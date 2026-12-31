// SPDX-License-Identifier: BSD-3-Clause

package pins

import (
	"bytes"
	"encoding/json"
	"errors"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// pinned is a pretty body whose values each take a captured form: a number with two fraction digits, a string, a
// string holding a number with one, an integer, a number with an exponent, an object and a null.
const pinned = "{\n  \"A\": 1.50,\n  \"S\": \"x\",\n  \"M\": \"31.0\",\n  \"N\": 7,\n  \"E\": 1.5e2,\n" +
	"  \"O\": {\"P\": true},\n  \"Z\": null\n}"

const at0 = "/redfish/v1/Systems/1"

var clockAt = time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)

// table is a pin table on a clock the test moves.
func table() (*Pins, *time.Time) {
	now := clockAt
	return NewPins(func() time.Time { return now }), &now
}

func on(pointer string) Target { return Target{Controller: "bmc", Path: at0, Pointer: pointer} }

func pinOf(tg Target, value string) Pin { return Pin{Target: tg, Value: json.RawMessage(value)} }

// renderCases are a value pinned at a pointer of pinned, and the member as it then reads, its key and spacing kept.
var renderCases = []struct{ pointer, value, from, to string }{
	{"/A", "2", `"A": 1.50`, `"A": 2.00`},
	{"/A", "2.5", `"A": 1.50`, `"A": 2.50`},
	{"/A", "2.125", `"A": 1.50`, `"A": 2.125`},
	{"/A", "-3", `"A": 1.50`, `"A": -3.00`},
	{"/A", `"3"`, `"A": 1.50`, `"A": 3.00`},
	{"/A", `"abc"`, `"A": 1.50`, `"A": "abc"`},
	{"/A", "null", `"A": 1.50`, `"A": null`},
	{"/A", "1e3", `"A": 1.50`, `"A": 1e3`},
	{"/S", "5", `"S": "x"`, `"S": "5"`},
	{"/S", "5.25", `"S": "x"`, `"S": "5.25"`},
	{"/S", `"y z"`, `"S": "x"`, `"S": "y z"`},
	{"/M", "40", `"M": "31.0"`, `"M": "40.0"`},
	{"/M", `"40"`, `"M": "31.0"`, `"M": "40.0"`},
	{"/M", `"hot"`, `"M": "31.0"`, `"M": "hot"`},
	{"/N", "7.5", `"N": 7`, `"N": 7.5`},
	{"/N", `"8"`, `"N": 7`, `"N": 8`},
	{"/N", "8.000", `"N": 7`, `"N": 8.000`},
	{"/E", "2", `"E": 1.5e2`, `"E": 2`},
	{"/O", `{ "Q" : [1, 2] }`, `"O": {"P": true}`, `"O": {"Q":[1,2]}`},
	{"/O/P", "false", `"P": true`, `"P": false`},
	{"/Z", `"set"`, `"Z": null`, `"Z": "set"`},
}

