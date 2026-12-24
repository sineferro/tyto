// SPDX-License-Identifier: BSD-3-Clause

// Package strictjson reads and writes the JSON of a capture directory: a value read with nothing missing, unknown or null,
// a value written as one line, and a file replaced whole.
package strictjson

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Decode reads one value into v with encoding/json/v2, whose
// Unmarshal refuses keys in another case, keys twice, unknown fields, trailing data and arrays of
// another length, which v1 accepts. A null it would take as empty, so the scan refuses it first.
// Its refusals give the offset alone: the library's words quote names, numbers and bytes of the data.
func Decode(data []byte, v any) error {
	dec := jsontext.NewDecoder(bytes.NewReader(data))
	for {
		tok, err := dec.ReadToken()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("not valid JSON after offset %d", dec.InputOffset())
		}
		if tok.Kind() == 'n' {
			return errors.New("a null member")
		}
	}
	if err := json.Unmarshal(data, v, json.RejectUnknownMembers(true)); err != nil {
		if e, ok := errors.AsType[*json.SemanticError](err); ok {
			return fmt.Errorf("a value not of the format after offset %d", e.ByteOffset)
		}
		return errors.New("a value not of the format")
	}
	return present(data, reflect.TypeOf(v).Elem(), "")
}

// present refuses an object that lacks a field of t, the type it was read into: the zero values
// Unmarshal leaves cannot tell a missing field from an empty one. Fields marked omitempty or
// omitzero are optional. It runs on data Unmarshal has taken into t.
func present(data []byte, t reflect.Type, at string) error {
	missing, err := presentIn(jsontext.NewDecoder(bytes.NewReader(data)), t)
	if err != nil {
		return err
	}
	if missing != "" {
		return fmt.Errorf("no %s", at+missing)
	}
	return nil
}

// presentIn reads the next value of d as one of type t, and returns the path below it of the first field it lacks
// in the order of t's fields, depth first, or "" when it lacks none.
func presentIn(d *jsontext.Decoder, t reflect.Type) (string, error) {
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() == reflect.Slice {
		if err := expect(d, '['); err != nil {
			return "", err
		}
		var missing string
		for i := 0; d.PeekKind() != ']'; i++ {
			m, err := presentIn(d, t.Elem())
			if err != nil {
				return "", err
			}
			if m != "" && missing == "" {
				missing = "/" + strconv.Itoa(i) + m
			}
		}
		return missing, expect(d, ']')
	}
	if t.Kind() != reflect.Struct || t == reflect.TypeFor[time.Time]() {
		return "", d.SkipValue()
	}
	if err := expect(d, '{'); err != nil {
		return "", err
	}
	fs := fieldsOf(t)
	seen, below := make([]bool, len(fs.list)), make([]string, len(fs.list))
	for d.PeekKind() != '}' {
		tok, err := d.ReadToken()
		if err != nil {
			return "", err
		}
		i, ok := fs.at[tok.String()]
		if !ok {
			if err := d.SkipValue(); err != nil {
				return "", err
			}
			continue
		}
		seen[i] = true
		if below[i], err = presentIn(d, fs.list[i].t); err != nil {
			return "", err
		}
	}
	if err := expect(d, '}'); err != nil {
		return "", err
	}
	for i, f := range fs.list {
		switch {
		case !seen[i] && !f.optional:
			return "/" + f.name, nil
		case below[i] != "":
			return "/" + f.name + below[i], nil
		}
	}
	return "", nil
}

// expect reads the next token of d, which must be of kind k.
func expect(d *jsontext.Decoder, k jsontext.Kind) error {
	tok, err := d.ReadToken()
	if err == nil && tok.Kind() != k {
		err = errors.New("a value of another kind")
	}
	return err
}

// structFields are the fields of a struct type by their JSON names, in the type's order.
type structFields struct {
	list []structField
	at   map[string]int
}

type structField struct {
	name     string
	optional bool
	t        reflect.Type
}

// fieldCache holds the fields of each struct type present has met: a type's tags are read once, not once a line.
var fieldCache sync.Map

func fieldsOf(t reflect.Type) structFields {
	if fs, ok := fieldCache.Load(t); ok {
		return fs.(structFields)
	}
	fs := structFields{at: map[string]int{}}
	for i := range t.NumField() {
		name, opts, _ := strings.Cut(t.Field(i).Tag.Get("json"), ",")
		fs.at[name] = len(fs.list)
		fs.list = append(fs.list, structField{name, opts == "omitempty" || opts == "omitzero", t.Field(i).Type})
	}
	fieldCache.Store(t, fs)
	return fs
}

// Line is v as one line. Nil lists and maps are written empty, so no line holds a null, but for
// a field marked omitzero, which is left out.
func Line(v any) ([]byte, error) {
	b, err := json.Marshal(v, json.Deterministic(true))
	return append(b, '\n'), err
}

// CheckedLine is v as one line once check takes it; an error names what v is.
func CheckedLine[T any](what string, v T, check func(T) error) ([]byte, error) {
	err := check(v)
	var line []byte
	if err == nil {
		line, err = Line(v)
	}
	if err != nil {
		return nil, fmt.Errorf("capdir: %s: %w", what, err)
	}
	return line, nil
}

// Replace writes data to a new file under root and renames it over name.
func Replace(root *os.Root, name string, data []byte) error {
	temp := TempName(name)
	f, err := root.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err == nil {
		err = root.Rename(temp, name)
	}
	if err != nil {
		return errors.Join(err, root.Remove(temp))
	}
	return nil
}

// TempName is the file Replace writes before renaming it over name; a kill can leave it.
func TempName(name string) string { return "." + name + ".tmp" }
