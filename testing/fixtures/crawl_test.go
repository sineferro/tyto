// SPDX-License-Identifier: BSD-3-Clause

package fixtures_test

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/marker"
	"github.com/sineferro/tyto/platform/answerer"
	"github.com/sineferro/tyto/roost"
	"github.com/sineferro/tyto/testing/build"
	"github.com/sineferro/tyto/testing/fixtures"
	"github.com/sineferro/tyto/testing/testkit"
)

const crawlRoot = "/redfish/v1"

var crawled = []answerer.Record{
	{Path: crawlRoot, Status: 200, Body: []byte(`{"@odata.id":"/redfish/v1"}`), Headers: []answerer.Header{
		{Name: "Allow", Value: "GET"}, {Name: "Allow", Value: "HEAD"}, {Name: "X-Raw", Value: "caf\xe9 \\"},
		{Name: "Content-Length", Value: "26"}}},
	{Path: crawlRoot + "/Gone", Status: 404, Headers: []answerer.Header{{Name: "Content-Length", Value: "0"}}},
}

// Crawl writes the directory the importer reads as it reads the sanitizer's output, with no marker to take off.
func TestCrawlDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "crawl")
	testkit.Must(t, fixtures.Crawl(dir, crawled, now, "", ""))
	t.Run("the importer reads it, each header as it arrived", func(t *testing.T) {
		s, _, err := importer.Import(dir, importer.Options{Family: "dmtf"})
		testkit.Must(t, err)
		r, ok := s.Resource(crawlRoot)
		if !ok || len(r.Headers) != 4 || r.Headers[1].Value != "HEAD" || !r.Merged || len(s.Failures()) != 1 {
			t.Errorf("imported %+v (found %v) and %d failures, want the crawl's headers, repeated, and one failure", r, ok,
				len(s.Failures()))
		}
		if !slices.Equal(r.Escaped, []int{2}) {
			t.Errorf("headers %v are escaped, want the third alone, whose value is not UTF-8", r.Escaped)
		}
	})
	t.Run("it holds no marker", func(t *testing.T) {
		if _, err := os.Lstat(filepath.Join(dir, marker.Name)); !os.IsNotExist(err) {
			t.Errorf("the marker stands: %v", err)
		}
	})
	t.Run("ReadCrawl gives the records back as written", func(t *testing.T) {
		got, err := fixtures.ReadCrawl(dir)
		testkit.Must(t, err)
		if len(got) != len(crawled) || got[0].Path != crawled[0].Path || string(got[0].Body) != string(crawled[0].Body) ||
			!slices.Equal(got[0].Headers, crawled[0].Headers) || got[1].Status != 404 {
			t.Errorf("read %+v, want %+v", got, crawled)
		}
	})
	t.Run("a directory that exists is not written over", func(t *testing.T) {
		if err := fixtures.Crawl(dir, crawled, now, "", ""); err == nil {
			t.Error("a second write into the same directory succeeded")
		}
	})
}

// A crawl fetches what a followed link names: a resource only a data source link names is never fetched, and a
// header the controller wrote twice is two headers.
func TestRecordsFollowLinks(t *testing.T) {
	recs, _, err := fixtures.Records(mockup, 1, now, nil)
	testkit.Must(t, err)
	at := func(p string) (answerer.Record, bool) {
		i := slices.IndexFunc(recs, func(r answerer.Record) bool { return r.Path == p })
		if i < 0 {
			return answerer.Record{}, false
		}
		return recs[i], true
	}
	if r, ok := at(crawlRoot + "/Chassis/1U/Sensors/PS1InputPower"); !ok || r.Status != 200 {
		t.Errorf("a linked sensor: %d, found %v, want fetched", r.Status, ok)
	}
	if _, ok := at(crawlRoot + "/Chassis/1U/Sensors/CPU1Power"); ok {
		t.Error("a resource linked by a data source alone was fetched")
	}
	if r, ok := at(crawlRoot + "/Chassis/1U/Sensors/PS1InputPower"); ok && len(r.Headers) == len(mergedNames(r.Headers)) {
		t.Error("a relayed sensor's repeated Allow header was merged")
	}
	if _, ok := at(crawlRoot + "/Registries"); !ok {
		t.Error("a seed the mockup lacks was not fetched")
	}
}

// mergedNames are the distinct header names of hs, without case.
func mergedNames(hs []answerer.Header) []string {
	var out []string
	for _, h := range hs {
		if !slices.ContainsFunc(out, func(n string) bool { return strings.EqualFold(n, h.Name) }) {
			out = append(out, h.Name)
		}
	}
	return out
}

