// SPDX-License-Identifier: BSD-3-Clause

package capdir_test

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"testing/iotest"
	"time"

	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/marker"
	"github.com/sineferro/tyto/testing/testkit"
)

var start = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

func sha(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

const rootBody = "{\"Big\": 1152921504606846977 }"

type sampleFetch struct {
	req  capdir.Request
	body []byte
	file string // where the body lands, by its Content-Type
}

func sampleFetches() []sampleFetch {
	get := func(seq int, url string, status int, headers ...[2]string) capdir.Request {
		return capdir.Request{
			Seq: seq, Phase: "crawl", Method: "GET", URL: url, From: "/redfish/v1", ReqHeaders: [][2]string{},
			Status: status, RespHeaders: headers, Reused: true,
		}
	}
	escaped := func(r capdir.Request, raw ...int) capdir.Request { r.RawHeaders = raw; return r }
	root := capdir.Request{Seq: 1, Phase: "crawl", Method: "GET", URL: "/redfish/v1",
		ReqHeaders: [][2]string{{"X-Auth-Token", "<redacted:32>"}}, Status: 200, Reason: "OK",
		RespHeaders: [][2]string{{"Content-Type", "application/json; charset=UTF-8"}, {"Allow", "GET"}, {"Allow", "HEAD"}},
		Timing:      capdir.Timing{DNS: 1, Connect: 3, TLS: 11, TTFB: 420, Total: 431}}
	return []sampleFetch{
		{root, []byte(rootBody), "bodies/1.json"},
		{
			escaped(get(2, "/redfish/v1/Fabrics/RELAY_0", 404, [2]string{"Server", "x"}, [2]string{"content-type", "text/html"},
				[2]string{"X-Raw", `caf\x80 \\`}, [2]string{"X-Path", `C:\temp`}), 2),
			[]byte("<html>404</html>"), "bodies/2.html",
		},
		{get(3, "/redfish/v1/Retired", 404), []byte{}, "bodies/3.bin"},
		{get(4, "/redfish/v1/$metadata", 200, [2]string{"Content-Type", "application/xml"}), []byte("<Edmx/>"), "bodies/4.xml"},
		{get(5, "/redfish/v1/Shelf", 404, [2]string{"Content-Type", "text/plain"}), []byte("Not Found"), "bodies/5.txt"},
		{
			get(6, "/redfish/v1/Problem", 400, [2]string{"Content-Type", "application/problem+json"}),
			[]byte("{}"), "bodies/6.json",
		},
		{ // 7 went unsent
			get(8, "/redfish/v1/Blob", 200, [2]string{"Content-Type", "application/octet-stream"}),
			[]byte{0, 1}, "bodies/8.bin",
		},
		{get(9, "/redfish/v1/Upper", 200, [2]string{"Content-Type", "Application/JSON"}), []byte("{}"), "bodies/9.json"},
		{
			get(10, "/redfish/v1/Spaced", 200, [2]string{"Content-Type", " text/plain ; charset=utf-8"}),
			[]byte("x"), "bodies/10.txt",
		},
		{get(11, "/redfish/v1/TextXML", 200, [2]string{"Content-Type", "text/xml"}), []byte("<a/>"), "bodies/11.xml"},
		{get(12, "/redfish/v1/Atom", 200, [2]string{"Content-Type", "application/atom+xml"}), []byte("<feed/>"), "bodies/12.xml"},
		{
			get(13, "/redfish/v1/TwoTypes", 200,
				[2]string{"Content-Type", "image/png"}, [2]string{"Content-Type", "application/json"}),
			[]byte("{}"), "bodies/13.bin",
		},
		{
			func() capdir.Request {
				r := get(14, "/redfish/v1/SessionService/Sessions", 201)
				r.Method, r.Reused, r.Resent = "POST", false, true
				return r
			}(),
			[]byte{}, "bodies/14.bin",
		},
		{
			func() capdir.Request {
				r := get(15, "/redfish/v1/Accented", 200)
				r.Reason, r.RawReason = `caf\xe9 \\`, true
				return r
			}(),
			[]byte{}, "bodies/15.bin",
		},
		{ // nil lists, written as []
			capdir.Request{
				Seq: 16, Phase: "probe", Method: "GET", URL: "/redfish/v1/Gone", From: "/redfish/v1", Error: "connection reset",
			},
			nil, "",
		},
	}
}

var sampleLinks = []capdir.Link{
	{
		From: "/redfish/v1", Pointer: "/Systems/@odata.id", Raw: "/redfish/v1/Systems/",
		Key: "/redfish/v1/Systems", Action: "alias",
	},
	{
		From: "/redfish/v1", Pointer: "/Links/0/@odata.id", Raw: "https://pdu.example/x",
		Key: "https://pdu.example/x", Action: "external",
	},
	{
		From: "/redfish/v1/UpdateService", Pointer: "/HttpPushUri", Raw: "/redfish/v1/UpdateService/upload",
		Key: "/redfish/v1/UpdateService/upload", Action: "skipped", Rule: "upload",
	},
}

// sampleProbes are one line of each outcome, the unsent one as a stop leaves it; the sent one is the
// sample's probe-phase request.
var sampleProbes = []capdir.Probe{
	{ID: "unknown-path", Target: "/redfish/v1/Gone", Outcome: "sent", Seq: new(16)},
	{ID: "sensors-expand-1", Target: "", Outcome: "not-applicable"},
	{ID: "root-if-none-match", Target: "", Outcome: "unsent"},
}

func startCapture() capdir.Capture {
	return capdir.Capture{Format: capdir.Format, Tool: "tyto capture 0.5.0", Start: start,
		Target: "bmc.example", PlatformID: "plat-x", Role: "bmc",
		HostState: capdir.HostState{Start: map[string]string{"/redfish/v1/Systems/1": "On"}},
		Logout:    "none",
		Sessions:  capdir.Sessions{Start: &capdir.SessionCount{Count: 2, Own: true}},
		Limits: capdir.Limits{IntervalMS: 250, TimeoutMS: 60000, BackoffBaseMS: 5000, BackoffCapMS: 300000, Retries: 3,
			ErrorRun: 5, MaxRequests: 50000, MaxRuntimeMS: 7200000, ReloginWindowMS: 60000, MaxBody: 64 << 20, LogPages: 2,
			LogEntries: 20, MaxMembers: new(200), MaxLinks: 500000, MaxLinkBytes: 256 << 20, LatencyFactor: 3,
			Pass2DelayMS: 60000, Pass2Changes: 10000, HealthFails: 3, MaxUnhealthyMS: 600000, ProbeTimeoutMS: 270000},
		Probes: capdir.Probes{Catalogue: 1, Enabled: true}, Pass2: "default"}
}

func endCapture() capdir.Capture {
	c := startCapture()
	c.End = start.Add(41 * time.Minute)
	c.HostState.End = map[string]string{
		"/redfish/v1/Systems/3": "Off", "/redfish/v1/Systems/1": "On",
		"/redfish/v1/Systems/4": "On", "/redfish/v1/Systems/2": "Off",
	}
	c.HostState.Changed = new(true)
	c.Sessions.End = &capdir.SessionCount{}
	c.Logout = "ok"
	c.TLS = capdir.TLSFacts{
		Version: "TLS 1.3", Cipher: "TLS_AES_128_GCM_SHA256", LeafSHA256: "ab", Subject: "CN=bmc", Issuer: "CN=ca",
	}
	c.Guards = capdir.Guards{Backoff: 3, Errors: 2}
	forty, none := 40, 0
	c.Caps = []capdir.Cap{
		{Collection: "/redfish/v1/Managers/1/LogServices/Log/Entries", Pages: 3, Entries: 20, Count: &forty},
		{Collection: "/redfish/v1/Systems/1/LogServices/SEL/Entries", Pages: 1, Entries: 2},
		{Collection: "/redfish/v1/Systems/1/LogServices/Event/Entries", Pages: 1, Entries: 0, Count: &none},
	}
	c.Stop = "complete"
	c.Skew = &capdir.Skew{MS: -9000, Seq: 1}
	return c
}

// newDir is an empty output directory, as atrest.Open makes one.
func newDir(t testing.TB) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "capture")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

