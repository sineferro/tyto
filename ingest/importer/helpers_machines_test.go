// SPDX-License-Identifier: BSD-3-Clause

package importer_test

import (
	"encoding/json"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/testing/fixtures"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/ingest/importer"
)

// The legs below run a case on each machine of a roost. Each takes what the machine file declares as its oracle and
// the capture the fixture builder makes of it as the input; the importer's own reading is never the expectation.

// captured is a capture of m in form, still marked as raw, and the options that read it as its family.
func captured(t *testing.T, m *machines.M, form fixtures.Form) (string, importer.Options) {
	t.Helper()
	return m.Capture(t, form, m.Tree(t)), importer.Options{Family: m.Machine.Family, Families: m.Families(t)}
}

// capturedStore is the capture directory of m in form, sanitized and imported as its family, and its path.
func capturedStore(t *testing.T, m *machines.M, form fixtures.Form) (*importer.Store, string) {
	t.Helper()
	path, opts := captured(t, m, form)
	path = sanitized(t, path, "capture")
	s, _ := imported(t, path, opts)
	return s, path
}

// crawlOfMachine is what the capture tool's crawl of m fetches, as records.
func crawlOfMachine(t *testing.T, m *machines.M) []importer.Record {
	t.Helper()
	recs, _, err := fixtures.TreeRecords(m.Tree(t), fixtures.Tree{Seed: 7, Now: machines.Crawled})
	if err != nil {
		t.Fatalf("machine %s builds no records: %v", m.Name, err)
	}
	return recs
}

// crawlDir is the crawl of m written as the capture directory the tool leaves, without its marker.
func crawlDir(t *testing.T, m *machines.M) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "crawl")
	at := fixtures.Tree{Seed: 7, Now: machines.Crawled}
	if _, err := fixtures.BuildTree(out, fixtures.CrawlDir, m.Tree(t), at); err != nil {
		t.Fatal(err)
	}
	return out
}

// recordsStore is the crawl of m imported as its family from memory.
func recordsStore(t *testing.T, m *machines.M) *importer.Store {
	t.Helper()
	s, _, err := importer.ImportRecords(crawlOfMachine(t, m), importer.Options{Family: m.Machine.Family, Families: m.Families(t)})
	if err != nil {
		t.Fatalf("machine %s: import refused: %v", m.Name, err)
	}
	return s
}

// The legs of the import cases, which read a machine's capture as its file says it is.

// session says a path is a session record, which the importer drops as the crawler made it.
func session(path string) bool {
	rest, ok := strings.CutPrefix(path, root+"/SessionService/Sessions/")
	return ok && !strings.Contains(rest, "/")
}

func legStatus(t *testing.T, m *machines.M) {
	s := recordsStore(t, m)
	x, unreached := m.Expanded(t), m.Unreached(t)
	for _, r := range x.Resources {
		if _, ok := s.Resource(r.Path); !ok && !session(r.Path) && !slices.Contains(unreached, r.Path) {
			t.Errorf("%s: the machine answers it with 200, it is not imported as a resource", r.Path)
		}
	}
	for _, f := range x.Failures {
		if got, ok := find(s.Failures(), f.Path); !ok || got.Status != f.Status {
			t.Errorf("%s: status %d (found %v), the machine answers %d", f.Path, got.Status, ok, f.Status)
		}
		if _, ok := s.Resource(f.Path); ok {
			t.Errorf("%s: the machine fails it, it is also a resource", f.Path)
		}
	}
}

func legHeaders(t *testing.T, m *machines.M) {
	s, unreached := recordsStore(t, m), m.Unreached(t)
	for _, r := range m.Expanded(t).Resources {
		got, ok := s.Resource(r.Path)
		if session(r.Path) || slices.Contains(unreached, r.Path) {
			continue
		}
		if want := slices.Contains(r.HeaderTags, "twice"); !ok || got.Merged != want {
			t.Errorf("%s: merged %v (found %v), want %v", r.Path, got.Merged, ok, want)
		}
	}
}

func legBodies(t *testing.T, m *machines.M) {
	s, unreached := recordsStore(t, m), m.Unreached(t)
	checked := 0
	for _, r := range m.Expanded(t).Resources {
		got, ok := s.Resource(r.Path)
		if session(r.Path) || slices.Contains(unreached, r.Path) {
			continue
		}
		if !ok {
			t.Errorf("%s: not imported", r.Path)
			continue
		}
		var body map[string]json.RawMessage
		if json.Unmarshal(got.Body, &body) != nil {
			continue
		}
		for _, mem := range r.Body {
			want, isScalar := machines.Scalar(mem.Value)
			if !isScalar {
				continue
			}
			checked++
			lit := string(body[mem.Name])
			var text string
			if json.Unmarshal(body[mem.Name], &text) == nil {
				lit = text
			}
			if lit != want {
				t.Errorf("%s: %s is %s, the machine declares %s", r.Path, mem.Name, lit, want)
			}
		}
	}
	if checked == 0 {
		t.Error("the machine declares no scalar in a body")
	}
}

