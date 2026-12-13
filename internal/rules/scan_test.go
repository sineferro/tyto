// SPDX-License-Identifier: BSD-3-Clause

package rules_test

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/rules"
)

// leafLines is each leaf a nil set gives over body, one line a leaf: its kind, its path, its text.
func leafLines(body string) ([]string, error) {
	var out []string
	var set *rules.Set
	_, err := set.Scan([]byte(body), false, nil, func(l rules.Leaf) error {
		kind := "string"
		switch {
		case l.Name:
			kind = "name"
		case l.Number:
			kind = "number"
		}
		out = append(out, fmt.Sprintf("%s %s %v %s", kind, strings.Join(l.Names, "/"), l.Index, body[l.Start:l.End]))
		return nil
	})
	return out, err
}

func TestScanLeaves(t *testing.T) {
	cases := []struct {
		name, body string
		want       []string
	}{
		{"a member's name is a leaf with its own name last, then its value", `{"a": "x"}`,
			[]string{`name a [false] "a"`, `string a [false] "x"`}},
		{"an array's strings go by index, and a number is a leaf", `{"a": ["x", 7]}`,
			[]string{`name a [false] "a"`, `string a/0 [false true] "x"`, `number a/1 [false true] 7`}},
		{"a name under an index is under it", `[{"b": 1}]`,
			[]string{`name 0/b [true false] "b"`, `number 0/b [true false] 1`}},
		{"a value that is no string or number is no leaf", `{"a": null, "b": true, "c": {}}`,
			[]string{`name a [false] "a"`, `name b [false] "b"`, `name c [false] "c"`}},
		{"a root string or number has no path", `"s"`, []string{`string  [] "s"`}},
		{"each value of a text of several is read", `1 "a"`, []string{`number  [] 1`, `string  [] "a"`}},
		{"a text cut short gives its leaves up to the cut", `{"a": "x", "b": ["y`,
			[]string{`name a [false] "a"`, `string a [false] "x"`, `name b [false] "b"`}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, _ := leafLines(c.body)
			if !slices.Equal(got, c.want) {
				t.Errorf("leaves\n%q\nwant\n%q", got, c.want)
			}
		})
	}
	t.Run("a text cut short is an error, and one that goes on after a value is too", func(t *testing.T) {
		for _, body := range []string{`{"a": "x"`, `[1,`, `{"a": 1} }`} {
			if _, err := leafLines(body); err == nil {
				t.Errorf("%q read with no error", body)
			}
		}
	})
	t.Run("a leaf's error is the walk's, as it is", func(t *testing.T) {
		stop := errors.New("stop here")
		var n int
		_, err := (*rules.Set)(nil).Scan([]byte(`{"a": "x", "b": "y"}`), false, nil, func(rules.Leaf) error {
			if n++; n == 3 {
				return stop
			}
			return nil
		})
		if err != stop || n != 3 {
			t.Errorf("error %v after %d leaves, want the leaf's own after 3", err, n)
		}
	})
}

