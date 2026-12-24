// SPDX-License-Identifier: BSD-3-Clause

package importer_test

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/marker"
	"github.com/sineferro/tyto/platform/answerer"
	"github.com/sineferro/tyto/sanitize"
	"github.com/sineferro/tyto/testing/fixtures"
)

// canary is planted wherever input bytes could reach an error or a report; it must never come back.
const canary = "ZQXCANARYQXZ"

// otherCanary is a second canary, for the same fault with other bytes.
const otherCanary = "QZXOTHERBYTESXZQ"

var when = time.Date(2026, 11, 26, 16, 33, 10, 0, time.UTC)

const (
	root        = "/redfish/v1"
	jsonCharset = "application/json; charset=UTF-8"
	nativeTag   = `"0123456789abcdef01234567"`
	relayTag    = `"7C41E09B2D"`
)

// rec is one answer to write into an input.
type rec struct {
	path    string
	status  int
	headers []answerer.Header
	body    string
}

// native is a native answer: a 24-hex ETag and a charset.
func native(path, body string) rec {
	return rec{path, 200, []answerer.Header{{Name: "ETag", Value: nativeTag}, {Name: "Content-Type", Value: jsonCharset},
		{Name: "OData-Version", Value: "4.0"}, {Name: "Allow", Value: "GET"}}, body}
}

// relayed is a relayed controller answer relayed by the BMC: a 10-hex ETag and Pragma, no charset.
func relayed(path, body string) rec {
	return rec{path, 200, []answerer.Header{{Name: "Allow", Value: "GET, PATCH"}, {Name: "ETag", Value: relayTag},
		{Name: "Pragma", Value: "no-cache"},
		{Name: "Content-Type", Value: "application/json"}}, body}
}

// stub is a BMC-generated answer under an RELAY_ path: no ETag, a charset.
func stub(path, body string) rec {
	return rec{path, 200, []answerer.Header{{Name: "Content-Type", Value: jsonCharset}}, body}
}

// failed is a failure with the given Content-Type, none when empty.
func failed(path string, status int, contentType, body string) rec {
	var h []answerer.Header
	if contentType != "" {
		h = append(h, answerer.Header{Name: "Content-Type", Value: contentType})
	}
	return rec{path, status, h, body}
}

// framed is r's headers with a Content-Length matching its body, unless it has one.
func framed(r rec) []answerer.Header {
	h := slices.Clone(r.headers)
	if !slices.ContainsFunc(h, func(x answerer.Header) bool { return strings.EqualFold(x.Name, "Content-Length") }) {
		h = append(h, answerer.Header{Name: "Content-Length", Value: strconv.Itoa(len(r.body))})
	}
	return h
}

// recordsFrom are recs as the records the importer takes in memory, each with a Content-Length matching its body unless
// it has one.
func recordsFrom(recs []rec) []importer.Record {
	out := make([]importer.Record, len(recs))
	for i, r := range recs {
		out[i] = importer.Record{Path: r.path, Status: r.status, Headers: framed(r), Body: []byte(r.body)}
	}
	return out
}

// fromRecs imports recs as records, failing the test on a refusal.
func fromRecs(t testing.TB, opts importer.Options, recs ...rec) (*importer.Store, importer.Report) {
	t.Helper()
	s, rep, err := importer.ImportRecords(recordsFrom(recs), withTable(opts))
	if err != nil {
		t.Fatalf("import refused: %v", err)
	}
	return s, rep
}

// fileOf writes data as a file in a new directory and returns its path.
func fileOf(t testing.TB, data []byte) string {
	t.Helper()
	return fileNamed(t, "input.txt", data)
}

