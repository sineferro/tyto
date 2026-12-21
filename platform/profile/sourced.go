// SPDX-License-Identifier: BSD-3-Clause

package profile

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Sourced is one value in use that no capture supplied.
type Sourced struct {
	Name       string
	Value      any // text, or a []string where the row is a list
	From       From
	Controller string // the relayed controller the row describes; empty where the profile does not say
}

// Scope is which of a profile's values a node runs on: the errors, queries and sessions always, the writes and the
// controller's own body forms where its bodies are rebound from a model, the IPMI ones where the controller's set states
// that it serves IPMI, and the relays it serves.
type Scope struct {
	Modelled bool
	IPMI     bool
	Relays   []string // the relayed controllers served
}

// Sourced lists the values in use that no capture supplied, grouped by what they describe. A value is a row when its source is
// given and not the capture.
func (p Profile) Sourced(s Scope) []Sourced {
	if !s.Modelled {
		p.Writes, p.Bodies = Writes{}, Bodies{}
	}
	if !s.IPMI {
		p.IPMI = IPMI{}
	}
	served := map[string]Relay{}
	for _, id := range s.Relays {
		if r, ok := p.Relays[id]; ok {
			served[id] = r
		}
	}
	p.Relays = served
	// An answer to every query is all a level that gives one uses of its queries, and of its relays', since it answers
	// before a request is relayed. A collection is paged without a query, so a page size stays in use.
	if p.Queries.All.V.Status != 0 {
		p.Queries = Queries{All: p.Queries.All, AllAfter: p.Queries.AllAfter, PerPage: p.Queries.PerPage}
		for id, r := range p.Relays {
			r.Queries = Queries{PerPage: r.Queries.PerPage}
			p.Relays[id] = r
		}
	}
	rows := sourcedRows(reflect.ValueOf(p), "")
	if s.IPMI && p.IPMI.barred() {
		rows = append(rows, Sourced{Name: "IPMI roles", Value: "no role has access", From: Manual})
	}
	return rows
}

// A Value is recognised by this method, never by its type's name.
type sourcedValue interface{ origin() (From, any) }

func (v Value[T]) origin() (From, any) { return v.From, v.V }

var valueType = reflect.TypeFor[sourcedValue]()

// tag is what a field's sourced tag says:
// "<name>[,omitzero][,bytes][,fixed=<text>][,zero=<text>][,optional][,key=type][,empty=<text>][,controller]".
// On a struct or a map of structs the name is the prefix of its rows' names, and on a map of values it holds {key}
// where the entry's key goes; omitzero skips a zero value, bytes gives a string as its length, fixed gives that text
// in place of the value, zero gives that text in place of a zero value, key=type names a collection type by its
// lower-case type, empty names the empty key, and optional marks a form a family may leave out, and controller marks
// a map of structs keyed by controller id, whose rows each name that controller.
type tag struct {
	name, fixed, empty, zero          string
	omitZero, bytes, optional, byType bool
	fixes, controller                 bool
}

func parseTag(s string) (tag, error) {
	name, opts, _ := strings.Cut(s, ",")
	t := tag{name: name}
	if opts == "" {
		return t, nil
	}
	for _, o := range strings.Split(opts, ",") {
		switch k, v, _ := strings.Cut(o, "="); {
		case o == "omitzero":
			t.omitZero = true
		case o == "bytes":
			t.bytes = true
		case o == "optional":
			t.optional = true
		case o == "key=type":
			t.byType = true
		case o == "controller":
			t.controller = true
		case k == "fixed" && v != "":
			t.fixed, t.fixes = v, true
		case k == "empty" && v != "":
			t.empty = v
		case k == "zero" && v != "":
			t.zero = v
		default:
			return t, fmt.Errorf("unknown option %q", o)
		}
	}
	return t, nil
}