func TestPinOver(t *testing.T) {
	t.Run("a pinned value replaces the captured one in its captured form, every other byte kept", func(t *testing.T) {
		for _, c := range renderCases {
			p, _ := table()
			if err := p.Set([]byte(pinned), pinOf(on(c.pointer), c.value)); err != nil {
				t.Errorf("pin %s to %s: %v", c.pointer, c.value, err)
				continue
			}
			body := []byte(pinned)
			got, touched := p.Over("bmc", at0, body)
			want := strings.Replace(pinned, c.from, c.to, 1)
			if !slices.Equal(touched, []string{c.pointer}) || string(got) != want {
				t.Errorf("pin %s to %s: %v %q, want %q", c.pointer, c.value, touched, got, want)
			}
			if string(body) != pinned {
				t.Errorf("pin %s to %s: the captured body was written over", c.pointer, c.value)
			}
		}
	})
	t.Run("another path or another controller's answer is not touched", func(t *testing.T) {
		p, _ := table()
		if err := p.Set([]byte(pinned), pinOf(on("/A"), "2")); err != nil {
			t.Fatal(err)
		}
		for _, w := range []struct{ controller, path string }{{"satellite", at0}, {"bmc", at0 + "/Other"},
			{"bmc", "/redfish/v1"}} {
			body := []byte(pinned)
			if got, touched := p.Over(w.controller, w.path, body); touched != nil || !bytes.Equal(got, body) {
				t.Errorf("%s %s: %v %q, want untouched", w.controller, w.path, touched, got)
			}
		}
	})
	t.Run("pins on one body all apply, in the order set, and a pin set again replaces the first", func(t *testing.T) {
		p, now := table()
		for _, pin := range []Pin{pinOf(on("/A"), "2"), pinOf(on("/S"), `"y"`), pinOf(on("/O"), `{"Q":1}`),
			pinOf(on("/O/P"), "false")} {
			if err := p.Set([]byte(pinned), pin); err != nil {
				t.Fatal(err)
			}
		}
		*now = clockAt.Add(time.Minute)
		if err := p.Set([]byte(pinned), pinOf(on("/A"), "3")); err != nil {
			t.Fatal(err)
		}
		got, touched := p.Over("bmc", at0, []byte(pinned))
		want := strings.NewReplacer(`"A": 1.50`, `"A": 3.00`, `"S": "x"`, `"S": "y"`, `"O": {"P": true}`, `"O": {"Q":1}`).
			Replace(pinned)
		if len(touched) != 3 || string(got) != want {
			t.Errorf("Over = %v %q, want %q: a pin under one set later over it is not applied", touched, got, want)
		}
		list := p.List()
		var pointers []string
		for _, pin := range list {
			pointers = append(pointers, pin.Pointer)
		}
		if !slices.Equal(pointers, []string{"/S", "/O", "/O/P", "/A"}) || string(list[3].Value) != "3" ||
			!list[3].At.Equal(clockAt.Add(time.Minute)) || !list[0].At.Equal(clockAt) {
			t.Errorf("List = %+v, want /S, /O, /O/P then /A at 3, set a minute later", list)
		}
		list[0].Value = json.RawMessage(`"changed"`)
		if again := p.List(); string(again[0].Value) != `"y"` {
			t.Errorf("a change to the listed pins reached the table: %s", again[0].Value)
		}
	})
	t.Run("of two pins that name one metric entry, one by its id too, the later stands", func(t *testing.T) {
		const report = `{"MetricValues":[{"MetricId":"U","MetricProperty":"/p","MetricValue":"1"}]}`
		byProperty := Target{Controller: "bmc", Path: "/r", MetricProperty: "/p"}
		byID := byProperty
		byID.MetricID = "U"
		for _, order := range [][]Target{{byProperty, byID}, {byID, byProperty}} {
			p, _ := table()
			for i, tg := range order {
				if err := p.Set([]byte(report), pinOf(tg, strconv.Itoa(7+i))); err != nil {
					t.Fatal(err)
				}
			}
			want := strings.Replace(report, `"1"`, `"8"`, 1)
			if got, _ := p.Over("bmc", "/r", []byte(report)); string(got) != want {
				t.Errorf("%v: Over = %s, want %s", order, got, want)
			}
		}
	})
	t.Run("a metric entry is pinned by its property, and by its id on a tie, in its string form", func(t *testing.T) {
		const report = `{"MetricValues":[{"MetricId":"T","MetricProperty":"/p#/a","MetricValue":"44.5"},` +
			`{"MetricId":"U","MetricProperty":"/p#/b","MetricValue":"2"},{"MetricId":"V","MetricProperty":"/p#/b",` +
			`"MetricValue":"3"}]}`
		p, _ := table()
		if err := p.Set([]byte(report), Pin{Target: Target{Controller: "satellite", Path: "/r", MetricProperty: "/p#/a"},
			Value: json.RawMessage("40")}, Pin{Target: Target{Controller: "satellite", Path: "/r", MetricProperty: "/p#/b",
			MetricID: "V"}, Value: json.RawMessage("9")}); err != nil {
			t.Fatal(err)
		}
		got, touched := p.Over("satellite", "/r", []byte(report))
		want := strings.NewReplacer(`"MetricValue":"44.5"`, `"MetricValue":"40.0"`, `"MetricValue":"3"`,
			`"MetricValue":"9"`).Replace(report)
		if !slices.Equal(touched, []string{"/MetricValues", "/MetricValues"}) || string(got) != want {
			t.Errorf("Over = %v %s, want %s", touched, got, want)
		}
	})
}

