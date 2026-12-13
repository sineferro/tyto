// SPDX-License-Identifier: BSD-3-Clause

package capdir_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/marker"
)

// A capture directory is bounded by what the capture tool writes under the limits its capture.json records: its
// lines by the request limit, past which a run writes only its session DELETEs, under a ceiling of 1M; what its lines
// hold once decoded by a sixteenth of the total.
func TestCaptureBounds(t *testing.T) {
	runs := func(n int) []capdir.Run { return make([]capdir.Run, n) }
	for _, c := range []struct {
		name  string
		limit int
		runs  []capdir.Run
		lines int
	}{
		{"the default request limit, one run", 50000, nil, 50003},
		{"a request limit of three runs", 50000, runs(3), 50015},
		{"no request limit recorded", 0, nil, 1 << 20},
		{"a request limit past the ceiling", 5 << 20, nil, 1 << 20},
		{"a request limit just under the ceiling", 1<<20 - 3, nil, 1 << 20},
		{"a request limit that would pass the ceiling with its DELETEs", 1<<20 - 2, nil, 1 << 20},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := capdir.CaptureBounds(capdir.Capture{Limits: capdir.Limits{MaxRequests: c.limit}, Runs: c.runs}, 7<<30)
			want := capdir.Bounds{Bytes: 7 << 30, Lines: c.lines, Headers: 4096, Header: 256 << 10, AllHeaders: 1 << 22,
				ListHeaders: 1 << 21, Volatile: 16 << 20, Held: 7 << 26, Links: 1 << 21}
			if b != want {
				t.Errorf("%+v, want %+v", b, want)
			}
		})
	}
	for _, c := range []struct {
		name                 string
		recorded, ceiling, n int64
	}{
		{"none recorded", 0, capdir.DefaultBody, capdir.DefaultBody},
		{"one recorded below the ceiling", 16, capdir.DefaultBody, 16},
		{"one recorded past the ceiling", capdir.MaxBody, capdir.DefaultBody, capdir.DefaultBody},
		{"one recorded under a raised ceiling", capdir.MaxBody, capdir.MaxBody, capdir.MaxBody},
	} {
		t.Run("a body limit, "+c.name, func(t *testing.T) {
			got := capdir.BodyLimit(capdir.Capture{Limits: capdir.Limits{MaxBody: c.recorded}}, c.ceiling)
			if got != c.n {
				t.Errorf("%d, want %d", got, c.n)
			}
		})
	}
}

// listed writes a capture directory recording a request limit of limit, of lines lines each with req request and
// resp response headers.
func listed(t *testing.T, limit, lines, req, resp int) string {
	t.Helper()
	dir := newDir(t)
	c := startCapture()
	c.Limits.MaxRequests = limit
	w, err := capdir.Create(dir, marker.Capture, c)
	if err != nil {
		t.Fatal(err)
	}
	fill := func(n int) [][2]string {
		hs := make([][2]string, n)
		for i := range hs {
			hs[i] = [2]string{"X-A", "b"}
		}
		return hs
	}
	for i := range lines {
		r := capdir.Request{Seq: i + 1, Phase: "crawl", Method: "GET", URL: fmt.Sprintf("/redfish/v1/X%d", i),
			Status: 404, Reason: "Not Found", ReqHeaders: fill(req), RespHeaders: fill(resp)}
		if err := w.Add(r); err != nil {
			t.Fatal(err)
		}
	}
	end := endCapture()
	end.Limits.MaxRequests = limit
	if err := w.Close(end); err != nil {
		t.Fatal(err)
	}
	return dir
}

// OpenCapture reads a directory under the bounds its capture.json gives.
func TestOpenCapture(t *testing.T) {
	if d, err := capdir.OpenCapture(listed(t, 2, 5, 1, 1), capdir.DefaultTotal); err != nil {
		t.Errorf("a request limit of 2 and its 3 DELETEs: %v", err)
	} else {
		d.Close()
	}
	if _, err := capdir.OpenCapture(listed(t, 2, 6, 1, 1), capdir.DefaultTotal); !errors.Is(err, capdir.ErrLimit) {
		t.Errorf("a line past them: %v, want ErrLimit", err)
	}
	if _, err := capdir.OpenCapture(listed(t, 2, 1, 1, 1), 100); !errors.Is(err, capdir.ErrLimit) {
		t.Errorf("a total under the files': %v, want ErrLimit", err)
	}
}

// The request headers of every line are bounded together, and the response headers apart: the two are not summed.
func TestListHeaders(t *testing.T) {
	under := capdir.Bounds{Bytes: 1 << 30, ListHeaders: 20}
	if err := openUnder(t, listed(t, 0, 4, 5, 5), under); err != nil {
		t.Errorf("20 request and 20 response headers under 20 a list: %v", err)
	}
	for name, dir := range map[string]string{"request": listed(t, 0, 3, 7, 0), "response": listed(t, 0, 3, 0, 7)} {
		if err := openUnder(t, dir, under); !errors.Is(err, capdir.ErrLimit) {
			t.Errorf("21 %s headers under 20: %v, want ErrLimit", name, err)
		}
	}
}

// ReadCapture reads capture.json as an open does, and ReadMarkerIn the marker, each through the root given.
func TestReadThroughRoot(t *testing.T) {
	dir := listed(t, 9, 1, 0, 0)
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if c, err := capdir.ReadCapture(root); err != nil || c.Limits.MaxRequests != 9 {
		t.Errorf("capture.json: request limit %d, %v; want 9", c.Limits.MaxRequests, err)
	}
	if line, err := capdir.ReadMarkerIn(root); err != nil || len(line) == 0 {
		t.Errorf("the marker: %q, %v", line, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "capture.json"), []byte(`{"format":1}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, marker.Name)); err != nil {
		t.Fatal(err)
	}
	if _, err := capdir.ReadCapture(root); err == nil {
		t.Error("a capture.json short of its fields was read")
	}
	if _, err := capdir.ReadMarkerIn(root); err == nil {
		t.Error("a missing marker was read")
	}
}
