// SPDX-License-Identifier: BSD-3-Clause

package capdir_test

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/format/capdir"
)

var stateCases = []struct {
	name   string
	states []string
	valid  bool
}{
	{"none", nil, true},
	{"one", []string{"psu2-pulled"}, true},
	{"digits and hyphens", []string{"fan3-failed", "a1-b2-c3"}, true},
	{"eight", []string{"a", "b", "c", "d", "e", "f", "g", "h"}, true},
	{"the longest id", []string{strings.Repeat("a", 64)}, true},
	{"nine", []string{"a", "b", "c", "d", "e", "f", "g", "h", "i"}, false},
	{"an id over 64", []string{strings.Repeat("a", 65)}, false},
	{"twice", []string{"a", "a"}, false},
	{"empty", []string{""}, false},
	{"upper case", []string{"Fan"}, false},
	{"an underscore", []string{"fan_3"}, false},
	{"a leading digit", []string{"3fan"}, false},
	{"a trailing hyphen", []string{"fan-"}, false},
	{"a double hyphen", []string{"fan--3"}, false},
	{"a space", []string{"fan 3"}, false},
}

func TestValidStates(t *testing.T) {
	for _, c := range stateCases {
		t.Run(c.name, func(t *testing.T) {
			if got := capdir.ValidStates(c.states); got != c.valid {
				t.Errorf("ValidStates(%q) = %v, want %v", c.states, got, c.valid)
			}
		})
	}
}

func TestStatesRoundTrip(t *testing.T) {
	for _, c := range stateCases {
		t.Run(c.name, func(t *testing.T) {
			dir, w := started(t)
			if err := w.Close(endCapture()); err != nil {
				t.Fatal(err)
			}
			err := capdir.SetTags(dir, c.states, "", "")
			if (err == nil) != c.valid {
				t.Fatalf("SetTags = %v, want valid %v", err, c.valid)
			}
			d, openErr := capdir.Open(dir)
			if openErr != nil {
				t.Fatalf("the capture does not read back after SetTags: %v", openErr)
			}
			defer d.Close()
			if want := map[bool][]string{true: c.states, false: nil}[c.valid]; !slices.Equal(d.Capture.States, want) {
				t.Errorf("states %q, want %q", d.Capture.States, want)
			}
		})
	}
}

func TestSetTags(t *testing.T) {
	t.Run("only capture.json changes, and the states replace the old", func(t *testing.T) {
		dir := writeSample(t)
		before := filesUnder(t, dir)
		for _, states := range [][]string{{"a", "b"}, {"c"}} {
			if err := capdir.SetTags(dir, states, "", ""); err != nil {
				t.Fatal(err)
			}
			if got := opened(t, dir).Capture.States; !slices.Equal(got, states) {
				t.Errorf("states %q, want %q", got, states)
			}
		}
		after := filesUnder(t, dir)
		for name, sum := range before {
			if filepath.Base(name) != "capture.json" && after[name] != sum {
				t.Errorf("%s changed", name)
			}
		}
		if !reflect.DeepEqual(slices.Sorted(mapKeys(before)), slices.Sorted(mapKeys(after))) {
			t.Errorf("files %v, want %v", after, before)
		}
	})
	t.Run("a family is recorded only as a family's name", func(t *testing.T) {
		dir := writeSample(t)
		was := opened(t, dir).Capture.Family
		for _, bad := range []string{"../x", "a b", "-a", strings.Repeat("a", 129), "a\n"} {
			if err := capdir.SetTags(dir, nil, "", bad); !errors.Is(err, capdir.ErrUntaggable) {
				t.Errorf("SetTags of a family of %d bytes that is no name = %v, want %v", len(bad), err, capdir.ErrUntaggable)
			}
		}
		if got := opened(t, dir).Capture.Family; got != was {
			t.Errorf("a refused tag changed the family")
		}
		for _, good := range []string{"dmtf", "A.b_c-1", strings.Repeat("a", 128)} {
			if err := capdir.SetTags(dir, nil, "", good); err != nil || opened(t, dir).Capture.Family != good {
				t.Errorf("SetTags of the family %q = %v", good, err)
			}
		}
	})
	t.Run("a capture that is not complete is refused", func(t *testing.T) {
		dir, w := started(t)
		if err := w.Close(func() capdir.Capture { c := endCapture(); c.Stop = capdir.StopMaxRequests; return c }()); err != nil {
			t.Fatal(err)
		}
		if err := capdir.SetTags(dir, []string{"a"}, "", ""); !errors.Is(err, capdir.ErrIncomplete) {
			t.Errorf("SetTags = %v, want ErrIncomplete", err)
		}
	})
	t.Run("a directory that is no capture is refused", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "capture.json"), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := capdir.SetTags(dir, []string{"a"}, "", ""); err == nil || errors.Is(err, capdir.ErrIncomplete) {
			t.Errorf("SetTags = %v, want a read refusal", err)
		}
	})
	t.Run("a temporary file an earlier tag left is no obstacle, and is gone after", func(t *testing.T) {
		dir := writeSample(t)
		before := filesUnder(t, dir)
		if err := os.WriteFile(filepath.Join(dir, ".capture.json.tmp"), []byte("cut"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := capdir.SetTags(dir, []string{"a"}, "", ""); err != nil {
			t.Fatalf("SetTags = %v", err)
		}
		if after := filesUnder(t, dir); len(after) != len(before) {
			t.Errorf("%d files, want %d", len(after), len(before))
		}
	})
	t.Run("a temporary file is not left behind", func(t *testing.T) {
		dir := writeSample(t)
		before := filesUnder(t, dir)
		if err := capdir.SetTags(dir, []string{"a"}, "", ""); err != nil {
			t.Fatal(err)
		}
		if after := filesUnder(t, dir); len(after) != len(before) {
			t.Errorf("%d files, want %d", len(after), len(before))
		}
	})
}

func FuzzStates(f *testing.F) {
	for _, c := range stateCases {
		f.Add(strings.Join(c.states, ","))
	}
	f.Add("a,,b")
	f.Add("\xff")
	f.Fuzz(func(t *testing.T, text string) {
		states := strings.Split(text, ",")
		dir := writeSample(t)
		err := capdir.SetTags(dir, states, "", "")
		d, openErr := capdir.Open(dir)
		if openErr != nil {
			t.Fatalf("a capture no longer reads after SetTags(%q) = %v: %v", states, err, openErr)
		}
		defer d.Close()
		if valid := capdir.ValidStates(states); (err == nil) != valid {
			t.Fatalf("SetTags(%q) = %v, but ValidStates says %v", states, err, valid)
		}
		if err == nil && !slices.Equal(d.Capture.States, states) {
			t.Fatalf("recorded %q, want %q", d.Capture.States, states)
		}
		if err != nil && len(d.Capture.States) != 0 {
			t.Fatalf("a refused tag left %q", d.Capture.States)
		}
	})
}

func mapKeys[M ~map[K]V, K comparable, V any](m M) func(func(K) bool) {
	return func(yield func(K) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}