const unlinked = `apiVersion: tyto/v1
kind: Machine
family: plain
styles: {c: {headers: [[Content-Length, "${length}"]]}}
errors: {empty: {headers: [[Content-Length, "${length}"]]}}
resources:
  - {path: /redfish/v1, style: c, body: {Links: {Sessions: {"@odata.id": /redfish/v1/S}}, Gone: {"@odata.id": /redfish/v1/Gone}}}
  - {path: /redfish/v1/S, style: c, body: {Members: []}}
failures:
  - {path: /redfish/v1/Gone, status: 404, form: empty}
  - {path: /redfish/v1/Unlinked, status: 500, form: empty}
`

// A machine's failure is fetched as any resource is, through a link: one that nothing links is never requested.
func TestTreeRecordsFailures(t *testing.T) {
	m, err := roost.ReadMachine([]byte(unlinked))
	testkit.Must(t, err)
	x, err := m.Expand(nil)
	testkit.Must(t, err)
	tree, err := build.New(x)
	testkit.Must(t, err)
	recs, _, err := fixtures.TreeRecords(tree, fixtures.Tree{Now: now})
	testkit.Must(t, err)
	status := map[string]int{}
	for _, r := range recs {
		status[r.Path] = r.Status
	}
	if status[crawlRoot+"/Gone"] != 404 {
		t.Errorf("the linked failure answered %d, want its 404", status[crawlRoot+"/Gone"])
	}
	if s, ok := status[crawlRoot+"/Unlinked"]; ok {
		t.Errorf("the failure nothing links was fetched, answered %d", s)
	}
}

// readLines are the phase, method, URL and status of each line of the capture directory out that reads the BMC's tree,
// in order: the service root the session phase reads, and the crawl.
func readLines(t *testing.T, out string) []string {
	t.Helper()
	d, err := capdir.OpenCapture(out, capdir.DefaultTotal)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	var lines []string
	for _, r := range d.Requests {
		if r.Phase == capdir.PhaseCrawl || r.Phase == capdir.PhaseSession && r.Method == "GET" && r.URL == crawlRoot+"/" {
			lines = append(lines, fmt.Sprintf("%s %s %s %d", r.Phase, r.Method, r.URL, r.Status))
		}
	}
	return lines
}

// The crawl form restates the capture tool's traversal instead of running it, so this holds it to the tool, line for
// line and in order. The one difference is the root: the tool reads it in its session phase, the crawl form as its
// crawl's first line.
func TestCrawlDirFollowsTheCapture(t *testing.T) {
	build := func(form fixtures.Form, dir string) string {
		out := filepath.Join(t.TempDir(), "out")
		if _, err := fixtures.Build(dir, out, form, 1, now, nil); err != nil {
			t.Fatal(err)
		}
		return out
	}
	same := func(t *testing.T, dir string) []string {
		t.Helper()
		got, want := readLines(t, build(fixtures.CrawlDir, dir)), readLines(t, build(fixtures.CaptureDir, dir))
		if len(want) < 200 {
			t.Fatalf("the capture read %d lines, want the whole mockup", len(want))
		}
		if len(got) == 0 || got[0] != "crawl GET "+crawlRoot+" 200" || want[0] != "session GET "+crawlRoot+"/ 200" {
			t.Fatalf("the roots are read as %q and %q, want the crawl form's first line and the session's read", got[0], want[0])
		}
		got, want = got[1:], want[1:]
		if !slices.Equal(got, want) {
			i := 0
			for i < min(len(got), len(want)) && got[i] == want[i] {
				i++
			}
			t.Errorf("the crawl form has %d lines and the capture %d; they part at line %d", len(got), len(want), i+1)
		}
		return want
	}
	t.Run("the crawl form has the capture's lines in its order", func(t *testing.T) { same(t, mockup) })
	t.Run("a resource only a fragment link reaches is fetched alike", func(t *testing.T) {
		dir := copyMockup(t, filepath.Join(t.TempDir(), "linked"))
		addResource(t, dir, "FragmentOnly", `{"Name": "reached by a fragment"}`)
		reachable(t, dir, "FragmentOnly")
		if !slices.Contains(same(t, dir), "crawl GET /redfish/v1/FragmentOnly 200") {
			t.Error("the capture's crawl did not reach the added resource")
		}
	})
}
