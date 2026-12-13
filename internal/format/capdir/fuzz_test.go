// SPDX-License-Identifier: BSD-3-Clause

package capdir_test

import (
	"bytes"
	jsonv1 "encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/marker"
)

func FuzzRoundTrip(f *testing.F) {
	f.Add(1, "GET", "/redfish/v1", "X-Auth-Token", "<redacted:32>", "application/json",
		[]byte(rootBody), true, "/redfish/v1/Systems/", "", false, false)
	f.Add(14, "GET", "/redfish/v1/Gone", "", "", "", []byte(nil), false, "https://pdu.example/x", "a note", true, false)
	f.Add(3, "POST", "/redfish/v1/SessionService/Sessions", "", "", "", []byte(nil), false, "", "", false, true)
	f.Add(4, "POST", "/redfish/v1/SessionService/Sessions", "", "", "", []byte(nil), false, "", "", true, true)
	f.Add(math.MinInt, "GET", "/x", "Server", "x", "text/html", []byte{}, true, "", "", false, false)
	f.Add(2, "GE\xffT", "/x", "X-Bad", "\xff", "image/png", []byte{0, 1}, true, "\xfe", "\xff", false, false)
	f.Fuzz(func(t *testing.T, seq int, method, url, name, value, contentType string, body []byte, hasBody bool, raw, note string,
		reused, resent bool) {
		dir := newDir(t)
		c := startCapture()
		c.Note = note
		w, err := capdir.Create(dir, marker.Capture, c)
		if err != nil {
			if entries, readErr := os.ReadDir(dir); readErr != nil || len(entries) != 0 {
				t.Fatalf("a refused Create (%v) left %s holding %d entries (%v)", err, dir, len(entries), readErr)
			}
			if utf8.ValidString(note) {
				t.Fatalf("Create refused a valid note %q: %v", note, err)
			}
			return
		}
		if !hasBody {
			body = nil
		} else if body == nil {
			body = []byte{}
		}
		r := capdir.Request{Seq: seq, Phase: "crawl", Method: method, URL: url, ReqHeaders: [][2]string{{name, value}},
			Status: 200, RespHeaders: [][2]string{{"Content-Type", contentType}}, Reused: reused, Resent: resent}
		before := filesUnder(t, dir)
		added := add(w, r, body) == nil
		if valid := seq != math.MinInt && allUTF8(method, url, name, value, contentType) && (!reused || !resent); added != valid {
			t.Fatalf("Add accepted %v, want %v", added, valid)
		}
		if !added && !reflect.DeepEqual(filesUnder(t, dir), before) {
			t.Fatal("a refused Add wrote")
		}
		if added {
			before = filesUnder(t, dir)
			if add(w, r, body) == nil || !reflect.DeepEqual(filesUnder(t, dir), before) {
				t.Fatal("Add took the same sequence number twice, or wrote when it refused it")
			}
		}
		l := capdir.Link{From: url, Pointer: "/@odata.id", Raw: raw, Key: raw, Action: "fetched"}
		linked := w.AddLink(l) == nil
		if linked != allUTF8(url, raw) {
			t.Fatalf("AddLink accepted %v, want %v", linked, !linked)
		}
		end := endCapture()
		end.Note = note
		if err := w.Close(end); err != nil {
			t.Fatal(err)
		}
		d := opened(t, dir)
		end.Format = capdir.Format
		if got, want := asJSON(t, d.Capture), asJSON(t, end); got != want {
			t.Fatalf("capture.json =\n%s\nwant\n%s", got, want)
		}
		if linked != (len(d.Links) == 1) || linked && d.Links[0] != l {
			t.Fatalf("links %+v, want %+v", d.Links, l)
		}
		if added != (len(d.Requests) == 1) {
			t.Fatalf("%d requests read back, want the one written", len(d.Requests))
		}
		if !added {
			return
		}
		got := d.Requests[0]
		if body == nil {
			if got.Body != nil {
				t.Fatalf("a request with no body read back with %+v", got.Body)
			}
		} else if back, err := d.Body(got); err != nil || !bytes.Equal(back, body) {
			t.Fatalf("body %q, %v; want %q", back, err, body)
		}
		r.Body = got.Body
		if !reflect.DeepEqual(got, r) {
			t.Fatalf("request %+v, want %+v", got, r)
		}
	})
}