// started is a writer just created on an empty directory.
func started(t testing.TB) (string, *capdir.Writer) {
	t.Helper()
	dir := newDir(t)
	w, err := capdir.Create(dir, marker.Capture, startCapture())
	if err != nil {
		t.Fatal(err)
	}
	return dir, w
}

// emptyAndUsable holds when dir was left empty and still takes a capture.
func emptyAndUsable(t *testing.T, dir string) {
	t.Helper()
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("the directory holds %d entries (%v), want it left empty", len(entries), err)
	}
	if _, err := capdir.Create(dir, marker.Capture, startCapture()); err != nil {
		t.Fatalf("the directory left behind refuses a valid capture: %v", err)
	}
}

// add writes r and its body as a capture does: the body, when there is one, streamed to its file
// first, then the line naming it.
func add(w *capdir.Writer, r capdir.Request, body []byte) error {
	if body != nil {
		b, err := w.Body(r.Seq, r.RespHeaders, bytes.NewReader(body))
		if err != nil {
			return err
		}
		r.Body = b
	}
	return w.Add(r)
}

func fill(t testing.TB, w *capdir.Writer) {
	t.Helper()
	for _, f := range sampleFetches() {
		if err := add(w, f.req, f.body); err != nil {
			t.Fatal(err)
		}
	}
	for _, l := range sampleLinks {
		if err := w.AddLink(l); err != nil {
			t.Fatal(err)
		}
	}
}

func writeSample(t testing.TB) string {
	t.Helper()
	dir, w := started(t)
	fill(t, w)
	if err := w.Close(endCapture()); err != nil {
		t.Fatal(err)
	}
	return dir
}