func TestPinRefusals(t *testing.T) {
	const report = `{"MetricValues":[{"MetricId":"U","MetricProperty":"/p#/b","MetricValue":"2"},` +
		`{"MetricId":"V","MetricProperty":"/p#/b","MetricValue":"3"}]}`
	refused := []struct {
		what string
		body string
		pins []Pin
	}{
		{"the whole body", pinned, []Pin{pinOf(on(""), "1")}},
		{"a pointer to nothing", pinned, []Pin{pinOf(on("/Missing"), "1")}},
		{"a malformed pointer", pinned, []Pin{pinOf(on("A"), "1")}},
		{"a pointer and a property", report, []Pin{pinOf(Target{Controller: "bmc", Path: at0, Pointer: "/MetricValues",
			MetricProperty: "/p#/b", MetricID: "U"}, "1")}},
		{"an id with no property", report, []Pin{pinOf(Target{Controller: "bmc", Path: at0, MetricID: "U"}, "1")}},
		{"no address", pinned, []Pin{pinOf(Target{Controller: "bmc", Path: at0}, "1")}},
		{"an entry by its place in the list", report, []Pin{pinOf(on("/MetricValues/0/MetricValue"), "1")}},
		{"an entry whole by its place", report, []Pin{pinOf(on("/MetricValues/1"), "{}")}},
		{"a tie left open", report, []Pin{pinOf(Target{Controller: "bmc", Path: at0, MetricProperty: "/p#/b"}, "1")}},
		{"no controller", pinned, []Pin{pinOf(Target{Path: at0, Pointer: "/A"}, "1")}},
		{"no path", pinned, []Pin{pinOf(Target{Controller: "bmc", Pointer: "/A"}, "1")}},
		{"a value cut short", pinned, []Pin{pinOf(on("/A"), "{")}},
		{"no value", pinned, []Pin{pinOf(on("/A"), "")}},
		{"two values", pinned, []Pin{pinOf(on("/A"), "1 2")}},
		{"a value that is not UTF-8", pinned, []Pin{pinOf(on("/S"), "\"\xff\"")}},
		{"no pins", pinned, nil},
		{"one good and one bad", pinned, []Pin{pinOf(on("/A"), "2"), pinOf(on("/Missing"), "1")}},
		{"two paths at once", pinned, []Pin{pinOf(on("/A"), "2"), pinOf(Target{Controller: "bmc", Path: "/other",
			Pointer: "/S"}, "1")}},
		{"two controllers at once", pinned, []Pin{pinOf(on("/A"), "2"), pinOf(Target{Controller: "satellite", Path: at0,
			Pointer: "/S"}, "1")}},
		{"a body that is no object", "[1]", []Pin{pinOf(on("/0"), "2")}},
	}
	t.Run("a pin the body cannot take, or not one pin, is refused and the table is left as it was", func(t *testing.T) {
		for _, c := range refused {
			p, _ := table()
			if err := p.Set([]byte(pinned), pinOf(on("/N"), "1")); err != nil {
				t.Fatal(err)
			}
			if err := p.Set([]byte(c.body), c.pins...); err == nil {
				t.Errorf("%s: pinned", c.what)
			}
			if list := p.List(); len(list) != 1 || list[0].Pointer != "/N" {
				t.Errorf("%s: the table holds %+v, want the one pin before", c.what, list)
			}
		}
	})
	t.Run("the table holds a bounded number of pins and bytes, and a pin set again fits where it stood", func(t *testing.T) {
		p, _ := table()
		var b strings.Builder
		b.WriteString("{")
		for i := range maxPins + 1 {
			if i > 0 {
				b.WriteString(",")
			}
			b.WriteString(`"K` + strconv.Itoa(i) + `":0`)
		}
		b.WriteString("}")
		body := []byte(b.String())
		key := func(i int) Target { return on("/K" + strconv.Itoa(i)) }
		for i := range maxPins {
			if err := p.Set(body, pinOf(key(i), "1")); err != nil {
				t.Fatalf("pin %d of %d: %v", i+1, maxPins, err)
			}
		}
		if err := p.Set(body, pinOf(key(maxPins), "1")); !errors.Is(err, ErrFull) {
			t.Errorf("a pin past the most = %v, want ErrFull", err)
		}
		every := make([]Pin, maxPins+1)
		for i := range every {
			every[i] = pinOf(key(i), "1")
		}
		if fresh, _ := table(); !errors.Is(fresh.Set(body, every...), ErrFull) {
			t.Error("more pins at once than the table holds were not refused as too many")
		}
		if err := p.Set(body, pinOf(key(0), "2")); err != nil {
			t.Errorf("a pin set again in a full table = %v, want it replaced", err)
		}
		big, _ := table()
		value := `"` + strings.Repeat("v", maxPinBytes/2) + `"`
		if err := big.Set([]byte(pinned), pinOf(on("/S"), value)); err != nil {
			t.Fatal(err)
		}
		if err := big.Set([]byte(pinned), pinOf(on("/M"), value)); !errors.Is(err, ErrFull) {
			t.Errorf("values past the most bytes = %v, want ErrFull", err)
		}
		if err := big.Set([]byte(pinned), pinOf(on("/S"), value)); err != nil {
			t.Errorf("a value set again where it stood = %v, want it replaced", err)
		}
	})
}

