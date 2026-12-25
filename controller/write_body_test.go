// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// A list of texts is bounded in how many it holds, its nulls among them, and in the bytes of each; a wrong type is told first.
func TestTextsBounds(t *testing.T) {
	list := func(n int, element string) string {
		return "[" + strings.Join(slices.Repeat([]string{element}, n), ",") + "]"
	}
	long := func(n int) string { return `"` + strings.Repeat("a", n-2) + `"` }
	for _, c := range []struct {
		name, value string
		want        Verdict
	}{
		{"as many as it may hold", list(maxTexts, `"a"`), Unjudged},
		{"one more", list(maxTexts+1, `"a"`), FormatError},
		{"one more, a null", list(maxTexts+1, `null`), FormatError},
		{"one as long as it may be", list(1, long(maxText)), Unjudged},
		{"one longer", list(1, long(maxText+1)), FormatError},
		{"one longer before a number", "[" + long(maxText+1) + ",1]", TypeError},
	} {
		if _, got := texts(json.RawMessage(c.value)); got != c.want {
			t.Errorf("%s: judged %v, want %v", c.name, got, c.want)
		}
	}
}

// A list with no null is kept in the bytes it was given in, so that one written back as read changes nothing.
func TestTextsBytes(t *testing.T) {
	const given = `[ "a", "b" ]`
	if got, _ := texts(json.RawMessage(given)); string(got) != given {
		t.Errorf("%s is kept as %s", given, got)
	}
}

// FuzzTexts holds that a list that is taken is the texts of the one given, in order, and is taken again as it is.
func FuzzTexts(f *testing.F) {
	for _, seed := range []string{`[]`, `["a", null, "b"]`, `[null]`, `["\u003c,]",""]`, `[1]`, `[{}]`, `[["a"]]`, `null`, `"a"`,
		`[ "a" ,null ]`, `["a"`, ``} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, value string) {
		got, v := texts(json.RawMessage(value))
		var given []*string
		isList := json.Unmarshal([]byte(value), &given) == nil && given != nil
		if v == TypeError == isList {
			t.Fatalf("%q is judged %v, a list of texts: %v", value, v, isList)
		}
		if v != Unjudged {
			return
		}
		want := []string{}
		for _, g := range given {
			if g != nil {
				want = append(want, *g)
			}
		}
		var held []string
		if err := json.Unmarshal(got, &held); err != nil || !slices.Equal(held, want) {
			t.Fatalf("%q is taken as %s (%v), want %q", value, got, err, want)
		}
		if again, v := texts(got); v != Unjudged || string(again) != string(got) {
			t.Fatalf("%s is taken again as %s, %v", got, again, v)
		}
	})
}
