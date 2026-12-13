// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/sineferro/tyto/internal/marker"
	"github.com/sineferro/tyto/testing/stubbmc"
)

// creations reports, in order, the names created or moved into dir since it was called.
func creations(t *testing.T, dir string) func() []string {
	t.Helper()
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { unix.Close(fd) })
	if _, err := unix.InotifyAddWatch(fd, dir, unix.IN_CREATE|unix.IN_MOVED_TO); err != nil {
		t.Fatal(err)
	}
	var names []string
	return func() []string {
		buf := make([]byte, 64<<10)
		for {
			n, err := unix.Read(fd, buf)
			if errors.Is(err, unix.EAGAIN) {
				return names
			}
			if err != nil {
				t.Fatal(err)
			}
			for off := 0; off+unix.SizeofInotifyEvent <= n; {
				ev := (*unix.InotifyEvent)(unsafe.Pointer(&buf[off]))
				name := buf[off+unix.SizeofInotifyEvent : off+unix.SizeofInotifyEvent+int(ev.Len)]
				names = append(names, string(bytes.TrimRight(name, "\x00")))
				off += unix.SizeofInotifyEvent + int(ev.Len)
			}
		}
	}
}

// markedFirst checks the marker as a run leaves it: the first file made, before capture.json, private,
// one JSON line naming tyto capture.
func markedFirst(t *testing.T, dir string, made []string) {
	t.Helper()
	if len(made) == 0 || made[0] != marker.Name || !slices.Contains(made, "capture.json") {
		t.Errorf("files made in order %q; want %s first, then capture.json", made, marker.Name)
	}
	p := filepath.Join(dir, marker.Name)
	info, err := os.Lstat(p)
	if err != nil || info.Mode() != 0o600 {
		t.Fatalf("marker %v (%v), want a regular file of mode 0600", info, err)
	}
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Count(data, []byte("\n")) != 1 || !bytes.HasSuffix(data, []byte("\n")) {
		t.Fatalf("marker %q is not one line ending in a newline", data)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("marker %q: %v", data, err)
	}
	want := map[string]any{"unsanitized": 1.0, "tool": marker.Capture.Name(), "format": 1.0,
		"created": epoch.Format(time.RFC3339)}
	if !reflect.DeepEqual(m, want) {
		t.Fatalf("marker = %v, want %v", m, want)
	}
}

func TestMarker(t *testing.T) {
	t.Run("T-CAP-200", func(t *testing.T) {
		t.Run("killed after its first request", func(t *testing.T) {
			b := serve(t, addRules(fault("POST", coll, 0, stubbmc.FaultHang)))
			r, _ := newRun(t, b)
			made := creations(t, r.Out.Path)
			ctx, cancel := context.WithCancel(t.Context())
			done := launch(ctx, r)
			until(t, b, done, "the request after the first", sent("POST", coll))
			markedFirst(t, r.Out.Path, made())
			cancel()
			finish(t, done)
		})
		t.Run("a complete run", func(t *testing.T) {
			b := serve(t, nil)
			r, _ := newRun(t, b)
			made := creations(t, r.Out.Path)
			clean(t, complete(t, r))
			markedFirst(t, r.Out.Path, made())
		})
	})
}
