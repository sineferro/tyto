// SPDX-License-Identifier: BSD-3-Clause

package fixtures_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"

	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/format/trace"
	"github.com/sineferro/tyto/internal/identity"
	"github.com/sineferro/tyto/internal/marker"
	"github.com/sineferro/tyto/testing/fixtures"
)

// The paired form's parts, by their path in its output.
const (
	pairedCapture = "capture"
	pairedTrace   = "trace"
	pairedMetrics = "metrics.prom"
)

// account is the mockup's one account the Accounts collection links.
const account = "/redfish/v1/AccountService/Accounts/1"

// sharedValues are the planted values the exporter's labels carry: a serial, a UUID, a MAC, an address and the
// host and BMC names, each of which the trace and the capture hold too.
var sharedValues = []string{"S-PLANTED-0001", "5f1a6c3e-9b2d-4e7f-8a01-c2d3e4f5a6b7", "02:00:00:A1:B2:C3",
	"203.0.113.17", "plantedhost", "host-planted.example", "plantedbmc", "bmc-planted.example"}

// pairedLines reads the trace of a paired build with the trace reader.
func pairedLines(t *testing.T, out string) *trace.Trace {
	t.Helper()
	f, err := os.Open(filepath.Join(out, pairedTrace, trace.File))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	tr, err := trace.Read(f, trace.DefaultLimits)
	if err != nil {
		t.Fatalf("the trace does not read: %v", err)
	}
	return tr
}

// sidecar is a body's stored bytes, which must be all of it and match its hash.
func sidecar(t *testing.T, out string, b *trace.Body) []byte {
	t.Helper()
	if b.File == "" {
		return nil
	}
	data, err := os.ReadFile(filepath.Join(out, pairedTrace, b.File))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	if int64(len(data)) != b.Len || b.Stored != b.Len || b.Truncated || hex.EncodeToString(sum[:]) != b.SHA256 {
		t.Errorf("%s: %d bytes stored of %d, hash %s; want all of it, hashed", b.File, len(data), b.Len, b.SHA256)
	}
	return data
}

// heldInPaired is heldIn for the paired form: the capture's strings, the trace's lines and bodies, then the
// metrics file's lines, each named by its path in the output.
func heldInPaired(t *testing.T, out string) []held {
	t.Helper()
	all := heldIn(t, fixtures.CaptureDir, filepath.Join(out, pairedCapture))
	for i := range all {
		all[i].file = pairedCapture + "/" + all[i].file
	}
	name := pairedTrace + "/" + trace.File
	all = append(all, heldInJSONLines(t, out, name)...)
	lines, err := os.ReadFile(filepath.Join(out, name))
	if err != nil {
		t.Fatal(err)
	}
	for l := range bytes.Lines(lines) {
		var r struct{ ReqBody, RespBody *struct{ File string } }
		if err := json.Unmarshal(l, &r); err != nil {
			t.Fatal(err)
		}
		for _, b := range []*struct{ File string }{r.ReqBody, r.RespBody} {
			if b == nil || b.File == "" {
				continue
			}
			file := pairedTrace + "/" + b.File
			data, err := os.ReadFile(filepath.Join(out, file))
			if err != nil {
				t.Fatal(err)
			}
			if json.Valid(data) {
				all = append(all, heldInJSON(t, data, file, 0, "")...)
			} else {
				all = append(all, heldInText(data, file)...)
			}
		}
	}
	data, err := os.ReadFile(filepath.Join(out, pairedMetrics))
	if err != nil {
		t.Fatal(err)
	}
	return append(all, heldInText(data, pairedMetrics)...)
}

// inPart says whether an entry has a position in the part of the paired output named part.
func inPart(e fixtures.Entry, part string) bool {
	return slices.ContainsFunc(e.Positions, func(p fixtures.Position) bool {
		return p.File == part || strings.HasPrefix(p.File, part+"/")
	})
}