// renderers write each type a Value holds the way a row shows it.
var renderers = map[reflect.Type]func(any) string{
	reflect.TypeFor[Form]():               func(v any) string { return v.(Form).String() },
	reflect.TypeFor[Envelope]():           func(v any) string { return v.(Envelope).String() },
	reflect.TypeFor[Match]():              func(v any) string { return v.(Match).String() },
	reflect.TypeFor[string]():             func(v any) string { return v.(string) },
	reflect.TypeFor[time.Duration]():      func(v any) string { return v.(time.Duration).String() },
	reflect.TypeFor[int]():                func(v any) string { return strconv.Itoa(v.(int)) },
	reflect.TypeFor[bool]():               func(v any) string { return strconv.FormatBool(v.(bool)) },
	reflect.TypeFor[uint8]():              func(v any) string { return fmt.Sprintf("0x%02x", v) },
	reflect.TypeFor[Level]():              func(v any) string { return v.(Level).String() },
	reflect.TypeFor[IPMIUsers]():          func(v any) string { return v.(IPMIUsers).String() },
	reflect.TypeFor[IPMIInvalidSensor]():  func(v any) string { return v.(IPMIInvalidSensor).String() },
	reflect.TypeFor[IPMIDevice]():         func(v any) string { return v.(IPMIDevice).String() },
	reflect.TypeFor[WarmReset]():          func(v any) string { return v.(WarmReset).String() },
	reflect.TypeFor[IPMIAuthentication](): func(v any) string { return v.(IPMIAuthentication).String() },
	reflect.TypeFor[[]CipherSuite]():      func(v any) string { return suitesText(v.([]CipherSuite)) },
	reflect.TypeFor[[]CommandLevel]():     func(v any) string { return commandLevelsText(v.([]CommandLevel)) },
	reflect.TypeFor[[]OEMCommand]():       func(v any) string { return oemText(v.([]OEMCommand)) },
	reflect.TypeFor[[]BootOption]():       func(v any) string { return bootOptionsText(v.([]BootOption)) },
	reflect.TypeFor[Number]():             func(v any) string { return numberNames[v.(Number)] },
	reflect.TypeFor[Invalid]():            func(v any) string { return v.(Invalid).String() },
	reflect.TypeFor[Rule]():               func(v any) string { return v.(Rule).Support.String() },
	reflect.TypeFor[Refusal](): func(v any) string {
		r := v.(Refusal)
		return strconv.Itoa(r.Status) + " " + r.Message
	},
	reflect.TypeFor[Expansion](): func(v any) string {
		e := v.(Expansion)
		if e.Checked {
			return strconv.Itoa(e.Levels) + ", where the capture's own expands are rebuilt"
		}
		return strconv.Itoa(e.Levels)
	},
	reflect.TypeFor[ETag](): func(v any) string {
		e := v.(ETag)
		out := strconv.Itoa(e.Digits) + " digits"
		if e.Seeded {
			out += ", seeded"
		}
		if e.InBody == AsHeader {
			out += ", in the body as in the head"
		}
		return out
	},
	reflect.TypeFor[[][]string](): func(v any) string {
		h := v.([][]string)
		if len(h) == 0 {
			return "no headers"
		}
		names := make([]string, len(h))
		for i, x := range h {
			if len(x) > 0 {
				names[i] = x[0]
			}
		}
		return strings.Join(names, ", ")
	},
	reflect.TypeFor[EntryForms](): func(v any) string {
		f := v.(EntryForms)
		out := "booleans " + spellingNames[f.Bools]
		if f.Invalid != "" {
			out += ", invalid " + strconv.Quote(f.Invalid)
		}
		if f.Stale != "" {
			out += ", stale mark at " + f.Stale
		}
		return out
	},
	reflect.TypeFor[Answer](): func(v any) string {
		a := v.(Answer)
		out := strconv.Itoa(a.Status)
		for _, h := range a.Headers {
			if len(h) == 2 && strings.EqualFold(h[0], "WWW-Authenticate") {
				out += " " + h[1]
			}
		}
		return out
	},
	reflect.TypeFor[Named](): func(v any) string { n := v.(Named); return n.Type + " " + strconv.Quote(n.Name) },
	reflect.TypeFor[Token](): func(v any) string {
		t := v.(Token)
		return strconv.Itoa(t.Length) + " of " + strconv.Itoa(len(t.Alphabet)) + " characters"
	},
}

// String is the surface as a family file names it.
func (s Surface) String() string { return surfaceNames[s] }

// checkSourced walks t, a struct, over its types alone, so a field no value reaches still fails: every exported field
// is a Value of a type the rows render, a struct or a map of structs, or a map of Values keyed by a string or a Stringer;
// each has its tag, and no two rows have one name.
func checkSourced(t reflect.Type) error {
	return checkSourcedAt(t, "", map[string]bool{})
}