func opened(t *testing.T, dir string) *capdir.Dir {
	t.Helper()
	d, err := capdir.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

func asJSON(t testing.TB, v any) string {
	t.Helper()
	b, err := json.Marshal(v, json.Deterministic(true))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestRoundTrip(t *testing.T) {
	d := opened(t, writeSample(t))
	if got, want := asJSON(t, d.Capture), asJSON(t, endCapture()); got != want {
		t.Errorf("capture.json =\n%s\nwant the final capture\n%s", got, want)
	}
	if !reflect.DeepEqual(d.Links, sampleLinks) {
		t.Errorf("links %+v, want %+v", d.Links, sampleLinks)
	}
	fetches := sampleFetches()
	if len(d.Requests) != len(fetches) {
		t.Fatalf("%d requests, want %d", len(d.Requests), len(fetches))
	}
	for i, f := range fetches {
		got, want := d.Requests[i], f.req
		if want.ReqHeaders == nil {
			want.ReqHeaders = [][2]string{}
		}
		if want.RespHeaders == nil {
			want.RespHeaders = [][2]string{}
		}
		if f.body != nil {
			want.Body = &capdir.Body{File: f.file, Len: len(f.body), SHA256: sha(f.body)}
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("request %d = %+v, want %+v", f.req.Seq, got, want)
			continue
		}
		if f.body == nil {
			continue
		}
		if body, err := d.Body(got); err != nil || string(body) != string(f.body) {
			t.Errorf("request %d body %q, %v; want %q", f.req.Seq, body, err, f.body)
		}
	}
}

func TestModes(t *testing.T) {
	old := syscall.Umask(0)
	defer syscall.Umask(old)
	err := filepath.WalkDir(writeSample(t), func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		want := fs.FileMode(0o600)
		if e.IsDir() {
			want = 0o700
		}
		if info.Mode().Perm() != want {
			t.Errorf("%s: mode %v, want %v", path, info.Mode().Perm(), want)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestCreate(t *testing.T) {
	t.Run("the marker, then capture.json as it starts", func(t *testing.T) {
		dir := newDir(t)
		if _, err := capdir.Create(dir, marker.Record, startCapture()); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(filepath.Join(dir, marker.Name))
		if err != nil {
			t.Fatal(err)
		}
		var m struct {
			Tool    string `json:"tool"`
			Format  int    `json:"format"`
			Created string `json:"created"`
		}
		if err := json.Unmarshal(data, &m); err != nil || m.Tool != marker.Record.Name() || m.Format != capdir.Format ||
			m.Created != start.Format(time.RFC3339) {
			t.Errorf("marker %q (%v), want tyto record, format %d, created at the start", data, err, capdir.Format)
		}
		data, err = os.ReadFile(filepath.Join(dir, "capture.json"))
		if err != nil || strings.TrimSpace(string(data)) != asJSON(t, startCapture()) || strings.Contains(string(data), "null") {
			t.Errorf("capture.json before Close = %q (%v), want the starting capture, with no null", data, err)
		}
	})
	t.Run("refuses a directory that does not exist, making none", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "absent")
		if _, err := capdir.Create(dir, marker.Capture, startCapture()); err == nil {
			t.Fatal("Create = nil, want a refusal")
		}
		if _, err := os.Lstat(dir); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("a refused Create made the directory (%v)", err)
		}
	})
	t.Run("refuses a directory that is not empty, leaving it as it was", func(t *testing.T) {
		dir := newDir(t)
		keep := filepath.Join(dir, "keep")
		if err := os.WriteFile(keep, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := capdir.Create(dir, marker.Capture, startCapture()); err == nil {
			t.Fatal("Create = nil, want a refusal")
		}
		if names := entryNames(t, dir); !reflect.DeepEqual(names, []string{"keep"}) {
			t.Fatalf("a refused Create left %v, want keep alone", names)
		}
		if err := os.Remove(keep); err != nil {
			t.Fatal(err)
		}
		emptyAndUsable(t, dir)
	})
	t.Run("the format whatever the capture says", func(t *testing.T) {
		dir := newDir(t)
		c := startCapture()
		c.Format = 0
		w, err := capdir.Create(dir, marker.Capture, c)
		if err != nil {
			t.Fatal(err)
		}
		if d := opened(t, dir); d.Capture.Format != capdir.Format {
			t.Fatalf("format %d before Close, want %d", d.Capture.Format, capdir.Format)
		}
		c.Format = 2
		if err := w.Close(c); err != nil {
			t.Fatal(err)
		}
		if d := opened(t, dir); d.Capture.Format != capdir.Format {
			t.Fatalf("format %d, want %d", d.Capture.Format, capdir.Format)
		}
	})
	for name, c := range map[string]struct {
		tool    marker.Tool
		capture func() capdir.Capture
	}{
		"a tool left unset": {marker.Tool{}, startCapture},
		"a start not in UTC": {marker.Capture, func() capdir.Capture {
			c := startCapture()
			c.Start = c.Start.In(time.FixedZone("", 0))
			return c
		}},
		"a capture that is not UTF-8": {marker.Capture, func() capdir.Capture {
			c := startCapture()
			c.Note = "caf\xe9"
			return c
		}},
	} {
		t.Run("refuses "+name+", leaving the directory empty", func(t *testing.T) {
			dir := newDir(t)
			if _, err := capdir.Create(dir, c.tool, c.capture()); err == nil {
				t.Fatal("Create = nil, want a refusal")
			}
			emptyAndUsable(t, dir)
		})
	}
	t.Run("leaves the directory as given when the marker cannot be written", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root writes into any directory")
		}
		dir := newDir(t)
		if err := os.Chmod(dir, 0o500); err != nil {
			t.Fatal(err)
		}
		if _, err := capdir.Create(dir, marker.Capture, startCapture()); err == nil {
			t.Fatal("Create = nil, want an error")
		}
		if err := os.Chmod(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		emptyAndUsable(t, dir)
	})
	t.Run("removes the marker when capture.json cannot be written", func(t *testing.T) {
		if !alone(t) {
			return
		}
		dir := newDir(t)
		c := startCapture()
		c.Note = strings.Repeat("n", 4096)
		restore := fileLimit(t, 1024) // the marker fits, capture.json does not
		_, err := capdir.Create(dir, marker.Capture, c)
		restore()
		if err == nil {
			t.Fatal("Create = nil, want an error")
		}
		emptyAndUsable(t, dir)
	})
}

func entryNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

func TestAdd(t *testing.T) {
	readBack := func(t *testing.T, dir string, w *capdir.Writer) *capdir.Dir {
		t.Helper()
		if err := w.Close(endCapture()); err != nil {
			t.Fatal(err)
		}
		return opened(t, dir)
	}
	t.Run("no body file when there is no body", func(t *testing.T) {
		dir, w := started(t)
		if err := add(w, capdir.Request{Seq: 1, Phase: "crawl"}, nil); err != nil {
			t.Fatal(err)
		}
		if d := readBack(t, dir, w); d.Requests[0].Body != nil || len(entryNames(t, filepath.Join(dir, "bodies"))) != 0 {
			t.Fatalf("body %+v, want none and no file", d.Requests[0].Body)
		}
	})
	t.Run("refuses a body record Body did not write for the request, writing nothing", func(t *testing.T) {
		dir, w := started(t)
		before := filesUnder(t, dir)
		forged := capdir.Request{Seq: 1, Phase: "crawl", Body: &capdir.Body{File: "capture.json", Len: 2}}
		if err := w.Add(forged); err == nil {
			t.Fatal("Add took a body record Body never wrote")
		}
		for _, edit := range []func(r *capdir.Request){
			func(r *capdir.Request) { r.Seq = 3 },
			func(r *capdir.Request) { r.Body.Len = 3 },
			func(r *capdir.Request) { r.Body.SHA256 = sha([]byte("[]")) },
			func(r *capdir.Request) { r.Body.File = "bodies/2.json" },
		} {
			b, err := w.Body(2, nil, strings.NewReader("{}"))
			if err != nil {
				t.Fatal(err)
			}
			r := capdir.Request{Seq: 2, Phase: "crawl", Body: b}
			edit(&r)
			if err := w.Add(r); err == nil {
				t.Fatalf("Add took %+v for the body %+v written for request 2", r, b)
			}
		}
		if after := filesUnder(t, dir); !reflect.DeepEqual(after, before) {
			t.Fatalf("the refused Adds left %v, want %v", after, before)
		}
	})
	t.Run("a body record carries the coding the body was decoded from, and no other", func(t *testing.T) {
		dir, w := started(t)
		b, err := w.Body(1, nil, strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		b.Coding = "gzip"
		if err := w.Add(capdir.Request{Seq: 1, Phase: "crawl", Body: b}); err != nil {
			t.Fatal(err)
		}
		if got := readBack(t, dir, w).Requests[0].Body; got == nil || *got != *b {
			t.Fatalf("read back %+v, want %+v", got, b)
		}
		_, w = started(t)
		if b, err = w.Body(1, nil, strings.NewReader("{}")); err != nil {
			t.Fatal(err)
		}
		b.Coding = "br"
		if err := w.Add(capdir.Request{Seq: 1, Phase: "crawl", Body: b}); err == nil {
			t.Fatal("Add took a body decoded from br, which the tool never decodes")
		}
	})
	t.Run("a refused line removes the body file Body wrote for it", func(t *testing.T) {
		dir, w := started(t)
		before := filesUnder(t, dir)
		b, err := w.Body(1, [][2]string{{"Content-Type", "application/json"}}, strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		if err := w.Add(capdir.Request{Seq: 1, Phase: "pass3", Body: b}); err == nil {
			t.Fatal("Add = nil, want a refusal")
		}
		if after := filesUnder(t, dir); !reflect.DeepEqual(after, before) {
			t.Fatalf("a refused Add left %v, want %v", after, before)
		}
	})
	t.Run("a line that cannot be appended whole leaves the file as it was and no body", func(t *testing.T) {
		if !alone(t) {
			return
		}
		dir, w := started(t)
		if err := add(w, capdir.Request{Seq: 1, Phase: "crawl"}, []byte("x")); err != nil {
			t.Fatal(err)
		}
		before := filesUnder(t, dir)
		info, err := os.Stat(filepath.Join(dir, "requests.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		b, err := w.Body(2, nil, strings.NewReader("y"))
		if err != nil {
			t.Fatal(err)
		}
		for _, room := range []uint64{0, 10} { // nothing of the line fits, then its first ten bytes alone
			restore := fileLimit(t, uint64(info.Size())+room)
			err = w.Add(capdir.Request{Seq: 2, Phase: "crawl", URL: strings.Repeat("u", 100), Body: b})
			restore()
			if err == nil {
				t.Fatalf("with room for %d bytes: Add = nil, want an error", room)
			}
			if after := filesUnder(t, dir); !reflect.DeepEqual(after, before) {
				t.Fatalf("with room for %d bytes: a failed Add left %v, want %v", room, after, before)
			}
			if b, err = w.Body(2, nil, strings.NewReader("y")); err != nil {
				t.Fatal(err)
			}
		}
		if err := w.Add(capdir.Request{Seq: 2, Phase: "crawl", Body: b}); err != nil {
			t.Fatalf("the line after the failures: %v", err)
		}
		if d := readBack(t, dir, w); len(d.Requests) != 2 {
			t.Fatalf("%d requests read back, want 2", len(d.Requests))
		}
	})
	t.Run("sequence numbers that rise, with gaps", func(t *testing.T) {
		dir, w := started(t)
		for _, seq := range []int{1, 2, 5} {
			if err := add(w, capdir.Request{Seq: seq, Phase: "crawl"}, []byte("x")); err != nil {
				t.Fatalf("seq %d: %v", seq, err)
			}
		}
		if d := readBack(t, dir, w); len(d.Requests) != 3 {
			t.Fatalf("%d requests, want 3", len(d.Requests))
		}
	})
	t.Run("takes every phase the format lists", func(t *testing.T) {
		dir, w := started(t)
		phases := []capdir.Phase{"session", "host", "crawl", "probe", "health", "pass2"}
		for i, phase := range phases {
			if err := add(w, capdir.Request{Seq: i + 1, Phase: phase}, nil); err != nil {
				t.Fatalf("phase %s: %v", phase, err)
			}
		}
		d := readBack(t, dir, w)
		for i, phase := range phases {
			if i >= len(d.Requests) || d.Requests[i].Phase != phase {
				t.Fatalf("requests read back %+v, want one in each phase %v", d.Requests, phases)
			}
		}
	})
	crawl := func(r capdir.Request) capdir.Request { r.Phase = "crawl"; return r }
	for name, c := range map[string]struct {
		req           capdir.Request
		mention, leak string
	}{
		"a sequence number again": {crawl(capdir.Request{Seq: 2}), "", ""},
		"a header value that is not UTF-8": {
			crawl(capdir.Request{Seq: 3, RespHeaders: [][2]string{{"Server", "caf\xe9"}}}), "header", "Server",
		},
		"a reason that is not UTF-8": {crawl(capdir.Request{Seq: 3, Reason: "caf\xe9"}), "reason", "caf"},
		"a phase outside the format": {capdir.Request{Seq: 3, Phase: "pass3"}, "phase", "pass3"},
	} {
		t.Run("refuses "+name+", writing nothing", func(t *testing.T) {
			dir, w := started(t)
			if err := add(w, capdir.Request{Seq: 2, Phase: "crawl"}, []byte("x")); err != nil {
				t.Fatal(err)
			}
			before := filesUnder(t, dir)
			err := add(w, c.req, []byte("y"))
			if err == nil || !strings.Contains(err.Error(), c.mention) {
				t.Fatalf("Add = %v, want a refusal naming %q", err, c.mention)
			}
			if c.leak != "" && strings.Contains(err.Error(), c.leak) {
				t.Fatalf("Add = %v, an error that quotes %q", err, c.leak)
			}
			if after := filesUnder(t, dir); !reflect.DeepEqual(after, before) {
				t.Fatalf("a refused Add changed the directory: %v, then %v", before, after)
			}
		})
	}
	t.Run("leaves no file open", func(t *testing.T) {
		writeSample(t)
		before := testkit.OpenFiles(t)
		dir := writeSample(t)
		d, err := capdir.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := d.Body(d.Requests[0]); err != nil {
			t.Fatal(err)
		}
		if err := d.Close(); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(filepath.Join(dir, "links.jsonl")); err != nil {
			t.Fatal(err)
		}
		if _, err := capdir.Open(dir); err == nil {
			t.Fatal("Open = nil, want an error")
		}
		for fd, target := range testkit.OpenFiles(t) {
			if before[fd] != target {
				t.Errorf("%s is open after writing and reading a capture, on descriptor %s", target, fd)
			}
		}
	})
}

// alone runs t again in a child process and reports whether this is that child, which goes on with
// the test. A test that caps file sizes needs one: the go command's test log, written by the same
// process, would fail under the cap.
func alone(t *testing.T) bool {
	t.Helper()
	const child = "CAPDIR_TEST_ALONE"
	if os.Getenv(child) == t.Name() {
		return true
	}
	var run []string
	for _, level := range strings.Split(t.Name(), "/") {
		run = append(run, "^"+regexp.QuoteMeta(level)+"$")
	}
	cmd := exec.Command(os.Args[0], "-test.run="+strings.Join(run, "/"), "-test.v")
	cmd.Env = append(os.Environ(), child+"="+t.Name())
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "--- PASS: "+t.Name()+" ") {
		t.Fatalf("%s in a child process: %v\n%s", t.Name(), err, out)
	}
	return false
}

// setCur sets a resource limit's field, which is unsigned on some systems and signed on others.
func setCur[T int64 | uint64](to *T, n uint64) { *to = T(n) }

// fileLimit caps the size of every file the process writes at n bytes, until the returned function
// puts the old cap back.
func fileLimit(t *testing.T, n uint64) (restore func()) {
	t.Helper()
	var limit syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_FSIZE, &limit); err != nil {
		t.Fatal(err)
	}
	small := limit
	setCur(&small.Cur, n)
	if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &small); err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &limit); err != nil {
			t.Fatal(err)
		}
	}
}

// failingReader yields its bytes, then err.
type failingReader struct {
	data []byte
	err  error
}

func (f *failingReader) Read(p []byte) (int, error) {
	if len(f.data) == 0 {
		return 0, f.err
	}
	n := copy(p, f.data)
	f.data = f.data[n:]
	return n, nil
}

func TestBody(t *testing.T) {
	t.Run("streams the body to its file, a byte at a time, hashing it on the way", func(t *testing.T) {
		dir, w := started(t)
		data := bytes.Repeat([]byte("{\"a\": 1}\n"), 1000)
		b, err := w.Body(7, [][2]string{{"Content-Type", "application/json"}}, iotest.OneByteReader(bytes.NewReader(data)))
		want := &capdir.Body{File: "bodies/7.json", Len: len(data), SHA256: sha(data)}
		if err != nil || !reflect.DeepEqual(b, want) {
			t.Fatalf("Body = %+v, %v; want %+v", b, err, want)
		}
		if got, err := os.ReadFile(filepath.Join(dir, "bodies", "7.json")); err != nil || !bytes.Equal(got, data) {
			t.Fatalf("the file holds %d bytes (%v), want the %d streamed", len(got), err, len(data))
		}
	})
	t.Run("refuses a sequence number not above the last, writing nothing", func(t *testing.T) {
		dir, w := started(t)
		if err := add(w, capdir.Request{Seq: 2, Phase: "crawl"}, nil); err != nil {
			t.Fatal(err)
		}
		before := filesUnder(t, dir)
		for _, seq := range []int{1, 2} {
			if b, err := w.Body(seq, nil, strings.NewReader("x")); err == nil {
				t.Fatalf("Body(%d) = %+v after request 2, want a refusal", seq, b)
			}
		}
		if after := filesUnder(t, dir); !reflect.DeepEqual(after, before) {
			t.Fatalf("a refused Body left %v, want %v", after, before)
		}
	})
	t.Run("a body that cannot be read to its end leaves no file", func(t *testing.T) {
		dir, w := started(t)
		before := filesUnder(t, dir)
		boom := errors.New("connection reset")
		if b, err := w.Body(1, nil, &failingReader{[]byte("half"), boom}); !errors.Is(err, boom) {
			t.Fatalf("Body = %+v, %v; want the read error", b, err)
		}
		if after := filesUnder(t, dir); !reflect.DeepEqual(after, before) {
			t.Fatalf("a failed Body left %v, want %v", after, before)
		}
	})
	t.Run("a body that cannot be written whole leaves no file", func(t *testing.T) {
		if !alone(t) {
			return
		}
		dir, w := started(t)
		before := filesUnder(t, dir)
		restore := fileLimit(t, 10)
		b, err := w.Body(1, nil, strings.NewReader(strings.Repeat("b", 100)))
		restore()
		if err == nil {
			t.Fatalf("Body = %+v, want an error", b)
		}
		if after := filesUnder(t, dir); !reflect.DeepEqual(after, before) {
			t.Fatalf("a failed Body left %v, want %v", after, before)
		}
	})
	t.Run("refuses to overwrite a body file", func(t *testing.T) {
		dir, w := started(t)
		planted := filepath.Join(dir, "bodies", "1.json")
		if err := os.WriteFile(planted, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := w.Body(1, [][2]string{{"Content-Type", "application/json"}}, strings.NewReader("{}"))
		if data, _ := os.ReadFile(planted); err == nil || string(data) != "keep" {
			t.Fatalf("Body = %v, file %q; want a refusal and the file kept", err, data)
		}
	})
}

func TestEscapeNonUTF8(t *testing.T) {
	for in, want := range map[string]struct {
		out string
		raw bool
	}{
		"":               {"", false},
		"OK":             {"OK", false},
		`C:\temp`:        {`C:\temp`, false},
		"caf\u00e9":      {"caf\u00e9", false},
		"caf\xe9":        {`caf\xe9`, true},
		"\xff\\\x00":     {`\xff\\` + "\x00", true},
		"\xe2\x82":       {`\xe2\x82`, true},
		"ok \u00e9 \xc3": {"ok \u00e9 " + `\xc3`, true},
	} {
		if out, raw := capdir.EscapeNonUTF8(in); out != want.out || raw != want.raw {
			t.Errorf("EscapeNonUTF8(%q) = %q, %v; want %q, %v", in, out, raw, want.out, want.raw)
		}
	}
}

func TestRedactionLen(t *testing.T) {
	for in, want := range map[string]struct {
		n  int
		ok bool
	}{
		"<redacted:12>":        {12, true},
		"<redacted:0>":         {0, true},
		"":                     {0, false},
		"<redacted:012>":       {0, false},
		"<redacted:12>x":       {0, false},
		"Bearer <redacted:12>": {0, false},
	} {
		if n, ok := capdir.RedactionLen(in); n != want.n || ok != want.ok {
			t.Errorf("RedactionLen(%q) = %d, %v; want %d, %v", in, n, ok, want.n, want.ok)
		}
	}
}

// linkRules are the rules a skipped link can carry.
var linkRules = []capdir.Rule{"action", "sse", "upload", "attachment", "image", "uri", "session", "outside"}

func TestAddLink(t *testing.T) {
	t.Run("takes every action, and every rule on a skipped link", func(t *testing.T) {
		dir, w := started(t)
		var want []capdir.Link
		for _, action := range []capdir.Action{"fetched", "alias", "fragment", "external", "capped", "unfetched"} {
			want = append(want, capdir.Link{From: "/redfish/v1", Pointer: "/x", Raw: "/r", Key: "/r", Action: action})
		}
		for _, rule := range linkRules {
			want = append(want, capdir.Link{From: "/redfish/v1", Pointer: "/x", Raw: "/r", Key: "/r", Action: "skipped",
				Rule: rule})
		}
		for _, l := range want {
			if err := w.AddLink(l); err != nil {
				t.Fatalf("AddLink(%+v) = %v", l, err)
			}
		}
		if err := w.Close(endCapture()); err != nil {
			t.Fatal(err)
		}
		if got := opened(t, dir).Links; !reflect.DeepEqual(got, want) {
			t.Fatalf("links read back %+v, want %+v", got, want)
		}
	})
	dir, w := started(t)
	if err := w.AddLink(sampleLinks[0]); err != nil {
		t.Fatal(err)
	}
	skipped := sampleLinks[2]
	for name, l := range map[string]capdir.Link{
		"an unknown action":   {Action: "followed"},
		"a rule on a fetched": {Action: "fetched", Rule: "upload"},
	} {
		t.Run("refuses "+name+", writing nothing", func(t *testing.T) {
			l.From, l.Pointer, l.Raw, l.Key = skipped.From, skipped.Pointer, skipped.Raw, skipped.Key
			before := filesUnder(t, dir)
			if err := w.AddLink(l); err == nil {
				t.Error("AddLink = nil, want a refusal")
			}
			if after := filesUnder(t, dir); !reflect.DeepEqual(after, before) {
				t.Fatalf("a refused AddLink changed the directory: %v, then %v", before, after)
			}
		})
	}
}

// writeProbed is the sample with a probes.jsonl line of each outcome.
func writeProbed(t testing.TB) string {
	t.Helper()
	dir, w := started(t)
	fill(t, w)
	for _, p := range sampleProbes {
		if err := w.AddProbe(p); err != nil {
			t.Fatalf("AddProbe(%+v) = %v", p, err)
		}
	}
	if err := w.Close(endCapture()); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestAddProbe(t *testing.T) {
	t.Run("an empty probes.jsonl from the start", func(t *testing.T) {
		dir := newDir(t)
		if _, err := capdir.Create(dir, marker.Capture, startCapture()); err != nil {
			t.Fatal(err)
		}
		if data, err := os.ReadFile(filepath.Join(dir, "probes.jsonl")); err != nil || len(data) != 0 {
			t.Fatalf("probes.jsonl after Create = %q (%v), want it empty", data, err)
		}
	})
	t.Run("each line as given, in order, 0600, and read back", func(t *testing.T) {
		old := syscall.Umask(0)
		defer syscall.Umask(old)
		dir := writeProbed(t)
		want := []string{
			`{"id":"unknown-path","target":"/redfish/v1/Gone","outcome":"sent","seq":16}`,
			`{"id":"sensors-expand-1","target":"","outcome":"not-applicable"}`,
			`{"id":"root-if-none-match","target":"","outcome":"unsent"}`,
		}
		if got := lines(t, filepath.Join(dir, "probes.jsonl")); !reflect.DeepEqual(got, want) {
			t.Errorf("probes.jsonl =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
		if info, err := os.Stat(filepath.Join(dir, "probes.jsonl")); err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("probes.jsonl: %v (%v), want mode 0600", info, err)
		}
		if got, want := asJSON(t, opened(t, dir).Probes), asJSON(t, sampleProbes); got != want {
			t.Errorf("probes read back %s, want %s", got, want)
		}
	})
	dir, w := started(t)
	if err := w.AddProbe(sampleProbes[0]); err != nil {
		t.Fatal(err)
	}
	for name, p := range map[string]capdir.Probe{
		"an unknown outcome":           {ID: "x", Target: "/t", Outcome: "skipped"},
		"a sent probe without its seq": {ID: "x", Target: "/t", Outcome: "sent"},
		"an id that is not UTF-8":      {ID: "x\xff", Target: "/t", Outcome: "sent", Seq: new(3)},
	} {
		t.Run("refuses "+name+", writing nothing", func(t *testing.T) {
			before := filesUnder(t, dir)
			if err := w.AddProbe(p); err == nil {
				t.Error("AddProbe = nil, want a refusal")
			}
			if after := filesUnder(t, dir); !reflect.DeepEqual(after, before) {
				t.Fatalf("a refused AddProbe changed the directory: %v, then %v", before, after)
			}
		})
	}
}

func TestProbeErrorsQuoteNoTarget(t *testing.T) {
	const target = "/redfish/v1/BmcSays/hello"
	_, w := started(t)
	err := w.AddProbe(capdir.Probe{ID: "x", Target: target, Outcome: "not-applicable"})
	if err == nil || strings.Contains(err.Error(), "BmcSays") {
		t.Errorf("AddProbe = %v, want a refusal that does not quote the target", err)
	}
	dir := writeProbed(t)
	if err := spoilFile(dir, "probes.jsonl", `"target":"","outcome":"not-applicable"`,
		`"target":"`+target+`","outcome":"not-applicable"`); err != nil {
		t.Fatal(err)
	}
	if _, err := capdir.Open(dir); err == nil || strings.Contains(err.Error(), "BmcSays") {
		t.Errorf("Open = %v, want a refusal that does not quote the target", err)
	}
}

func filesUnder(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		data, err := os.ReadFile(p)
		out[p] = string(data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestClose(t *testing.T) {
	long := startCapture()
	long.Note = strings.Repeat("a note longer than the final capture's ", 20)
	t.Run("replaces capture.json whole", func(t *testing.T) {
		dir := newDir(t)
		w, err := capdir.Create(dir, marker.Capture, long)
		if err != nil {
			t.Fatal(err)
		}
		reader, err := os.Open(filepath.Join(dir, "capture.json"))
		if err != nil {
			t.Fatal(err)
		}
		defer reader.Close()
		if err := w.Close(startCapture()); err != nil {
			t.Fatal(err)
		}
		if old, err := io.ReadAll(reader); err != nil || strings.TrimSpace(string(old)) != asJSON(t, long) {
			t.Errorf("a reader that opened capture.json before Close read %q (%v), want the old capture whole", old, err)
		}
		if data, err := os.ReadFile(filepath.Join(dir, "capture.json")); err != nil ||
			strings.TrimSpace(string(data)) != asJSON(t, startCapture()) {
			t.Errorf("capture.json after Close = %q (%v), want the final capture alone", data, err)
		}
		wantNames := []string{marker.Name, "bodies", "capture.json", "links.jsonl", "probes.jsonl", "requests.jsonl",
			"volatile.json"}
		if got := entryNames(t, dir); !reflect.DeepEqual(got, wantNames) {
			t.Errorf("directory holds %v", got)
		}
	})
	t.Run("refuses an end not in UTC, writing nothing", func(t *testing.T) {
		dir, w := started(t)
		before := filesUnder(t, dir)
		end := endCapture()
		end.End = end.End.In(time.FixedZone("", 0))
		if err := w.Close(end); err == nil {
			t.Fatal("Close = nil, want a refusal")
		}
		if after := filesUnder(t, dir); !reflect.DeepEqual(after, before) {
			t.Fatalf("a refused Close changed the directory: %v, then %v", before, after)
		}
	})
	t.Run("leaves out a host state and session snapshots not read", func(t *testing.T) {
		dir, w := started(t)
		end := endCapture()
		end.HostState, end.Sessions = capdir.HostState{Start: map[string]string{}}, capdir.Sessions{}
		if err := w.Close(end); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(filepath.Join(dir, "capture.json"))
		if err != nil || !strings.Contains(string(data), `"hostState":{"start":{}},`) ||
			!strings.Contains(string(data), `"sessions":{},`) {
			t.Errorf("capture.json = %q (%v), want an empty start map and nothing more of either", data, err)
		}
	})
	t.Run("a cap of zeros is taken", func(t *testing.T) {
		zero := 0
		end := endCapture()
		end.Caps = append(end.Caps, capdir.Cap{Collection: "/x", Count: &zero})
		_, w := started(t)
		if err := w.Close(end); err != nil {
			t.Errorf("Close(a cap of zeros) = %v, want it taken", err)
		}
	})
	t.Run("leaves no new file when the rename fails", func(t *testing.T) {
		dir := newDir(t)
		w, err := capdir.Create(dir, marker.Capture, long)
		if err != nil {
			t.Fatal(err)
		}
		capture := filepath.Join(dir, "capture.json")
		if err := os.Remove(capture); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(capture, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(startCapture()); err == nil {
			t.Fatal("Close = nil, want an error")
		}
		wantNames := []string{marker.Name, "bodies", "capture.json", "links.jsonl", "probes.jsonl", "requests.jsonl",
			"volatile.json"}
		if got := entryNames(t, dir); !reflect.DeepEqual(got, wantNames) {
			t.Fatalf("directory holds %v", got)
		}
	})
	t.Run("keeps the old capture.json when it cannot replace it", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root writes into any directory")
		}
		dir := newDir(t)
		w, err := capdir.Create(dir, marker.Capture, long)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, 0o500); err != nil {
			t.Fatal(err)
		}
		defer os.Chmod(dir, 0o700)
		if err := w.Close(startCapture()); err == nil {
			t.Fatal("Close = nil, want an error")
		}
		if data, err := os.ReadFile(filepath.Join(dir, "capture.json")); err != nil ||
			strings.TrimSpace(string(data)) != asJSON(t, long) {
			t.Fatalf("capture.json = %q (%v), want the old capture", data, err)
		}
	})
}

func lines(t *testing.T, path string) []string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		out = append(out, sc.Text())
	}
	return out
}

// sampleHostState and sampleSessions are the sample's objects as written.
const (
	sampleHostState = `"hostState":{"start":{"/redfish/v1/Systems/1":"On"},` +
		`"end":{"/redfish/v1/Systems/1":"On","/redfish/v1/Systems/2":"Off",` +
		`"/redfish/v1/Systems/3":"Off","/redfish/v1/Systems/4":"On"},"changed":true}`
	sampleSessions = `"sessions":{"start":{"count":2,"own":true},"end":{"count":0,"own":false}}`
)

func TestOnDisk(t *testing.T) {
	dir := writeSample(t)
	data, err := os.ReadFile(filepath.Join(dir, "capture.json"))
	if err != nil {
		t.Fatal(err)
	}
	wantCapture := `{"format":1,"tool":"tyto capture 0.5.0","start":"2026-12-01T10:00:00Z","end":"2026-12-01T10:41:00Z",` +
		`"target":"bmc.example",` +
		`"platformId":"plat-x","role":"bmc","note":"","auth":"","family":"",` +
		`"tls":{"version":"TLS 1.3","cipher":"TLS_AES_128_GCM_SHA256","leafSha256":"ab","subject":"CN=bmc","issuer":"CN=ca"},` +
		sampleHostState + `,"logout":"ok",` + sampleSessions + `,` +
		`"limits":{"interval_ms":250,"timeout_ms":60000,"backoffBase_ms":5000,"backoffCap_ms":300000,"retries":3,` +
		`"errorRun":5,"maxRequests":50000,"maxRuntime_ms":7200000,"reloginWindow_ms":60000,"maxBody":67108864,"logPages":2,` +
		`"logEntries":20,"maxMembers":200,"maxLinks":500000,"maxLinkBytes":268435456,"latencyFactor":3,"pass2Delay_ms":60000,` +
		`"pass2Changes":10000,"healthFails":3,` +
		`"maxUnhealthy_ms":600000,"probeTimeout_ms":270000},"guards":{"backoff":3,"errors":2,"latency":0},` +
		`"caps":[{"collection":"/redfish/v1/Managers/1/LogServices/Log/Entries","pages":3,"entries":20,"count":40},` +
		`{"collection":"/redfish/v1/Systems/1/LogServices/SEL/Entries","pages":1,"entries":2},` +
		`{"collection":"/redfish/v1/Systems/1/LogServices/Event/Entries","pages":1,"entries":0,"count":0}],` +
		`"stop":"complete","exit":0,"probes":{"catalogue":1,"enabled":true},"pass2":"default",` +
		`"skew":{"ms":-9000,"seq":1}}`
	if got := strings.TrimSpace(string(data)); got != wantCapture {
		t.Errorf("capture.json =\n%s\nwant\n%s", got, wantCapture)
	}

	reqs := lines(t, filepath.Join(dir, "requests.jsonl"))
	if len(reqs) != len(sampleFetches()) {
		t.Fatalf("requests.jsonl has %d lines, want one per request, %d", len(reqs), len(sampleFetches()))
	}
	for i, want := range map[int]string{
		0: `{"seq":1,"phase":"crawl","method":"GET","url":"/redfish/v1","from":"",` +
			`"reqHeaders":[["X-Auth-Token","<redacted:32>"]],` +
			`"status":200,"reason":"OK",` +
			`"respHeaders":[["Content-Type","application/json; charset=UTF-8"],["Allow","GET"],["Allow","HEAD"]],` +
			`"body":{"file":"bodies/1.json","len":` + strconv.Itoa(len(rootBody)) +
			`,"sha256":"` + sha([]byte(rootBody)) + `"},` +
			`"timing_ms":{"dns":1,"connect":3,"tls":11,"ttfb":420,"total":431},"reused":false}`,
		len(reqs) - 3: `{"seq":14,"phase":"crawl","method":"POST","url":"/redfish/v1/SessionService/Sessions",` +
			`"from":"/redfish/v1","reqHeaders":[],"status":201,"reason":"","respHeaders":[],` +
			`"body":{"file":"bodies/14.bin","len":0,"sha256":"` + sha(nil) + `"},` +
			`"timing_ms":{"dns":0,"connect":0,"tls":0,"ttfb":0,"total":0},"reused":false,"resent":true}`,
		len(reqs) - 2: `{"seq":15,"phase":"crawl","method":"GET","url":"/redfish/v1/Accented","from":"/redfish/v1",` +
			`"reqHeaders":[],"status":200,"reason":"caf\\xe9 \\\\","rawReason":true,"respHeaders":[],` +
			`"body":{"file":"bodies/15.bin","len":0,"sha256":"` + sha(nil) + `"},` +
			`"timing_ms":{"dns":0,"connect":0,"tls":0,"ttfb":0,"total":0},"reused":true}`,
		len(reqs) - 1: `{"seq":16,"phase":"probe","method":"GET","url":"/redfish/v1/Gone","from":"/redfish/v1",` +
			`"reqHeaders":[],"status":0,"reason":"","respHeaders":[],` +
			`"timing_ms":{"dns":0,"connect":0,"tls":0,"ttfb":0,"total":0},"reused":false,"error":"connection reset"}`,
	} {
		if reqs[i] != want {
			t.Errorf("requests.jsonl line %d =\n%s\nwant\n%s", i+1, reqs[i], want)
		}
	}

	wantLinks := []string{
		`{"from":"/redfish/v1","pointer":"/Systems/@odata.id","raw":"/redfish/v1/Systems/",` +
			`"key":"/redfish/v1/Systems","action":"alias"}`,
		`{"from":"/redfish/v1","pointer":"/Links/0/@odata.id","raw":"https://pdu.example/x",` +
			`"key":"https://pdu.example/x","action":"external"}`,
		`{"from":"/redfish/v1/UpdateService","pointer":"/HttpPushUri","raw":"/redfish/v1/UpdateService/upload",` +
			`"key":"/redfish/v1/UpdateService/upload","action":"skipped","rule":"upload"}`,
	}
	if got := lines(t, filepath.Join(dir, "links.jsonl")); !reflect.DeepEqual(got, wantLinks) {
		t.Errorf("links.jsonl =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(wantLinks, "\n"))
	}
}

// openRefusals each spoil one line of the probed sample, one row per rule the reader holds; FuzzOpen is seeded
// from them. The decode is one strict path for every file, so its generic rules (an unknown, recased, repeated or
// missing key, a null, a value of another type) take one row each.
var openRefusals = []struct{ name, file, old, new string }{
	{"an unknown field", "capture.json", `"format":1`, `"format":1,"colour":"red"`},
	{"a capture key in another case", "capture.json", `"format":1`, `"FORMAT":1`},
	{"a capture key twice", "capture.json", `"format":1`, `"format":2,"format":1`},
	{"more after the capture", "capture.json", `"seq":1}}`, `"seq":1}} {}`},
	{"a null in the capture", "capture.json", `"note":""`, `"note":null`},
	{"no limits.retries", "capture.json", `,"retries":3`, ``},
	{"a hostState.changed without the end", "capture.json", sampleHostState, `"hostState":{"start":{},"changed":false}`},
	{"no hostState.changed", "capture.json", `,"changed":true`, ``},
	{"a start at +00:00", "capture.json", `"start":"2026-12-01T10:00:00Z"`, `"start":"2026-12-01T10:00:00+00:00"`},
	{"a logout outside its values", "capture.json", `"logout":"ok"`, `"logout":"partly"`},
	{"a pass2 of some", "capture.json", `"pass2":"default"`, `"pass2":"some"`},
	{"a skew at seq 0", "capture.json", `"seq":1}`, `"seq":0}`},
	{"a cap without its entries", "capture.json", `"pages":1,"entries":2`, `"pages":1`},
	{"a cap count that is not an integer", "capture.json", `"count":40`, `"count":"40"`},
	{"a cap with a negative count", "capture.json", `"count":40`, `"count":-40`},
	{"a cap with an empty collection", "capture.json", `"collection":"/redfish/v1/Systems/1/LogServices/SEL/Entries"`,
		`"collection":""`},
	{"a request line that is not JSON", "requests.jsonl", `{"seq":2`, `{seq:2`},
	{"two requests on a line", "requests.jsonl", `{"seq":2`, `{"seq":1}{"seq":2`},
	{"a header pair of one", "requests.jsonl", `["Server","x"]`, `["Server"]`},
	{"a seq repeated", "requests.jsonl", `{"seq":2,`, `{"seq":1,`},
	{"a seq that falls", "requests.jsonl", `{"seq":16,`, `{"seq":12,`},
	{"an unknown phase", "requests.jsonl", `"phase":"probe"`, `"phase":"P"`},
	{"a negative body length", "requests.jsonl", `"len":` + strconv.Itoa(len(rootBody)), `"len":-1`},
	{"a body decoded from a coding never decoded", "requests.jsonl", `"len":` + strconv.Itoa(len(rootBody)),
		`"len":` + strconv.Itoa(len(rootBody)) + `,"coding":"br"`},
	{"a negative timing", "requests.jsonl", `"dns":1,`, `"dns":-1,`},
	{"a body file above the directory", "requests.jsonl", `"file":"bodies/2.html"`, `"file":"../outside"`},
	{"a rawReason on a reason not escaped", "requests.jsonl", `"reason":"OK",`, `"reason":"OK","rawReason":true,`},
	{"a resend on a reused connection", "requests.jsonl", `"reused":false,"resent":true`, `"reused":true,"resent":true`},
	{"a raw header index past the headers", "requests.jsonl", `"rawHeaders":[2]`, `"rawHeaders":[4]`},
	{"a negative raw header index", "requests.jsonl", `"rawHeaders":[2]`, `"rawHeaders":[-1]`},
	{"a raw header index of a value not escaped", "requests.jsonl", `"rawHeaders":[2]`, `"rawHeaders":[0]`},
	{"a raw header value holding a lone backslash", "requests.jsonl", `caf\\x80`, `caf\\q80`},
	{"an unknown action", "links.jsonl", `"action":"alias"`, `"action":"A"`},
	{"a skipped link without its rule", "links.jsonl", `,"rule":"upload"`, ``},
	{"an unknown rule", "links.jsonl", `"rule":"upload"`, `"rule":"push"`},
	{"a rule on a link not skipped", "links.jsonl", `"action":"alias"`, `"action":"alias","rule":"uri"`},
	{"an empty id", "probes.jsonl", `"id":"unknown-path"`, `"id":""`},
	{"an unknown outcome", "probes.jsonl", `"outcome":"unsent"`, `"outcome":"skipped"`},
	{"a sent probe without its seq", "probes.jsonl", `,"seq":16`, ``},
	{"a seq on a probe unsent", "probes.jsonl", `"outcome":"unsent"`, `"outcome":"unsent","seq":17`},
	{"a sent probe with seq 0", "probes.jsonl", `"seq":16`, `"seq":0`},
	{"a target on a probe not applicable", "probes.jsonl", `"target":"","outcome":"not-applicable"`,
		`"target":"/redfish/v1/Sensors","outcome":"not-applicable"`},
	{"a sent probe without a target", "probes.jsonl", `"target":"/redfish/v1/Gone"`, `"target":""`},
}

func TestOpen(t *testing.T) {
	t.Run("without the marker, as a sanitized directory is", func(t *testing.T) {
		dir := writeSample(t)
		if err := os.Remove(filepath.Join(dir, marker.Name)); err != nil {
			t.Fatal(err)
		}
		opened(t, dir)
	})
	t.Run("a capture.json made before the member cap reads as one with no member cap", func(t *testing.T) {
		dir := writeSample(t)
		if err := spoilFile(dir, "capture.json", `,"maxMembers":200`, ``); err != nil {
			t.Fatal(err)
		}
		limits, err := json.Marshal(opened(t, dir).Capture.Limits)
		if err != nil || bytes.Contains(limits, []byte("maxMembers")) {
			t.Errorf("its limits read back as %s (%v), want no maxMembers", limits, err)
		}
		limits, err = json.Marshal(opened(t, writeSample(t)).Capture.Limits)
		if err != nil || !bytes.Contains(limits, []byte(`"maxMembers":200`)) {
			t.Errorf("a capture.json with its cap reads back as %s (%v), want maxMembers 200", limits, err)
		}
	})
	t.Run("an empty probes.jsonl is a probe phase never reached", func(t *testing.T) {
		dir := writeProbed(t)
		if err := os.WriteFile(filepath.Join(dir, "probes.jsonl"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if d := opened(t, dir); len(d.Probes) != 0 || len(d.Requests) != len(sampleFetches()) {
			t.Fatalf("read %d probes and %d requests, want none and %d", len(d.Probes), len(d.Requests), len(sampleFetches()))
		}
	})
	for _, f := range []string{"capture.json", "probes.jsonl"} {
		t.Run("refuses no "+f, func(t *testing.T) {
			dir := writeSample(t)
			if err := os.Remove(filepath.Join(dir, f)); err != nil {
				t.Fatal(err)
			}
			if d, err := capdir.Open(dir); err == nil {
				t.Fatalf("Open = %+v, want an error", d)
			}
		})
	}
	for _, r := range openRefusals {
		t.Run("refuses "+r.name, func(t *testing.T) {
			dir := writeProbed(t)
			if err := spoilFile(dir, r.file, r.old, r.new); err != nil {
				t.Fatal(err)
			}
			if d, err := capdir.Open(dir); err == nil {
				t.Fatalf("Open = %+v, want an error", d)
			}
		})
	}
	t.Run("a host state and session snapshots not read are absent", func(t *testing.T) {
		for _, c := range []struct {
			hostState, sessions string
			start               map[string]string
			sessionStart        *capdir.SessionCount
		}{
			{`"hostState":{}`, `"sessions":{}`, nil, nil},
			{`"hostState":{"start":{}}`, `"sessions":{"start":{"count":2,"own":true}}`, map[string]string{},
				&capdir.SessionCount{Count: 2, Own: true}},
		} {
			dir := writeSample(t)
			err := errors.Join(spoilFile(dir, "capture.json", sampleHostState, c.hostState),
				spoilFile(dir, "capture.json", sampleSessions, c.sessions))
			if err != nil {
				t.Fatal(err)
			}
			got := opened(t, dir).Capture
			want := capdir.Capture{HostState: capdir.HostState{Start: c.start}, Sessions: capdir.Sessions{Start: c.sessionStart}}
			if !reflect.DeepEqual(got.HostState, want.HostState) || !reflect.DeepEqual(got.Sessions, want.Sessions) {
				t.Errorf("%s, %s read as %+v, %+v; want %+v, %+v", c.hostState, c.sessions, got.HostState, got.Sessions,
					want.HostState, want.Sessions)
			}
		}
	})
	t.Run("every logout the format lists", func(t *testing.T) {
		for _, logout := range []string{"ok", "failed", "timeout", "none"} {
			dir := writeSample(t)
			if err := spoilFile(dir, "capture.json", `"logout":"ok"`, `"logout":"`+logout+`"`); err != nil {
				t.Fatal(err)
			}
			if got := opened(t, dir).Capture.Logout; got != logout {
				t.Fatalf("read logout %q, want %q", got, logout)
			}
		}
	})
	t.Run("Body refuses a request with no body", func(t *testing.T) {
		d := opened(t, writeSample(t))
		if body, err := d.Body(d.Requests[len(d.Requests)-1]); err == nil {
			t.Fatalf("Body = %q, want an error", body)
		}
	})
	for name, c := range map[string]struct {
		spoil func(dir string) error
	}{
		"a changed byte": {func(dir string) error {
			return os.WriteFile(filepath.Join(dir, "bodies", "2.html"), []byte("<html>405</html>"), 0o600)
		}},
		"a byte more": {func(dir string) error {
			return os.WriteFile(filepath.Join(dir, "bodies", "2.html"), []byte("<html>404</html>\n"), 0o600)
		}},
		"a missing file": {func(dir string) error { return os.Remove(filepath.Join(dir, "bodies", "2.html")) }},
		"a symlink out of the directory": {func(dir string) error {
			outside := filepath.Join(dir, "..", "outside")
			if err := os.WriteFile(outside, []byte("<html>404</html>"), 0o600); err != nil {
				return err
			}
			body := filepath.Join(dir, "bodies", "2.html")
			return errors.Join(os.Remove(body), os.Symlink(outside, body))
		}},
	} {
		t.Run("Body refuses "+name, func(t *testing.T) {
			dir := writeSample(t)
			if err := c.spoil(dir); err != nil {
				t.Fatal(err)
			}
			d := opened(t, dir)
			if body, err := d.Body(d.Requests[1]); err == nil {
				t.Fatalf("Body = %q, want an error", body)
			}
		})
	}
}

func spoilFile(dir, file, old, replacement string) error {
	path := filepath.Join(dir, file)
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if !strings.Contains(string(data), old) {
		return os.ErrNotExist
	}
	return os.WriteFile(path, []byte(strings.Replace(string(data), old, replacement, 1)), 0o600)
}