func legHostState(t *testing.T, m *machines.M) {
	s := recordsStore(t, m)
	want := map[string]string{}
	for _, r := range m.Expanded(t).Resources {
		for _, mem := range r.Body {
			if v, ok := mem.Value.(string); ok && mem.Name == "PowerState" && r.Build == "ComputerSystem" {
				want[r.Path] = v
			}
		}
	}
	if len(want) == 0 {
		t.Fatal("the machine declares no system with a PowerState")
	}
	if got := s.HostState(); !slices.Equal(slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(want))) {
		t.Errorf("host state %v, the machine declares %v", got, want)
	}
	for p, v := range want {
		if got := s.HostState()[p]; got != v {
			t.Errorf("%s: host state %q, the machine declares %q", p, got, v)
		}
	}
}

func legDirectory(t *testing.T, m *machines.M) {
	opts := importer.Options{Family: m.Machine.Family, Families: m.Families(t)}
	mem, _, err := importer.ImportRecords(crawlOfMachine(t, m), opts)
	if err != nil {
		t.Fatal(err)
	}
	crawl := crawlDir(t, m)
	dir, _ := imported(t, crawl, opts)
	sameStores(t, mem, dir)
	passes, _ := captured(t, m, fixtures.CaptureDirPasses)
	withoutMarker(t, passes)
	twoPass, _ := imported(t, passes, opts)
	// The records are what a run of the capture tool fetches, each answer dated at its own instant.
	sameStores(t, mem, twoPass, "Date")
	if _, ok := twoPass.Volatile(); !ok {
		t.Error("the directory's second pass was not imported")
	}
	swept, _ := captured(t, m, fixtures.CaptureDirPasses)
	clean, _ := imported(t, sanitized(t, swept, "capture"), opts)
	if _, ok := clean.Volatile(); !ok || len(clean.Resources()) == 0 {
		t.Errorf("the sanitized directory imported %d resources, second pass %v", len(clean.Resources()), ok)
	}
}

// legAnswering says each resource the machine file has a controller answer is told as that controller's, by the
// marks the machine's family gives; one a controller answers with a tag the marks do not read is told as none.
func legAnswering(t *testing.T, m *machines.M) {
	s := recordsStore(t, m)
	off := m.Machine.HostOff
	if off == nil || len(off.Dark) == 0 {
		t.Fatalf("machine %s declares no relayed controller", m.Name)
	}
	relayed := 0
	for _, r := range m.Expanded(t).Resources {
		want := answerer.BMC
		if slices.Contains(off.Dark, r.Style) {
			want, relayed = answerer.ID(m.RelayID(t)), relayed+1
		}
		if tag := m.Machine.Styles[r.Style].ETag; tag != nil && !tag.Quoted {
			want = answerer.Unknown // the marks read a quoted tag, and a vote never guesses
		}
		if got, ok := s.Resource(r.Path); ok && got.Controller != want {
			t.Errorf("%s: answered by %q, the machine file has %q", r.Path, got.Controller, want)
		}
	}
	if relayed == 0 {
		t.Errorf("machine %s declares no resource a relayed controller answers", m.Name)
	}
}

// legFormats says a directory of the machine's crawl is read at its format, and refused at any other.
func legFormats(t *testing.T, m *machines.M) {
	opts := importer.Options{Family: m.Machine.Family, Families: m.Families(t)}
	crawl := crawlDir(t, m)
	if s, _ := imported(t, crawl, opts); len(s.Resources()) == 0 {
		t.Fatal("the crawl at its format imported no resource")
	}
	setFormat(t, crawl, "2")
	refused(t, crawl, opts, importer.ErrVersion)
}

func legMarked(t *testing.T, m *machines.M) {
	for _, form := range []fixtures.Form{fixtures.CaptureDir, fixtures.CaptureDirPasses} {
		raw, opts := captured(t, m, form)
		policy(t, refused(t, raw, opts, importer.ErrUnsanitized))
		raw = sanitized(t, raw, "capture")
		if s, _ := imported(t, raw, opts); len(s.Resources()) == 0 {
			t.Errorf("form %d: the sanitized capture imported no resource", form)
		}
	}
}