func allUTF8(s ...string) bool {
	for _, v := range s {
		if !utf8.ValidString(v) {
			return false
		}
	}
	return true
}

func FuzzOpen(f *testing.F) {
	dir := writeSample(f)
	read := func(name string) []byte {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			f.Fatal(err)
		}
		return b
	}
	capture, requests, links := read("capture.json"), read("requests.jsonl"), read("links.jsonl")
	var probes []byte
	for _, p := range sampleProbes {
		probes = append(append(probes, asJSON(f, p)...), '\n')
	}
	f.Add(capture, requests, links, probes)
	f.Add(capture, []byte{}, []byte{}, []byte{})
	// Edges TestOpen has no row for, forms taken and refusals of other shapes, then the refusals it holds.
	spoils := [][3]string{
		{"requests.jsonl", `["Server","x"]`, `["Server","x","y"]`},
		{"links.jsonl", `{"from"`, `{"from":"x","from"`},
		{"capture.json", `,"latency":0`, ``},
		{"requests.jsonl", `"reused":false,"resent":true`, `"reused":false,"resent":false`},
		{"capture.json", `"start":"2026-12-01T10:00:00Z"`, `"start":"2026-12-01T11:00:00+01:00"`},
		{"capture.json", `"count":40`, `"count":null`},
		{"capture.json", `"pages":1,"entries":2`, `"pages":-1,"entries":-2`},
		{"requests.jsonl", `"phase":"probe"`, `"phase":"host"`},
		{"links.jsonl", `"action":"alias"`, `"action":"unfetched"`},
		{"probes.jsonl", `"outcome":"unsent"`, `"outcome":"Unsent"`},
		{"probes.jsonl", `"target":"","outcome":"unsent"`, `"target":"/redfish/v1/Gone","outcome":"interrupted"`},
		{"probes.jsonl", `"target":"","outcome":"unsent"`, `"target":"","outcome":"interrupted"`},
		{"capture.json", `"format":1`, `"format":1,"runs":[{"start":"2026-12-01T10:00:00Z","gap_ms":0,"stop":"killed"},` +
			`{"start":"2026-12-01T11:00:00Z","gap_ms":5,"stop":"complete","staleLogout":["ok"]}]`},
		{"capture.json", `"format":1`, `"format":1,"runs":[{"start":"2026-12-01T10:00:00Z","gap_ms":0,"stop":"killed"}]`},
		{"capture.json", `"format":1`, `"format":1,"runs":[{"start":"2026-12-01T10:00:00Z","gap_ms":0,"stop":"killed"},` +
			`{"start":"2026-12-01T11:00:00Z","gap_ms":0,"clockBack":true,"stop":""}]`},
		{"probes.jsonl", `{"id"`, "null\n" + `{"id"`},
		{"capture.json", sampleHostState, `"hostState":{}`},
		{"capture.json", sampleSessions, `"sessions":{}`},
		{"capture.json", sampleSessions, `"sessions":{"start":{"count":2,"own":true},"end":{}}`},
	}
	for _, r := range openRefusals {
		spoils = append(spoils, [3]string{r.file, r.old, r.new})
	}
	for _, spoil := range spoils {
		in := map[string][]byte{"capture.json": capture, "requests.jsonl": requests, "links.jsonl": links,
			"probes.jsonl": probes}
		in[spoil[0]] = bytes.Replace(in[spoil[0]], []byte(spoil[1]), []byte(spoil[2]), 1)
		f.Add(in["capture.json"], in["requests.jsonl"], in["links.jsonl"], in["probes.jsonl"])
	}
	f.Fuzz(func(t *testing.T, capture, requests, links, probes []byte) {
		dir := placed(t, capture, requests, links, probes)
		d, err := capdir.Open(dir)
		if err != nil {
			return
		}
		defer d.Close()
		if d.Capture.Format != capdir.Format {
			t.Fatalf("Open took format %d", d.Capture.Format)
		}
		for _, at := range []time.Time{d.Capture.Start, d.Capture.End} {
			if at.Location() != time.UTC {
				t.Fatalf("Open took the time %v", at)
			}
		}
		if h := d.Capture.HostState; (h.Changed != nil) != (h.Start != nil && h.End != nil) {
			t.Fatalf("Open took the host state %+v", h)
		}
		for _, c := range d.Capture.Caps {
			if c.Collection == "" || c.Pages < 0 || c.Entries < 0 || c.Count != nil && *c.Count < 0 {
				t.Fatalf("Open took the cap %+v", c)
			}
		}
		for i, r := range d.Requests {
			tm := r.Timing
			rises := i == 0 || r.Seq > d.Requests[i-1].Seq
			phase := slices.Contains([]capdir.Phase{"session", "host", "crawl", "probe", "health", "pass2"}, r.Phase)
			body := r.Body == nil || r.Body.Len >= 0 && filepath.IsLocal(r.Body.File)
			if !rises || !phase || !body || min(tm.DNS, tm.Connect, tm.TLS, tm.TTFB, tm.Total) < 0 || r.Resent && r.Reused {
				t.Fatalf("Open took request %d: %+v", i+1, r)
			}
		}
		for _, l := range d.Links {
			action := slices.Contains([]capdir.Action{"fetched", "alias", "fragment", "external", "skipped", "capped",
				"unfetched"}, l.Action)
			if !action || (l.Action == "skipped") != slices.Contains(linkRules, l.Rule) || l.Action != "skipped" && l.Rule != "" {
				t.Fatalf("Open took link %+v", l)
			}
		}
		for _, p := range d.Probes {
			outcome := slices.Contains([]capdir.Outcome{"sent", "not-applicable", "unsent"}, p.Outcome)
			sent := p.Outcome == "sent"
			if !outcome || p.ID == "" || sent != (p.Seq != nil) || sent && (*p.Seq < 1 || p.Target == "") ||
				p.Outcome == "not-applicable" && p.Target != "" {
				t.Fatalf("Open took probe %+v", p)
			}
		}
		values := map[string][]any{"capture.json": {d.Capture}, "requests.jsonl": nil, "links.jsonl": nil, "probes.jsonl": nil}
		for _, r := range d.Requests {
			values["requests.jsonl"] = append(values["requests.jsonl"], r)
		}
		for _, l := range d.Links {
			values["links.jsonl"] = append(values["links.jsonl"], l)
		}
		for _, p := range d.Probes {
			values["probes.jsonl"] = append(values["probes.jsonl"], p)
		}
		given := map[string][]byte{"capture.json": capture, "requests.jsonl": requests, "links.jsonl": links,
			"probes.jsonl": probes}
		encoded := map[string][]byte{}
		for name, vs := range values {
			var lines [][]byte
			for line := range bytes.Lines(given[name]) {
				lines = append(lines, line)
			}
			if len(lines) != len(vs) {
				t.Fatalf("%s: %d values from %d lines", name, len(vs), len(lines))
			}
			for i, v := range vs {
				out := []byte(asJSON(t, v))
				strict(t, name, lines[i], out)
				encoded[name] = append(append(encoded[name], out...), '\n')
			}
		}
		again, err := capdir.Open(placed(t, encoded["capture.json"], encoded["requests.jsonl"], encoded["links.jsonl"],
			encoded["probes.jsonl"]))
		if err != nil {
			t.Fatalf("Open refused what it read, re-encoded: %v", err)
		}
		defer again.Close()
		if asJSON(t, again.Capture) != asJSON(t, d.Capture) || asJSON(t, again.Requests) != asJSON(t, d.Requests) ||
			asJSON(t, again.Links) != asJSON(t, d.Links) || asJSON(t, again.Probes) != asJSON(t, d.Probes) {
			t.Fatal("what Open read, re-encoded, reads back different")
		}
	})
}