func TestLocalTrace(t *testing.T) {
	t.Run("T-STUB-213", func(t *testing.T) {
		plant := fixtures.Default()
		out, m := plantedBuild(t, fixtures.LocalTrace, plant)
		entries, err := os.ReadDir(out)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		if want := []string{pairedCapture, pairedMetrics, pairedTrace}; !slices.Equal(names, want) {
			t.Fatalf("the output holds %q, want %q", names, want)
		}
		if ok, err := marker.Present(os.DirFS(filepath.Join(out, pairedTrace))); err != nil || !ok {
			t.Errorf("the trace's marker: present %v (%v), want present", ok, err)
		}

		d, err := capdir.OpenCapture(filepath.Join(out, pairedCapture), capdir.DefaultTotal)
		if err != nil {
			t.Fatalf("the capture does not read: %v", err)
		}
		t.Cleanup(func() { d.Close() })
		tr := pairedLines(t, out)
		h := tr.Header
		if h.Format != trace.Format || h.Mode != "local" || h.Upstream != strings.TrimPrefix(d.Capture.Target, "https://") ||
			h.Label == "" || len(h.DownstreamSHA256) != 64 {
			t.Errorf("the trace's header is %+v, want a local trace of %s", h, d.Capture.Target)
		}
		if h.Start.Before(d.Capture.Start) || h.Start.After(d.Capture.End) {
			t.Errorf("the trace starts at %v, outside the capture's %v to %v", h.Start, d.Capture.Start, d.Capture.End)
		}
		if tr.Stop == nil || tr.Role == "" {
			t.Errorf("the trace has stop %v and role %q; want both", tr.Stop, tr.Role)
		}
		var withBody, jsonErrors, otherErrors int
		served := map[string]*trace.Line{}
		for i, l := range tr.Lines {
			if l.ReqBody != nil && len(sidecar(t, out, l.ReqBody)) > 0 {
				withBody++
			}
			if l.RespBody == nil {
				continue
			}
			body := sidecar(t, out, l.RespBody)
			if l.Status.Code >= 400 && len(body) > 0 {
				if json.Valid(body) {
					jsonErrors++
				} else {
					otherErrors++
				}
			}
			if l.Origin == "" && l.Method == "GET" {
				served[string(l.RawPath)+"?"+string(l.RawQuery)] = &tr.Lines[i]
			}
		}
		if withBody == 0 || jsonErrors == 0 || otherErrors == 0 {
			t.Errorf("%d request bodies, %d JSON and %d other error bodies; want some of each", withBody, jsonErrors,
				otherErrors)
		}
		// The client reads what the capture's crawl read of the mockup, the root first, and is answered alike.
		for i, r := range d.Requests {
			if i > 0 && r.Phase != "crawl" {
				continue // capture's own reads around the crawl
			}
			path, query, _ := strings.Cut(r.URL, "?")
			l, ok := served[strings.TrimSuffix(path, "/")+"?"+query]
			if !ok && r.Status == 404 {
				continue // what the mockup lacks, which capture asks for and the client does not
			}
			if !ok {
				t.Errorf("%s: the capture read it, the trace has no GET of it", r.URL)
				continue
			}
			var headers [][2]string
			for _, f := range l.RespHeaderList {
				headers = append(headers, [2]string{string(f.Name), string(f.Value)})
			}
			if l.Status.Code != r.Status || !slices.Equal(headers, r.RespHeaders) {
				t.Errorf("%s: answered %d %q in the trace, %d %q in the capture", r.URL, l.Status.Code, headers, r.Status,
					r.RespHeaders)
			}
			if r.Body == nil {
				continue
			}
			want, err := d.Body(r)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(sidecar(t, out, l.RespBody), want) {
				t.Errorf("%s: the trace's body is not the capture's", r.URL)
			}
		}

		data, err := os.ReadFile(filepath.Join(out, pairedMetrics))
		if err != nil {
			t.Fatal(err)
		}
		parser := expfmt.NewTextParser(model.UTF8Validation)
		families, err := parser.TextToMetricFamilies(bytes.NewReader(data))
		labelled, series := map[string]bool{}, 0
		for _, f := range families {
			for _, s := range f.GetMetric() {
				series++
				for _, l := range s.GetLabel() {
					labelled[l.GetValue()] = true
				}
			}
		}
		if err != nil || series == 0 {
			t.Fatalf("the metrics file parses to %d series (%v)", series, err)
		}

		checkEntries(t, fixtures.LocalTrace, m)
		checkManifest(t, fixtures.LocalTrace, out, m)
		for _, v := range sharedValues {
			i := slices.IndexFunc(m, func(e fixtures.Entry) bool { return e.Value == v })
			if i < 0 {
				t.Fatalf("%s: not in the manifest", v)
			}
			for _, part := range []string{pairedCapture, pairedTrace, pairedMetrics} {
				if !inPart(m[i], part) {
					t.Errorf("%s: no position in %s", v, part)
				}
			}
			if !slices.ContainsFunc(slices.Collect(maps.Keys(labelled)), func(l string) bool {
				return slices.ContainsFunc(m[i].Notations, func(n string) bool { return strings.Contains(l, n) })
			}) {
				t.Errorf("%s: no label of the metrics holds it", v)
			}
		}
		for _, e := range m {
			if inPart(e, pairedMetrics) && (!inPart(e, pairedTrace) || !inPart(e, pairedCapture)) {
				t.Errorf("%.40q is in the metrics, but not in both the trace and the capture", e.Value)
			}
			if inPart(e, pairedCapture) != inPart(e, pairedTrace) {
				t.Errorf("%.40q is in only one of the capture and the trace", e.Value)
			}
		}
		if !reflect.DeepEqual(plant, fixtures.Default()) {
			t.Error("Build changed the plant set it was given")
		}

		huge := `"` + strings.Repeat("x", 1<<20) + `"`
		for name, refused := range map[string]*fixtures.Plant{
			// The proxy cuts a role read's answer over its cap and redials, which the builder does not model.
			"a role read's answer over its cap": {Edits: []fixtures.Edit{
				fixtures.Add{Path: account, Member: "Padding", JSON: huge}}},
			"a role read's answer that closes the connection": {Edits: []fixtures.Edit{
				fixtures.Header{Path: account, Name: "Connection", Values: []string{"close"}}}},
			// Found nowhere only once all three parts are written, so what was written is removed.
			"a value that lands nowhere": {Values: []fixtures.Value{{Class: identity.Serial, Value: "S-NOWHERE-0001"}}},
			// The login's password is the builder's own text, so a planted value there could not be told apart.
			"a value the trace's own text holds": {
				Values: []fixtures.Value{{Class: identity.Secret, Value: "fixtures-password"}},
				Edits:  []fixtures.Edit{fixtures.Set{Path: chassis, Pointer: "/Name", JSON: `"fixtures-password"`}},
			},
			"a value the metrics' own text holds": {
				Values: []fixtures.Value{{Class: identity.Name, Value: "gauge"}},
				Edits:  []fixtures.Edit{fixtures.Set{Path: chassis, Pointer: "/Name", JSON: `"gauge"`}},
			},
			// The proxy records a header value as it reads it, without the whitespace around it.
			"a header edit's value wrapped in whitespace": {Edits: []fixtures.Edit{
				fixtures.Header{Path: chassis, Name: "X-Planted", Values: []string{" v "}}}},
			"an exchange's request header value wrapped in whitespace": {Exchanges: []fixtures.Exchange{{Method: "GET",
				Target: chassis, Headers: [][2]string{{"X-Planted", "v\t"}}, Status: 200}}},
			"an exchange's answer header value wrapped in whitespace": {Exchanges: []fixtures.Exchange{{Method: "GET",
				Target: chassis, Status: 200, RespHeaders: [][2]string{{"X-Planted", " v"}}}}},
			"a label the metrics would escape": {
				Values: []fixtures.Value{{Class: identity.Serial, Value: "S-QUOTED-0001"}},
				Edits:  []fixtures.Edit{fixtures.Set{Path: chassis, Pointer: "/SerialNumber", JSON: `"S-QUOTED-0001 \"x\""`}},
			},
		} {
			dir := filepath.Join(t.TempDir(), "refused")
			if _, err := fixtures.Build(mockup, dir, fixtures.LocalTrace, 1, now, refused); err == nil {
				t.Errorf("%s: built", name)
			}
			if _, err := os.Lstat(dir); !os.IsNotExist(err) {
				t.Errorf("%s: the output exists (%v)", name, err)
			}
		}

		bare := filepath.Join(t.TempDir(), "bare")
		um, err := fixtures.Build(mockup, bare, fixtures.LocalTrace, 1, now, nil)
		if err != nil || len(um) != 0 {
			t.Fatalf("unplanted: %d entries (%v), want none", len(um), err)
		}
		if role := pairedLines(t, bare).Role; role != "Administrator" {
			t.Errorf("unplanted: role %q, want the mockup's Administrator", role)
		}
		files := filesUnder(t, bare)
		for _, e := range m {
			for _, n := range e.Notations {
				for name, data := range files {
					if bytes.Contains(data, []byte(n)) || bytes.Contains(data, []byte(quoted(t, n))) {
						t.Errorf("unplanted: %s holds %.40q", name, n)
					}
				}
			}
		}
	})
}