func TestScanWithRules(t *testing.T) {
	set := setOf(t, baseFile(t), shipped(t, "extra", props(
		"{property: Kept, action: keep}", "{property: Looked, action: review}", "{property: Word, action: vocabulary}")))
	event := func(body string, plain bool) []string {
		var out []string
		_, err := set.Scan([]byte(body), plain, func(h rules.Hit) {
			if h.Offset >= 0 {
				out = append(out, fmt.Sprintf("hit %d at %d", h.Kind, h.Offset))
			}
		}, func(l rules.Leaf) error {
			if !l.Name {
				out = append(out, fmt.Sprintf("leaf at %d", l.Start))
			}
			return nil
		})
		if err != nil {
			t.Fatalf("%s: %v", body, err)
		}
		return out
	}
	t.Run("a leaf comes after the hit of its own member: identified, kept, listed for review and a word", func(t *testing.T) {
		for body, hit := range map[string]rules.Kind{`{"SerialNumber": "ABC12345"}`: rules.Identify,
			`{"Kept": "kept text"}`: rules.Keep, `{"Looked": "look here"}`: rules.Review, `{"Word": "a word"}`: rules.Plain} {
			got := event(body, hit == rules.Plain)
			at := strings.Index(body, `": "`) + 3
			want := []string{fmt.Sprintf("hit %d at %d", hit, at), fmt.Sprintf("leaf at %d", at)}
			if !slices.Equal(got, want) {
				t.Errorf("%s: %q, want %q", body, got, want)
			}
		}
	})
	t.Run("a string or number is ruled under any rule, its own or inherited, and not under none", func(t *testing.T) {
		const body = `{"SerialNumber": 1234, "Kept": "k", "Looked": 77, "Word": "w", "SecretKey": {"A": ["s", 5]},
  "Plain": "p", "N": 9, "Deep": {"X": "x"}}`
		ruled := map[string]bool{}
		if _, err := set.Scan([]byte(body), false, nil, func(l rules.Leaf) error {
			if !l.Name {
				ruled[body[l.Start:l.End]] = l.Ruled
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		want := map[string]bool{"1234": true, `"k"`: true, "77": true, `"w"`: true, `"s"`: true, "5": true,
			`"p"`: false, "9": false, `"x"`: false}
		if !maps.Equal(ruled, want) {
			t.Errorf("ruled %v, want %v", ruled, want)
		}
	})
	t.Run("a leaf no rule names has no hit", func(t *testing.T) {
		if got := event(`{"Plain": "text"}`, false); !slices.Equal(got, []string{"leaf at 10"}) {
			t.Errorf("events %q", got)
		}
	})
	t.Run("a set reads one value and refuses a second, and a root cut short before any leaf", func(t *testing.T) {
		for _, body := range []string{`{"Plain": "x"} {"Plain": "y"}`, `{"Plain": "x"`, `{"Plain": "x"} ]`} {
			var n int
			if _, err := set.Scan([]byte(body), false, nil, func(rules.Leaf) error { n++; return nil }); err == nil {
				t.Errorf("%q read with no error", body)
			}
			if strings.HasSuffix(body, `"x"`) && n != 0 {
				t.Errorf("%q gave %d leaves before it was refused", body, n)
			}
		}
	})
	t.Run("a set's leaves are a nil set's, as are their spans in order", func(t *testing.T) {
		const body = `{"SerialNumber": "ABC12345", "Kept": "k", "N": [1, {"Looked": "x"}], "Word": "w"}`
		var withSet, none [][2]int
		if _, err := set.Scan([]byte(body), true, nil, func(l rules.Leaf) error {
			withSet = append(withSet, [2]int{l.Start, l.End})
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := (*rules.Set)(nil).Scan([]byte(body), false, nil, func(l rules.Leaf) error {
			none = append(none, [2]int{l.Start, l.End})
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(withSet, none) || len(none) != 10 {
			t.Errorf("spans %v and %v, want the same 10", withSet, none)
		}
	})
}

// FuzzScanLeaves holds that a set gives the leaves a nil set does, spans in order that do not overlap, wherever the
// text is JSON a set reads.
func FuzzScanLeaves(f *testing.F) {
	for _, s := range []string{`{"SerialNumber": "ABC12345", "Kept": "k", "N": [1, {"Looked": "x"}]}`, `[]`, `"s"`,
		`{"a": {"b": ["c", 2.5e3]}}`, `{"Word": "w", "Oem": {"V": {"BoardSN": "x"}}}`,
		`{"@odata.type": "#A.v1.A", "SerialNumber": 12}`} {
		f.Add([]byte(s))
	}
	set := setOf(f, baseFile(f), shipped(f, "extra", props(
		"{property: Kept, action: keep}", "{property: Looked, action: review}", "{property: Word, action: vocabulary}")))
	f.Fuzz(func(t *testing.T, body []byte) {
		spans := func(s *rules.Set) ([][2]int, error) {
			var out [][2]int
			_, err := s.Scan(body, true, nil, func(l rules.Leaf) error {
				out = append(out, [2]int{l.Start, l.End})
				return nil
			})
			return out, err
		}
		with, err := spans(set)
		if err != nil {
			return
		}
		none, err := spans(nil)
		if err != nil || !slices.Equal(with, none) {
			t.Fatalf("a set's leaves %v, a nil set's %v (%v)", with, none, err)
		}
		last := 0
		for _, s := range with {
			if s[0] < last || s[1] <= s[0] || s[1] > len(body) {
				t.Fatalf("span %v after %d in %d bytes", s, last, len(body))
			}
			last = s[1]
		}
	})
}
