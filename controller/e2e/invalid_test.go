// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"encoding/json"
	"testing"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/machinetest"
)

// unreadable answers readingsPath, captured as body, with bs bound, every key of values unpowered but those in valid.
func unreadable(t *testing.T, body string, values map[statekey.Key]string, valid []statekey.Key, pins controller.Pins,
	bs ...controller.BoundProperty) string {
	t.Helper()
	clk := clock.NewDriven(epoch)
	state := map[statekey.Key]machine.Value{}
	for k, v := range values {
		state[k] = machine.Value{Text: v, Validity: machine.Unpowered}
	}
	for _, k := range valid {
		state[k] = machine.Value{Text: values[k], Validity: machine.Valid}
	}
	src := held{answers: map[string]controller.Resource{readingsPath: {Status: 200, Body: []byte(body)}}, head: own}
	opts := []controller.Option{controller.WithBinding(binding(lower24, bs...))}
	if pins != nil {
		opts = append(opts, controller.WithPins(pins, false))
	}
	s, err := controller.New(src, wrapped, machinetest.New(clk, state), clk, opts...)
	if err != nil {
		t.Fatal(err)
	}
	got := get(s, readingsPath)
	if got.Status != 200 || !json.Valid(got.Body) {
		t.Fatalf("%d %s, want a JSON body", got.Status, got.Body)
	}
	return string(got.Body)
}