// The trace plant puts each secret in the trace alone, at the places a local trace holds credentials, and each of
// its exchanges' identifiers where the capture has them too; the exchanges are the local trace form's only.
func TestTracePlant(t *testing.T) {
	if testing.Short() {
		t.Skip("plants two traces, about 8 s")
	}
	secrets := []string{fixtures.TracePassword, fixtures.TraceToken, fixtures.TraceBearer, fixtures.TraceCookie,
		fixtures.TraceVendor, fixtures.TraceSessionH, fixtures.TraceAuthKey, fixtures.TraceBasic}
	for _, authority := range []string{"bmc-planted.example:443", "203.0.113.17:443"} {
		t.Run(authority, func(t *testing.T) {
			out, m := plantedBuild(t, fixtures.LocalTrace, fixtures.TracePlant(authority))
			checkManifest(t, fixtures.LocalTrace, out, m)
			if h := pairedLines(t, out).Header; h.Upstream != authority {
				t.Errorf("the trace's upstream is %q, want %q", h.Upstream, authority)
			}
			for _, s := range secrets {
				i := slices.IndexFunc(m, func(e fixtures.Entry) bool { return e.Value == s })
				if i < 0 || m[i].Class != identity.Secret {
					t.Fatalf("%.40q: not a secret of the manifest", s)
				}
				if !inPart(m[i], pairedTrace) || inPart(m[i], pairedCapture) || inPart(m[i], pairedMetrics) {
					t.Errorf("%.40q: want it in the trace alone", s)
				}
			}
			// Each secret stands in each of its four notations somewhere.
			for _, s := range secrets {
				i := slices.IndexFunc(m, func(e fixtures.Entry) bool { return e.Value == s })
				if len(m[i].Notations) != 4 {
					t.Errorf("%.40q has %d notations, want 4", s, len(m[i].Notations))
				}
				for _, n := range m[i].Notations {
					if !slices.ContainsFunc(m[i].Positions, func(p fixtures.Position) bool { return p.Notation == n }) {
						t.Errorf("%.40q: the notation %q stands nowhere", s, n)
					}
				}
			}
		})
	}
	other := fixtures.Default()
	other.Exchanges = fixtures.TracePlant("bmc-planted.example").Exchanges
	if _, err := fixtures.Build(mockup, filepath.Join(t.TempDir(), "dir"), fixtures.CaptureDir, 1, now, other); err == nil {
		t.Error("a capture directory took the trace's exchanges")
	}
}
