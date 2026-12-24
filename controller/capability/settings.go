// SPDX-License-Identifier: BSD-3-Clause

package capability

import (
	"cmp"
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/platform"
	"github.com/sineferro/tyto/platform/profile"
)

// staged is the staged-settings capability: the settings a resource holds at one pointer, its BIOS's attributes by
// default, written to the settings object it links, judged by the attribute registry the capture holds for them, else
// by their captured kinds and the enumerations given, and applied by the machine.
type staged struct {
	live, pending string
	at            []string // the tokens of the pointer the settings sit at
	computer      string
	refuse        bool                       // a write of the current settings is refused, not staged
	full          bool                       // the settings object shows every setting, not the changes alone
	now           bool                       // the changes apply at once, not at the next POST
	attrs         []string                   // the settings, in captured order
	captured      map[string]json.RawMessage // each setting's captured value
	kinds         map[string]byte            // each setting's captured JSON kind
	integral      map[string]bool            // the numeric settings captured as integers
	enums         map[string][]string
	registry      map[string]attribute // the captured attribute registry's settings; nil for none
	registryAt    string               // where the capture holds it
	failing       bool                 // an apply may fail, showing its message in the current settings
}

// applyResults is where the current settings show the messages of an apply that failed.
var applyResults = redfish.Pointer("@Redfish.Settings", "Messages")

func buildStaged(s *Set, b *building, caps platform.Capabilities) error {
	c := caps.StagedSettings
	sys, err := b.systemOf()
	if err != nil {
		return err
	}
	live, object := sys.Bios.ID, ""
	if c.Resource != "" {
		if live, err = b.resolved(c.Resource); err != nil {
			return err
		}
	}
	if c.Object != "" {
		if object, err = b.resolved(c.Object); err != nil {
			return err
		}
	}
	tokens, ok := redfish.Tokens(cmp.Or(c.Attributes, "/Attributes"))
	res, captured := b.ctx.Source.Captured(live)
	var settings struct {
		Settings struct{ SettingsObject ref } `json:"@Redfish.Settings"`
	}
	if !ok || len(tokens) == 0 || !captured || live == "" || res.Status/100 != 2 || len(res.Body) > maxBody ||
		json.Unmarshal(res.Body, &settings) != nil {
		return ErrConfig
	}
	pending := settings.Settings.SettingsObject.ID
	below := func(p string) bool { return strings.HasPrefix(pending, p+"/") }
	if pending == "" || pending == live || object != "" && pending != object ||
		object == "" && !below(b.ctx.System) && !below(live) {
		return ErrConfig
	}
	at, err := redfish.Locate(res.Body, cmp.Or(c.Attributes, "/Attributes"))
	if err != nil {
		return ErrConfig
	}
	ms, err := redfish.Members(res.Body[at.Start:at.End])
	if err != nil || len(ms) > maxMembers*16 {
		return ErrConfig
	}
	st := &staged{live: live, pending: pending, at: tokens, computer: b.ctx.Computer, refuse: c.LivePatch == "refuse",
		full: c.Copy == "full", now: c.ApplyOn == "immediate", captured: map[string]json.RawMessage{},
		kinds: map[string]byte{}, integral: map[string]bool{}, enums: b.ctx.Enumerations, failing: c.ApplyFailure != nil}
	st.registry, st.registryAt = registry(b.ctx.Source, res.Body)
	for _, mb := range ms {
		var name string
		v := res.Body[at.Start+mb.Value.Start : at.Start+mb.Value.End]
		if json.Unmarshal(res.Body[at.Start+mb.Key.Start:at.Start+mb.Key.End], &name) != nil || name == "" ||
			strings.Contains(name, "/") {
			return ErrConfig
		}
		st.attrs = append(st.attrs, name)
		st.captured[name] = v
		st.kinds[name] = controller.JSONKind(v)
		st.integral[name] = controller.JSONKind(v) == '0' && !strings.ContainsAny(string(v), ".eE")
	}
	s.staged = st
	s.parts = append(s.parts, st)
	return nil
}

// pointer is where a setting sits in the current settings and the settings object.
func (st *staged) pointer(name string) string {
	return redfish.Pointer(append(slices.Clone(st.at), name)...)
}

func (st *staged) claims() []controller.Place {
	out := []controller.Place{{Path: st.pending, Pointer: redfish.Pointer(st.at...)}}
	for _, a := range st.attrs {
		out = append(out, controller.Place{Path: st.live, Pointer: st.pointer(a)})
	}
	if st.failing {
		out = append(out, controller.Place{Path: st.live, Pointer: applyResults})
	}
	return out
}

func (st *staged) properties(out map[controller.Place]controller.WriteRule) {
	for _, a := range st.attrs {
		out[controller.Place{Path: st.pending, Pointer: st.pointer(a)}] = controller.WriteRule{Class: controller.WriteBound,
			ReadOnly: st.registry[a].readOnly}
		if st.refuse {
			out[controller.Place{Path: st.live, Pointer: st.pointer(a)}] = controller.WriteRule{ReadOnly: true}
		}
	}
}

func (st *staged) sourced() []profile.Sourced {
	out := []profile.Sourced{{Name: "BIOS attribute registry", Value: "none captured: each attribute judged by its " +
		"captured kind and enumeration; no registry served", From: profile.Provisional}}
	switch {
	case st.registry != nil:
		out[0].Value, out[0].From = "captured at "+st.registryAt, profile.Capture
	case st.registryAt != "":
		out[0].Value = "named at " + st.registryAt + " but not read whole: each attribute judged by its captured kind " +
			"and enumeration; no registry served"
	}
	for _, a := range st.attrs {
		if _, registered := st.registry[a]; registered {
			continue
		}
		if _, listed := st.enums[a]; !listed && (st.kinds[a] == '"' || st.kinds[a] == 'n') {
			out = append(out, profile.Sourced{Name: "BIOS enumeration of " + a, Value: "none captured: any value of the " +
				"attribute's type", From: profile.Provisional})
		}
	}
	return out
}

