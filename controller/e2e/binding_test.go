// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/machinetest"
)

const (
	readingsPath = "/redfish/v1/Chassis/1/Sensors/Readings"
	readingsBody = `{"@odata.id":"/redfish/v1/Chassis/1/Sensors/Readings","A":52, "B":12.18,"C":"38.375000","D":38.375,` +
		`"E":88,"F":"x","G":3e5,"H":null,"I":"abc","@odata.etag":"\"capturedtag01\""}`
	capturedTag = `"capturedtag01"`
)

// boundSim is a controller answering readingsPath with b, its readings the machine's values.
func boundSim(t *testing.T, values map[statekey.Key]string, b controller.Binding) *controller.Sim {
	t.Helper()
	return capturedAs(t, values, b, readingsBody, hdr("ETag", capturedTag, "OData-Version", "4.0"))
}

// capturedAs is boundSim with readingsPath captured as body under head.
func capturedAs(t *testing.T, values map[statekey.Key]string, b controller.Binding, body string, head []wire.Header,
) *controller.Sim {
	t.Helper()
	clk := clock.NewDriven(epoch)
	src := held{answers: map[string]controller.Resource{readingsPath: {Status: 200, Body: []byte(body),
		Header: head}}, head: own}
	s, err := controller.New(src, wrapped, machinetest.New(clk, readable(values)), clk, controller.WithBinding(b))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// readable is values as readings the machine holds and can read.
func readable(values map[statekey.Key]string) map[statekey.Key]machine.Value {
	out := map[statekey.Key]machine.Value{}
	for k, v := range values {
		out[k] = machine.Value{Text: v, Validity: machine.Valid}
	}
	return out
}

func binding(e profile.ETag, bs ...controller.BoundProperty) controller.Binding {
	return controller.Binding{ETag: func(string) profile.ETag { return e }, At: func(path string) []controller.BoundProperty {
		if path == readingsPath {
			return bs
		}
		return nil
	}}
}

func get(s *controller.Sim, path string) controller.Answer {
	return s.Do(context.Background(), &controller.Request{Method: "GET", Path: path})
}

var lower24 = profile.ETag{Digits: 24}

func TestBinding(t *testing.T) {
	asCaptured, shortest := profile.AsCaptured, profile.Shortest
	all := []controller.BoundProperty{{Pointer: "/A", Key: "a", Number: asCaptured},
		{Pointer: "/B", Key: "b", Number: asCaptured},
		{Pointer: "/C", Key: "c", Number: asCaptured}, {Pointer: "/D", Key: "d", Number: shortest}}
	t.Run("a bound property is written from the machine in its form; every other byte is as captured", func(t *testing.T) {
		for _, c := range []struct {
			name   string
			values map[statekey.Key]string
			want   string
		}{
			{"moved", map[statekey.Key]string{"a": "53", "b": "12.2", "c": "42", "d": "42.000"},
				`"A":53, "B":12.20,"C":"42.000000","D":42,`},
			{"rounded half away from zero", map[statekey.Key]string{"a": "52.5", "b": "-9.995", "c": "38.6", "d": "-0.50"},
				`"A":53, "B":-10.00,"C":"38.600000","D":-0.5,`},
			{"no negative zero", map[statekey.Key]string{"a": "-0.4", "b": "-0.001", "c": "-0.000000", "d": "-0.000"},
				`"A":0, "B":0.00,"C":"0.000000","D":0,`},
		} {
			got := get(boundSim(t, c.values, binding(lower24, all...)), readingsPath)
			want := `{"@odata.id":"/redfish/v1/Chassis/1/Sensors/Readings",` + c.want +
				`"E":88,"F":"x","G":3e5,"H":null,"I":"abc","@odata.etag":`
			if got.Status != 200 || len(got.Body) < len(want) || string(got.Body[:len(want)]) != want {
				t.Errorf("%s: %d %s, want it to begin %s", c.name, got.Status, got.Body, want)
			}
		}
	})
	t.Run("a value the machine does not hold, or a literal no form writes, is as captured", func(t *testing.T) {
		values := map[statekey.Key]string{"g": "4", "h": "5", "i": "6", "f": "7"}
		s := boundSim(t, values, binding(lower24, controller.BoundProperty{Pointer: "/A", Key: "absent", Number: asCaptured},
			controller.BoundProperty{Pointer: "/I", Key: "i", Number: asCaptured},
			controller.BoundProperty{Pointer: "/F", Key: "f", Number: shortest},
			controller.BoundProperty{Pointer: "/Z", Key: "g"},
			controller.BoundProperty{Pointer: "/C", Key: "i", Number: shortest}))
		if got := get(s, readingsPath); string(got.Body) != readingsBody || !reflect.DeepEqual(without(got.Header, "Date"),
			hdr("ETag", capturedTag, "OData-Version", "4.0")) {
			t.Errorf("%v %s, want the captured head and body", got.Header, got.Body)
		}
	})
	t.Run("a value the machine holds but cannot read is as captured", func(t *testing.T) {
		clk := clock.NewDriven(epoch)
		m := machinetest.New(clk, map[statekey.Key]machine.Value{"a": {Text: "45", Validity: machine.Unpowered},
			"b": {Text: "13.01", Validity: machine.Valid}})
		src := held{answers: map[string]controller.Resource{readingsPath: {Status: 200, Body: []byte(readingsBody),
			Header: hdr("ETag", capturedTag)}}, head: own}
		s, err := controller.New(src, wrapped, m, clk, controller.WithBinding(binding(lower24, all[0], all[1])))
		if err != nil {
			t.Fatal(err)
		}
		if got := get(s, readingsPath); !bytes.Contains(got.Body, []byte(`"A":52, "B":13.01,`)) {
			t.Errorf("%s, want A as captured and B from the machine", got.Body)
		}
	})
	t.Run("a place held apart shows its captured literal until its quantity first moves, then the machine's", func(t *testing.T) {
		apart := binding(lower24, controller.BoundProperty{Pointer: "/A", Key: "a", Number: asCaptured, Apart: true}, all[1])
		apart.Apart = map[statekey.Key]string{"a": "50"}
		rig := func(a string) (*controller.Sim, *machinetest.Machine) {
			clk := clock.NewDriven(epoch)
			m := machinetest.New(clk, readable(map[statekey.Key]string{"a": a, "b": "12.18"}))
			src := held{answers: map[string]controller.Resource{readingsPath: {Status: 200, Body: []byte(readingsBody),
				Header: hdr("ETag", capturedTag, "OData-Version", "4.0")}}, head: own}
			s, err := controller.New(src, wrapped, m, clk, controller.WithBinding(apart))
			if err != nil {
				t.Fatal(err)
			}
			return s, m
		}
		set := func(m *machinetest.Machine, v string) {
			m.Publish(machine.Command{}, machine.Change{Key: "a", Value: machine.Value{Text: v, Validity: machine.Valid}})
		}
		shows := func(s *controller.Sim, want, when string) {
			t.Helper()
			if got := get(s, readingsPath); !bytes.Contains(got.Body, []byte(want)) {
				t.Errorf("%s: %s, want %s", when, got.Body, want)
			}
		}
		s, m := rig("50")
		if got := get(s, readingsPath); string(got.Body) != readingsBody || valueOf(got, "ETag") != capturedTag {
			t.Errorf("at the start: %s under %q, want the captured body and tag", got.Body, valueOf(got, "ETag"))
		}
		set(m, "53")
		shows(s, `"A":53, "B":12.18,`, "once moved")
		set(m, "50")
		shows(s, `"A":50, "B":12.18,`, "back at the captured value")
		if got := get(s, readingsPath); valueOf(got, "ETag") == capturedTag {
			t.Errorf("back at the captured value, the captured tag %q", capturedTag)
		}
		started, _ := rig("53")
		shows(started, `"A":53, "B":12.18,`, "at a start at another value")

		moved := s.Save()
		if !slices.Equal(moved.Moved, []statekey.Key{"a"}) {
			t.Errorf("saved %v as moved, want a", moved.Moved)
		}
		restored, _ := rig("50")
		testkit.Must(t, restored.Restore(moved))
		shows(restored, `"A":50, "B":12.18,`, "restored from a state that moved")
		still, _ := rig("50")
		unmoved := still.Save()
		again, am := rig("50")
		set(am, "53")
		set(am, "50")
		shows(again, `"A":50, "B":12.18,`, "moved and back before a restore")
		testkit.Must(t, again.Restore(unmoved))
		shows(again, `"A":52, "B":12.18,`, "restored from a state that never moved")

		away, _ := rig("53")
		testkit.Must(t, away.Restore(controller.Durable{}))
		shows(away, `"A":53, "B":12.18,`, "restored from a state that lists no move, the machine away from the captured value")

		fitted, _ := rig("50")
		testkit.Must(t, fitted.Restore(fitted.Fit(controller.Durable{Moved: []statekey.Key{"a", "b"}})))
		shows(fitted, `"A":50, "B":12.18,`, "restored from another level's state that moved a and b")

		// What the machine has dropped of its history, unread, takes no quantity from its captured literal but one that moved.
		dropped, dm := rig("50")
		other := func() {
			dm.Publish(machine.Command{}, machine.Change{Key: "c", Value: machine.Value{Text: "1", Validity: machine.Valid}})
			dm.Forget(dm.View().Seq())
		}
		other()
		if got := get(dropped, readingsPath); string(got.Body) != readingsBody || valueOf(got, "ETag") != capturedTag {
			t.Errorf("never moved, past a dropped history: %s under %q, want the captured body and tag", got.Body,
				valueOf(got, "ETag"))
		}
		held := dropped.Save()
		if len(held.Moved) != 0 {
			t.Errorf("never moved, past a dropped history: saved %v as moved, want none", held.Moved)
		}
		set(dm, "53")
		set(dm, "50")
		other()
		shows(dropped, `"A":50, "B":12.18,`, "moved and back, past a dropped history")
		testkit.Must(t, dropped.Restore(held))
		other()
		shows(dropped, `"A":52, "B":12.18,`, "past a history dropped since a restore")

		plain, _ := rig("50")
		for name, ks := range map[string][]statekey.Key{"a key held apart by no place": {"b"}, "a key twice": {"a", "a"}} {
			if err := plain.Restore(controller.Durable{Moved: ks}); !errors.Is(err, controller.ErrDurable) {
				t.Errorf("%s: restored with %v", name, err)
			}
		}
		if err := boundSim(t, map[statekey.Key]string{"a": "50"}, binding(lower24, all[0])).Restore(
			controller.Durable{Moved: []statekey.Key{"a"}}); !errors.Is(err, controller.ErrDurable) {
			t.Errorf("a controller holding no place apart restored a moved key with %v", err)
		}
		bare := boundSim(t, map[statekey.Key]string{"a": "50"}, binding(lower24, all[0]))
		wantIs(t, "accounts for a controller of none", bare.Restore(bare.Fit(controller.Durable{
			Accounts: []controller.SavedAccount{{UserName: "a"}}})), controller.ErrDurable)
		if err := bare.Restore(bare.Fit(controller.Durable{Moved: []statekey.Key{"a"}})); err != nil {
			t.Errorf("a controller holding no place apart refused another level's moved key, fitted, with %v", err)
		}
	})
	t.Run("a changed body is tagged by the rule, in its head and where it repeats its tag", func(t *testing.T) {
		values := map[statekey.Key]string{"a": "53", "b": "12.18", "c": "38.375", "d": "38.375"}
		for _, e := range []profile.ETag{lower24, {Digits: 10, Upper: true}} {
			got := get(boundSim(t, values, binding(e, all...)), readingsPath)
			tag := e.Tag(nil, "", capturedTag, []byte(readingsBody), got.Body)
			want := `{"@odata.id":"/redfish/v1/Chassis/1/Sensors/Readings","A":53, "B":12.18,"C":"38.375000","D":38.375,` +
				`"E":88,"F":"x","G":3e5,"H":null,"I":"abc","@odata.etag":` + jsonQuoted(tag) + `}`
			if tag == capturedTag || string(got.Body) != want ||
				!reflect.DeepEqual(without(got.Header, "Date"), hdr("ETag", tag, "OData-Version", "4.0")) {
				t.Errorf("%+v: %v %s; want ETag %s in the head and the body", e, got.Header, got.Body, tag)
			}
		}
	})
	t.Run("a body the machine leaves as captured keeps its captured tag", func(t *testing.T) {
		values := map[statekey.Key]string{"a": "52", "b": "12.180", "c": "38.375000", "d": "38.3750"}
		got := get(boundSim(t, values, binding(lower24, all...)), readingsPath)
		if string(got.Body) != readingsBody || !reflect.DeepEqual(without(got.Header, "Date"),
			hdr("ETag", capturedTag, "OData-Version", "4.0")) {
			t.Errorf("%v %s, want the captured head and body", got.Header, got.Body)
		}
	})
	t.Run("a body's own tag is rewritten only where it repeats the captured head's", func(t *testing.T) {
		values := map[statekey.Key]string{"a": "53"}
		other := strings.Replace(readingsBody, `\"capturedtag01\"`, `\"othertag02\"`, 1)
		for name, c := range map[string]struct {
			body string
			head []wire.Header
		}{
			"a body repeating another tag": {other, hdr("ETag", capturedTag)},
			"a head with no tag":           {readingsBody, hdr("OData-Version", "4.0")},
		} {
			got := get(capturedAs(t, values, binding(lower24, all[0]), c.body, c.head), readingsPath)
			want := strings.Replace(c.body, `"A":52`, `"A":53`, 1)
			if string(got.Body) != want || !reflect.DeepEqual(without(got.Header, "Date")[1:], c.head[1:]) {
				t.Errorf("%s: %v %s; want the moved body with its own tag as captured, and the head's tags as they were",
					name, got.Header, got.Body)
			}
		}
	})
	t.Run("a batch's stamp stays, and a form of no digits drops the tag", func(t *testing.T) {
		values := map[statekey.Key]string{"a": "53"}
		kept := get(boundSim(t, values, binding(profile.ETag{Kept: true, Digits: 24}, all[0])), readingsPath)
		if !reflect.DeepEqual(without(kept.Header, "Date"), hdr("ETag", capturedTag, "OData-Version", "4.0")) ||
			string(kept.Body) == readingsBody {
			t.Errorf("kept: %v %s; want the moved body under the captured tag", kept.Header, kept.Body)
		}
		dropped := get(boundSim(t, values, binding(profile.ETag{}, all[0])), readingsPath)
		if !reflect.DeepEqual(without(dropped.Header, "Date"), hdr("OData-Version", "4.0")) {
			t.Errorf("no digits: %v, want no ETag", dropped.Header)
		}
	})
	t.Run("a path with nothing bound is as captured, whatever the machine holds", func(t *testing.T) {
		s := boundSim(t, map[statekey.Key]string{"a": "53"},
			controller.Binding{ETag: func(string) profile.ETag { return lower24 },
				At: func(string) []controller.BoundProperty { return nil }})
		if got := get(s, readingsPath); string(got.Body) != readingsBody {
			t.Errorf("%s, want the captured body", got.Body)
		}
	})
}

// stubPins pins one member of a body by replacing its captured text.
type stubPins struct{ pointer, from, to string }

func (p stubPins) Over(_ string, body []byte) ([]byte, []string) {
	if !bytes.Contains(body, []byte(p.from)) {
		return body, nil
	}
	return bytes.Replace(body, []byte(p.from), []byte(p.to), 1), []string{p.pointer}
}

func (stubPins) Write(string, []controller.Property) bool { return false }

// A pin wins over the binding at its place and below it, the binding writes the rest, and the body is tagged once.
func TestBindingUnderPins(t *testing.T) {
	const body = `{"Fan":{"Reading":5},"A":52,"@odata.etag":"\"capturedtag01\""}`
	src := held{answers: map[string]controller.Resource{readingsPath: {Status: 200, Body: []byte(body),
		Header: hdr("ETag", capturedTag)}}, head: own}
	b := binding(lower24, controller.BoundProperty{Pointer: "/Fan/Reading", Key: "f"},
		controller.BoundProperty{Pointer: "/A", Key: "a"})
	sim := func(pin stubPins) *controller.Sim {
		clk := clock.NewDriven(epoch)
		m := machinetest.New(clk, readable(map[statekey.Key]string{"a": "53", "f": "6"}))
		s, err := controller.New(src, wrapped, m, clk, controller.WithBinding(b), controller.WithPins(pin, false))
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := sim(stubPins{"/Fan", `{"Reading":5}`, `{"Reading":9}`})
	got := get(s, readingsPath)
	served := `{"Fan":{"Reading":9},"A":53,"@odata.etag":`
	tag := lower24.Tag(nil, "", capturedTag, []byte(body), got.Body)
	if string(got.Body) != served+jsonQuoted(tag)+"}" || tag == capturedTag || !got.Pinned ||
		!reflect.DeepEqual(without(got.Header, "Date"), hdr("ETag", tag)) {
		t.Errorf("%v %s (pinned %v); want %s under one fresh tag %s, marked", got.Header, got.Body, got.Pinned, served, tag)
	}
	// A body only the binding changed is tagged afresh too, and no pin marks it.
	got = get(sim(stubPins{"/Fan", `{"Reading":4}`, `{"Reading":9}`}), readingsPath)
	moved := `{"Fan":{"Reading":6},"A":53,"@odata.etag":`
	tag = lower24.Tag(nil, "", capturedTag, []byte(body), got.Body)
	if string(got.Body) != moved+jsonQuoted(tag)+"}" || tag == capturedTag || got.Pinned {
		t.Errorf("%s (pinned %v); want %s under the fresh tag %s, unmarked", got.Body, got.Pinned, moved, tag)
	}
}

func jsonQuoted(tag string) string {
	out := []byte{'"'}
	for _, c := range []byte(tag) {
		if c == '"' {
			out = append(out, '\\')
		}
		out = append(out, c)
	}
	return string(append(out, '"'))
}

// A stated form writes a string of an integer, rounded, over a number or a string; a floor takes the greatest
// integer not above the value first. Neither writes over a literal that is not a plain decimal.
func TestBindingIntString(t *testing.T) {
	const body = `{"@odata.id":"/redfish/v1/Chassis/1/Sensors/Readings","A":"38","B":38,"C":"x","D":"38.5"}`
	for _, c := range []struct {
		name  string
		floor bool
		v     string
		want  string
	}{
		{"rounded", false, "38.5", `"A":"39","B":"39","C":"x","D":"39"`},
		{"floored", true, "38.9", `"A":"38","B":"38","C":"x","D":"38"`},
		{"floored below zero", true, "-0.5", `"A":"-1","B":"-1","C":"x","D":"-1"`},
		{"a whole value floored", true, "-3.000", `"A":"-3","B":"-3","C":"x","D":"-3"`},
		{"a negative zero floored", true, "-0.000", `"A":"0","B":"0","C":"x","D":"0"`},
	} {
		var bs []controller.BoundProperty
		for _, p := range []string{"/A", "/B", "/C", "/D"} {
			bs = append(bs, controller.BoundProperty{Pointer: p, Key: "v", Number: profile.IntString, Floor: c.floor})
		}
		got := get(capturedAs(t, map[statekey.Key]string{"v": c.v}, binding(lower24, bs...), body, nil), readingsPath)
		want := `{"@odata.id":"/redfish/v1/Chassis/1/Sensors/Readings",` + c.want + "}"
		if string(got.Body) != want {
			t.Errorf("%s: %s, want %s", c.name, got.Body, want)
		}
	}
}

// taggedSim is a controller answering readingsPath, captured as body under head, its /A bound to the machine's a, which
// reads 53, its bodies tagged by e, and opts given.
func taggedSim(t *testing.T, e profile.ETag, body string, head []wire.Header, opts ...controller.Option) *controller.Sim {
	t.Helper()
	clk := clock.NewDriven(epoch)
	src := held{answers: map[string]controller.Resource{readingsPath: {Status: 200, Body: []byte(body), Header: head}},
		head: own}
	opts = append(opts, controller.WithBinding(binding(e, controller.BoundProperty{Pointer: "/A", Key: "a"})))
	s, err := controller.New(src, wrapped, machinetest.New(clk, readable(map[statekey.Key]string{"a": "53"})), clk, opts...)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// bodyTagOf is the @odata.etag body holds at its top, and whether it holds one.
func bodyTagOf(t *testing.T, body []byte) (string, bool) {
	t.Helper()
	var v map[string]any
	if err := json.Unmarshal(body, &v); err != nil {
		t.Fatalf("%s: %v", body, err)
	}
	tag, ok := v["@odata.etag"].(string)
	return tag, ok
}

func TestSeededTags(t *testing.T) {
	seeded := profile.ETag{Digits: 12, Seeded: true}
	moved := strings.Replace(readingsBody, `"A":52`, `"A":53`, 1)
	read := func(seed []byte) controller.Answer {
		var opts []controller.Option
		if seed != nil {
			opts = append(opts, controller.WithTagSeed(seed))
		}
		return get(taggedSim(t, seeded, readingsBody, hdr("ETag", capturedTag), opts...), readingsPath)
	}
	t.Run("a changed body is tagged by the rule drawn under the controller's seed, in its head and its body", func(t *testing.T) {
		got := read([]byte("seed-a"))
		want := seeded.Tag([]byte("seed-a"), readingsPath, capturedTag, []byte(readingsBody), got.Body)
		body, _ := bodyTagOf(t, got.Body)
		if !regexp.MustCompile(`^"[0-9a-f]{12}"$`).MatchString(want) || valueOf(got, "ETag") != want || body != want {
			t.Errorf("head %q, body %q; want both %q", valueOf(got, "ETag"), body, want)
		}
		if want := strings.Replace(moved, `\"capturedtag01\"`, strings.ReplaceAll(want, `"`, `\"`), 1); string(got.Body) != want {
			t.Errorf("body %s, want %s", got.Body, want)
		}
	})
	t.Run("the same seed draws the same tags, and another seed others", func(t *testing.T) {
		a, again, b := valueOf(read([]byte("seed-a")), "ETag"), valueOf(read([]byte("seed-a")), "ETag"),
			valueOf(read([]byte("seed-b")), "ETag")
		if a != again || a == b {
			t.Errorf("seed a: %s, then %s; seed b: %s; want one tag per seed", a, again, b)
		}
	})
	t.Run("each reboot starts a life drawn under a seed of its own, the same for the same seed and life", func(t *testing.T) {
		lives := func(seed string, reboots int) []string {
			s := taggedSim(t, seeded, readingsBody, hdr("ETag", capturedTag), controller.WithTagSeed([]byte(seed)))
			tags := []string{valueOf(get(s, readingsPath), "ETag")}
			for range reboots {
				s.Reset()
				tags = append(tags, valueOf(get(s, readingsPath), "ETag"))
			}
			return tags
		}
		a, again := lives("seed-a", 2), lives("seed-a", 2)
		if a[0] == a[1] || a[1] == a[2] || a[0] == a[2] || !slices.Equal(a, again) {
			t.Errorf("seed a, two reboots: %q, then %q; want another tag each life, the same again", a, again)
		}
	})
	t.Run("a controller given no seed draws under the empty one", func(t *testing.T) {
		got := read(nil)
		if want := seeded.Tag(nil, readingsPath, capturedTag, []byte(readingsBody), got.Body); valueOf(got, "ETag") != want {
			t.Errorf("%q, want %q", valueOf(got, "ETag"), want)
		}
	})
	t.Run("an unseeded rule ignores the seed", func(t *testing.T) {
		plain := profile.ETag{Digits: 12}
		got := get(taggedSim(t, plain, readingsBody, hdr("ETag", capturedTag), controller.WithTagSeed([]byte("seed-a"))),
			readingsPath)
		if want := plain.Tag(nil, "", capturedTag, []byte(readingsBody), got.Body); valueOf(got, "ETag") != want {
			t.Errorf("%q, want the body's digest %q", valueOf(got, "ETag"), want)
		}
	})
}

func TestBodyTagForm(t *testing.T) {
	inBody := profile.ETag{Digits: 24, InBody: profile.AsHeader}
	captured := func(member string) string {
		return strings.Replace(readingsBody, `"\"capturedtag01\""`, member, 1)
	}
	t.Run("a body repeating its tag in another form repeats the fresh one as the head gives it", func(t *testing.T) {
		for _, member := range []string{`"capturedtag01"`, `"W/\"capturedtag01\""`} {
			got := get(taggedSim(t, inBody, captured(member), hdr("ETag", capturedTag)), readingsPath)
			body, ok := bodyTagOf(t, got.Body)
			if head := valueOf(got, "ETag"); !ok || head == capturedTag || body != head {
				t.Errorf("captured %s: head %q, body %q; want the body to repeat the fresh head", member, head, body)
			}
		}
	})
	t.Run("with no form stated, a body repeating another form keeps it", func(t *testing.T) {
		got := get(taggedSim(t, lower24, captured(`"capturedtag01"`), hdr("ETag", capturedTag)), readingsPath)
		if body, _ := bodyTagOf(t, got.Body); body != "capturedtag01" {
			t.Errorf("body %q, want it as captured", body)
		}
	})
	t.Run("a tag dropped leaves the body too, only where the form is stated", func(t *testing.T) {
		got := get(taggedSim(t, profile.ETag{InBody: profile.AsHeader}, readingsBody, hdr("ETag", capturedTag)), readingsPath)
		if _, ok := bodyTagOf(t, got.Body); ok || valueOf(got, "ETag") != "" {
			t.Errorf("head %v, body %s; want no tag in either", got.Header, got.Body)
		}
		got = get(taggedSim(t, profile.ETag{}, readingsBody, hdr("ETag", capturedTag)), readingsPath)
		if body, ok := bodyTagOf(t, got.Body); !ok || body != capturedTag {
			t.Errorf("no form stated: body %s; want the captured tag left in it", got.Body)
		}
	})
	t.Run("a head captured with no tag leaves none in the body, only where the form is stated", func(t *testing.T) {
		got := get(taggedSim(t, inBody, readingsBody, nil), readingsPath)
		if _, ok := bodyTagOf(t, got.Body); ok || valueOf(got, "ETag") != "" || !strings.Contains(string(got.Body), `"A":53`) {
			t.Errorf("head %v, body %s; want the changed body and no tag in either", got.Header, got.Body)
		}
		got = get(taggedSim(t, lower24, readingsBody, nil), readingsPath)
		if body, ok := bodyTagOf(t, got.Body); !ok || body != capturedTag {
			t.Errorf("no form stated: body %s; want the captured tag left in it", got.Body)
		}
	})
	t.Run("a body captured with no tag of its own gets none", func(t *testing.T) {
		bare := strings.Replace(readingsBody, `,"@odata.etag":"\"capturedtag01\""`, "", 1)
		got := get(taggedSim(t, inBody, bare, hdr("ETag", capturedTag)), readingsPath)
		if _, ok := bodyTagOf(t, got.Body); ok || valueOf(got, "ETag") == capturedTag {
			t.Errorf("head %v, body %s; want a fresh head and no tag in the body", got.Header, got.Body)
		}
	})
}
