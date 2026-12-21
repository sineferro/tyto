// SPDX-License-Identifier: BSD-3-Clause

package fixtures_test

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/marker"
	"github.com/sineferro/tyto/platform/answerer"
	"github.com/sineferro/tyto/testing/fixtures"
	"github.com/sineferro/tyto/testing/testkit"
)

const mockup = "../../testing/testdata/dmtf/public-rackmount1"

var now = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

var forms = []fixtures.Form{fixtures.CrawlDir, fixtures.CaptureDir}

func TestMain(m *testing.M) { os.Exit(testkit.Isolated(m.Run)) }

func copyMockup(t *testing.T, dst string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.CopyFS(dst, os.DirFS(mockup)); err != nil {
		t.Fatal(err)
	}
	return dst
}

func addResource(t *testing.T, root, rel, body string) {
	t.Helper()
	dir := filepath.Join(root, rel)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "index.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// reachable links each of rels from the service root, after the root's other links and in that order, so that
// capture's crawl reaches them. The links are fragments: they queue a resource but lift no upload URI.
func reachable(t *testing.T, root string, rels ...string) {
	t.Helper()
	rootFile := filepath.Join(root, "index.json")
	data, err := os.ReadFile(rootFile)
	if err != nil {
		t.Fatal(err)
	}
	end := bytes.LastIndexByte(data, '}')
	var links []byte
	for _, rel := range rels {
		n := bytes.Count(data, []byte(`"Reach`)) + bytes.Count(links, []byte(`"Reach`))
		links = fmt.Appendf(links, `, "Reach%d": {"Link": {"@odata.id": "/redfish/v1/%s#/Reach"}}`, n, rel)
	}
	if err := os.WriteFile(rootFile, slices.Concat(data[:end], links, data[end:]), 0o600); err != nil {
		t.Fatal(err)
	}
}

func plantMarker(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, marker.Name), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// gitRepo makes a git work tree that ignores its raw directory, free of the machine's own git configuration.
func gitRepo(t *testing.T) string {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	repo := t.TempDir()
	if out, err := exec.Command("git", "-C", repo, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	if err := os.WriteFile(filepath.Join(repo, ".gitignore"), []byte("raw/\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return repo
}

func mustSymlink(t *testing.T, target, link string) string {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	return link
}

// mockupFiles maps each resource the mockup serves to its file's bytes.
func mockupFiles(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	err := filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		rel, err := filepath.Rel(dir, filepath.Dir(p))
		if err != nil {
			return err
		}
		resource := e.Name() == "index.json" || e.Name() == "index.xml" && rel == "$metadata"
		if !resource {
			return nil
		}
		key := "/redfish/v1"
		if rel != "." {
			key += "/" + filepath.ToSlash(rel)
		}
		out[key], err = os.ReadFile(p)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// filesUnder reads every file under dir, by its path relative to dir.
func filesUnder(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	err := filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		out[rel], err = os.ReadFile(p)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// outputFiles reads a build's output, a file or a directory, by path relative to it.
func outputFiles(t *testing.T, out string) map[string][]byte {
	t.Helper()
	if info, err := os.Stat(out); err == nil && !info.IsDir() {
		data, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		return map[string][]byte{".": data}
	}
	return filesUnder(t, out)
}

// crawl is the records of a capture directory of the crawl alone.
type crawl struct{ Records []answerer.Record }

func rawFrom(t *testing.T, dir string, seed uint64) (*crawl, string) {
	t.Helper()
	out := filepath.Join(t.TempDir(), "crawl")
	if _, err := fixtures.Build(dir, out, fixtures.CrawlDir, seed, now, nil); err != nil {
		t.Fatal(err)
	}
	return readDump(t, out), out
}

func dirFrom(t *testing.T, dir string, seed uint64) (string, *capdir.Dir) {
	t.Helper()
	out := filepath.Join(t.TempDir(), "capture")
	if _, err := fixtures.Build(dir, out, fixtures.CaptureDir, seed, now, nil); err != nil {
		t.Fatal(err)
	}
	d, err := capdir.OpenCapture(out, capdir.DefaultTotal)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return out, d
}

func plantedBuild(t *testing.T, form fixtures.Form, plant *fixtures.Plant) (string, fixtures.Manifest) {
	t.Helper()
	return plantedBuildOf(t, mockup, form, plant)
}

func plantedBuildOf(t *testing.T, dir string, form fixtures.Form, plant *fixtures.Plant) (string, fixtures.Manifest) {
	t.Helper()
	out := filepath.Join(t.TempDir(), "out")
	m, err := fixtures.Build(dir, out, form, 1, now, plant)
	if err != nil {
		t.Fatal(err)
	}
	return out, m
}

func readDump(t *testing.T, out string) *crawl {
	t.Helper()
	recs, err := fixtures.ReadCrawl(out)
	if err != nil {
		t.Fatal(err)
	}
	return &crawl{recs}
}

// recordLine is the place, from 1, of the dump's record for p.
func recordLine(t *testing.T, d *crawl, p string) int {
	t.Helper()
	i := slices.IndexFunc(d.Records, func(r answerer.Record) bool { return r.Path == p })
	if i < 0 {
		t.Fatalf("no record for %s", p)
	}
	return i + 1
}

// byPath is a dump's records less its fragment and trailing-slash repeats, by path.
func byPath(d *crawl) map[string]answerer.Record {
	out := map[string]answerer.Record{}
	for _, r := range d.Records {
		if strings.Contains(r.Path, "#") || strings.HasSuffix(r.Path, "/") {
			continue
		}
		out[r.Path] = r
	}
	return out
}

// requestIndex maps each request's URL to its line in requests.jsonl and its body file, and
// gives the opened directory.
func requestIndex(t *testing.T, out string) (map[string]int, map[string]string, *capdir.Dir) {
	t.Helper()
	d, err := capdir.OpenCapture(out, capdir.DefaultTotal)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	// Each resource's own line: its crawl line, or the root's first; the root is keyed as the mockup names it.
	lines, files := map[string]int{}, map[string]string{}
	for i, r := range d.Requests {
		url := r.URL
		if i == 0 {
			url = strings.TrimSuffix(url, "/")
		} else if r.Phase != "crawl" {
			continue
		}
		if _, seen := lines[url]; seen {
			continue
		}
		lines[url] = i + 1
		if r.Body != nil {
			files[url] = r.Body.File
		}
	}
	return lines, files, d
}

// headerIndex is the place in hs of the header number nth named name.
func headerIndex(t *testing.T, hs [][2]string, name string, nth int) int {
	t.Helper()
	seen := 0
	for i, h := range hs {
		if h[0] == name {
			if seen == nth {
				return i
			}
			seen++
		}
	}
	t.Fatalf("no %s header number %d in %q", name, nth, hs)
	return 0
}

// bodyOf is the body a build serves for p.
func bodyOf(t *testing.T, form fixtures.Form, out, p string) string {
	t.Helper()
	if form == fixtures.CrawlDir {
		dump := readDump(t, out)
		return string(dump.Records[recordLine(t, dump, p)-1].Body)
	}
	_, files, _ := requestIndex(t, out)
	data, err := os.ReadFile(filepath.Join(out, files[p]))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// parentOf is the resource a raw-dump repeat record repeats, or p itself.
func parentOf(p string) string {
	base, _, _ := strings.Cut(p, "#")
	if len(base) > 1 {
		base = strings.TrimSuffix(base, "/")
	}
	return base
}

func header(hs []answerer.Header, name string) (string, bool) {
	for _, h := range hs {
		if h.Name == name {
			return h.Value, true
		}
	}
	return "", false
}

func headerValues(hs []answerer.Header, name string) []string {
	var out []string
	for _, h := range hs {
		if h.Name == name {
			out = append(out, h.Value)
		}
	}
	return out
}

func headerNames(hs []answerer.Header) []string {
	var out []string
	for _, h := range hs {
		out = append(out, h.Name)
	}
	return out
}

func firstValue(hs [][2]string, name string) (string, bool) {
	for _, h := range hs {
		if strings.EqualFold(h[0], name) {
			return h[1], true
		}
	}
	return "", false
}

// asArrived are the headers of a request line as they arrived: each as many times as it was given.
func asArrived(hs [][2]string) []answerer.Header {
	var out []answerer.Header
	for _, h := range hs {
		out = append(out, answerer.Header{Name: h[0], Value: h[1]})
	}
	return out
}

func phaseLines(d *capdir.Dir, phase capdir.Phase) []capdir.Request {
	var out []capdir.Request
	for _, r := range d.Requests {
		if r.Phase == phase {
			out = append(out, r)
		}
	}
	return out
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func quoted(t *testing.T, s string) string {
	t.Helper()
	q, err := jsontext.AppendQuote(nil, s)
	if err != nil {
		t.Fatal(err)
	}
	return string(q[1 : len(q)-1])
}

// linksOf is the links of d, read from links.jsonl in order.
func linksOf(t *testing.T, d *capdir.Dir) []capdir.Link {
	t.Helper()
	var out []capdir.Link
	if err := d.EachLink(func(l capdir.Link) error { out = append(out, l); return nil }); err != nil {
		t.Fatal(err)
	}
	return out
}
