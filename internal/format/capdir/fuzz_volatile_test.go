// SPDX-License-Identifier: BSD-3-Clause

package capdir_test

import (
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/marker"
	"github.com/sineferro/tyto/internal/redfish"
)

// FuzzVolatile holds the reader and the writer to one another: what the reader takes, the writer
// writes, and it reads back equal; written twice, it is the same bytes.
func FuzzVolatile(f *testing.F) {
	f.Add([]byte(sampleVolatileText))
	f.Add([]byte(`{"complete":false,"resources":[]}`))
	for _, spoil := range [][2]string{
		{`"complete":true`, `"complete":true,"colour":"red"`},
		{`"kind":"presence"`, `"kind":"size"`},
		{`"pointer":"/x~1y~0z"`, `"pointer":"/x~2y~0z"`},
		{`"first":12`, `"first":0`},
		{`"status":0,"reason":"none"`, `"status":503,"reason":"none"`},
		{`"reason":"status"`, `"reason":"status","changes":[]`},
		{`"pointer":"/Reading"`, `"pointer":""`},
		{`"url":"/redfish/v1/Managers/1"`, `"url":"/redfish/v1/\u00e9"`},
	} {
		f.Add([]byte(strings.Replace(sampleVolatileText, spoil[0], spoil[1], 1)))
	}
	f.Fuzz(func(t *testing.T, text []byte) {
		dir := writeSample(t)
		path := filepath.Join(dir, "volatile.json")
		if err := os.WriteFile(path, text, 0o600); err != nil {
			t.Fatal(err)
		}
		d, err := capdir.Open(dir)
		if err != nil {
			return
		}
		read := d.Volatile
		d.Close()
		out := newDir(t)
		w, err := capdir.Create(out, marker.Capture, startCapture())
		if err != nil {
			t.Fatal(err)
		}
		if err := w.Volatile(read); err != nil {
			t.Fatalf("the writer refuses what the reader took: %v", err)
		}
		first, err := os.ReadFile(filepath.Join(out, "volatile.json"))
		if err != nil {
			t.Fatal(err)
		}
		if err := w.Volatile(read); err != nil {
			t.Fatal(err)
		}
		if again, err := os.ReadFile(filepath.Join(out, "volatile.json")); err != nil || string(again) != string(first) {
			t.Fatalf("written twice: %q then %q (%v)", first, again, err)
		}
		if err := w.Close(endCapture()); err != nil {
			t.Fatal(err)
		}
		back, err := capdir.Open(out)
		if err != nil {
			t.Fatalf("what the writer wrote does not read back: %v", err)
		}
		defer back.Close()
		if !reflect.DeepEqual(back.Volatile, read) {
			t.Fatalf("read back %+v, want %+v", back.Volatile, read)
		}
	})
}

// FuzzVolatileChanges holds the writer to taking whatever the comparison of two bodies finds, so a
// hostile member name cannot make a run's output unwritable.
func FuzzVolatileChanges(f *testing.F) {
	f.Add([]byte(`{"Reading": 1.0, "x/y~z": 1, "List": [1, 2]}`), []byte(`{"Reading": 1, "List": [1], "New": {}}`))
	f.Add([]byte(`{"a": "\ud800", "\u00ff": 1}`), []byte(`{"a": "\udfff", "\u00ff": 2, "": 3}`))
	f.Add([]byte("{\"\xff\xfe\": 1}"), []byte("{\"\xff\xfe\": 2, \"~\": 1, \"~0\": 2}"))
	f.Add([]byte(`[]`), []byte(`{}`))
	f.Add([]byte("{\"\xff\": 1, \"\xfe\": 2}"), []byte("{\"\xff\": 2, \"\xfe\": 3}"))
	f.Fuzz(func(t *testing.T, a, b []byte) {
		ta, errA := redfish.Walk(a, 1000, 1<<16)
		tb, errB := redfish.Walk(b, 1000, 1<<16)
		for i, body := range [][]byte{a, b} {
			if err := []error{errA, errB}[i]; err == nil && !utf8.Valid(body) {
				t.Fatalf("the walk takes %q, which is not UTF-8", body)
			}
		}
		if errA != nil || errB != nil {
			return
		}
		changes := []capdir.Change{}
		found, _ := redfish.Compare(ta, tb, math.MaxInt)
		for _, c := range found {
			changes = append(changes, capdir.Change{Pointer: c.Pointer, Kind: c.Kind})
		}
		dir, w := started(t)
		v := capdir.Volatile{Complete: true, Resources: []capdir.Refetch{{URL: "/redfish/v1/S", First: 1, Second: 2,
			Compared: true, Status: 200, Changes: changes, Capped: new(false), ETagChanged: new(false),
			LengthChanged: new(len(a) != len(b))}}}
		if err := w.Volatile(v); err != nil {
			t.Fatalf("the writer refuses the changes %+v: %v", changes, err)
		}
		if err := w.Close(endCapture()); err != nil {
			t.Fatal(err)
		}
		d, err := capdir.Open(dir)
		if err != nil {
			t.Fatalf("what the writer wrote does not read back: %v", err)
		}
		defer d.Close()
		if !reflect.DeepEqual(d.Volatile, v) {
			t.Fatalf("read back %+v, want %+v", d.Volatile, v)
		}
	})
}
