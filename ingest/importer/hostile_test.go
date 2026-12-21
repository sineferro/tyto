// SPDX-License-Identifier: BSD-3-Clause

package importer_test

import (
	"bytes"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/platform/answerer"
)

func limited(l importer.Limits) importer.Options {
	return importer.Options{Family: markedFamily, Families: markedTable, Limits: l}
}

// jsonOf is a JSON body of exactly n bytes.
func jsonOf(n int) string { return `{"x":"` + strings.Repeat("a", n-8) + `"}` }

// longHeader is a native answer with one header of 106 bytes, name and value together.
func longHeader(path string) rec {
	r := native(path, `{}`)
	r.headers = append(r.headers, answerer.Header{Name: "X-Long", Value: strings.Repeat("v", 100)})
	return r
}

// filesSize is the bytes of every regular file under dir.
func filesSize(t *testing.T, dir string) int64 {
	t.Helper()
	var n int64
	err := filepath.WalkDir(dir, func(_ string, e fs.DirEntry, err error) error {
		if err != nil || !e.Type().IsRegular() {
			return err
		}
		info, err := e.Info()
		n += info.Size()
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

type limitCase struct {
	name      string
	input     func(t *testing.T) string
	over, at  importer.Limits
	importing func(path string, opts importer.Options) (*importer.Store, importer.Report, error)
}

// recordRow is the limit case of records held in memory, which have no path.
func recordRow(name string, recs []rec, over, at importer.Limits) limitCase {
	return limitCase{name, func(t *testing.T) string { return filepath.Join(t.TempDir(), "none") }, over, at,
		func(_ string, opts importer.Options) (*importer.Store, importer.Report, error) {
			return importer.ImportRecords(recordsFrom(recs), opts)
		}}
}

func limitCases() []limitCase {
	three := []rec{native(root, `{}`), native(root+"/Systems", `{}`), native(root+"/Chassis", `{}`)}
	headed := native(root, `{}`) // four headers and its Content-Length
	return []limitCase{
		recordRow("records' body", []rec{native(root, jsonOf(1024))}, importer.Limits{Body: 1023}, importer.Limits{Body: 1024}),
		recordRow("records", three, importer.Limits{Records: 2}, importer.Limits{Records: 3}),
		recordRow("records' headers", []rec{headed}, importer.Limits{Headers: 4}, importer.Limits{Headers: 5}),
		recordRow("records' header bytes", []rec{longHeader(root)}, importer.Limits{Header: 105}, importer.Limits{Header: 106}),
		recordRow("records' headers in all", three, importer.Limits{AllHeaders: 14}, importer.Limits{AllHeaders: 15}),
		{"a directory's body", func(t *testing.T) string { return crawlOf(t, "", "", native(root, jsonOf(2000))) },
			importer.Limits{Body: 1999}, importer.Limits{Body: 2000}, importer.Import},
		{"a directory's lines", func(t *testing.T) string { return crawlOf(t, "", "", three...) },
			importer.Limits{Records: 2}, importer.Limits{Records: 3}, importer.Import},
		{"a directory's headers", func(t *testing.T) string { return crawlOf(t, "", "", headed) },
			importer.Limits{Headers: 4}, importer.Limits{Headers: 5}, importer.Import},
		{"a directory's header bytes", func(t *testing.T) string { return crawlOf(t, "", "", longHeader(root)) },
			importer.Limits{Header: 105}, importer.Limits{Header: 106}, importer.Import},
		{"a directory's headers in all", func(t *testing.T) string { return crawlOf(t, "", "", three...) },
			importer.Limits{AllHeaders: 14}, importer.Limits{AllHeaders: 15}, importer.Import},
		// What one answer of no body holds refuses three; exactly where is held by the builder's own test.
		// What one answer of no body holds refuses three; exactly where is held by the builder's own test.
		recordRow("records' answers held", three, importer.Limits{Held: importer.AnswerCost}, importer.Limits{Held: 1 << 20}),
		{"a directory's answers held", func(t *testing.T) string { return crawlOf(t, "", "", three...) },
			importer.Limits{Held: importer.AnswerCost}, importer.Limits{Held: 1 << 20}, importer.Import},
	}
}

// Each limit refuses the input one past it and takes the input at it.
func TestLimits(t *testing.T) {
	for _, c := range limitCases() {
		t.Run(c.name, func(t *testing.T) {
			path := c.input(t)
			checkRefusal(t, path, importer.ErrLimit)(c.importing(path, limited(c.over)))
			s, _, err := c.importing(path, limited(c.at))
			if err != nil || s == nil || len(s.Resources()) == 0 {
				t.Errorf("at the limit the input was refused (%v) or imported nothing", err)
			}
		})
	}
}

// A zero field takes DefaultLimits' value, and a negative one admits nothing: one row for each field and each reader.
func TestDefaultLimits(t *testing.T) {
	rows := map[string]bool{"records' body": true, "records": true, "records' headers": true,
		"records' header bytes": true, "records' headers in all": true, "records' answers held": true,
		"a directory's body": true}
	for _, c := range limitCases() {
		if !rows[c.name] {
			continue
		}
		t.Run(c.name, func(t *testing.T) {
			path := c.input(t)
			if s, _, err := c.importing(path, limited(importer.Limits{})); err != nil || s == nil {
				t.Fatalf("under the defaults the input was refused: %v", err)
			}
			lowered := importer.DefaultLimits()
			if c.over.Bytes != 0 {
				lowered.Bytes = c.over.Bytes
			}
			if c.over.Held != 0 {
				lowered.Held = c.over.Held
			}
			for _, f := range []struct {
				to *int
				v  int
			}{{&lowered.Records, c.over.Records}, {&lowered.Body, c.over.Body},
				{&lowered.Headers, c.over.Headers}, {&lowered.Header, c.over.Header},
				{&lowered.AllHeaders, c.over.AllHeaders}, {&lowered.Entries, c.over.Entries}} {
				if f.v != 0 {
					*f.to = f.v
				}
			}
			restore := importer.LowerDefaults(lowered)
			checkRefusal(t, path, importer.ErrLimit)(c.importing(path, limited(importer.Limits{})))
			restore()
			negative := c.over
			for _, f := range []*int{&negative.Records, &negative.Body, &negative.Headers, &negative.Header,
				&negative.AllHeaders, &negative.Entries} {
				if *f != 0 {
					*f = -1
				}
			}
			if negative.Bytes != 0 {
				negative.Bytes = -1
			}
			if negative.Held != 0 {
				negative.Held = -1
			}
			checkRefusal(t, path, importer.ErrLimit)(c.importing(path, limited(negative)))
		})
	}
}

// inflate grows one metadata file of a directory being written, so that file alone dominates what an import reads.
var inflate = map[string]func(s *dirSpec){
	"capture.json": func(s *dirSpec) { s.note = strings.Repeat("n", 4000) },
	"requests.jsonl": func(s *dirSpec) {
		for range 100 {
			s.fetches = append(s.fetches, fetch{phase: "health", url: root, answer: rec{status: 200}, noBody: true})
		}
	},
	"links.jsonl": func(s *dirSpec) {
		for i := range 100 {
			key := fmt.Sprintf("%s/Linked/%d", root, i)
			s.links = append(s.links, capdir.Link{From: root, Pointer: "/L", Raw: key, Key: key, Action: "unfetched"})
		}
	},
	"probes.jsonl": func(s *dirSpec) {
		for i := range 100 {
			s.probes = append(s.probes, capdir.Probe{ID: capdir.ProbeID(fmt.Sprintf("probe-%d", i)), Outcome: "not-applicable"})
		}
	},
	"volatile.json": func(s *dirSpec) {
		v := &capdir.Volatile{Resources: []capdir.Refetch{}}
		n := len(s.fetches)
		for i := range 40 {
			s.fetches = append(s.fetches, crawled(native(fmt.Sprintf("%s/Sensors/%d", root, i), `{}`)))
		}
		for i := range 40 {
			s.fetches = append(s.fetches, fetch{phase: "pass2", url: fmt.Sprintf("%s/Sensors/%d", root, i)})
			v.Resources = append(v.Resources, capdir.Refetch{URL: fmt.Sprintf("%s/Sensors/%d", root, i), First: n + i + 1,
				Second: n + 40 + i + 1, Status: 0, Reason: "none"})
		}
		s.volatile = v
	},
}

// Bytes counts every file an import reads: each metadata file, grown, takes the total past a limit one under it.
func TestMetadataBytes(t *testing.T) {
	for _, name := range slices.Sorted(maps.Keys(inflate)) {
		t.Run(name, func(t *testing.T) {
			ds := crawlSpec("", markedFamily, native(root, `{}`))
			inflate[name](&ds)
			dir := captureDir(t, ds)
			total := filesSize(t, dir)
			if s, _, err := importer.Import(dir, limited(importer.Limits{Bytes: total})); err != nil || s == nil {
				t.Errorf("at its total of %d bytes the directory was refused: %v", total, err)
			}
			refused(t, dir, limited(importer.Limits{Bytes: total - 1}), importer.ErrLimit)
		})
	}
	t.Run("probe bodies", func(t *testing.T) {
		ds := probeSpec()
		ds.fetches[3].answer.body = jsonOf(3000)
		dir := captureDir(t, ds)
		total := filesSize(t, dir)
		if s, _, err := importer.Import(dir, limited(importer.Limits{Bytes: total})); err != nil || s == nil {
			t.Errorf("at its total the directory was refused: %v", err)
		}
		refused(t, dir, limited(importer.Limits{Bytes: total - 1}), importer.ErrLimit)
		refused(t, dir, limited(importer.Limits{Bytes: total - 2000}), importer.ErrLimit)
	})
	t.Run("a request line past its bound", func(t *testing.T) {
		dir := crawlOf(t, "", markedFamily, native(root, `{}`))
		appendTo(t, dir, "requests.jsonl", `{"seq":9,"url":"`+strings.Repeat("x", capdir.MaxLine)+`"}`+"\n")
		refused(t, dir, importer.Options{}, importer.ErrLimit)
	})
}

// allocating is the bytes allocated by read's import of path, and that import.
func allocating(read importing, path string, opts importer.Options) (uint64, *importer.Store, importer.Report, error) {
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	s, rep, err := read(path, opts)
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc, s, rep, err
}

// A file far past the limit is refused by its size, before it is read.
func TestRefusedUnread(t *testing.T) {
	const huge, limit, room = 256 << 20, 1 << 20, 16 << 20
	for _, c := range []struct {
		name  string
		input func(t *testing.T) (path, grown string)
	}{
		{"links.jsonl", func(t *testing.T) (string, string) {
			dir := crawlOf(t, "", markedFamily, native(root, `{}`))
			return dir, filepath.Join(dir, "links.jsonl")
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			path, grown := c.input(t)
			if s, _, err := importer.Import(path, limited(importer.Limits{Bytes: limit})); err != nil || s == nil {
				t.Fatalf("the sound input was refused: %v", err)
			}
			if err := os.Truncate(grown, huge); err != nil {
				t.Fatal(err)
			}
			n, s, _, err := allocating(importer.Import, path, limited(importer.Limits{Bytes: limit}))
			checkRefusal(t, path, importer.ErrLimit)(s, importer.Report{}, err)
			if n > room {
				t.Errorf("refusing a file of %d bytes allocated %d", huge, n)
			}
		})
	}
}

// rewrite replaces name under dir with data, or, with a nil data, removes it.
func rewrite(t *testing.T, dir, name string, data []byte) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.Remove(p); err != nil && (data == nil || !os.IsNotExist(err)) {
		t.Fatal(err)
	}
	if data == nil {
		return
	}
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func appendTo(t *testing.T, dir, name, line string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	rewrite(t, dir, name, append(data, line...))
}

// dirFaults put a sound capture directory out of its format, the given bytes where the fault is.
var dirFaults = []struct {
	name    string
	corrupt func(t *testing.T, dir, c string)
}{
	{"an unknown key in capture.json", func(t *testing.T, dir, c string) {
		data, err := os.ReadFile(filepath.Join(dir, "capture.json"))
		if err != nil {
			t.Fatal(err)
		}
		rewrite(t, dir, "capture.json", bytes.Replace(data, []byte("{"), []byte(`{"`+c+`":1,`), 1))
	}},
	{"a null in requests.jsonl", func(t *testing.T, dir, c string) {
		appendTo(t, dir, "requests.jsonl", `{"`+c+`": null}`+"\n")
	}},
	{"a body that differs from its record", func(t *testing.T, dir, c string) {
		rewrite(t, dir, "bodies/2.json", []byte(`{"Name":"`+c+`" }`))
	}},
	{"a body file that is a symlink out", func(t *testing.T, dir, c string) {
		outside := filepath.Join(t.TempDir(), "outside.json")
		if err := os.WriteFile(outside, []byte(`{"Name": "`+c+`"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		rewrite(t, dir, "bodies/2.json", nil)
		if err := os.Symlink(outside, filepath.Join(dir, "bodies", "2.json")); err != nil {
			t.Fatal(err)
		}
	}},
	{"a body file missing", func(t *testing.T, dir, _ string) { rewrite(t, dir, "bodies/2.json", nil) }},
	{"a probe outcome out of its values", func(t *testing.T, dir, c string) {
		appendTo(t, dir, "probes.jsonl", `{"id":"x","target":"/redfish/v1","outcome":"`+c+`"}`+"\n")
	}},
	{"a link action out of its values", func(t *testing.T, dir, c string) {
		appendTo(t, dir, "links.jsonl", `{"from":"/redfish/v1","pointer":"/a","raw":"/b","key":"/b","action":"`+c+`"}`+"\n")
	}},
	{"volatile.json not one value", func(t *testing.T, dir, c string) {
		rewrite(t, dir, "volatile.json", []byte(`{"complete":false,"resources":[]} "`+c+`"`))
	}},
	{"no volatile.json", func(t *testing.T, dir, _ string) { rewrite(t, dir, "volatile.json", nil) }},
	{"no capture.json", func(t *testing.T, dir, _ string) { rewrite(t, dir, "capture.json", nil) }},
}

// sameRefusal runs fault with each canary, which returns its refusal; the two must read alike.
func sameRefusal(t *testing.T, fault func(c string) error) {
	t.Helper()
	a, b := fault(canary), fault(otherCanary)
	if a != nil && b != nil && a.Error() != b.Error() {
		t.Errorf("the same fault in other bytes gave %q and %q", a, b)
	}
}

// Each input is out of its format; it is refused as malformed in fixed words that quote none of it and name no local
// path: the same fault in other bytes, under another name, gives the same message, and its sound form imports.
func TestMalformed(t *testing.T) {
	recs := func(c string) []rec {
		return []rec{native(root, serviceRoot), native(root+"/Systems", `{"Name": "`+c+`"}`)}
	}
	for _, f := range dirFaults {
		t.Run(f.name, func(t *testing.T) {
			sameRefusal(t, func(c string) error {
				ds := crawlSpec("", markedFamily, recs(c)...)
				ds.name = "capture-" + c
				dir := captureDir(t, ds)
				if s, _ := imported(t, dir, importer.Options{}); len(s.Resources()) != 2 {
					t.Errorf("the sound directory imported %d resources, want 2", len(s.Resources()))
				}
				f.corrupt(t, dir, c)
				return refused(t, dir, importer.Options{}, importer.ErrMalformed)
			})
		})
	}
	t.Run("a path that is not there", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "absent-"+canary)
		refused(t, missing, byMarked(), importer.ErrMalformed)
	})
}

// Only the crawl's answers are resources; a path answered more than once keeps its last answer, and a request with no
// answer leaves nothing.
func TestPhases(t *testing.T) {
	const (
		sessions = root + "/SessionService/Sessions"
		system   = root + "/Systems/1"
		chassis  = root + "/Chassis/1"
	)
	dir := captureDir(t, dirSpec{family: markedFamily, fetches: []fetch{
		{phase: "session", method: "POST", url: sessions, answer: rec{status: 201, body: `{"Id":"s1"}`}},
		{phase: "host", url: system, answer: native(system, `{"PowerState":"On","Name":"host"}`)},
		crawled(native(root, serviceRoot)),
		crawled(native(system, `{"PowerState":"On","Name":"crawl"}`)),
		crawled(failed(chassis, 503, "", "")),
		crawled(native(chassis, `{"Id":"1"}`)),
		{phase: "crawl", url: root + "/Managers/1"},
		crawled(failed(root+"/Managers/2", 503, "", "")),
		crawled(failed(root+"/Managers/2", 503, "", "")),
		{phase: "health", url: root, answer: native(root, `{"Name":"health"}`)},
		{phase: "pass2", url: system, answer: native(system, `{"PowerState":"On","Name":"pass2"}`)},
		{phase: "session", method: "DELETE", url: sessions + "/s1", answer: rec{status: 204}, noBody: true},
	}})
	s, _ := imported(t, dir, importer.Options{})
	if got, want := paths(s.Resources()), []string{root, chassis, system}; !slices.Equal(got, want) {
		t.Errorf("resources %q, want %q", got, want)
	}
	for p, body := range map[string]string{system: `{"PowerState":"On","Name":"crawl"}`, root: serviceRoot,
		chassis: `{"Id":"1"}`} {
		if r, _ := s.Resource(p); string(r.Body) != body {
			t.Errorf("%s: body %q, want the crawl's last answer %q", p, r.Body, body)
		}
	}
	if got := paths(s.Failures()); !slices.Equal(got, []string{root + "/Managers/2"}) {
		t.Errorf("failures %q, want the twice-refused path once", got)
	}
}

// A body nested past any walk's depth, or as large as the limit allows, at every place a body is read, is stored as
// received and read within bounded memory.
func TestBodiesOnEveryPath(t *testing.T) {
	const deepBytes = 1_000_000
	deep := strings.Repeat("[", deepBytes)
	large := jsonOf(1 << 20)
	places := func(body string) []rec {
		return []rec{
			native(root, body),
			native(root+"/Systems/1", body),
			native(root+"/Chassis/1", body),
			native(bmcPath, body),
			native(root+"/Managers/1/LogServices/Log/Entries", body),
			failed(root+"/Broken", 500, "application/json", body),
		}
	}
	for _, c := range []struct {
		name string
		body string
	}{{"nested a million deep", deep}, {"at the body limit", large}} {
		t.Run(c.name, func(t *testing.T) {
			recs := places(c.body)
			in := recordsFrom(recs)
			n, s, _, err := allocating(func(_ string, opts importer.Options) (*importer.Store, importer.Report, error) {
				return importer.ImportRecords(in, opts)
			}, "", limited(importer.Limits{Body: len(c.body)}))
			if err != nil || s == nil {
				t.Fatalf("refused: %v", err)
			}
			for _, r := range recs {
				list := s.Resources()
				if r.status != 200 {
					list = s.Failures()
				}
				if got, ok := find(list, r.path); !ok || string(got.Body) != c.body {
					t.Errorf("%s: not stored as received (found %v)", r.path, ok)
				}
			}
			if room := uint64(16 * len(recs) * len(c.body)); n > room {
				t.Errorf("reading %d bodies of %d bytes allocated %d", len(recs), len(c.body), n)
			}
		})
	}
}

// entries are the files and directories under dir, dir itself aside.
func entries(t *testing.T, dir string) int {
	t.Helper()
	n := -1
	if err := filepath.WalkDir(dir, func(_ string, _ fs.DirEntry, err error) error { n++; return err }); err != nil {
		t.Fatal(err)
	}
	return n
}

// A directory walk stops at its entries' limit, the files no import reads counted with the rest.
func TestEntries(t *testing.T) {
	junk := func(t *testing.T, dir string) {
		for i := range 3 {
			writeMarker(t, filepath.Join(dir, fmt.Sprintf("junk-%d.txt", i)), []byte("x"))
		}
	}
	for _, c := range []struct {
		name      string
		input     func(t *testing.T) string
		importing importing
	}{
		{"a capture directory", func(t *testing.T) string {
			dir := crawlOf(t, "", markedFamily, native(root, serviceRoot), native(root+"/Systems", `{}`))
			junk(t, filepath.Join(dir, "bodies"))
			return dir
		}, importer.Import},
	} {
		t.Run(c.name, func(t *testing.T) {
			path := c.input(t)
			n := entries(t, path)
			if s, _, err := c.importing(path, limited(importer.Limits{Entries: n})); err != nil || s == nil {
				t.Errorf("at its %d entries the input was refused: %v", n, err)
			}
			checkRefusal(t, path, importer.ErrLimit)(c.importing(path, limited(importer.Limits{Entries: n - 1})))
		})
	}
}

// A request line past a bound is refused as it is read, before a line after it that is out of the format.
func TestRequestLinesStreamed(t *testing.T) {
	dir := crawlOf(t, "", markedFamily, native(root, serviceRoot), native(root+"/Systems", `{}`))
	appendTo(t, dir, "requests.jsonl", "not json "+canary+"\n")
	refused(t, dir, limited(importer.Limits{}), importer.ErrMalformed)
	refused(t, dir, limited(importer.Limits{Headers: 4}), importer.ErrLimit)
}

// A directory walk goes no deeper than 64 directories below the input; one deeper is refused by its depth.
func TestWalkDepth(t *testing.T) {
	chain := func(t *testing.T, dir string, n int) {
		if err := os.MkdirAll(filepath.Join(dir, strings.Repeat("d/", n)), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		name      string
		input     func(t *testing.T) string
		importing importing
		base      string
	}{
		{"a capture directory", func(t *testing.T) string {
			return crawlOf(t, "", markedFamily, native(root, serviceRoot))
		}, importer.Import, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			at, past := c.input(t), c.input(t)
			// The chain starts at base, so is shorter by base's directories to reach the same depth from the root.
			below := 0
			if c.base != "" {
				below = strings.Count(c.base, "/") + 1
			}
			chain(t, filepath.Join(at, filepath.FromSlash(c.base)), 64-below)
			chain(t, filepath.Join(past, filepath.FromSlash(c.base)), 65-below)
			if s, _, err := c.importing(at, byMarked()); err != nil || s == nil {
				t.Errorf("64 directories deep: refused (%v)", err)
			}
			checkRefusal(t, past, importer.ErrLimit)(c.importing(past, byMarked()))
		})
	}
}

// volatile.json has a bound of its own, far under the import's: one past it is refused by its size, unread.
func TestVolatileBound(t *testing.T) {
	dir := crawlOf(t, "", markedFamily, native(root, serviceRoot))
	sound(t, dir, 1)
	if err := os.Truncate(filepath.Join(dir, "volatile.json"), 64<<20); err != nil {
		t.Fatal(err)
	}
	n, s, _, err := allocating(importer.Import, dir, byMarked())
	checkRefusal(t, dir, importer.ErrLimit)(s, importer.Report{}, err)
	if n > 16<<20 {
		t.Errorf("refusing a volatile.json of 64 MiB allocated %d", n)
	}
}

// A byte limit at the type's ceiling reads as a limit, not one that wraps when a read adds to it.
func TestBytesCeiling(t *testing.T) {
	for _, c := range []struct {
		name      string
		input     func(t *testing.T) string
		importing importing
	}{
		{"a capture directory", func(t *testing.T) string {
			return crawlOf(t, "", markedFamily, native(root, serviceRoot))
		}, importer.Import},
	} {
		t.Run(c.name, func(t *testing.T) {
			if s, _, err := c.importing(c.input(t), limited(importer.Limits{Bytes: math.MaxInt64})); err != nil ||
				s == nil || len(s.Resources()) == 0 {
				t.Errorf("under a limit of MaxInt64 bytes: refused (%v) or imported nothing", err)
			}
		})
	}
}

// A volatile.json under its byte bound but of many small entries, which would decode to far more than its size, is
// refused before it is decoded; one of entries as capture writes them is read.
func TestVolatileEntries(t *testing.T) {
	ds := crawlSpec("", markedFamily, native(root, serviceRoot))
	inflate["volatile.json"](&ds)
	dir := captureDir(t, ds)
	sound(t, dir, 41)
	for _, c := range []struct{ name, entry string }{
		{"resources", "{}"},
		{"changes", `{"url":"/x","first":1,"second":2,"compared":true,"status":200,"changes":[` +
			strings.TrimSuffix(strings.Repeat("{},", 1<<20), ",") +
			`],"capped":false,"etagChanged":false,"lengthChanged":false}`},
	} {
		t.Run("many small "+c.name, func(t *testing.T) {
			small := filepath.Join(t.TempDir(), "capture")
			if err := os.CopyFS(small, os.DirFS(dir)); err != nil {
				t.Fatal(err)
			}
			n := 1
			if c.name == "resources" {
				n = 1 << 20
			}
			body := `{"complete":true,"resources":[` + strings.TrimSuffix(strings.Repeat(c.entry+",", n), ",") + "]}"
			rewrite(t, small, "volatile.json", []byte(body))
			alloc, s, _, err := allocating(importer.Import, small, byMarked())
			checkRefusal(t, small, importer.ErrLimit)(s, importer.Report{}, err)
			// Decoded, these entries would take some hundred times the file; refused, a few times it, under the race
			// detector too.
			if room := 8 * uint64(len(body)); alloc > room {
				t.Errorf("refusing a volatile.json of %d bytes allocated %d, past %d", len(body), alloc, room)
			}
		})
	}
}