func placed(t *testing.T, capture, requests, links, probes []byte) string {
	t.Helper()
	dir := t.TempDir()
	for name, data := range map[string][]byte{"capture.json": capture, "requests.jsonl": requests, "links.jsonl": links,
		"probes.jsonl": probes} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// strict checks an accepted input with the v1 decoder: one value, no null, no key twice in an
// object, and the same keys as the re-encoded value, every field present.
func strict(t *testing.T, name string, given, reencoded []byte) {
	t.Helper()
	dec := jsonv1.NewDecoder(bytes.NewReader(given))
	if err := oneValue(dec); err != nil {
		t.Fatalf("%s: Open accepted %q: %v", name, given, err)
	}
	if _, err := dec.Token(); err != io.EOF {
		t.Fatalf("%s: Open accepted %q, which holds more than one value", name, given)
	}
	var in, out any
	if jsonv1.Unmarshal(given, &in) != nil || jsonv1.Unmarshal(reencoded, &out) != nil {
		t.Fatalf("%s: %q or its re-encoding %q is not JSON", name, given, reencoded)
	}
	if key, ok := keysKept(in, out); !ok {
		t.Fatalf("%s: Open accepted the key %q in %q", name, key, given)
	}
	if key, ok := keysKept(out, in); !ok {
		t.Fatalf("%s: Open accepted %q without the key %q", name, given, key)
	}
}

func oneValue(dec *jsonv1.Decoder) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	switch tok {
	case nil:
		return errors.New("a null")
	case jsonv1.Delim('['):
		for dec.More() {
			if err := oneValue(dec); err != nil {
				return err
			}
		}
	case jsonv1.Delim('{'):
		seen := map[string]bool{}
		for dec.More() {
			key, err := dec.Token()
			if err != nil {
				return err
			}
			if seen[key.(string)] {
				return errors.New("a key twice: " + key.(string))
			}
			seen[key.(string)] = true
			if err := oneValue(dec); err != nil {
				return err
			}
		}
	default:
		return nil
	}
	_, err = dec.Token()
	return err
}

