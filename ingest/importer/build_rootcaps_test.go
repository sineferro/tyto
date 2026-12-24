// SPDX-License-Identifier: BSD-3-Clause

package importer_test

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sineferro/tyto/capture"
	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/marker"
	"github.com/sineferro/tyto/internal/redfish"
)

// pairedRoot is a service root linking a path both forms of which were answered.
func pairedRoot(limits capdir.Limits) dirSpec {
	s := crawlSpec("", markedFamily, native(root, `{"@odata.id": "/redfish/v1", "L": {"@odata.id": "/redfish/v1/Systems/"}}`),
		native(root+"/Systems", `{"Name":"unslashed"}`), native(root+"/Systems/", `{"Name":"slashed"}`))
	s.limits = limits
	return s
}

// TestRootLinksUnderTheCapturesCaps pins that the service root's links, which decide the form a pair keeps, are read
// under the caps its capture recorded, and that a root passing them is refused.
func TestRootLinksUnderTheCapturesCaps(t *testing.T) {
	// What the capture tool counts of each link: its pointer, its text and its key.
	cost := func(pointer, raw string) int64 {
		return int64(len(pointer) + len(raw) + len(redfish.ParseRef(raw).Key))
	}
	room := cost("/@odata.id", "/redfish/v1") + cost("/L/@odata.id", "/redfish/v1/Systems/")
	for _, c := range []struct {
		name   string
		limits capdir.Limits
		ok     bool
	}{
		{"links at the cap", capdir.Limits{MaxLinks: 2, MaxLinkBytes: room}, true},
		{"one link over the cap", capdir.Limits{MaxLinks: 1, MaxLinkBytes: room}, false},
		{"bytes one over the cap", capdir.Limits{MaxLinks: 2, MaxLinkBytes: room - 1}, false},
		{"no caps recorded", capdir.Limits{}, true},
		{"caps at the top of their types", capdir.Limits{MaxLinks: math.MaxInt, MaxLinkBytes: math.MaxInt64}, true},
		{"a link cap at the top of its type, bytes one over", capdir.Limits{MaxLinks: math.MaxInt, MaxLinkBytes: room - 1},
			false},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, _, err := importer.Import(captureDir(t, pairedRoot(c.limits)), importer.Options{})
			if !c.ok {
				if !errors.Is(err, importer.ErrLimit) || s != nil {
					t.Fatalf("Import = %v, %v, want the root passing the capture's caps refused", s, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got, ok := s.Alias(root + "/Systems"); !ok || got != root+"/Systems/" {
				t.Errorf("alias %q (%v), want the slashed form the root links", got, ok)
			}
		})
	}
}

// TestRootCapsAreTheCaptureTools pins that a root within the caps a capture runs under by default is within the importer's.
func TestRootCapsAreTheCaptureTools(t *testing.T) {
	if importer.RootLinks != capture.DefaultMaxLinks || importer.RootLinkBytes != capture.DefaultMaxLinkBytes {
		t.Errorf("caps of %d links and %d bytes, want the capture tool's %d and %d", importer.RootLinks, importer.RootLinkBytes,
			capture.DefaultMaxLinks, capture.DefaultMaxLinkBytes)
	}
}

// TestRecordedCapsUnderTheImporters pins that the caps a capture records never raise the importer's own: a root past the
// importer's link cap is refused whatever its capture.json says, and one at it is read.
func TestRecordedCapsUnderTheImporters(t *testing.T) {
	if testing.Short() {
		t.Skip("writes roots of half a million links")
	}
	top := capdir.Limits{MaxLinks: math.MaxInt, MaxLinkBytes: math.MaxInt64}
	for _, c := range []struct {
		name  string
		links int
		ok    bool
	}{{"links at the importer's cap", capture.DefaultMaxLinks, true}, {"one past it", capture.DefaultMaxLinks + 1, false}} {
		t.Run(c.name, func(t *testing.T) {
			// The root's own id and its link to the pair are two of its links.
			members := strings.Repeat(`{"@odata.id":"/a"},`, c.links-3) + `{"@odata.id":"/a"}`
			s := crawlSpec("", markedFamily,
				native(root, `{"@odata.id":"/redfish/v1","L":{"@odata.id":"/redfish/v1/Systems/"},"M":[`+members+`]}`),
				native(root+"/Systems", `{"Name":"unslashed"}`), native(root+"/Systems/", `{"Name":"slashed"}`))
			s.limits = top
			s2, _, err := importer.Import(unmarkedDir(t, s), importer.Options{})
			if c.ok != (err == nil) || !c.ok && !errors.Is(err, importer.ErrLimit) {
				t.Fatalf("Import = %v, %v; want it read %v", s2 != nil, err, c.ok)
			}
		})
	}
}

// unmarkedDir is a capture directory as the writer leaves it, but with no marker: what a hostile input that skipped
// the sanitizer looks like to the importer.
func unmarkedDir(t *testing.T, s dirSpec) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "capture")
	if err := writeCapture(dir, s); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, marker.Name)); err != nil {
		t.Fatal(err)
	}
	return dir
}

// TestDirBounds pins that a capture directory is opened under the tighter of the importer's limit and the capture
// tool's own on each field, the lists of headers, the links and volatile.json being the tool's.
func TestDirBounds(t *testing.T) {
	tool := capdir.CaptureBounds(capdir.Capture{}, 1<<30)
	if tool.ListHeaders <= 0 || tool.Links <= 0 || tool.Volatile <= 0 {
		t.Fatalf("the capture tool's bounds %+v leave a list unbounded", tool)
	}
	tight := importer.Limits{Bytes: 1 << 30, Records: 11, Headers: 12, Header: 13, AllHeaders: 14, Held: 1 << 10}
	b := importer.DirBounds(capdir.Capture{}, tight)
	if b.Lines != 11 || b.Headers != 12 || b.Header != 13 || b.AllHeaders != 14 || b.Held != 1<<8 {
		t.Errorf("bounds %+v under tight limits, want the importer's", b)
	}
	if b.ListHeaders != tool.ListHeaders || b.Links != tool.Links || b.Volatile != tool.Volatile || b.Bytes != tight.Bytes {
		t.Errorf("bounds %+v, want the tool's lists, links and volatile.json under any limits", b)
	}
	loose := importer.Limits{Bytes: 1 << 30, Records: math.MaxInt, Headers: math.MaxInt, Header: math.MaxInt,
		AllHeaders: math.MaxInt, Held: math.MaxInt64}
	got := importer.DirBounds(capdir.Capture{}, loose)
	if got.Held != math.MaxInt64/4 {
		t.Errorf("held %d under loose limits, want the importer's quarter", got.Held)
	}
	got.Held = tool.Held
	if got != tool {
		t.Errorf("bounds %+v under limits looser than the tool's, want the tool's %+v", got, tool)
	}
}
