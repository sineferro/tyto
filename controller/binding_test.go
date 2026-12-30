// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/machinetest"
)

func TestWrittenScalars(t *testing.T) {
	for _, c := range []struct {
		what, body, v string
		kind          Kind
		want          string
	}{
		{"a bool is not written as a string", `{"0":true}`, "0", Text, `{"0":true}`},
		{"a number and a quoted number are each written in their own form", `{"A":44,"B":"41.625000"}`, "45.5", Number,
			`{"A":46,"B":"45.500000"}`},
		{"a text that is no number of a part is written as it is, whatever blanks the captured one has", `{"0":"TAG-1   "}`,
			" X", Text, `{"0":" X"}`},
	} {
		t.Run(c.what, func(t *testing.T) {
			m := machinetest.New(clock.NewDriven(time.Unix(0, 0)), map[statekey.Key]machine.Value{
				"q": {Text: c.v, Validity: machine.Valid}})
			at := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
			var bs []BoundProperty
			for _, p := range []string{"/0", "/A", "/B"} {
				bs = append(bs, BoundProperty{Pointer: p, Key: "q", Kind: c.kind})
			}
			s := &Sim{binding: &Binding{At: func(string) []BoundProperty { return bs },
				Report: func(string) (machine.Value, time.Time, bool) {
					return machine.Value{Text: c.v, Validity: machine.Valid}, at, true
				}}}
			if got := string(s.withReadings("/x", []byte(c.body), Live(m.View()), nil)); got != c.want {
				t.Errorf("written %s = %s, want %s", c.body, got, c.want)
			}
		})
	}
}

// A place shows the words it states for the machine's, and the words of any place for one it states none for: at a string, and
// as true or false, however that is spelt, where the words are those.
func TestWrittenWords(t *testing.T) {
	const body = `{"State":"x","On":false}`
	for power, want := range map[string]string{statekey.PowerOff: `{"State":"Paused","On":false}`,
		statekey.PowerOn: `{"State":"On","On":true}`} {
		key := statekey.Region("host", statekey.PowerRegion)
		m := machinetest.New(clock.NewDriven(time.Unix(0, 0)), map[statekey.Key]machine.Value{
			key: {Text: power, Validity: machine.Valid}})
		s := &Sim{binding: &Binding{At: func(string) []BoundProperty {
			return []BoundProperty{{Pointer: "/State", Key: key, Kind: Text, Words: map[string]string{"off": "Paused"}},
				{Pointer: "/On", Key: key, Kind: Bool, Words: map[string]string{"off": "false", "on": "true"}}}
		}}}
		if got := string(s.withReadings("/x", []byte(body), Live(m.View()), nil)); got != want {
			t.Errorf("with the power %s, written %s, want %s", power, got, want)
		}
	}
}

// A place shows its other text while its guard does not hold, whatever the machine holds at its key.
func TestWrittenWhile(t *testing.T) {
	for key, want := range map[string]string{"true": `{"Now":"Enabled","On":true}`, "false": `{"Now":"Disabled","On":false}`,
		"": `{"Now":"Disabled","On":false}`} {
		values := map[statekey.Key]machine.Value{"part.boot.active": {Text: "true", Validity: machine.Valid}}
		if key != "" {
			values["part.key.active"] = machine.Value{Text: key, Validity: machine.Valid}
		}
		holds := platform.Guard{Key: "part.key.active", Equal: true, Word: "true"}
		words := map[string]string{"true": "Enabled", "false": "Disabled"}
		m := machinetest.New(clock.NewDriven(time.Unix(0, 0)), values)
		s := &Sim{binding: &Binding{At: func(string) []BoundProperty {
			return []BoundProperty{
				{Pointer: "/Now", Key: "part.boot.active", Kind: Text, Words: words, While: holds, Else: "Disabled"},
				{Pointer: "/On", Key: "part.boot.active", Kind: Bool, While: holds, Else: "false"}}
		}}}
		if got := string(s.withReadings("/x", []byte(`{"Now":"x","On":true}`), Live(m.View()), nil)); got != want {
			t.Errorf("where the guard's key holds %q, written %s, want %s", key, got, want)
		}
	}
}