func fileNamed(t testing.TB, name string, data []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// fetch is one request line of a capture directory.
type fetch struct {
	phase       capdir.Phase
	method, url string
	answer      rec // its path is unused; status 0 is no answer
	noBody      bool
	sent        [][2]string // the request's headers
	coding      string      // the content coding the body file records it was decoded from
}

func crawled(r rec) fetch { return fetch{phase: "crawl", url: r.path, answer: r} }

// dirSpec is a capture directory to write. A fetch's seq is its place, from 1, or its entry in seqs when given. Name,
// when set, names the directory; hostState is capture.json's map at the start.
type dirSpec struct {
	name, label, family, note string
	fetches                   []fetch
	seqs                      []int
	probes                    []capdir.Probe
	links                     []capdir.Link
	volatile                  *capdir.Volatile
	hostState                 map[string]string
	stop                      *capdir.Stop // capture.json's stop, complete when nil
	limits                    capdir.Limits
}

func baseCapture(s dirSpec) capdir.Capture {
	c := capdir.Capture{Format: capdir.Format, Tool: "tyto capture 0.5.0", Start: when, End: when.Add(time.Hour),
		Target: "bmc.example", PlatformID: s.label, Role: "bmc", Family: s.family, Note: s.note, Logout: "none",
		Stop: "complete", Probes: capdir.Probes{Catalogue: 1, Enabled: true}, Pass2: "default",
		HostState: capdir.HostState{Start: s.hostState}, Limits: s.limits}
	if s.stop != nil {
		c.Stop = *s.stop
	}
	return c
}

// testKey is the one sanitizer key every test input is sanitized with.
var testKey = bytes.Repeat([]byte{0x5a}, 32)

// sanitizeInput runs the sanitizer over the marked capture directory in, writing its output
// at out; it reports whether the run was clean, which is the only way an input loses its marker. The run is made
// from dir, so the staging it makes beside the working directory is not the repository's own.
func sanitizeInput(dir, in, out string) (err error) {
	if in, err = filepath.Abs(in); err != nil {
		return err
	}
	if out, err = filepath.Abs(out); err != nil {
		return err
	}
	wd, err := os.Getwd()
	if err != nil {
		return err
	}
	if err := os.Chdir(dir); err != nil {
		return err
	}
	defer func() {
		if cerr := os.Chdir(wd); cerr != nil {
			err = errors.Join(err, cerr)
		}
	}()
	key := filepath.Join(dir, "sanitize.key")
	if err := os.WriteFile(key, testKey, 0o600); err != nil {
		return err
	}
	var stderr bytes.Buffer
	err = sanitize.Main(sanitize.Env{Stdout: io.Discard, Stderr: &stderr}, map[string]string{"in": in, "out": out,
		"key": key})
	if err != nil {
		return fmt.Errorf("the sanitizer exited %d: %s", exit.Code(err), strings.TrimSpace(stderr.String()))
	}
	return nil
}

// sanitized is the sanitizer's clean output of the marked capture directory in, in a new directory under the name
// given.
func sanitized(t testing.TB, in, name string) string {
	t.Helper()
	dir := t.TempDir()
	out := filepath.Join(dir, name)
	if err := sanitizeInput(dir, in, out); err != nil {
		t.Fatalf("%v on a synthetic input: fix the fixture", err)
	}
	return out
}

// captureDir writes s as a capture directory, as capture writes one, marked, and returns the sanitizer's output of it.
func captureDir(t testing.TB, s dirSpec) string {
	t.Helper()
	raw := filepath.Join(t.TempDir(), "raw")
	if err := writeCapture(raw, s); err != nil {
		t.Fatalf("writing the capture directory: %v", err)
	}
	return sanitized(t, raw, cmp.Or(s.name, "capture"))
}

// tryCapture is captureDir for input the writer or the sanitizer may refuse; false when either does.
func tryCapture(t testing.TB, s dirSpec) (string, bool) {
	t.Helper()
	dir := t.TempDir()
	raw, out := filepath.Join(dir, "raw"), filepath.Join(dir, "capture")
	if writeCapture(raw, s) != nil || sanitizeInput(dir, raw, out) != nil {
		return "", false
	}
	return out, true
}

func writeCapture(dir string, s dirSpec) error {
	if err := os.Mkdir(dir, 0o700); err != nil {
		return err
	}
	w, err := capdir.Create(dir, marker.Capture, baseCapture(s))
	if err != nil {
		return err
	}
	for i, f := range s.fetches {
		seq := i + 1
		if s.seqs != nil {
			seq = s.seqs[i]
		}
		var resp [][2]string
		var escaped []int
		if f.answer.status != 0 {
			for _, h := range framed(f.answer) {
				v, raw := capdir.EscapeNonUTF8(h.Value)
				if raw {
					escaped = append(escaped, len(resp))
				}
				resp = append(resp, [2]string{h.Name, v})
			}
		}
		line := capdir.Request{Seq: seq, Phase: f.phase, Method: cmp.Or(f.method, "GET"), URL: f.url,
			ReqHeaders: append([][2]string{}, f.sent...), Status: f.answer.status, RespHeaders: resp, RawHeaders: escaped,
			Timing: timingOf(seq)}
		if resp == nil {
			line.RespHeaders, line.Error = [][2]string{}, "connection reset"
		}
		if f.answer.status != 0 {
			line.Reason = "OK"
			if !f.noBody {
				if line.Body, err = w.Body(seq, resp, strings.NewReader(f.answer.body)); err != nil {
					return err
				}
				line.Body.Coding = f.coding
			}
		}
		if err := w.Add(line); err != nil {
			return err
		}
	}
	for _, l := range s.links {
		if err := w.AddLink(l); err != nil {
			return err
		}
	}
	for _, p := range s.probes {
		if err := w.AddProbe(p); err != nil {
			return err
		}
	}
	if s.volatile != nil {
		if err := w.Volatile(*s.volatile); err != nil {
			return err
		}
	}
	return w.Close(baseCapture(s))
}

// timingOf is the timing a written line carries, distinct per seq.
func timingOf(seq int) capdir.Timing { return capdir.Timing{TTFB: 10 + seq, Total: 20 + seq} }

func crawlSpec(label, family string, recs ...rec) dirSpec {
	s := dirSpec{label: label, family: family}
	for _, r := range recs {
		s.fetches = append(s.fetches, crawled(r))
	}
	return s
}

// crawlOf is a capture directory whose crawl answered recs, in order.
func crawlOf(t testing.TB, label, family string, recs ...rec) string {
	t.Helper()
	return captureDir(t, crawlSpec(label, family, recs...))
}

// dmtfDir is the DMTF tree the synthetic captures are built from.
const dmtfDir = "../../testing/testdata/dmtf/public-rackmount1"

// twinDir is the capture directory of the tree as the capture tool's crawl leaves it: the crawl alone, no marker.
func twinDir(t *testing.T) string {
	t.Helper()
	in := filepath.Join(t.TempDir(), "fixture")
	if _, err := fixtures.Build(dmtfDir, in, fixtures.CrawlDir, 1, when, nil); err != nil {
		t.Fatalf("building the fixture: %v", err)
	}
	return in
}

// passesDir is the DMTF tree's capture directory with its second pass, its marker taken off.
func passesDir(t *testing.T) string {
	t.Helper()
	in := filepath.Join(t.TempDir(), "fixture")
	if _, err := fixtures.Build(dmtfDir, in, fixtures.CaptureDirPasses, 1, when, nil); err != nil {
		t.Fatalf("building the fixture: %v", err)
	}
	withoutMarker(t, in)
	return in
}

// withoutMarker takes the marker off the capture directory in, as a clean sanitizer run does; a file has none.
func withoutMarker(t *testing.T, in string) {
	t.Helper()
	info, err := os.Lstat(in)
	if err != nil {
		t.Fatal(err)
	}
	if info.IsDir() {
		if err := os.Remove(filepath.Join(in, marker.Name)); err != nil {
			t.Fatal(err)
		}
	}
}

// imported imports path, failing the test on a refusal.
func imported(t *testing.T, path string, opts importer.Options) (*importer.Store, importer.Report) {
	t.Helper()
	s, rep, err := importer.Import(path, withTable(opts))
	if err != nil {
		t.Fatalf("import refused: %v", err)
	}
	if s == nil {
		t.Fatal("import returned no store and no error")
	}
	return s, rep
}

// refused imports path and checks it is refused with want, in fixed words that hold no canary and no local path, and
// with no store.
func refused(t *testing.T, path string, opts importer.Options, want error) error {
	t.Helper()
	return checkRefusal(t, path, want)(importer.Import(path, withTable(opts)))
}

func checkRefusal(t *testing.T, path string, want error) func(*importer.Store, importer.Report, error) error {
	return func(s *importer.Store, rep importer.Report, err error) error {
		t.Helper()
		switch {
		case err == nil:
			t.Errorf("import accepted the input, want %v", want)
		case !errors.Is(err, want):
			t.Errorf("import refused with %q, want %v", err, want)
		case strings.Contains(err.Error(), canary) || strings.Contains(err.Error(), otherCanary):
			t.Errorf("the refusal quotes the input: %q", err)
		case strings.Contains(err.Error(), filepath.Dir(path)):
			t.Errorf("the refusal names the local path: %q", err)
		}
		if s != nil {
			t.Errorf("a refused import returned a store")
		}
		noCanary(t, rep)
		return err
	}
}

// policy checks that err exits as a refusal by policy.
func policy(t *testing.T, err error) {
	t.Helper()
	if code := exit.Code(err); code != int(exit.Policy) {
		t.Errorf("the refusal exits %d, want %d", code, exit.Policy)
	}
}

// noCanary checks that no warning of rep holds the canary.
func noCanary(t *testing.T, rep importer.Report) {
	t.Helper()
	for _, w := range rep.Warnings {
		if strings.Contains(w.String(), canary) || strings.Contains(w.Label, canary) ||
			strings.Contains(w.String(), otherCanary) ||
			strings.Contains(strings.Join([]string{w.Key.Model, w.Key.Board, w.Key.Line, w.Key.Channel, w.Key.Version},
				" "), canary) {
			t.Errorf("a warning quotes the input: %+v", w)
		}
	}
}

func paths(rs []importer.Resource) []string {
	var out []string
	for _, r := range rs {
		out = append(out, r.Path)
	}
	return out
}

func find(rs []importer.Resource, path string) (importer.Resource, bool) {
	i := slices.IndexFunc(rs, func(r importer.Resource) bool { return r.Path == path })
	if i < 0 {
		return importer.Resource{}, false
	}
	return rs[i], true
}

// joined is headers with those of one name, case aside, joined with ", " at the first one's place: what the legacy
// crawler's HTTP library made of duplicates.
func joined(headers []answerer.Header) []answerer.Header {
	var out []answerer.Header
	for _, h := range headers {
		i := slices.IndexFunc(out, func(o answerer.Header) bool { return strings.EqualFold(o.Name, h.Name) })
		if i < 0 {
			out = append(out, h)
		} else {
			out[i].Value += ", " + h.Value
		}
	}
	return out
}

func repeated(headers []answerer.Header) bool {
	return len(joined(headers)) != len(headers)
}

const serviceRoot = `{"@odata.id": "/redfish/v1", "Id": "RootService", "Systems": {"@odata.id": "/redfish/v1/Systems"}, ` +
	`"Chassis": {"@odata.id": "/redfish/v1/Chassis"}}`

// importing is one of the importer's readers.
type importing func(path string, opts importer.Options) (*importer.Store, importer.Report, error)