func checkSourcedAt(t reflect.Type, prefix string, names map[string]bool) error {
	if t.Kind() != reflect.Struct {
		return errors.New("not a struct")
	}
	for f := range t.Fields() {
		if !f.IsExported() {
			return fmt.Errorf("field %s is not exported", f.Name)
		}
		raw := f.Tag.Get("sourced")
		tg, err := parseTag(raw)
		if err != nil {
			return fmt.Errorf("field %s: %w", f.Name, err)
		}
		row := func(name string, v reflect.Type) error {
			switch {
			case tg.name == "":
				return fmt.Errorf("field %s has no name", f.Name)
			case names[prefix+name]:
				return fmt.Errorf("field %s repeats the name %s", f.Name, prefix+name)
			case renderers[v.Field(0).Type] == nil:
				return fmt.Errorf("field %s holds a type no row renders", f.Name)
			case tg.bytes && v.Field(0).Type.Kind() != reflect.String:
				return fmt.Errorf("field %s takes bytes of what is not text", f.Name)
			}
			names[prefix+name] = true
			return nil
		}
		switch ft := f.Type; {
		case ft.Kind() == reflect.Pointer:
			err = fmt.Errorf("field %s is a pointer", f.Name)
		case ft.Implements(valueType):
			err = row(tg.name, ft)
		case ft.Kind() == reflect.Struct:
			err = checkSourcedAt(ft, prefix+tg.name, names)
		case ft.Kind() == reflect.Map && ft.Key().Kind() != reflect.String && !ft.Key().Implements(stringer):
			err = fmt.Errorf("field %s is a map not keyed by text", f.Name)
		case ft.Kind() == reflect.Map && ft.Elem().Implements(valueType):
			err = row(tg.name, ft.Elem())
		case ft.Kind() == reflect.Map && ft.Elem().Kind() == reflect.Struct:
			err = checkSourcedAt(ft.Elem(), prefix+tg.name, names)
		default:
			err = fmt.Errorf("field %s is of a kind a row cannot come from", f.Name)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

var stringer = reflect.TypeFor[fmt.Stringer]()

func init() {
	if err := checkSourced(reflect.TypeFor[Profile]()); err != nil {
		panic("profile: " + err.Error())
	}
}

// sourcedRows are the rows of v, a struct checkSourced passed, each name after prefix, in field order, a map's by its keys.
func sourcedRows(v reflect.Value, prefix string) []Sourced {
	var out []Sourced
	for i := range v.NumField() {
		f := v.Type().Field(i)
		raw := f.Tag.Get("sourced")
		tg, _ := parseTag(raw)
		fv := v.Field(i)
		switch {
		case f.Type.Implements(valueType):
			out = append(out, rowOf(fv, prefix+tg.name, tg)...)
		case f.Type.Kind() == reflect.Struct:
			out = append(out, sourcedRows(fv, prefix+tg.name)...)
		case f.Type.Kind() == reflect.Map:
			keys := fv.MapKeys()
			slices.SortFunc(keys, func(a, b reflect.Value) int { return strings.Compare(keyText(a), keyText(b)) })
			for _, k := range keys {
				if e := fv.MapIndex(k); f.Type.Elem().Implements(valueType) {
					out = append(out, rowOf(e, strings.ReplaceAll(prefix+tg.name, "{key}", keyName(k, tg)), tg)...)
				} else {
					rows := sourcedRows(e, prefix+tg.name)
					if tg.controller {
						for i := range rows {
							rows[i].Controller = keyText(k)
						}
					}
					out = append(out, rows...)
				}
			}
		}
	}
	return out
}

func keyText(k reflect.Value) string {
	if s, ok := k.Interface().(fmt.Stringer); ok {
		return s.String()
	}
	return k.String()
}

// keyName is a map key as a row's name gives it.
func keyName(k reflect.Value, tg tag) string {
	s := keyText(k)
	switch {
	case s == "" && tg.empty != "":
		return tg.empty
	case tg.byType:
		return strings.ToLower(strings.TrimSuffix(s, "Collection"))
	}
	return s
}

func rowOf(v reflect.Value, name string, tg tag) []Sourced {
	from, val := v.Interface().(sourcedValue).origin()
	if from == Capture || from == "" || tg.omitZero && reflect.ValueOf(val).IsZero() {
		return nil
	}
	text := renderers[reflect.TypeOf(val)](val)
	switch {
	case tg.zero != "" && reflect.ValueOf(val).IsZero():
		text = tg.zero
	case tg.fixes:
		text = tg.fixed
	case tg.bytes:
		text = strconv.Itoa(len(text)) + " bytes"
	}
	return []Sourced{{Name: name, Value: text, From: from}}
}

// WriteForm is a refusal a controller writes, and whether a family may leave it unset.
type WriteForm struct {
	Refusal  Refusal
	Optional bool
	Args     string // the arguments it comes with, as its args tag names them
}

// Forms are the refusals the writes hold, in the order they are declared.
func (w Writes) Forms() []WriteForm {
	var out []WriteForm
	v := reflect.ValueOf(w)
	for i := range v.NumField() {
		if r, ok := v.Field(i).Interface().(Value[Refusal]); ok {
			tg, _ := parseTag(v.Type().Field(i).Tag.Get("sourced"))
			out = append(out, WriteForm{Refusal: r.V, Optional: tg.optional, Args: v.Type().Field(i).Tag.Get("args")})
		}
	}
	return out
}