// A place of what waits shows what does, else what is in effect, and is as captured only where the machine holds neither.
func TestWrittenUnheld(t *testing.T) {
	bound := BoundProperty{Pointer: "/A", Key: "waits", Unheld: "now", Kind: Text}
	alone := bound
	alone.Unheld = ""
	both := map[statekey.Key]string{"waits": "b", "now": "a"}
	for _, c := range []struct {
		b    BoundProperty
		held map[statekey.Key]string
		want string
	}{
		{bound, both, "b"}, {bound, map[statekey.Key]string{"now": "a"}, "a"}, {bound, nil, "x"},
		{alone, map[statekey.Key]string{"now": "a"}, "x"},
	} {
		values := map[statekey.Key]machine.Value{}
		for k, text := range c.held {
			values[k] = machine.Value{Text: text, Validity: machine.Valid}
		}
		m := machinetest.New(clock.NewDriven(time.Unix(0, 0)), values)
		s := &Sim{binding: &Binding{At: func(string) []BoundProperty { return []BoundProperty{c.b} }}}
		if got := string(s.withReadings("/x", []byte(`{"A":"x"}`), Live(m.View()), nil)); got != `{"A":"`+c.want+`"}` {
			t.Errorf("a place of %q, else %q, is written %s where %v is held, want %s", c.b.Key, c.b.Unheld, got, c.held, c.want)
		}
	}
}

// A defect is served as captured, whatever the binding holds for its places, since strict JSON reads none of it.
func TestDefectUnbound(t *testing.T) {
	t.Parallel()
	const twice = `{"A":44,"B":1,"B":2}`
	m := machinetest.New(clock.NewDriven(time.Unix(0, 0)), map[statekey.Key]machine.Value{
		"q": {Text: "45.5", Validity: machine.Valid}})
	s := &Sim{binding: &Binding{At: func(string) []BoundProperty { return []BoundProperty{{Pointer: "/A", Key: "q"}} }}}
	for body, want := range map[string]string{twice: twice, `{"A":44,"B":1}`: `{"A":46,"B":1}`} {
		res := Resource{Status: 200, Body: []byte(body), Defect: body == twice}
		served, _, _, changed := s.asServedWith("/x", res, nil, Live(m.View()))
		if string(served.Body) != want || changed != (body != want) {
			t.Errorf("%s is served as %s, changed %v; want %s", body, served.Body, changed, want)
		}
		if got := s.rendered("/x", res, Live(m.View())); string(got.Body) != want {
			t.Errorf("%s, the answer to a query, is written as %s; want %s", body, got.Body, want)
		}
	}
}

// A number that the machine was given is at the places that no row binds once it holds one, and under what a client set there,
// until that is forgotten.
func TestNumbersOverCapture(t *testing.T) {
	const body = `{"MACAddress":"M-1","Name":"x"}`
	const key = statekey.Key("q:/x#/MACAddress")
	unheld := machinetest.New(clock.NewDriven(time.Unix(0, 0)), nil)
	held := machinetest.New(clock.NewDriven(time.Unix(0, 0)), map[statekey.Key]machine.Value{
		key: {Text: "M-2", Validity: machine.Valid}})
	at := Place{"/x", "/MACAddress"}
	client := []StoredValue{{at, json.RawMessage(`"M-3"`)}, {Place{"/x", "/Name"}, json.RawMessage(`"y"`)}}
	for _, c := range []struct {
		name   string
		m      machine.Machine
		set    []StoredValue
		forget []Place
		want   string
	}{
		{"none given", unheld, nil, nil, body},
		{"given", held, nil, nil, `{"MACAddress":"M-2","Name":"x"}`},
		{"set by a client since", held, client, nil, `{"MACAddress":"M-3","Name":"y"}`},
		{"given again", held, client, []Place{at}, `{"MACAddress":"M-2","Name":"y"}`},
	} {
		s := &Sim{m: c.m, store: slices.Clone(c.set), binding: &Binding{At: func(string) []BoundProperty { return nil },
			Numbers: func(string) []BoundProperty { return []BoundProperty{{Pointer: "/MACAddress", Key: key, Kind: Text}} }}}
		s.Forget(c.forget)
		view := Live(c.m.View())
		ks, _ := s.keptAt("/x", view)
		got, _ := s.stored("/x", []byte(body), ks, nil, view)
		if got := string(s.withReadings("/x", got, view, nil)); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}