func TestPinClear(t *testing.T) {
	tie := Target{Controller: "bmc", Path: at0, MetricProperty: "/p#/b", MetricID: "U"}
	const report = `{"MetricValues":[{"MetricId":"U","MetricProperty":"/p#/b","MetricValue":"2"},` +
		`{"MetricId":"V","MetricProperty":"/p#/b","MetricValue":"3"}]}`
	pinsOf := func(t *testing.T) *Pins {
		p, _ := table()
		if err := p.Set([]byte(pinned), pinOf(on("/A"), "2"), pinOf(on("/S"), "3")); err != nil {
			t.Fatal(err)
		}
		if err := p.Set([]byte(report), pinOf(tie, "1")); err != nil {
			t.Fatal(err)
		}
		return p
	}
	t.Run("a pin cleared is gone, and the others stay", func(t *testing.T) {
		p := pinsOf(t)
		if err := p.Clear(on("/A")); err != nil {
			t.Fatal(err)
		}
		got, _ := p.Over("bmc", at0, []byte(pinned))
		if want := strings.Replace(pinned, `"S": "x"`, `"S": "3"`, 1); string(got) != want {
			t.Errorf("Over = %q, want %q", got, want)
		}
		if len(p.List()) != 2 {
			t.Errorf("List = %+v, want two pins", p.List())
		}
	})
	t.Run("clearing what is not pinned is refused and clears nothing", func(t *testing.T) {
		p := pinsOf(t)
		for _, tg := range []Target{on("/N"), {Controller: "satellite", Path: at0, Pointer: "/S"},
			{Controller: "bmc", Path: at0, MetricProperty: "/p#/b", MetricID: "V"},
			{Controller: "bmc", Path: at0, MetricProperty: "/p#/b"}} {
			if err := p.Clear(tg); err == nil {
				t.Errorf("Clear(%+v) cleared", tg)
			}
		}
		if len(p.List()) != 3 {
			t.Errorf("List = %+v, want all three pins left", p.List())
		}
	})
}

