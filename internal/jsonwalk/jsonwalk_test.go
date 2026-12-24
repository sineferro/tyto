// SPDX-License-Identifier: BSD-3-Clause

package jsonwalk_test

import (
	"encoding/json/jsontext"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/jsonwalk"
)

const canary = "Zq7Canary"

// refusal checks err is one of the package's two errors, and says nothing of the input.
func refusal(t *testing.T, name string, err, want error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Errorf("%s: error %v, want %v", name, err, want)
		return
	}
	if strings.Contains(err.Error(), canary) {
		t.Errorf("%s: the error quotes the input: %v", name, err)
	}
}

func TestText(t *testing.T) {
	for name, c := range map[string]struct {
		in, want string
		most     int
	}{
		"a string":                 {`"abc"`, "abc", 5},
		"an escape decoded":        {`"a\u003c\n"`, "a<\n", 11},
		"as written, to the bound": {`"` + strings.Repeat(`\u003c`, 4) + `"`, "<<<<", 26},
	} {
		w := jsonwalk.New([]byte(c.in))
		got, err := w.Text(c.most)
		if err != nil || got != c.want {
			t.Errorf("%s: read %q, %v, want %q", name, got, err, c.want)
		}
	}
	for name, c := range map[string]struct {
		in   string
		most int
		want error
	}{
		"a byte past the bound as written": {`"abcd"`, 5, jsonwalk.ErrBound},
		"escapes past the bound":           {`"` + strings.Repeat(`\u003c`, 4) + `"`, 25, jsonwalk.ErrBound},
		"a number":                         {`12`, 9, jsonwalk.ErrShape},
		"a bad escape":                     {`"\q"`, 9, jsonwalk.ErrShape},
		"a lone surrogate":                 {`"\ud800"`, 20, jsonwalk.ErrShape},
		"no end":                           {`"abc`, 9, jsonwalk.ErrShape},
		"nothing":                          {``, 9, jsonwalk.ErrShape},
		"a canary past the bound":          {`"` + canary + `"`, 5, jsonwalk.ErrBound},
		"a canary not a string":            {`{"` + canary + `":1}`, 50, jsonwalk.ErrShape},
	} {
		_, err := jsonwalk.New([]byte(c.in)).Text(c.most)
		refusal(t, name, err, c.want)
	}
}

func TestNumber(t *testing.T) {
	for in, want := range map[string]string{"12": "12", "-0": "-0", "1.50": "1.50", "1E+2": "1E+2"} {
		got, err := jsonwalk.New([]byte(in)).Number(4)
		if err != nil || got != want {
			t.Errorf("%s: read %q, %v", in, got, err)
		}
	}
	for name, c := range map[string]struct {
		in   string
		most int
		want error
	}{
		"a byte past the bound": {`12345`, 4, jsonwalk.ErrBound},
		"a string":              {`"12"`, 9, jsonwalk.ErrShape},
		"a bad number":          {`1.`, 9, jsonwalk.ErrShape},
		"nothing":               {``, 9, jsonwalk.ErrShape},
	} {
		_, err := jsonwalk.New([]byte(c.in)).Number(c.most)
		refusal(t, name, err, c.want)
	}
}

func TestInt(t *testing.T) {
	for in, want := range map[string]int{"0": 0, "42": 42, "-7": -7} {
		got, err := jsonwalk.New([]byte(in)).Int(8)
		if err != nil || got != want {
			t.Errorf("%s: read %d, %v", in, got, err)
		}
	}
	for name, c := range map[string]struct {
		in   string
		most int
		want error
	}{
		"a fraction":     {`1.5`, 8, jsonwalk.ErrShape},
		"an exponent":    {`1e2`, 8, jsonwalk.ErrShape},
		"past the int":   {`9223372036854775808`, 32, jsonwalk.ErrShape},
		"a string":       {`"1"`, 8, jsonwalk.ErrShape},
		"past the bound": {`123456789`, 8, jsonwalk.ErrBound},
	} {
		_, err := jsonwalk.New([]byte(c.in)).Int(c.most)
		refusal(t, name, err, c.want)
	}
}

func TestBool(t *testing.T) {
	for in, want := range map[string]bool{"true": true, "false": false} {
		got, err := jsonwalk.New([]byte(in)).Bool()
		if err != nil || got != want {
			t.Errorf("%s: read %v, %v", in, got, err)
		}
	}
	for _, in := range []string{`"true"`, `1`, `null`, ``} {
		_, err := jsonwalk.New([]byte(in)).Bool()
		refusal(t, in, err, jsonwalk.ErrShape)
	}
}