func keysKept(in, out any) (string, bool) {
	switch in := in.(type) {
	case map[string]any:
		o, _ := out.(map[string]any)
		for k, v := range in {
			ov, ok := o[k]
			if a, list := v.([]any); !ok && (v == false || v == "" || list && len(a) == 0) {
				continue // an optional field given empty, which the encoding leaves out
			}
			if !ok {
				return k, false
			}
			if key, ok := keysKept(v, ov); !ok {
				return key, false
			}
		}
	case []any:
		o, _ := out.([]any)
		for i := range min(len(in), len(o)) {
			if key, ok := keysKept(in[i], o[i]); !ok {
				return key, false
			}
		}
	}
	return "", true
}

func FuzzRawHeaders(f *testing.F) {
	f.Add("caf\x80 \\", `C:\temp`, "On", uint8(0), 0)
	f.Add("caf\x80 \\", `C:\temp`, "\xff\xfe", uint8(0b001_001), 0)
	f.Add("caf\xe9", "x", "", uint8(0b001), 0)
	f.Add(`a\x80\q`, `\xc3\xa9`, `\X80`, uint8(0b111), 0)
	f.Add("\x80", "", "\\", uint8(0b1000_0001), 3)
	f.Add("\x80", "", "", uint8(0b1000_1001), -1)
	f.Fuzz(func(t *testing.T, a, b, c string, mask uint8, stray int) {
		values := []string{a, b, c}
		dir, w := started(t)
		recorded := capdir.Request{Seq: 1, Phase: "crawl", ReqHeaders: [][2]string{}}
		for i, v := range values {
			if !utf8.ValidString(v) {
				v = escapeRaw(v)
				recorded.RawHeaders = append(recorded.RawHeaders, i)
			}
			recorded.RespHeaders = append(recorded.RespHeaders, [2]string{"X-Value", v})
		}
		// The reason is recorded as the last header value is.
		recorded.Reason, recorded.RawReason = recorded.RespHeaders[2][1], slices.Contains(recorded.RawHeaders, 2)
		if err := w.Add(recorded); err != nil {
			t.Fatalf("Add refused the values %q as capture records them: %v", values, err)
		}

		listed := capdir.Request{Seq: 2, Phase: "crawl", ReqHeaders: [][2]string{}}
		accept, pinned := true, true
		for i, v := range values {
			if mask&(1<<(i+3)) != 0 {
				v = escapeRaw(v)
			}
			accept = accept && utf8.ValidString(v)
			listed.RespHeaders = append(listed.RespHeaders, [2]string{"X-Value", v})
			if mask&(1<<i) == 0 {
				continue
			}
			listed.RawHeaders = append(listed.RawHeaders, i)
			raw, ok := unescapeRaw(v)
			accept = accept && ok && !utf8.Valid(raw)
			pinned = pinned && escapeRaw(string(raw)) == v
		}
		listed.Reason, listed.RawReason = listed.RespHeaders[2][1], mask&(1<<2) != 0
		if mask&0x80 != 0 {
			if stray >= 0 && stray < len(values) {
				t.Skip()
			}
			listed.RawHeaders = append(listed.RawHeaders, stray)
			accept = false
		}
		before := filesUnder(t, dir)
		err := w.Add(listed)
		switch {
		case !accept && err == nil:
			t.Fatalf("Add took the values %q listed at %v", listed.RespHeaders, listed.RawHeaders)
		case accept && pinned && err != nil:
			t.Fatalf("Add refused the values %q listed at %v: %v", listed.RespHeaders, listed.RawHeaders, err)
		case err != nil && !reflect.DeepEqual(filesUnder(t, dir), before):
			t.Fatal("a refused Add wrote")
		}
		if err := w.Close(endCapture()); err != nil {
			t.Fatal(err)
		}
		d := opened(t, dir)
		want := []capdir.Request{recorded}
		if err == nil {
			want = append(want, listed)
		}
		if !reflect.DeepEqual(d.Requests, want) {
			t.Fatalf("requests read back %+v, want %+v", d.Requests, want)
		}
		for i, h := range d.Requests[0].RespHeaders {
			back := []byte(h[1])
			if slices.Contains(d.Requests[0].RawHeaders, i) {
				back, _ = unescapeRaw(h[1])
			}
			if !bytes.Equal(back, []byte(values[i])) {
				t.Fatalf("value %d read back as %q, want %q", i, back, values[i])
			}
		}
		if reason := []byte(d.Requests[0].Reason); d.Requests[0].RawReason {
			if back, _ := unescapeRaw(string(reason)); !bytes.Equal(back, []byte(c)) {
				t.Fatalf("the reason read back as %q, want %q", back, c)
			}
		} else if string(reason) != c {
			t.Fatalf("the reason read back as %q, want %q", reason, c)
		}
	})
}

func escapeRaw(v string) string {
	var b strings.Builder
	for i := 0; i < len(v); {
		r, n := utf8.DecodeRuneInString(v[i:])
		switch {
		case r == utf8.RuneError && n == 1:
			fmt.Fprintf(&b, `\x%02x`, v[i])
		case r == '\\':
			b.WriteString(`\\`)
		default:
			b.WriteString(v[i : i+n])
		}
		i += n
	}
	return b.String()
}

func unescapeRaw(v string) ([]byte, bool) {
	var out []byte
	for i := 0; i < len(v); i++ {
		switch {
		case v[i] != '\\':
			out = append(out, v[i])
		case strings.HasPrefix(v[i:], `\\`):
			out = append(out, '\\')
			i++
		case strings.HasPrefix(v[i:], `\x`) && i+4 <= len(v):
			n, err := strconv.ParseUint(v[i+2:i+4], 16, 8)
			if err != nil {
				return nil, false
			}
			out = append(out, byte(n))
			i += 3
		default:
			return nil, false
		}
	}
	return out, true
}
