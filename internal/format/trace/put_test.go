// SPDX-License-Identifier: BSD-3-Clause

package trace_test

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/sineferro/tyto/internal/format/trace"
)

func TestPut(t *testing.T) {
	// Past what a streamed sidecar holds waiting for the disk, which a body in hand must not be held to.
	big := bytes.Repeat([]byte("0123456789abcdef"), 9<<20/16)
	t.Run("a body in hand is stored whole before Put returns", func(t *testing.T) {
		dir := newDir(t)
		w := create(t, dir)
		b, err := w.Put("bodies/1.resp", big)
		if err != nil {
			t.Fatal(err)
		}
		want := trace.Body{File: "bodies/1.resp", Len: int64(len(big)), SHA256: sum(big), Stored: int64(len(big))}
		if !reflect.DeepEqual(b, want) {
			t.Errorf("body %+v, want %+v", b, want)
		}
		got, err := os.ReadFile(filepath.Join(dir, b.File))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, big) {
			t.Errorf("the sidecar holds %d bytes, want the %d of the body", len(got), len(big))
		}
		if info, err := os.Stat(filepath.Join(dir, b.File)); err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("the sidecar's mode: %v %v", info, err)
		}
	})
	t.Run("a body past the trace's cap is refused whole and leaves its share of the cap", func(t *testing.T) {
		dir := newDir(t)
		w, err := trace.Create(dir, header(), 100)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Put("bodies/1.resp", bytes.Repeat([]byte("x"), 101)); err == nil {
			t.Fatal("Put stored a body past the trace's cap")
		}
		if _, err := os.Stat(filepath.Join(dir, "bodies/1.resp")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("a refused body left its sidecar: %v", err)
		}
		if b, err := w.Put("bodies/2.resp", bytes.Repeat([]byte("y"), 100)); err != nil || b.Stored != 100 {
			t.Errorf("a body at the cap after a refusal: %+v %v", b, err)
		}
	})
	t.Run("a name that is not a sidecar's, one taken, or a closed writer is refused", func(t *testing.T) {
		dir := newDir(t)
		w := create(t, dir)
		if _, err := w.Put("bodies/1.req", []byte("a")); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"../x", "trace.jsonl", "bodies/1.body", "bodies/1.req"} {
			if _, err := w.Put(name, []byte("b")); err == nil {
				t.Errorf("Put took %q", name)
			}
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Put("bodies/2.req", []byte("c")); err == nil {
			t.Error("Put wrote through a closed writer")
		}
	})
}