func TestInstant(t *testing.T) {
	got, err := jsonwalk.New([]byte(`"2026-01-02T03:04:05.6Z"`)).Instant()
	if want := time.Date(2026, 1, 2, 3, 4, 5, 6e8, time.UTC); err != nil || !got.Equal(want) {
		t.Errorf("read %v, %v", got, err)
	}
	for in, want := range map[string]error{`"` + canary + `"`: jsonwalk.ErrShape, `1`: jsonwalk.ErrShape,
		`"2026-01-02T03:04:05.` + strings.Repeat("6", 50) + `Z"`: jsonwalk.ErrBound} {
		_, err := jsonwalk.New([]byte(in)).Instant()
		refusal(t, in, err, want)
	}
}

func TestKind(t *testing.T) {
	kinds := map[string]jsontext.Kind{`{}`: '{', `[]`: '[', `"a"`: '"', `-1`: '0', `true`: 't', `null`: 'n', ``: 0, `x`: 0}
	for in, want := range kinds {
		if got := jsonwalk.New([]byte(in)).Kind(); got != want {
			t.Errorf("%q: kind %q, want %q", in, got, want)
		}
	}
	w := jsonwalk.New([]byte(`12`))
	w.Kind()
	if n, err := w.Int(8); err != nil || n != 12 {
		t.Errorf("a value looked at is still there to read: %d, %v", n, err)
	}
}

func TestObject(t *testing.T) {
	read := func(in string) (map[string]string, error) {
		got := map[string]string{}
		var w *jsonwalk.Walk
		field := func(name string) func() error {
			return func() (err error) { got[name], err = w.Text(20); return err }
		}
		w = jsonwalk.New([]byte(in))
		err := w.Object(map[string]func() error{"a": field("a"), "b": field("b")})
		return got, err
	}
	got, err := read(`{"b":"2", "a":"1"}`)
	if err != nil || got["a"] != "1" || got["b"] != "2" || len(got) != 2 {
		t.Errorf("an object of its fields reads %v, %v", got, err)
	}
	for name, in := range map[string]string{
		"a name twice":                     `{"a":"1","b":"2","a":"1"}`,
		"a name missing":                   `{"a":"1"}`,
		"a name of no field":               `{"a":"1","b":"2","c":"3"}`,
		"a name in other case":             `{"a":"1","B":"2"}`,
		"a list":                           `["a","b"]`,
		"a field of the wrong kind":        `{"a":1,"b":"2"}`,
		"an open object":                   `{"a":"1","b":"2"`,
		"a name twice, a canary its value": `{"a":"1","b":"2","a":"` + canary + `"}`,
	} {
		_, err := read(in)
		refusal(t, name, err, jsonwalk.ErrShape)
	}
	for name, in := range map[string]string{
		"a name too long": `{"a":"1","b":"2","` + strings.Repeat("n", 2000) + `":"3"}`,
		"a canary name":   `{"a":"1","b":"2","` + canary + `":"3"}`,
	} {
		_, err = read(in)
		refusal(t, name, err, jsonwalk.ErrBound)
	}
	boom := errors.New("boom")
	err = jsonwalk.New([]byte(`{"a":1}`)).Object(map[string]func() error{"a": func() error { return boom }})
	if !errors.Is(err, boom) {
		t.Errorf("a field's error is returned as it is: %v", err)
	}
}

func TestMembers(t *testing.T) {
	var names, values []string
	w := jsonwalk.New([]byte(` {"x":1, "y":"two", "x":3} `))
	err := w.Members(8, func(name string) error {
		names = append(names, name)
		raw, err := w.Raw(8)
		values = append(values, string(raw))
		return err
	})
	if err != nil || strings.Join(names, ",") != "x,y,x" || strings.Join(values, ",") != `1,"two",3` {
		t.Errorf("members read as %v of %v, %v", names, values, err)
	}
	for name, c := range map[string]struct {
		in   string
		most int
		want error
	}{
		"a name past the bound":   {`{"abcdef":1}`, 7, jsonwalk.ErrBound},
		"a list":                  {`[]`, 9, jsonwalk.ErrShape},
		"an open object":          {`{"a":1`, 9, jsonwalk.ErrShape},
		"a bad value":             {`{"a":x}`, 9, jsonwalk.ErrShape},
		"a name that is a canary": {`{"` + canary + `":1}`, 5, jsonwalk.ErrBound},
	} {
		w := jsonwalk.New([]byte(c.in))
		refusal(t, name, w.Members(c.most, func(string) error { _, err := w.Raw(9); return err }), c.want)
	}
	if err := jsonwalk.New([]byte(`{"abcde":1}`)).Members(7, func(string) error { return errors.New("stop") }); err == nil ||
		err.Error() != "stop" {
		t.Errorf("a name at the bound is handed on, and what each returns is returned: %v", err)
	}
}

