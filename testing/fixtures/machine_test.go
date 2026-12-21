// SPDX-License-Identifier: BSD-3-Clause

package fixtures_test

import (
	"bytes"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/platform/answerer"
	"github.com/sineferro/tyto/testing/build"
	"github.com/sineferro/tyto/testing/fixtures"
	"github.com/sineferro/tyto/testing/machines"
)

// eachVariant holds a machine to check as it stands, with each of its switches on alone, and with its host off when it
// has one, building one variant at a time.
func eachVariant(check func(*testing.T, *machines.M, *build.Tree)) func(*testing.T, *machines.M) {
	return func(t *testing.T, m *machines.M) {
		variants := append([]string{""}, m.Machine.Switches...)
		if m.Has("host-off") {
			variants = append(variants, "host off")
		}
		for _, v := range variants {
			t.Run("variant="+v, func(t *testing.T) {
				var tree *build.Tree
				switch v {
				case "":
					tree = m.Tree(t)
				case "host off":
					tree = m.Tree(t)
					if err := tree.Shut([]byte(`{"error":"off"}`)); err != nil {
						t.Fatalf("machine %s does not go off: %v", m.Name, err)
					}
				default:
					tree = m.Tree(t, v)
				}
				check(t, m, tree)
			})
		}
	}
}

// rawDumpHolds checks a raw dump of the machine holds each resource it describes, answered 200 with the body its
// controller writes, each failure a link reaches with its status and body, and nothing the machine does not answer.
func rawDumpHolds(t *testing.T, m *machines.M, tree *build.Tree) {
	dump, unreached := readDump(t, m.Capture(t, fixtures.CrawlDir, tree)), m.Unreached(t)
	got := map[string]answerer.Record{}
	for _, r := range dump.Records {
		if _, seen := got[r.Path]; !seen {
			got[r.Path] = r
		}
	}
	for _, p := range slices.Sorted(maps.Keys(tree.Files)) {
		if slices.Contains(unreached, p) {
			if _, ok := got[p]; ok {
				t.Errorf("the crawl holds %s, which no link it follows reaches", p)
			}
			continue
		}
		// The crawl never fetches a session's record: capture reads it in its own phase.
		if strings.HasPrefix(p, "/redfish/v1/SessionService/Sessions/") {
			if _, ok := got[p]; ok {
				t.Errorf("the crawl holds the session record %s", p)
			}
			continue
		}
		if r, ok := got[p]; !ok || r.Status != http.StatusOK || !bytes.Equal(r.Body, tree.Files[p]) {
			t.Errorf("%s: status %d, held %v; want 200 and the body the machine's controller writes", p, r.Status, ok)
		}
	}
	for _, f := range tree.Failing {
		if r, ok := got[f.Path]; ok && (r.Status != f.Status || !bytes.Equal(r.Body, f.Body)) {
			t.Errorf("%s: status %d; want the failure's %d", f.Path, r.Status, f.Status)
		}
	}
	failing := map[string]bool{}
	for _, f := range tree.Failing {
		failing[f.Path] = true
	}
	for p, r := range got {
		// A seed the machine lacks is a 404, as the crawl of a real one meets.
		if key := redfish.ParseRef(p).Key; tree.Files[key] == nil && !failing[key] && r.Status != http.StatusNotFound {
			t.Errorf("the crawl holds %s, which the machine does not answer", p)
		}
	}
}

// captureHolds checks a capture directory of the machine is a complete crawl, recorded for the machine's platform, that
// fetched every resource a link it followed named, each answered as the machine answers it: a resource's body as its
// controller writes it, a failure's status and body.
func captureHolds(t *testing.T, m *machines.M, tree *build.Tree) {
	dir := m.Capture(t, fixtures.CaptureDir, tree)
	d, err := capdir.OpenCapture(dir, capdir.DefaultTotal)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if d.Capture.Stop != "complete" || d.Capture.PlatformID != m.Machine.PlatformID {
		t.Errorf("the capture stopped %q for platform %q; want complete for %q", d.Capture.Stop, d.Capture.PlatformID,
			m.Machine.PlatformID)
	}
	failing := map[string]build.Failure{}
	for _, f := range tree.Failing {
		failing[f.Path] = f
	}
	read := map[string]bool{}
	for _, r := range d.Requests {
		u, err := url.Parse(r.URL)
		if err != nil || r.Method != http.MethodGet || u.RawQuery != "" {
			continue
		}
		var got []byte
		if r.Body != nil {
			if got, err = os.ReadFile(filepath.Join(dir, r.Body.File)); err != nil {
				t.Fatal(err)
			}
		}
		key := redfish.ParseRef(u.Path).Key
		if f, ok := failing[key]; ok && (r.Status != f.Status || !bytes.Equal(got, f.Body)) {
			t.Errorf("%s answered %d, want the failure's %d and its body", u.Path, r.Status, f.Status)
		}
		if body, ok := tree.Files[key]; ok && r.Status == http.StatusOK {
			read[key] = true
			if !bytes.Equal(got, body) {
				t.Errorf("%s: the body captured is not the one the machine's controller writes", u.Path)
			}
		}
	}
	fetched := map[string]bool{}
	for _, l := range d.Links {
		switch _, held := tree.Files[l.Key]; {
		case l.Action == "unfetched":
			t.Errorf("a complete crawl left %s unfetched", l.Key)
		case l.Action == "fetched" && held:
			fetched[l.Key] = true
		}
	}
	for p := range fetched {
		if !read[p] {
			t.Errorf("%s was fetched by a link, but no 200 of it was read", p)
		}
	}
	if len(read) < 2 || len(read) < len(fetched) {
		t.Errorf("the capture read %d of the machine's resources, of %d its links fetched", len(read), len(fetched))
	}
}