func TestPinOverlaps(t *testing.T) {
	t.Run("a pin over one set before it replaces it whole, and one set later under it is not applied", func(t *testing.T) {
		p, _ := table()
		for _, pin := range []Pin{pinOf(on("/O/P"), "false"), pinOf(on("/O"), `{"R":2}`), pinOf(on("/S"), `"y"`),
			pinOf(on("/O/P"), "false")} {
			if err := p.Set([]byte(pinned), pin); err != nil {
				t.Fatal(err)
			}
		}
		// /O/P was set again last, so it now lies under /O, set before it.
		got, touched := p.Over("bmc", at0, []byte(pinned))
		want := strings.NewReplacer(`"O": {"P": true}`, `"O": {"R":2}`, `"S": "x"`, `"S": "y"`).Replace(pinned)
		if string(got) != want || !slices.Equal(touched, []string{"/O", "/S"}) {
			t.Errorf("Over = %v %q, want %v %q", touched, got, []string{"/O", "/S"}, want)
		}
	})
}

func TestPinOverlapsInReports(t *testing.T) {
	const report = `{"MetricValues":[{"MetricId":"T","MetricProperty":"/p#/a","MetricValue":"31"}],"Id":"R"}`
	entry := Pin{Target: Target{Controller: "satellite", Path: "/r", MetricProperty: "/p#/a"}, Value: json.RawMessage("40")}
	list := Pin{Target: Target{Controller: "satellite", Path: "/r", Pointer: "/MetricValues"}, Value: json.RawMessage("[]")}
	for _, c := range []struct {
		what  string
		order []Pin
		want  string
		ptrs  []string
	}{
		{"an entry pinned after its list was is not applied", []Pin{list, entry},
			`{"MetricValues":[],"Id":"R"}`, []string{"/MetricValues"}},
		{"a list pinned after an entry of it replaces the entry with the rest", []Pin{entry, list},
			`{"MetricValues":[],"Id":"R"}`, []string{"/MetricValues"}},
		{"an entry alone", []Pin{entry}, strings.Replace(report, `"31"`, `"40"`, 1), []string{"/MetricValues"}},
	} {
		p, _ := table()
		for _, pin := range c.order {
			if err := p.Set([]byte(report), pin); err != nil {
				t.Fatal(err)
			}
		}
		if got, touched := p.Over("satellite", "/r", []byte(report)); string(got) != c.want || !slices.Equal(touched, c.ptrs) {
			t.Errorf("%s: Over = %v %s, want %v %s", c.what, touched, got, c.ptrs, c.want)
		}
	}
}

// TestPinOverReadsOnce holds that pins are applied in one read of the body, not one read of it each: what Over
// allocates is bounded by a few bodies' bytes, however many pins it applies.
func TestPinOverReadsOnce(t *testing.T) {
	const pins = 64
	var b strings.Builder
	b.WriteString(`{"Pad":"` + strings.Repeat("p", 1<<20) + `"`)
	for i := range pins {
		b.WriteString(`,"K` + strconv.Itoa(i) + `":0`)
	}
	b.WriteString("}")
	body := []byte(b.String())
	p, _ := table()
	for i := range pins {
		if err := p.Set(body, pinOf(on("/K"+strconv.Itoa(i)), "1")); err != nil {
			t.Fatal(err)
		}
	}
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	_, touched := p.Over("bmc", at0, body)
	runtime.ReadMemStats(&after)
	if len(touched) != pins {
		t.Fatalf("Over applied %d pins, want %d", len(touched), pins)
	}
	if n := after.TotalAlloc - before.TotalAlloc; n > 8*uint64(len(body)) {
		t.Errorf("Over allocated %d bytes for %d pins on a %d-byte body, want at most 8 bodies' worth", n, pins, len(body))
	}
}