func TestElements(t *testing.T) {
	var got []int
	w := jsonwalk.New([]byte(`[1, 2,3]`))
	err := w.Elements(3, func() error {
		n, err := w.Int(4)
		got = append(got, n)
		return err
	})
	if err != nil || len(got) != 3 || got[0] != 1 || got[2] != 3 {
		t.Errorf("a list of the most reads %v, %v", got, err)
	}
	got = nil
	w = jsonwalk.New([]byte(`[]`))
	if err := w.Elements(0, func() error { got = append(got, 0); return nil }); err != nil || len(got) != 0 {
		t.Errorf("an empty list reads %v, %v", got, err)
	}
	for name, c := range map[string]struct {
		in   string
		most int
		want error
	}{
		"one past the most":      {`[1,2,3,4]`, 3, jsonwalk.ErrBound},
		"one past none":          {`[1]`, 0, jsonwalk.ErrBound},
		"an object":              {`{}`, 3, jsonwalk.ErrShape},
		"an open list":           {`[1,2`, 3, jsonwalk.ErrShape},
		"a canary past the most": {`["` + canary + `",1]`, 1, jsonwalk.ErrBound},
		"a bad element":          {`[1,x]`, 3, jsonwalk.ErrShape},
	} {
		w := jsonwalk.New([]byte(c.in))
		refusal(t, name, w.Elements(c.most, func() error { _, err := w.Raw(9); return err }), c.want)
	}
}

func TestRaw(t *testing.T) {
	for name, in := range map[string]string{
		"a number": `12`, "a string": `"a\"b"`, "null": `null`, "a list": `[1, {"a":[]}, "x"]`, "an object": `{"a": 1, "a": 2}`,
	} {
		b := []byte(" " + in + " ")
		got, err := jsonwalk.New(b).Raw(len(in))
		if err != nil || string(got) != in {
			t.Errorf("%s: read %q, %v", name, got, err)
			continue
		}
		b[1] = '#'
		if got[0] != '#' {
			t.Errorf("%s: the value is a copy of the input, not a slice of it", name)
		}
	}
	for name, c := range map[string]struct {
		in   string
		most int
		want error
	}{
		"a string a byte past":  {`"abcd"`, 5, jsonwalk.ErrBound},
		"a list a byte past":    {`[1,2,3]`, 6, jsonwalk.ErrBound},
		"an object a byte past": {`{"a":{"b":[]}}`, 13, jsonwalk.ErrBound},
		"a canary past":         {`{"a":"` + canary + `"}`, 8, jsonwalk.ErrBound},
		"an open list":          {`[1,2`, 99, jsonwalk.ErrShape},
		"a mismatch":            {`[1}`, 99, jsonwalk.ErrShape},
		"nothing":               {``, 99, jsonwalk.ErrShape},
		"a bad number":          {`-`, 99, jsonwalk.ErrShape},
		"too deep":              {strings.Repeat("[", 1<<16), 1 << 20, jsonwalk.ErrShape},
	} {
		_, err := jsonwalk.New([]byte(c.in)).Raw(c.most)
		refusal(t, name, err, c.want)
	}
	w := jsonwalk.New([]byte(`[1] 2`))
	if raw, err := w.Raw(9); err != nil || string(raw) != "[1]" {
		t.Fatalf("a value then another reads %q, %v", raw, err)
	}
	if raw, err := w.Raw(9); err != nil || string(raw) != "2" {
		t.Errorf("the next value reads %q, %v", raw, err)
	}
}

// Handing on a value costs nothing in its size: a list of many elements, or an object of many names, allocates what
// a few do.
func TestRawAllocatesNothingForSize(t *testing.T) {
	list := func(n int) []byte { return []byte("[" + strings.Repeat(`"abc",1,`, n) + "null]") }
	object := func(n int) []byte { return []byte("{" + strings.Repeat(`"k":"abc","k":1,`, n) + `"z":null}`) }
	allocs := func(b []byte) float64 {
		return testing.AllocsPerRun(20, func() {
			if got, err := jsonwalk.New(b).Raw(len(b)); err != nil || len(got) != len(b) {
				t.Fatalf("a value of %d bytes reads as %d bytes, %v", len(b), len(got), err)
			}
		})
	}
	for name, gen := range map[string]func(int) []byte{"list": list, "object": object} {
		if small, large := allocs(gen(4)), allocs(gen(20000)); large != small {
			t.Errorf("%s: 20000 units allocate %v, 4 allocate %v", name, large, small)
		}
	}
}

func TestEnd(t *testing.T) {
	w := jsonwalk.New([]byte(" [1] \n\t"))
	if _, err := w.Raw(9); err != nil {
		t.Fatal(err)
	}
	if err := w.End(); err != nil {
		t.Errorf("only space after the value: %v", err)
	}
	for name, in := range map[string]string{
		"another value": `[1] 2`, "a stray byte": `[1]x`, "a canary after": `[1] "` + canary + `"`, "a closing": `[1]]`,
	} {
		w := jsonwalk.New([]byte(in))
		if _, err := w.Raw(9); err != nil {
			t.Fatal(err)
		}
		refusal(t, name, w.End(), jsonwalk.ErrShape)
	}
	if err := jsonwalk.New(nil).End(); err != nil {
		t.Errorf("no value at all: %v", err)
	}
}