// readBack is v, the value of setting a, as a read shows it: a password reads as null, as the registry's type has it
// write-only.
func (st *staged) readBack(a, v string) string {
	if st.registry[a].kind == "Password" {
		return "null"
	}
	return v
}

// attribute is the name of the setting a pointer into the settings object names.
func (st *staged) attribute(pointer string) (string, bool) {
	tokens, ok := redfish.Tokens(pointer)
	if !ok || len(tokens) != len(st.at)+1 || !slices.Equal(tokens[:len(st.at)], st.at) {
		return "", false
	}
	return tokens[len(st.at)], true
}

func (st *staged) act(props []controller.Property, _ machine.Instant) machine.Act {
	settings := map[string]string{}
	for _, p := range props {
		name, ok := st.attribute(p.Pointer)
		if !ok {
			return nil
		}
		settings[name] = st.canonical(name, p.Value)
	}
	return machine.Stage{Computer: st.computer, Settings: settings, Now: st.now}
}

// canonical is a BIOS value as the computer holds it: JSON of the attribute's captured kind.
func (st *staged) canonical(name string, v json.RawMessage) string {
	var s string
	isString := v[0] == '"' && json.Unmarshal(v, &s) == nil
	switch {
	case st.integral[name]:
		n, _ := strconv.ParseInt(cmp.Or(s, string(v)), 10, 64)
		return strconv.FormatInt(n, 10)
	case st.kinds[name] == '0' && isString, st.kinds[name] == 'b' && isString:
		return s
	case st.kinds[name] == 'n' && isString:
		return string(quoted(s))
	}
	return string(v)
}

// check judges a BIOS value by its registry, then by the registry stand-in: an enumeration takes its values, a free
// string any string, and a number or a boolean its own kind or a string that reads as one.
func (st *staged) check(p controller.Property) controller.Verdict {
	name, ok := st.attribute(p.Pointer)
	if !ok {
		return controller.Unjudged
	}
	// The registry stands in for the enumerations given; where it and the captured kind disagree, the value must
	// pass both, as a unit would refuse what either refuses. A setting captured null shows no kind to disagree with.
	registered := controller.Unjudged
	if a, ok := st.registry[name]; ok {
		registered = a.judge(p.Value)
		if registered != controller.Unjudged && (registered != controller.Passed || st.kinds[name] == 'n') {
			return registered
		}
	}
	if list, ok := st.enums[name]; ok && registered == controller.Unjudged {
		return in(p.Value, list)
	}
	v := p.Value
	var s string
	isString := json.Unmarshal(v, &s) == nil && v[0] == '"'
	ok = false
	switch st.kinds[name] {
	case '"':
		ok = isString
	case 'n':
		ok = isString || string(v) == "null"
	case '0':
		text := string(v)
		if isString {
			text = s
		}
		_, err := strconv.ParseInt(text, 10, 64)
		ok = err == nil
		if !st.integral[name] {
			var n json.Number
			ok = controller.JSONKind(v) == '0' ||
				isString && json.Unmarshal([]byte(s), &n) == nil && s != "" && strings.IndexByte("-0123456789", s[0]) >= 0
		}
	case 'b':
		ok = controller.JSONKind(v) == 'b' || isString && (s == "true" || s == "false")
	}
	if !ok {
		return controller.TypeError
	}
	return controller.Passed
}

// value is the setting at key as a body can show it: JSON, or "" for none.
func value(snap machine.Instant, key machine.Key) string {
	if v := text(snap, key); json.Valid([]byte(v)) {
		return v
	}
	return ""
}

// shown is the current settings the machine holds, at the live resource; at the settings object, the changes staged,
// or with a full copy every setting, staged, current or as captured.
func (st *staged) shown(path string, snap machine.Instant) []controller.Property {
	var out []controller.Property
	switch path {
	case st.live:
		for _, a := range st.attrs {
			if v := value(snap, machine.Setting(st.computer, a)); v != "" {
				out = append(out, controller.Property{Pointer: st.pointer(a), Value: json.RawMessage(st.readBack(a, v))})
			}
		}
		if id := text(snap, machine.Region(st.computer, machine.ApplyFailed)); id != "" {
			msg, _ := json.Marshal([]struct {
				ID       string `json:"MessageId"`
				Severity string `json:"MessageSeverity"`
			}{{id, "Critical"}})
			out = append(out, controller.Property{Pointer: applyResults, Value: msg})
		}
		return out
	case st.pending:
	default:
		return nil
	}
	attrs := []byte("{")
	for _, a := range st.attrs {
		v := value(snap, machine.Staged(st.computer, a))
		if v == "" && st.full {
			v = cmp.Or(value(snap, machine.Setting(st.computer, a)), string(st.captured[a]))
		}
		if v != "" {
			if len(attrs) > 1 {
				attrs = append(attrs, ',')
			}
			attrs = append(append(append(attrs, quoted(a)...), ':'), st.readBack(a, v)...)
		}
	}
	if len(attrs) > 1 {
		out = append(out, controller.Property{Pointer: redfish.Pointer(st.at...), Value: append(attrs, '}')})
	}
	return out
}
