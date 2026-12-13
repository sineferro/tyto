// SPDX-License-Identifier: BSD-3-Clause

package logx

import (
	"context"
	"encoding"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/wire"
)

const redacted = "[redacted]"

// Values nested deeper than this are not walked; a cycle would otherwise never end.
const maxDepth = 32

// New returns a JSON-lines slog logger that writes to w at Info and above, whose time comes from clk and whose every
// line carries mode, node and component as attributes of those names. They are labels written as given: mode and
// component say how the process runs and which part of it is logging, and node which node, which may be empty.
// Keys in redact are matched without case, at any depth, wherever the package doc says a secret may sit. A nil redact
// redacts nothing. Loggers derived with With or WithGroup keep the redaction, the clock and the labels.
func New(w io.Writer, clk clock.Clock, mode, node, component string, redact []string) *slog.Logger {
	r := redactor{keys: make(map[string]bool, len(redact))}
	for _, k := range redact {
		r.keys[strings.ToLower(k)] = true
	}
	h := slog.NewJSONHandler(w, &slog.HandlerOptions{ReplaceAttr: r.replace})
	return slog.New(clockHandler{h, clk}).With("mode", mode, "node", node, "component", component)
}

// clockHandler stamps records from the injected clock; slog itself reads the wall clock.
type clockHandler struct {
	slog.Handler
	clk clock.Clock
}

func (h clockHandler) Handle(ctx context.Context, r slog.Record) error {
	r.Time = h.clk.Now()
	return h.Handler.Handle(ctx, r)
}

func (h clockHandler) WithAttrs(as []slog.Attr) slog.Handler {
	return clockHandler{h.Handler.WithAttrs(as), h.clk}
}

func (h clockHandler) WithGroup(name string) slog.Handler {
	return clockHandler{h.Handler.WithGroup(name), h.clk}
}

type redactor struct{ keys map[string]bool }

func (r redactor) secret(key string) bool { return r.keys[strings.ToLower(key)] }

func (r redactor) replace(groups []string, a slog.Attr) slog.Attr {
	if len(groups) == 0 {
		switch {
		case a.Key == slog.TimeKey && a.Value.Kind() == slog.KindTime:
			return slog.String("ts", a.Value.Time().UTC().Format(time.RFC3339Nano))
		case a.Key == slog.LevelKey && a.Value.Kind() == slog.KindAny:
			return slog.String(slog.LevelKey, strings.ToLower(a.Value.String()))
		}
	}
	// slog never passes a group attr itself here, only its members with the group in groups.
	for _, g := range groups {
		if r.secret(g) {
			return slog.String(a.Key, redacted)
		}
	}
	if r.secret(a.Key) {
		return slog.String(a.Key, redacted)
	}
	if a.Value.Kind() == slog.KindAny {
		return slog.Any(a.Key, r.value("", reflect.ValueOf(a.Value.Any()), 0))
	}
	return a
}

var (
	headerType    = reflect.TypeFor[wire.Header]()
	timeType      = reflect.TypeFor[time.Time]()
	errorType     = reflect.TypeFor[error]()
	valuerType    = reflect.TypeFor[slog.LogValuer]()
	marshalerType = reflect.TypeFor[json.Marshaler]()
	textType      = reflect.TypeFor[encoding.TextMarshaler]()
)

// value turns v into plain JSON data, redacting by key at every depth. slog hands a composite value
// to encoding/json whole, which never shows us a header's name or a nested key. A LogValuer is
// resolved and walked like any value; a type that renders itself (json.Marshaler, TextMarshaler) is trusted to keep its
// own secrets.
func (r redactor) value(key string, v reflect.Value, depth int) any {
	if r.secret(key) {
		return redacted
	}
	if !v.IsValid() {
		return nil
	}
	if depth > maxDepth {
		return "[too deep]"
	}
	if (v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface) && v.IsNil() {
		return nil
	}
	t := v.Type()
	switch {
	case t == headerType:
		h := v.Interface().(wire.Header)
		if r.secret(h.Name) {
			h.Value, h.Raw = redacted, h.Name+": "+redacted
		}
		return map[string]any{"Name": h.Name, "Value": h.Value, "Raw": h.Raw}
	case t == timeType:
		return v.Interface().(time.Time).UTC().Format(time.RFC3339Nano)
	case t.Implements(valuerType):
		return r.value("", reflect.ValueOf(v.Interface().(slog.LogValuer).LogValue().Resolve().Any()), depth+1)
	case t.Implements(marshalerType):
		b, err := v.Interface().(json.Marshaler).MarshalJSON()
		if err != nil || !json.Valid(b) {
			return "[unencodable " + t.String() + "]"
		}
		return json.RawMessage(b)
	case t.Implements(textType):
		b, err := v.Interface().(encoding.TextMarshaler).MarshalText()
		if err != nil {
			return "[unencodable " + t.String() + "]"
		}
		return string(b)
	case t.Implements(errorType):
		return v.Interface().(error).Error()
	}
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface:
		return r.value("", v.Elem(), depth+1)
	case reflect.Bool:
		return v.Bool()
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return v.Int()
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return v.Uint()
	case reflect.Float32, reflect.Float64:
		f := v.Float()
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return strconv.FormatFloat(f, 'g', -1, 64) // else the whole value fails to encode
		}
		return f
	case reflect.String:
		return v.String()
	case reflect.Slice:
		if v.IsNil() {
			return nil
		}
		if t.Elem().Kind() == reflect.Uint8 {
			return base64.StdEncoding.EncodeToString(v.Bytes())
		}
		fallthrough
	case reflect.Array:
		out := make([]any, v.Len())
		for i := range out {
			out[i] = r.value("", v.Index(i), depth+1)
		}
		return out
	case reflect.Map:
		if v.IsNil() {
			return nil
		}
		out := make(map[string]any, v.Len())
		for it := v.MapRange(); it.Next(); {
			k := fmt.Sprint(it.Key().Interface())
			out[k] = r.value(k, it.Value(), depth+1)
		}
		return out
	case reflect.Struct:
		out := make(map[string]any)
		for i := range v.NumField() {
			f := t.Field(i)
			name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			if !f.IsExported() || name == "-" {
				continue
			}
			if name == "" {
				name = f.Name
			}
			out[name] = r.value(name, v.Field(i), depth+1)
		}
		return out
	}
	return "[" + v.Kind().String() + "]"
}
