// SPDX-License-Identifier: BSD-3-Clause

package capdir_test

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/format/capdir"
)

var unitCases = []struct {
	name  string
	unit  string
	valid bool
}{
	{"a word", "u1", true},
	{"digits and hyphens", "rack-4-slot-2", true},
	{"the longest", "a" + strings.Repeat("b", 31), true},
	{"over 32", "a" + strings.Repeat("b", 32), false},
	{"empty", "", false},
	{"upper case", "Unit", false},
	{"a leading digit", "1u", false},
	{"a leading hyphen", "-u", false},
	{"an underscore", "u_1", false},
	{"a dot", "u.1", false},
	{"a space", "u 1", false},
}

func TestValidUnit(t *testing.T) {
	for _, c := range unitCases {
		t.Run(c.name, func(t *testing.T) {
			if got := capdir.ValidUnit(c.unit); got != c.valid {
				t.Errorf("ValidUnit(%q) = %v, want %v", c.unit, got, c.valid)
			}
		})
	}
}

func TestSetUnit(t *testing.T) {
	t.Run("the unit is recorded and replaced, and the states beside it are kept", func(t *testing.T) {
		dir := writeSample(t)
		if err := capdir.SetTags(dir, []string{"a", "b"}, "", ""); err != nil {
			t.Fatal(err)
		}
		for _, unit := range []string{"u1", "u2"} {
			if err := capdir.SetTags(dir, nil, unit, ""); err != nil {
				t.Fatal(err)
			}
			c := opened(t, dir).Capture
			if c.Unit != unit || !slices.Equal(c.States, []string{"a", "b"}) {
				t.Errorf("unit %q states %q, want %q and [a b]", c.Unit, c.States, unit)
			}
		}
	})
	t.Run("states set beside a unit leave it as it was", func(t *testing.T) {
		dir := writeSample(t)
		if err := capdir.SetTags(dir, nil, "u1", ""); err != nil {
			t.Fatal(err)
		}
		if err := capdir.SetTags(dir, []string{"c"}, "", ""); err != nil {
			t.Fatal(err)
		}
		if c := opened(t, dir).Capture; c.Unit != "u1" || !slices.Equal(c.States, []string{"c"}) {
			t.Errorf("unit %q states %q, want u1 and [c]", c.Unit, c.States)
		}
	})
	t.Run("both are set in one write", func(t *testing.T) {
		dir := writeSample(t)
		if err := capdir.SetTags(dir, []string{"c"}, "u3", ""); err != nil {
			t.Fatal(err)
		}
		if c := opened(t, dir).Capture; c.Unit != "u3" || !slices.Equal(c.States, []string{"c"}) {
			t.Errorf("unit %q states %q, want u3 and [c]", c.Unit, c.States)
		}
	})
	t.Run("a unit that is no label is refused, and the capture keeps the one it had", func(t *testing.T) {
		dir := writeSample(t)
		if err := capdir.SetTags(dir, nil, "u1", ""); err != nil {
			t.Fatal(err)
		}
		if err := capdir.SetTags(dir, []string{"c"}, "Bad_Unit", ""); !errors.Is(err, capdir.ErrUntaggable) {
			t.Errorf("SetTags = %v, want ErrUntaggable", err)
		}
		if c := opened(t, dir).Capture; c.Unit != "u1" || len(c.States) != 0 {
			t.Errorf("unit %q states %q, want u1 and none: a refused tag changed the capture", c.Unit, c.States)
		}
	})
	t.Run("a capture that is not complete is refused", func(t *testing.T) {
		dir, w := started(t)
		if err := w.Close(func() capdir.Capture { c := endCapture(); c.Stop = capdir.StopMaxRequests; return c }()); err != nil {
			t.Fatal(err)
		}
		if err := capdir.SetTags(dir, nil, "u1", ""); !errors.Is(err, capdir.ErrIncomplete) {
			t.Errorf("SetTags = %v, want ErrIncomplete", err)
		}
	})
	// The bytes are written past the writer, which refuses the same values, so that the reader's own check is what holds.
	t.Run("a capture.json that holds a unit that is no label does not read, and the error does not quote it", func(t *testing.T) {
		for _, c := range unitCases {
			if c.valid || c.unit == "" {
				continue
			}
			dir := writeSample(t)
			if err := capdir.SetTags(dir, nil, "u1", ""); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "capture.json")
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			bad, err := json.Marshal(c.unit)
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Count(data, []byte(`"u1"`)) != 1 {
				t.Fatalf("capture.json holds the unit other than once: %s", data)
			}
			data = bytes.Replace(data, []byte(`"u1"`), bad, 1)
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, data, 0o600); err != nil {
				t.Fatal(err)
			}
			d, err := capdir.Open(dir)
			if err == nil {
				d.Close()
				t.Errorf("%s: a capture.json of a unit that is no label was read", c.name)
				continue
			}
			if strings.Contains(err.Error(), c.unit) {
				t.Errorf("%s: Open = %v, which quotes the unit", c.name, err)
			}
		}
	})
}

func TestUnitRoundTrip(t *testing.T) {
	for _, c := range unitCases {
		if c.unit == "" {
			continue
		}
		t.Run(c.name, func(t *testing.T) {
			dir := writeSample(t)
			err := capdir.SetTags(dir, nil, c.unit, "")
			if (err == nil) != c.valid {
				t.Fatalf("SetTags = %v, want valid %v", err, c.valid)
			}
			if got, want := opened(t, dir).Capture.Unit, map[bool]string{true: c.unit, false: ""}[c.valid]; got != want {
				t.Errorf("unit %q, want %q", got, want)
			}
		})
	}
}

// FuzzUnit tags a unit and a family together: the family is held to a family's name, and any text must leave a capture that
// reads, with both recorded or neither.
func FuzzUnit(f *testing.F) {
	for _, c := range unitCases {
		f.Add(c.unit, "")
	}
	f.Add("\xff", "")
	f.Add("u1\n", "")
	f.Add("", "relayed")
	f.Add("u1", "Lab.unit_2-a")
	f.Add("Bad_Unit", "relayed")
	f.Add("", "f\xff")
	f.Add("", "a\x00\"\\")
	f.Add("", "../x")
	f.Fuzz(func(t *testing.T, unit, family string) {
		dir := writeSample(t)
		err := capdir.SetTags(dir, nil, unit, family)
		d, openErr := capdir.Open(dir)
		if openErr != nil {
			t.Fatalf("a capture no longer reads after SetTags(%q, %q) = %v: %v", unit, family, err, openErr)
		}
		defer d.Close()
		if want := (unit == "" || capdir.ValidUnit(unit)) && (family == "" || capdir.ValidFamily(family)); (err == nil) != want {
			t.Fatalf("SetTags(%q, %q) = %v, want it taken %v", unit, family, err, want)
		}
		c := d.Capture
		if err != nil && (c.Unit != "" || c.Family != "") {
			t.Fatalf("SetTags(%q, %q) = %v left the unit %q and the family %q", unit, family, err, c.Unit, c.Family)
		}
		if err == nil && (unit != "" && c.Unit != unit || family != "" && c.Family != family) {
			t.Fatalf("SetTags(%q, %q) recorded the unit %q and the family %q", unit, family, c.Unit, c.Family)
		}
	})
}