// A reading the machine cannot read is written in the form its surface states: null, left out with its member, or
// as last read, with the State and Health of the Status beside it where the form gives them. A form states nothing
// of a reading the machine can read.
func TestInvalidForm(t *testing.T) {
	const sensor = `{"Reading":31,"Status":{"State":"Enabled","Health":"OK"},"Name":"T"}`
	vals := map[statekey.Key]string{"r": "35", "a": "1", "b": "2", "c": "3"}
	bound := func(f profile.Invalid) controller.BoundProperty {
		return controller.BoundProperty{Pointer: "/Reading", Key: "r", Number: profile.AsCaptured, Invalid: f}
	}
	for _, c := range []struct {
		name string
		form profile.Invalid
		want string
	}{
		{"null", profile.Invalid{Reading: profile.Null},
			`{"Reading":null,"Status":{"State":"Enabled","Health":"OK"},"Name":"T"}`},
		{"left out", profile.Invalid{Reading: profile.Omitted}, `{"Status":{"State":"Enabled","Health":"OK"},"Name":"T"}`},
		{"as last read", profile.Invalid{Reading: profile.Last},
			`{"Reading":35,"Status":{"State":"Enabled","Health":"OK"},"Name":"T"}`},
		{"a state and a health", profile.Invalid{Reading: profile.Null, State: "Absent", Health: "Critical"},
			`{"Reading":null,"Status":{"State":"Absent","Health":"Critical"},"Name":"T"}`},
		{"a state alone, the reading as the default writes it", profile.Invalid{State: "UnavailableOffline"},
			`{"Reading":31,"Status":{"State":"UnavailableOffline","Health":"OK"},"Name":"T"}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := unreadable(t, sensor, vals, nil, nil, bound(c.form)); got != c.want {
				t.Errorf("unpowered: %s, want %s", got, c.want)
			}
			want := `{"Reading":35,"Status":{"State":"Enabled","Health":"OK"},"Name":"T"}`
			if got := unreadable(t, sensor, vals, []statekey.Key{"r"}, nil, bound(c.form)); got != want {
				t.Errorf("readable: %s, want %s", got, want)
			}
		})
	}
	t.Run("with no form stated the default stands: null where the binding asks, else as captured", func(t *testing.T) {
		b := bound(profile.Invalid{})
		if got := unreadable(t, sensor, vals, nil, nil, b); got != sensor {
			t.Errorf("%s, want %s", got, sensor)
		}
		b.Null = true
		if got, want := unreadable(t, sensor, vals, nil, nil, b),
			`{"Reading":null,"Status":{"State":"Enabled","Health":"OK"},"Name":"T"}`; got != want {
			t.Errorf("%s, want %s", got, want)
		}
	})
	t.Run("a stated reading form wins over the default's null", func(t *testing.T) {
		b := bound(profile.Invalid{Reading: profile.Last})
		b.Null = true
		if got, want := unreadable(t, sensor, vals, nil, nil, b),
			`{"Reading":35,"Status":{"State":"Enabled","Health":"OK"},"Name":"T"}`; got != want {
			t.Errorf("%s, want %s", got, want)
		}
	})
	t.Run("a member left out leaves its object whole, wherever it stands", func(t *testing.T) {
		left := profile.Invalid{Reading: profile.Omitted}
		for _, c := range []struct{ name, body, want string }{
			{"first", `{"A":1, "B":2,"C":3}`, `{"B":2,"C":3}`},
			{"between", `{"A":1, "B":2,"C":3}`, `{"A":1,"C":3}`},
			{"last", `{"A":1, "B":2,"C":3}`, `{"A":1, "B":2}`},
			{"alone", `{"A":1}`, `{}`},
			{"spaced", "{ \"A\" : 1 ,\n \"B\" : 2 }", "{ \"B\" : 2 }"},
		} {
			p := map[string]string{"first": "/A", "between": "/B", "last": "/C", "alone": "/A", "spaced": "/A"}[c.name]
			b := controller.BoundProperty{Pointer: p, Key: statekey.Key(map[string]string{"/A": "a", "/B": "b", "/C": "c"}[p]),
				Invalid: left}
			if got := unreadable(t, c.body, vals, nil, nil, b); got != c.want {
				t.Errorf("%s: %s, want %s", c.name, got, c.want)
			}
		}
		every := []controller.BoundProperty{{Pointer: "/A", Key: "a", Invalid: left}, {Pointer: "/B", Key: "b", Invalid: left},
			{Pointer: "/C", Key: "c", Invalid: left}}
		if got := unreadable(t, `{"A":1, "B":2,"C":3,"D":4}`, vals, nil, nil, every...); got != `{"D":4}` {
			t.Errorf("three side by side: %s, want {\"D\":4}", got)
		}
		if got := unreadable(t, `{"A":1, "B":2,"C":3}`, vals, nil, nil, every...); got != `{}` {
			t.Errorf("every member: %s, want {}", got)
		}
	})
	t.Run("a legacy member's status is its own, beside its reading", func(t *testing.T) {
		const legacy = `{"Temperatures":[{"ReadingCelsius":40,"Status":{"State":"Enabled"}},` +
			`{"ReadingCelsius":41,"Status":{"State":"Enabled"}}]}`
		b := controller.BoundProperty{Pointer: "/Temperatures/1/ReadingCelsius", Key: "r",
			Invalid: profile.Invalid{Reading: profile.Null, State: "Absent"}}
		want := `{"Temperatures":[{"ReadingCelsius":40,"Status":{"State":"Enabled"}},` +
			`{"ReadingCelsius":null,"Status":{"State":"Absent"}}]}`
		if got := unreadable(t, legacy, vals, nil, nil, b); got != want {
			t.Errorf("%s, want %s", got, want)
		}
	})
	t.Run("a status the body lacks is not added", func(t *testing.T) {
		b := bound(profile.Invalid{Reading: profile.Null, State: "Absent", Health: "Critical"})
		if got := unreadable(t, `{"Reading":31,"Name":"T"}`, vals, nil, nil, b); got != `{"Reading":null,"Name":"T"}` {
			t.Errorf("%s, want only the reading written", got)
		}
	})
	t.Run("the form's status is written over a state the machine gives the same place", func(t *testing.T) {
		b := bound(profile.Invalid{Reading: profile.Null, State: "Absent"})
		state := controller.BoundProperty{Pointer: "/Status/State", Key: "s", Kind: controller.Text}
		values := map[statekey.Key]string{"r": "35", "s": "Standby"}
		want := `{"Reading":null,"Status":{"State":"Absent","Health":"OK"},"Name":"T"}`
		if got := unreadable(t, sensor, values, []statekey.Key{"s"}, nil, b, state); got != want {
			t.Errorf("%s, want %s", got, want)
		}
		want = `{"Reading":35,"Status":{"State":"Standby","Health":"OK"},"Name":"T"}`
		if got := unreadable(t, sensor, values, []statekey.Key{"r", "s"}, nil, b, state); got != want {
			t.Errorf("readable: %s, want %s", got, want)
		}
	})
	t.Run("an absent part's state is Absent, whatever the form's", func(t *testing.T) {
		b := bound(profile.Invalid{Reading: profile.Null, State: "UnavailableOffline"})
		state := controller.BoundProperty{Pointer: "/Status/State", Part: "gpu3", Kind: controller.Text}
		gone := statekey.Faulted("gpu3", statekey.FaultAbsent)
		values := map[statekey.Key]string{"r": "35", gone: ""}
		want := `{"Reading":null,"Status":{"State":"Absent","Health":"OK"},"Name":"T"}`
		if got := unreadable(t, sensor, values, []statekey.Key{gone}, nil, b, state); got != want {
			t.Errorf("%s, want %s", got, want)
		}
	})
	t.Run("a pinned status is the pin's", func(t *testing.T) {
		b := bound(profile.Invalid{Reading: profile.Null, State: "Absent"})
		pin := stubPins{"/Status/State", `"State":"Enabled"`, `"State":"Pinned"`}
		want := `{"Reading":null,"Status":{"State":"Pinned","Health":"OK"},"Name":"T"}`
		if got := unreadable(t, sensor, vals, nil, pin, b); got != want {
			t.Errorf("%s, want %s", got, want)
		}
	})
}

// A form that drops what holds an unreadable reading leaves the sensor out of each array that links it, as a
// collection's members, and a member out of the array that holds it, the count beside each lessened; read again, the
// reading is listed again. A form that keeps it, or none, lists it as captured.
func TestInvalidDropped(t *testing.T) {
	const (
		sensors = "/redfish/v1/Chassis/1/Sensors"
		a, b    = sensors + "/A", sensors + "/B"
		thermal = "/redfish/v1/Chassis/1/Thermal"
		chassis = "/redfish/v1/Chassis/1"
	)
	listing := `{"Members":[{"@odata.id":"` + a + `"},{"@odata.id":"` + b + `"}],"Members@odata.count":2}`
	temps := `{"Temperatures":[{"ReadingCelsius":40},{"ReadingCelsius":41}],"Temperatures@odata.count":2}`
	links := `{"Links":{"Contains":[{"@odata.id":"` + a + `"},{"@odata.id":"` + b + `"},{"@odata.id":"` + thermal + `"}]}}`
	bodies := map[string]string{sensors: listing, a: `{"Reading":31}`, b: `{"Reading":32}`, thermal: temps,
		chassis: links}
	at := func(form profile.Listing) map[string][]controller.BoundProperty {
		f := profile.Invalid{Reading: profile.Null, Resource: form}
		return map[string][]controller.BoundProperty{a: {{Pointer: "/Reading", Key: "ra", Invalid: f}},
			b:       {{Pointer: "/Reading", Key: "rb", Invalid: f}},
			thermal: {{Pointer: "/Temperatures/1/ReadingCelsius", Key: "rb", Invalid: f}}}
	}
	vals := func(rb machine.Validity) map[statekey.Key]machine.Value {
		return map[statekey.Key]machine.Value{"ra": valid("31"), "rb": {Text: "32", Validity: rb}}
	}
	for _, c := range []struct {
		name           string
		form           profile.Listing
		rb             machine.Validity
		listed, legacy string
		status         int // the sensor's own answer
	}{
		{"dropped while unreadable, and not found", profile.Dropped, machine.Unpowered,
			`{"Members":[{"@odata.id":"` + a + `"}],"Members@odata.count":1}`,
			`{"Temperatures":[{"ReadingCelsius":40}],"Temperatures@odata.count":1}`, 404},
		{"unlisted while unreadable, still found", profile.Unlisted, machine.Unpowered,
			`{"Members":[{"@odata.id":"` + a + `"}],"Members@odata.count":1}`,
			`{"Temperatures":[{"ReadingCelsius":40}],"Temperatures@odata.count":1}`, 200},
		{"listed and found again once readable", profile.Dropped, machine.Valid, listing,
			`{"Temperatures":[{"ReadingCelsius":40},{"ReadingCelsius":32}],"Temperatures@odata.count":2}`, 200},
		{"kept while unreadable", profile.Kept, machine.Unpowered, listing,
			`{"Temperatures":[{"ReadingCelsius":40},{"ReadingCelsius":null}],"Temperatures@odata.count":2}`, 200},
		{"kept where the form says nothing", 0, machine.Unpowered, listing,
			`{"Temperatures":[{"ReadingCelsius":40},{"ReadingCelsius":null}],"Temperatures@odata.count":2}`, 200},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := staged(t, bodies, at(c.form), vals(c.rb))
			if l := got.body(t, sensors); l != c.listed {
				t.Errorf("the collection: %s, want %s", l, c.listed)
			}
			if l := got.body(t, thermal); l != c.legacy {
				t.Errorf("the legacy members: %s, want %s", l, c.legacy)
			}
			want := links
			if c.listed != listing {
				// The legacy resource stays linked: only its member holding the reading is dropped.
				want = `{"Links":{"Contains":[{"@odata.id":"` + a + `"},{"@odata.id":"` + thermal + `"}]}}`
			}
			if l := got.body(t, chassis); l != want {
				t.Errorf("the links: %s, want %s", l, want)
			}
			if r := get(got.sim, b); r.Status != c.status {
				t.Errorf("the sensor itself answers %d, want %d", r.Status, c.status)
			}
		})
	}
	t.Run("a count read as captured, past what a counter counts, is readable, listed and found", func(t *testing.T) {
		wide := map[statekey.Key]machine.Value{"ra": valid("31"), "rb": valid("18446744073709551615")}
		got := staged(t, bodies, at(profile.Dropped), wide)
		if l := got.body(t, sensors); l != listing {
			t.Errorf("the collection: %s, want %s", l, listing)
		}
		if l := got.body(t, b); l != `{"Reading":18446744073709551615}` {
			t.Errorf("the sensor: %s, want its count", l)
		}
	})
	t.Run("a pin keeps listed, and found, what it sets", func(t *testing.T) {
		for _, c := range []struct {
			name   string
			pin    stubPins
			path   string
			listed string
		}{
			{"the sensor's own reading", stubPins{"/Reading", `"Reading":32`, `"Reading":33`}, sensors, listing},
			{"the collection's member", stubPins{"/Members/1", `"` + b + `"}]`, `"` + b + `","Pinned":1}]`}, sensors,
				`{"Members":[{"@odata.id":"` + a + `"},{"@odata.id":"` + b + `","Pinned":1}],"Members@odata.count":2}`},
			{"a member beside the legacy reading", stubPins{"/Temperatures/1/Name", `{"ReadingCelsius":41}`,
				`{"ReadingCelsius":41,"Name":"p"}`}, thermal,
				`{"Temperatures":[{"ReadingCelsius":40},{"ReadingCelsius":null,"Name":"p"}],"Temperatures@odata.count":2}`},
		} {
			got := staged(t, bodies, at(profile.Dropped), vals(machine.Unpowered), controller.WithPins(c.pin, false))
			if l := got.body(t, c.path); l != c.listed {
				t.Errorf("%s pinned: %s, want %s", c.name, l, c.listed)
			}
		}
		pinned := staged(t, bodies, at(profile.Dropped), vals(machine.Unpowered),
			controller.WithPins(stubPins{"/Reading", `"Reading":32`, `"Reading":33`}, false))
		if r := get(pinned.sim, b); r.Status != 200 {
			t.Errorf("the sensor whose reading a pin sets answers %d, want 200", r.Status)
		}
	})
}
