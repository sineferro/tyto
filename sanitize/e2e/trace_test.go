// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"
	"github.com/sineferro/tyto/internal/format/trace"
	"github.com/sineferro/tyto/internal/identity"
	"github.com/sineferro/tyto/internal/marker"
	"github.com/sineferro/tyto/internal/version"
	"github.com/sineferro/tyto/sanitize"
	"github.com/sineferro/tyto/testing/fixtures"
)

// The paired build's parts, by their path under its directory, and under a paired output.
const (
	partCapture = "capture"
	partTrace   = "trace"
	partMetrics = "metrics.prom"
)

var allParts = []string{partCapture, partTrace, partMetrics}

// The upstream authority of the trace plant, as a host name and as an address.
const (
	hostAuthority = "bmc-planted.example:443"
	ipAuthority   = "203.0.113.17:443"
)

const (
	plantedMAC  = "02:00:00:A1:B2:C3"
	plantedHost = "plantedhost"
	plantedBMC  = "bmc-planted.example"
	plantedIP   = "203.0.113.17"
	sessionsURL = "/redfish/v1/SessionService/Sessions"
)

// traceSecrets are the trace plant's secrets.
var traceSecrets = []string{fixtures.TracePassword, fixtures.TraceToken, fixtures.TraceBearer, fixtures.TraceCookie,
	fixtures.TraceVendor, fixtures.TraceSessionH, fixtures.TraceAuthKey, fixtures.TraceBasic}

// secretForms is every notation of every trace secret.
func secretForms(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, s := range traceSecrets {
		n, err := identity.Notations(identity.Secret, s)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, n...)
	}
	return out
}

// tracePlanted is the local trace form of the trace plant with its upstream at authority.
func tracePlanted(t *testing.T, authority string) (string, fixtures.Manifest) {
	t.Helper()
	return built(t, "trace "+authority, "paired", func(out string) (fixtures.Manifest, error) {
		return fixtures.Build(mockup, out, fixtures.LocalTrace, 1, now, fixtures.TracePlant(authority))
	})
}

// partArgs are the flags that give sanitize part of in, and its output at the same name under out.
func partArgs(in, out, part string) []string {
	from, to := filepath.Join(in, part), filepath.Join(out, part)
	switch part {
	case partCapture:
		return []string{"--in", from, "--out", to}
	case partTrace:
		return []string{"--trace", from, "--trace-out", to}
	}
	return []string{"--metrics", from, "--metrics-out", to}
}

// pairedReport is where a run with no --report writes its report: beside the capture's output, else the trace's,
// else the metrics'.
func pairedReport(args []string) string {
	if r := flagValue(args, "--report"); r != "" {
		return r
	}
	for _, f := range []string{"--out", "--trace-out", "--metrics-out"} {
		if o := flagValue(args, f); o != "" {
			return defaultReport(o)
		}
	}
	return ""
}

// quotesTrace says whether text quotes what a trace input may hold: the default set's values, a canary, or a
// trace secret in any notation.
func quotesTrace(t *testing.T, text string) bool {
	t.Helper()
	if quotesInput(text) {
		return true
	}
	lower := strings.ToLower(text)
	return slices.ContainsFunc(secretForms(t), func(n string) bool { return strings.Contains(lower, strings.ToLower(n)) })
}

// runTraced runs tyto capture sanitize, or tyto record sanitize when no --in is given, with a trace or metrics file
// among its inputs, and holds what every such run keeps:
// each input unchanged; a refusal never quotes an input and leaves the directories of every output and of the
// report as they were; a run with outputs adds nothing beside them but its report, which is 0600 and outside
// every output, and the metrics output's marker beside it, which stands there exactly when the run exits 1; a
// capture output keeps its marker unless the run exits 0; a trace output is a
// directory at rest, 0700 with every file 0600, keeps its input's marker byte for byte whatever the exit,
// reads with the trace reader, and holds every sidecar its lines name, whole, with their length and hash.
func runTraced(t *testing.T, args ...string) ran {
	t.Helper()
	ins := map[string]map[string]entry{}
	for _, f := range []string{"--in", "--trace", "--metrics"} {
		if p := flagValue(args, f); p != "" {
			ins[p] = snapshot(t, p)
		}
	}
	report := pairedReport(args)
	var outs []string
	for _, f := range []string{"--out", "--trace-out", "--metrics-out"} {
		if p := flagValue(args, f); p != "" {
			outs = append(outs, p)
		}
	}
	parents := map[string]map[string]entry{}
	names := map[string][]string{}
	for _, p := range append(slices.Clone(outs), report) {
		if p != "" {
			parents[filepath.Dir(p)] = snapshot(t, filepath.Dir(p))
			names[filepath.Dir(p)] = entries(t, filepath.Dir(p))
		}
	}
	r := runCommand(t, args...)
	if quotesTrace(t, r.text()) {
		t.Errorf("exit %d: the run's output quotes what an input holds: %q", r.code, r.text())
	}
	for p, before := range ins {
		sameSnapshot(t, "the input "+p, before, snapshot(t, p))
	}
	if r.code != 0 && r.code != 1 {
		for dir, before := range parents {
			sameAfterRefusal(t, "the directory "+dir, before, snapshot(t, dir))
		}
		return r
	}
	allowed := append(slices.Clone(outs), report)
	if m := flagValue(args, "--metrics-out"); m != "" && r.code == 1 {
		allowed = append(allowed, m+"."+marker.Name)
	}
	for dir, before := range names {
		for _, n := range entries(t, dir) {
			if p := filepath.Join(dir, n); !slices.Contains(before, n) && !slices.Contains(allowed, p) {
				t.Errorf("exit %d: the run left %s beside its outputs", r.code, n)
			}
		}
	}
	info, err := os.Lstat(report)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
		t.Errorf("exit %d: the report %s is missing or not 0600 (%v)", r.code, report, err)
	}
	for _, o := range outs {
		if _, err := os.Lstat(o); err != nil {
			t.Errorf("exit %d: the output %s is missing (%v)", r.code, o, err)
		}
		if rel, err := filepath.Rel(o, report); err == nil && !strings.HasPrefix(rel, "..") {
			t.Errorf("the report %s is inside the output %s", report, o)
		}
	}
	// A capture's output and a metrics output lose their markers only on a clean run.
	if m := flagValue(args, "--metrics-out"); m != "" {
		_, err := os.Lstat(m + "." + marker.Name)
		if (r.code == 0) != errors.Is(err, fs.ErrNotExist) {
			t.Errorf("exit %d: the metrics output's marker: %v", r.code, err)
		}
	}
	if o := flagValue(args, "--out"); o != "" {
		_, err := os.Lstat(filepath.Join(o, marker.Name))
		if (r.code == 0) != errors.Is(err, fs.ErrNotExist) {
			t.Errorf("exit %d: the capture's output marker: %v", r.code, err)
		}
	}
	if from, to := flagValue(args, "--trace"), flagValue(args, "--trace-out"); to != "" {
		tracedAtRest(t, from, to, slices.Contains(args, "--keep-logs"))
		stampHeld(t, to, report, r.code)
	}
	return r
}

// stampHeld requires a trace output's stamp to be this run's on exit 0 and absent on any other exit: this build,
// the hash of the report, the report's rule files, and the hash of the output as it stands less the stamp.
func stampHeld(t *testing.T, out, report string, code int) {
	t.Helper()
	raw, first := stampOf(t, out)
	if code != 0 {
		if raw != nil {
			t.Errorf("exit %d: the trace output is stamped: %s", code, first)
		}
		return
	}
	var stamp struct {
		Sanitizer string     `json:"sanitizer"`
		Rules     []ruleFile `json:"rules"`
		Output    string     `json:"output"`
		Report    string     `json:"report"`
	}
	if raw == nil || json.Unmarshal(raw, &stamp) != nil {
		t.Errorf("the clean run's trace output is not stamped: %s", first)
		return
	}
	data := readFile(t, report)
	var rep wantReport
	if err := json.Unmarshal(data, &rep); err != nil {
		t.Fatal(err)
	}
	if stamp.Sanitizer != version.String() || stamp.Report != sum(string(data)) || !slices.Equal(stamp.Rules, rep.Rules) ||
		len(stamp.Rules) == 0 || stamp.Output != unstampedSum(t, out, raw) {
		t.Errorf("stamp %s; want this build, this run's report %s, its rules and the output's hash", raw, sum(string(data)))
	}
}

// unstampedSum is the hash of the trace output at dir as the report defines an output's, its marker left out and
// its header without the stamp raw.
func unstampedSum(t *testing.T, dir string, raw json.RawMessage) string {
	t.Helper()
	all := files(t, dir)
	delete(all, marker.Name)
	all[trace.File] = []byte(strings.Replace(string(all[trace.File]), `,"sanitized":`+string(raw), "", 1))
	var b strings.Builder
	for _, name := range slices.Sorted(maps.Keys(all)) {
		b.WriteString(name + "\x00" + sum(string(all[name])) + "\n")
	}
	return sum(b.String())
}

// tracedAtRest holds what a trace output is whatever its run's exit: a directory at rest with a marker of the
// sanitizer's own; every record of its input in its place, each line differing only in what a rule may change, the
// header only in its upstream, label and proxy; each stored sidecar whole, with its length and hash; and a body not
// stored, or cut short, with a zero hash.
func tracedAtRest(t *testing.T, from, to string, keepLogs bool) {
	t.Helper()
	var m struct {
		Unsanitized int    `json:"unsanitized"`
		Tool        string `json:"tool"`
	}
	if got, err := os.ReadFile(filepath.Join(to, marker.Name)); err != nil || json.Unmarshal(got, &m) != nil ||
		m.Unsanitized != 1 || !strings.HasPrefix(m.Tool, "tyto sanitize") {
		t.Errorf("the trace output's marker is %q (%v), want one of the sanitizer's own", got, err)
	}
	err := filepath.WalkDir(to, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		switch {
		case err != nil:
			return err
		case d.IsDir() && info.Mode().Perm() != 0o700, !d.IsDir() && (!info.Mode().IsRegular() || info.Mode().Perm() != 0o600):
			t.Errorf("%s: mode %v, want a directory 0700 or a file 0600", p, info.Mode())
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	tr := readTraced(t, to)
	zero := strings.Repeat("0", 64)
	for _, l := range tr.Lines {
		for _, b := range []*trace.Body{l.ReqBody, l.RespBody} {
			switch {
			case b == nil:
				continue
			case b.Reason != "" || b.Truncated:
				if b.SHA256 != zero {
					t.Errorf("line %d: a body not stored whole has the hash %.12s, want zero", l.Seq, b.SHA256)
				}
			}
			for _, pt := range b.Parts {
				if pt.File == "" && pt.SHA256 != zero {
					t.Errorf("line %d: a part not stored has the hash %.12s, want zero", l.Seq, pt.SHA256)
				}
			}
			if b.File == "" {
				continue
			}
			data, err := os.ReadFile(filepath.Join(to, b.File))
			sum := sha256.Sum256(data)
			whole := !b.Truncated && b.Stored == b.Len && hex.EncodeToString(sum[:]) == b.SHA256
			if err != nil || int64(len(data)) != b.Stored || !b.Truncated && !whole || b.Truncated && b.Stored >= b.Len {
				t.Errorf("%s: %d bytes, the line says len %d, stored %d, truncated %v, sha256 %.12s (%v)", b.File,
					len(data), b.Len, b.Stored, b.Truncated, b.SHA256, err)
			}
		}
	}
	sameRecords(t, readTraced(t, from), tr, from, to, keepLogs)
}

// ruled is a line with every field a rule may change set to its zero: what is left must come out as it went in.
func ruled(l trace.Line) string {
	l.Label, l.Method, l.Path, l.RawPath, l.RawQuery = "", "", "", "", ""
	l.ReqBytes, l.RespBytes = 0, 0
	l.ReqHeaders.ContentType, l.RespHeaders.Location, l.RespHeaders.RetryAfter = "", "", ""
	blank := func(fs []trace.Field) []trace.Field {
		out := make([]trace.Field, len(fs))
		for i, f := range fs {
			out[i].Name = f.Name
		}
		return out
	}
	l.ReqHeaderList, l.RespHeaderList, l.Trailers = blank(l.ReqHeaderList), blank(l.RespHeaderList), blank(l.Trailers)
	in := make([]trace.Interim, len(l.Interim))
	for i, x := range l.Interim {
		in[i] = trace.Interim{Status: x.Status, Headers: blank(x.Headers)}
	}
	l.Interim = in
	q := make([]trace.Param, len(l.Query))
	for i, p := range l.Query {
		if p.Value != nil {
			q[i].Value = new(trace.Text)
		}
	}
	l.Query = q
	for _, bp := range []**trace.Body{&l.ReqBody, &l.RespBody} {
		if *bp == nil {
			continue
		}
		b := **bp
		b.Len, b.Stored, b.SHA256, b.Type = 0, 0, "", ""
		parts := make([]trace.Part, len(b.Parts))
		for i, p := range b.Parts {
			parts[i] = trace.Part{Headers: blank(p.Headers), File: p.File, Reason: p.Reason}
		}
		b.Parts = parts
		*bp = &b
	}
	data, _ := json.Marshal(l)
	return string(data)
}

// answerCoding is the Content-Encoding of a line's answer, in lower case.
func answerCoding(l trace.Line) string {
	for _, h := range l.RespHeaderList {
		if strings.EqualFold(string(h.Name), "Content-Encoding") {
			return strings.ToLower(strings.TrimSpace(string(h.Value)))
		}
	}
	return ""
}

// answerType is the type a line's stored answer names, read as its coding says, up to 64 KiB; ok says it reads as a
// JSON object.
func answerType(t *testing.T, dir string, l trace.Line) (typ string, ok bool) {
	t.Helper()
	if l.RespBody == nil || l.RespBody.File == "" {
		return "", false
	}
	data := readFile(t, filepath.Join(dir, l.RespBody.File))
	if c := answerCoding(l); c != "" {
		var r io.Reader
		var err error
		switch c {
		case "gzip":
			r, err = gzip.NewReader(bytes.NewReader(data))
		case "deflate":
			if r, err = zlib.NewReader(bytes.NewReader(data)); err != nil {
				r, err = flate.NewReader(bytes.NewReader(data)), nil
			}
		default:
			return "", false
		}
		if err != nil {
			return "", false
		}
		// An entry is small, so a bomb is read no further than one runs.
		if data, err = io.ReadAll(io.LimitReader(r, 64<<10)); err != nil {
			return "", false
		}
	}
	var doc map[string]any
	if json.Unmarshal(data, &doc) != nil {
		return "", false
	}
	s, _ := doc["@odata.type"].(string)
	return s[strings.LastIndexByte(s, '.')+1:], true
}

// sameRecords requires the output to hold the input's records in their places, lines alike but for what a rule may
// change, gaps and the stop as they were, and the header alike but for its upstream, label and proxy. Without
// keepLogs, every log entry is left out, and a line left out is an entry or an untyped answer a collection names.
func sameRecords(t *testing.T, in, out *trace.Trace, from, to string, keepLogs bool) {
	t.Helper()
	kept := map[int]bool{}
	for _, l := range out.Lines {
		kept[l.Seq] = true
	}
	for _, l := range in.Lines {
		// A coded answer kept is not read again, so a bomb costs the check nothing.
		if kept[l.Seq] && (keepLogs || answerCoding(l) != "") {
			continue
		}
		typ, ok := answerType(t, from, l)
		switch entry := ok && typ == "LogEntry"; {
		case !kept[l.Seq] && (keepLogs || !ok || !entry && typ != ""):
			t.Errorf("line %d is left out, though it is no log entry the run drops", l.Seq)
		case kept[l.Seq] && entry:
			t.Errorf("line %d, a log entry, is kept", l.Seq)
		}
	}
	if inKinds, outKinds := recordKinds(t, from, kept), recordKinds(t, to, nil); !slices.Equal(inKinds, outKinds) {
		t.Errorf("records %v, want %v", outKinds, inKinds)
	}
	if hi, ho := headerRest(t, in.Header), headerRest(t, out.Header); hi != ho {
		t.Errorf("the header became %s, want %s", ho, hi)
	}
	if !slices.Equal(in.Gaps, out.Gaps) || jsonOfAny(in.Stop) != jsonOfAny(out.Stop) {
		t.Errorf("gaps %v and stop %+v, want %v and %+v", out.Gaps, out.Stop, in.Gaps, in.Stop)
	}
	ins := map[int]trace.Line{}
	for _, l := range in.Lines {
		ins[l.Seq] = l
	}
	for _, l := range out.Lines {
		if a, b := ruled(ins[l.Seq]), ruled(l); a != b {
			t.Errorf("line %d changed beyond its rules:\n%s\nwant\n%s", l.Seq, b, a)
		}
	}
}

// headerRest is a header's JSON less the members sanitize may change: its upstream, label and proxy, and the stamp
// of a clean run.
func headerRest(t *testing.T, h trace.Header) string {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(jsonOfAny(h)), &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"upstream", "label", "proxy", "sanitized"} {
		delete(m, k)
	}
	return jsonOfAny(m)
}

func jsonOfAny(v any) string {
	data, _ := json.Marshal(v)
	return string(data)
}

// readTraced reads the trace in dir with the trace reader.
func readTraced(t *testing.T, dir string) *trace.Trace {
	t.Helper()
	f, err := os.Open(filepath.Join(dir, trace.File))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	tr, err := trace.Read(f, trace.DefaultLimits)
	if err != nil {
		t.Fatalf("%s does not read: %v", dir, err)
	}
	return tr
}

// sanitizePair runs sanitize on the parts of in, each output at its name under a new directory, the report beside
// them, and requires the outputs.
func sanitizePair(t *testing.T, in string, key []byte, parts []string, extra ...string) (string, ran) {
	t.Helper()
	return sanitizePairIn(t, t.TempDir(), in, key, parts, extra...)
}

// sanitizePairIn is sanitizePair with its output under base.
func sanitizePairIn(t *testing.T, base, in string, key []byte, parts []string, extra ...string) (string, ran) {
	t.Helper()
	out := filepath.Join(base, "sanitized")
	if err := os.Mkdir(out, 0o700); err != nil {
		t.Fatal(err)
	}
	args := []string{"--key", keyFile(t, key), "--report", filepath.Join(out, "report.json")}
	for _, p := range parts {
		args = append(args, partArgs(in, out, p)...)
	}
	r := runTraced(t, append(args, extra...)...)
	if r.code != 0 && r.code != 1 {
		t.Fatalf("tyto capture sanitize exited %d, want outputs (stderr %q)", r.code, r.stderr)
	}
	return out, r
}

// tracedLine is the line of tr that sent method to target, the nth such (from 1).
func tracedLine(t *testing.T, tr *trace.Trace, method, target string, nth int) (int, trace.Line) {
	t.Helper()
	for i, l := range tr.Lines {
		sent := string(l.RawPath)
		if l.RawQuery != "" {
			sent += "?" + string(l.RawQuery)
		}
		if string(l.Method) == method && (sent == target || string(l.RawPath) == target) && l.Origin == "" {
			if nth--; nth == 0 {
				return i, l
			}
		}
	}
	t.Fatalf("no %s %s in the trace", method, target)
	return -1, trace.Line{}
}

// sideOf is a body's sidecar bytes in the trace directory dir.
func sideOf(t *testing.T, dir string, b *trace.Body) []byte {
	t.Helper()
	if b == nil || b.File == "" {
		t.Fatal("the line has no stored body")
	}
	return readFile(t, filepath.Join(dir, b.File))
}

// heldAt is the string at p in the paired output out: in a file of JSON lines, the JSON string at p's pointer on
// p's line; in a JSON file, at its pointer; in a file that is not JSON, p's line.
func heldAt(t *testing.T, out string, p fixtures.Position) string {
	t.Helper()
	data := readFile(t, filepath.Join(out, p.File))
	if p.Line > 0 {
		lines := strings.SplitAfter(string(data), "\n")
		if p.Line > len(lines) {
			t.Fatalf("%s has no line %d", p.File, p.Line)
		}
		data = []byte(lines[p.Line-1])
	}
	if p.Pointer == "" {
		return string(data)
	}
	return stringAt(t, decoded(t, data), p.Pointer)
}

// pseudonymOf is the pseudonym the identity map in dir gives value of class.
func pseudonymOf(t *testing.T, dir, class, value string) string {
	t.Helper()
	_, lines := identityMapOf(t, dir)
	return lineFor(t, lines, class, value).Pseudonym
}

// holdsFold says whether s holds sub, case aside.
func holdsFold(s, sub string) bool { return strings.Contains(strings.ToLower(s), strings.ToLower(sub)) }

// agrees requires value, planted as class, to have become the pseudonym the map in mapDir gives it in each part
// sanitized: gone from the capture's output, which holds the pseudonym; and at each of its trace and metrics
// positions, every notation gone and the pseudonym in the place of the planted one.
func agrees(t *testing.T, m fixtures.Manifest, outs map[string]string, mapDir, class, value string) {
	t.Helper()
	p := pseudonymOf(t, mapDir, class, value)
	var e fixtures.Entry
	for _, x := range m {
		if x.Value == value {
			e = x
		}
	}
	if out, ok := outs[partCapture]; ok {
		// Member names are kept as they are, and reported where they keep an original.
		all := withoutNames(t, files(t, filepath.Join(out, partCapture)))
		if !slices.ContainsFunc(slices.Collect(maps.Values(all)), func(d []byte) bool { return bytes.Contains(d, []byte(p)) }) {
			t.Errorf("%s: the capture's output does not hold its pseudonym %s", value, p)
		}
		for name, d := range all {
			for _, n := range e.Notations {
				if holdsFold(string(d), n) {
					t.Errorf("%s: the capture's %s still holds %s", value, name, n)
				}
			}
		}
	}
	seen := 0
	for _, pos := range e.Positions {
		part, _, _ := strings.Cut(pos.File, "/")
		out, ok := outs[part]
		if !ok || part == partCapture || pos.Key {
			continue
		}
		seen++
		s := heldAt(t, out, pos)
		// A body blanked whole, for the credentials it holds, holds neither, nor does a raw query's redacted value.
		blanked := strings.HasPrefix(s, "<redacted:") || pos.Pointer == "/rawQuery" && strings.Contains(s, "<redacted:")
		if pos.Notation == value && !strings.Contains(s, p) && !blanked {
			t.Errorf("%s: %s line %d %s holds %.80q, not its pseudonym %s", value, pos.File, pos.Line, pos.Pointer, s, p)
		}
		for _, n := range e.Notations {
			if holdsFold(s, n) {
				t.Errorf("%s: %s line %d %s still holds %s", value, pos.File, pos.Line, pos.Pointer, n)
			}
		}
	}
	if _, tr := outs[partTrace]; tr && seen == 0 {
		t.Errorf("%s: no position in the trace or the metrics to look at", value)
	}
}

// outsOf names one output directory for each part.
func outsOf(out string, parts ...string) map[string]string {
	o := map[string]string{}
	for _, p := range parts {
		o[p] = out
	}
	return o
}

// sameFamilies requires the metrics output to keep every metric name and label key, in order, and each label
// value: one equal to an original of the map in mapDir as that original's pseudonym, one holding no original as it
// was.
func sameFamilies(t *testing.T, mapDir, in, out string) {
	t.Helper()
	parse := func(p string) map[string]*dto.MetricFamily {
		t.Helper()
		f, err := os.Open(p)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		tp := expfmt.NewTextParser(model.UTF8Validation)
		fams, err := tp.TextToMetricFamilies(f)
		if err != nil || len(fams) == 0 {
			t.Fatalf("%s parses to %d families (%v)", p, len(fams), err)
		}
		return fams
	}
	before, after := parse(filepath.Join(in, partMetrics)), parse(filepath.Join(out, partMetrics))
	if !slices.Equal(slices.Sorted(maps.Keys(before)), slices.Sorted(maps.Keys(after))) {
		t.Fatalf("families %v, want %v", slices.Sorted(maps.Keys(after)), slices.Sorted(maps.Keys(before)))
	}
	_, lines := identityMapOf(t, mapDir)
	// Every notation of every original, so a label holding one in another notation is not taken as holding none.
	var forms []string
	for _, l := range lines {
		n, err := identity.Notations(identity.Class(l.Class), l.Original)
		if err != nil {
			n = []string{l.Original}
		}
		forms = append(forms, n...)
	}
	changed, kept := 0, 0
	holds := func(v string) bool { return slices.ContainsFunc(forms, func(f string) bool { return holdsFold(v, f) }) }
	for name, b := range before {
		a := after[name]
		if a.GetType() != b.GetType() {
			t.Errorf("%s: type %v, want %v", name, a.GetType(), b.GetType())
		}
		switch h := b.GetHelp(); {
		case holds(h) && (a.GetHelp() == h || holds(a.GetHelp())):
			t.Errorf("%s: help %q, want its originals swept", name, a.GetHelp())
		case !holds(h) && a.GetHelp() != h:
			t.Errorf("%s: help %q, want it kept as %q", name, a.GetHelp(), h)
		}
		if len(a.Metric) != len(b.Metric) {
			t.Errorf("%s: %d series, want %d", name, len(a.Metric), len(b.Metric))
			continue
		}
		for i, bm := range b.Metric {
			am := a.Metric[i]
			if jsonOfAny(am.GetGauge()) != jsonOfAny(bm.GetGauge()) || jsonOfAny(am.GetCounter()) != jsonOfAny(bm.GetCounter()) ||
				jsonOfAny(am.GetUntyped()) != jsonOfAny(bm.GetUntyped()) {
				t.Errorf("%s %d: the value changed", name, i)
			}
			if len(am.Label) != len(bm.Label) {
				t.Errorf("%s %d: %d labels, want %d", name, i, len(am.Label), len(bm.Label))
				continue
			}
			for k, bl := range bm.Label {
				al, v := am.Label[k], bl.GetValue()
				o := slices.IndexFunc(lines, func(l mapLine) bool { return strings.EqualFold(l.Original, v) })
				switch {
				case al.GetName() != bl.GetName():
					t.Errorf("%s %d: label %s, want %s", name, i, al.GetName(), bl.GetName())
				case o >= 0 && !strings.EqualFold(al.GetValue(), lines[o].Pseudonym):
					t.Errorf("%s %d: %s is %q, want the pseudonym %q", name, i, bl.GetName(), al.GetValue(), lines[o].Pseudonym)
				case o >= 0:
					changed++
				case !holds(v):
					if al.GetValue() != v {
						t.Errorf("%s %d: %s is %q, want it kept as %q", name, i, bl.GetName(), al.GetValue(), v)
					}
					kept++
				}
			}
		}
	}
	if changed == 0 || kept == 0 {
		t.Errorf("%d labels changed and %d kept; the metrics should hold both", changed, kept)
	}
}

// secretHeader says whether a header is one the proxy's secret-header list names.
func secretHeader(name string) bool {
	n := strings.ToLower(name)
	return slices.Contains([]string{"authorization", "proxy-authorization", "x-auth-token", "cookie", "set-cookie"}, n) ||
		strings.Contains(n, "token") || strings.Contains(n, "auth") || strings.Contains(n, "cookie") ||
		strings.Contains(n, "session")
}

// redaction is what a secret of n bytes becomes.
func redaction(n int) string { return "<redacted:" + strconv.Itoa(n) + ">" }

// handLine is one line of a hand-written trace, with the bytes of its bodies' sidecars.
type handLine struct {
	line      trace.Line
	req, resp []byte
	reqType   string
	respType  string
}

// handTrace writes a local trace of lines from upstream into a new directory as the proxy's writer writes one,
// marker first, each body's sidecar written whole; role and gap follow the first line, the stop the last.
func handTrace(t *testing.T, upstream string, lines []handLine, role string, gap *trace.Gap) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "hand")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	h := trace.Header{Format: trace.Format, Proxy: "tyto record test", Mode: "local", Label: "hand", Start: now,
		DownstreamSHA256: strings.Repeat("ab", 32), Upstream: upstream, Intent: "write"}
	w, err := trace.Create(dir, h, 1<<30)
	if err != nil {
		t.Fatal(err)
	}
	stored := func(file string, data []byte, typ string) *trace.Body {
		b, err := w.Put(file, data)
		if err != nil {
			t.Fatal(err)
		}
		b.Type = trace.Text(typ)
		return &b
	}
	var at float64
	for i, hl := range lines {
		l := hl.line
		l.Seq, l.T, l.Label, l.Conn = i+1, at, "hand", 1
		if l.Method == "" {
			l.Method = "GET"
		}
		if l.Status == (trace.Status{}) {
			l.Status.Code = 200
		}
		if l.Auth == "" {
			l.Auth = "none"
		}
		if hl.req != nil {
			l.ReqBody = stored("bodies/"+strconv.Itoa(l.Seq)+".req", hl.req, hl.reqType)
			l.ReqBytes = int64(len(hl.req))
		}
		if hl.resp != nil {
			l.RespBody = stored("bodies/"+strconv.Itoa(l.Seq)+".resp", hl.resp, hl.respType)
			l.RespBytes = int64(len(hl.resp))
		}
		if err := w.Add(l); err != nil {
			t.Fatal(err)
		}
		if i == 0 && role != "" {
			if err := w.Role(role); err != nil {
				t.Fatal(err)
			}
		}
		if i == 0 && gap != nil {
			if err := w.Gap(*gap); err != nil {
				t.Fatal(err)
			}
		}
		at += 0.25
	}
	if err := w.Stop(trace.Stop{T: at}); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return dir
}

// sanitizeHand runs sanitize on the trace at dir alone, with extra flags, and returns the run and its output.
func sanitizeHand(t *testing.T, dir string, key []byte, extra ...string) (ran, string) {
	t.Helper()
	parent := t.TempDir()
	out := filepath.Join(parent, "trace")
	r := runTraced(t, append([]string{"--trace", dir, "--trace-out", out, "--key", keyFile(t, key),
		"--report", filepath.Join(parent, "report.json")}, extra...)...)
	return r, out
}

// fields is a header list of name and value pairs.
func fields(pairs ...string) []trace.Field {
	var out []trace.Field
	for i := 0; i+1 < len(pairs); i += 2 {
		out = append(out, trace.Field{Name: trace.Text(pairs[i]), Value: trace.Text(pairs[i+1])})
	}
	return out
}

// jsonOf decodes a body that must be JSON.
func jsonOf(t *testing.T, data []byte) map[string]any {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("not a JSON object: %v", err)
	}
	return doc
}

// recordsOf is every record of the trace in dir after its header, in order, each as its JSON.
func recordsOf(t *testing.T, dir string) []string {
	t.Helper()
	f, err := os.Open(filepath.Join(dir, trace.File))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	rd, err := trace.NewReader(f, trace.DefaultLimits)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for {
		rec, err := rd.Record()
		if errors.Is(err, io.EOF) {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		data, _ := json.Marshal(rec)
		out = append(out, string(data))
	}
}

// answerAt is the sidecar of line seq's answer in a trace output.
func answerAt(t *testing.T, out string, seq int) []byte {
	t.Helper()
	return readFile(t, filepath.Join(out, "bodies", strconv.Itoa(seq)+".resp"))
}

// coded is a GET answered with a JSON body sent in coding.
func coded(p, coding string, data []byte) handLine {
	return handLine{line: trace.Line{RawPath: trace.Text(p), Path: trace.Text(p),
		RespHeaderList: fields("Content-Type", jsonType, "Content-Encoding", coding)}, resp: data, respType: jsonType}
}

// A request's secrets are blanked in its own answer in one pass over it, longest first: a value repeated, or one a
// redaction holds, never blanks a redaction again, so the answer grows with its own length alone.
func TestTraceOwnOnePass(t *testing.T) {
	body := `{"q": "` + strings.Repeat("q", 100) + `"}`
	_, out, _ := handled(t, []handLine{get("/redfish/v1/x", 200, jsonType, body, "X-Auth-Token", "q")})
	want := `{"` + redaction(1) + `": "` + strings.Repeat(redaction(1), 100) + `"}`
	if got := string(answerAt(t, out, 1)); got != want {
		t.Errorf("the answer is %q, want each q blanked once", got)
	}
	_, out, _ = handled(t, []handLine{get("/redfish/v1/y", 400, textType, "ab abc abcd abcde red\n",
		"X-Auth-Token", "ab", "X-Auth-Token", "abc", "X-Auth-Token", "red", "X-Auth-Token", "cde")})
	want = redaction(2) + " " + redaction(3) + " " + redaction(3) + "d " + redaction(3) + "de " + redaction(3) + "\n"
	if got := string(answerAt(t, out, 1)); got != want {
		t.Errorf("the answer is %q, want %q: the longest first, no redaction blanked again", got, want)
	}
	const tok = "Tok3nValue0123456789abcd"
	_, out, _ = handled(t, []handLine{get("/redfish/v1/z", 400, textType, "red "+tok+"\n", "X-Auth-Token", "red",
		"X-Auth-Token", tok)})
	if got, want := string(answerAt(t, out, 1)), redaction(3)+" "+redaction(len(tok))+"\n"; got != want {
		t.Errorf("the answer is %q, want %q: a redaction the token left is not blanked again", got, want)
	}
}

// Cookies are read as cookies: every pair of a Cookie, only the first pair of a Set-Cookie, never its attributes,
// and a weak value is no echoed secret;
// a challenge is not split into secrets. A session create keeps its Location, Content-Type and JSON answer.
func TestTraceCookies(t *testing.T) {
	const ck = "C00kieValue0123456789"
	member := sessionsURL + "/abc17"
	create := withHeaders(sent("POST", sessionsURL, jsonType, `{"UserName": "root", "Password": "Sup3rS3cretPw99"}`, 201,
		jsonType, `{"@odata.id": "`+member+`", "Id": "abc17", "Manufacturer": "BMC", "SessionTimeout": 3600, `+
			`"Policy": "Strict", "Root": "/"}`),
		"Set-Cookie", "SESSION="+ck+"; Path=/; Max-Age=3600; SameSite=Strict; Secure; HttpOnly", "Location", member,
		"WWW-Authenticate", `Basic realm="BMC"`)
	other := get("/redfish/v1/SessionService", 200, jsonType, `{"SessionTimeout": 3600, "Text": "timeout 3600 s", `+
		`"Mode": "Strict", "Realm": "BMC", "Root": "/", "Echo": "`+ck+`", "Pair": "theme-dark"}`,
		"Cookie", "SESSION="+ck+"; theme=theme-dark")
	_, out, tr := handled(t, []handLine{create, other})
	l := tr.Lines[0]
	var loc, typ string
	for _, f := range l.RespHeaderList {
		switch string(f.Name) {
		case "Location":
			loc = string(f.Value)
		case "Content-Type":
			typ = string(f.Value)
		}
	}
	doc := jsonOf(t, answerAt(t, out, 1))
	if typ != jsonType || doc["@odata.id"] != loc || !strings.HasPrefix(loc, sessionsURL+"/") {
		t.Errorf("Content-Type %q, Location %q, @odata.id %v: want the type kept and the two still one path", typ, loc,
			doc["@odata.id"])
	}
	if doc["Manufacturer"] != "BMC" || doc["SessionTimeout"] != float64(3600) || doc["Policy"] != "Strict" ||
		doc["Root"] != "/" {
		t.Errorf("its own answer is %v: want what the cookie's attributes and the challenge's realm hold kept", doc)
	}
	again := jsonOf(t, answerAt(t, out, 2))
	for k, v := range map[string]any{"SessionTimeout": float64(3600), "Text": "timeout 3600 s", "Mode": "Strict",
		"Realm": "BMC", "Root": "/"} {
		if again[k] != v {
			t.Errorf("another answer's %s is %v, want %v", k, again[k], v)
		}
	}
	if again["Echo"] != redaction(len(ck)) || again["Pair"] != "theme-dark" {
		t.Errorf("another answer's echoes are %v and %v: want the strong cookie value blanked, the weak one kept",
			again["Echo"], again["Pair"])
	}
}

// A request's secret, weak or strong, is blanked anywhere in its own answer: in a JSON string as decoded, in a
// member name, inside a number, touching letters, in another case, and in each notation the sweep knows; the answer
// stays JSON. In another answer only a whole string or header value is blanked.
func TestTraceOwnAnswer(t *testing.T) {
	const tok = "Tok3nValue0123456789abcd"
	pw := `ca"l\vin é`
	forms, err := identity.Notations(identity.Secret, pw)
	if err != nil {
		t.Fatal(err)
	}
	q := strconv.Quote
	resp := `{"Message": ` + q("bad password "+pw+" given") + `, "Esc": ` + q("raw "+forms[1]+".") + `, "Pct": ` +
		q("p="+forms[2]+"&") + `, "B64": ` + q("x "+forms[3]+" y") + `, "A": "prefix` + tok + `", "B": "` + tok +
		`suffix", "C": "id` + strings.ToUpper(tok) + `", ` + q("n-"+tok) + `: 1}`
	login := sent("POST", sessionsURL, jsonType, `{"UserName": "root", "Password": `+q(pw)+`}`, 400, jsonType, resp)
	login.line.ReqHeaderList = fields("X-Auth-Token", tok)
	login = withHeaders(login, "X-Echo", "t="+tok+"x", "X-Pct", forms[2])
	elsewhere := get("/redfish/v1/Other", 200, jsonType, `{"A": "prefix`+tok+`", "M": `+q("bad password "+pw+" given")+`}`)
	r, out, tr := handled(t, []handLine{login, elsewhere})
	own := answerAt(t, out, 1)
	if !json.Valid(own) {
		t.Fatalf("its own answer is no longer JSON: %q", own)
	}
	heads := tr.Lines[0].RespHeaderList
	for _, s := range append(texts(own), string(heads[1].Value), string(heads[2].Value)) {
		for _, f := range append(forms, tok) {
			if holdsFold(s, f) {
				t.Errorf("its own answer holds %q in %q", f, s)
			}
		}
	}
	doc := jsonOf(t, answerAt(t, out, 2))
	left := strings.Contains(doc["A"].(string), tok)
	if doc["M"] != "bad password "+pw+" given" {
		t.Errorf("another answer's prose is %q, want the weak secret kept there and listed", doc["M"])
	}
	any := func(reportFinding) bool { return true }
	if left && (r.code != 1 || !findingIn(reportAt(t, out), "trace/bodies/2.resp", any)) {
		t.Errorf("exit %d: another answer keeps the token touching letters with no finding", r.code)
	}
}

// A value that is a secret and an identifier at once is swept everywhere, as a strong secret is: in paths, @odata.id,
// prose and in any case. A weak secret that is no identifier is blanked only whole elsewhere.
func TestTraceSecretIdentifier(t *testing.T) {
	mapDir := filepath.Join(t.TempDir(), "map")
	_, out, _ := handled(t, []handLine{
		sent("POST", sessionsURL, jsonType, `{"UserName": "opsadmin", "Password": "opsadmin"}`, 201, jsonType,
			`{"UserName": "opsadmin"}`),
		sent("PATCH", accountsURL+"/7", jsonType, `{"Password": "hunter-two"}`, 200, jsonType, `{}`),
		get(accountsURL+"/opsadmin", 200, jsonType, `{"@odata.id": "`+accountsURL+`/opsadmin", "UserName": "opsadmin", `+
			`"Description": "user opsadmin logged in with hunter-two", "Other": "OPSADMIN"}`),
	}, "--emit-map", mapDir)
	for name, data := range files(t, out) {
		if holdsFold(string(data), "opsadmin") {
			t.Errorf("%s holds the secret that is an account", name)
		}
	}
	nowhere(t, mapDir, []string{"opsadmin", "hunter-two"})
	doc := jsonOf(t, answerAt(t, out, 3))
	if d, _ := doc["Description"].(string); !strings.HasSuffix(d, " with hunter-two") {
		t.Errorf("the prose is %q: want a weak secret that is no identifier kept there", d)
	}
}

// A body that is not JSON is swept as text and given the not-json notice, a small error page aside; a body not
// text is swept as its bytes.
func TestTraceNotJSON(t *testing.T) {
	binary := []byte("\x89PNG\r\n\x1a\n\x00\xff\xfe" + fieldSN)
	carried := fieldMap(t)
	r, out, _ := handled(t, []handLine{
		get("/redfish/v1/Text", 200, textType, "plain text\n"),
		get("/redfish/v1/Missing", 404, textType, "not found\n"),
		sent("POST", "/redfish/v1/Thing", "application/x-www-form-urlencoded", "a=b", 200, jsonType, `{}`),
		get("/redfish/v1/Json", 200, jsonType, `{"Name": "x"}`),
		{line: trace.Line{RawPath: "/redfish/v1/Image", Path: "/redfish/v1/Image", RespHeaderList: fields("Content-Type",
			"image/png")}, resp: binary, respType: "image/png"},
	}, "--map-in", carried)
	rep := reportAt(t, out)
	for file, want := range map[string]bool{"trace/bodies/1.resp": true, "trace/bodies/2.resp": false,
		"trace/bodies/3.req": true, "trace/bodies/4.resp": false, "trace/bodies/5.resp": true} {
		if got := noticed(rep, file, "not-json"); got != want {
			t.Errorf("%s: not-json notice %v, want %v", file, got, want)
		}
	}
	if r.code != 1 {
		t.Errorf("exit %d, want 1 for the notices", r.code)
	}
	want := bytes.Replace(binary, []byte(fieldSN), []byte(pseudonymOf(t, carried, "serial", fieldSN)), 1)
	if got := answerAt(t, out, 5); !bytes.Equal(got, want) {
		t.Errorf("a body that is not text became %q, want %q", got, want)
	}
}

// Every value of the raw query is redacted but the Redfish query parameters', as the proxy records a query; so is a
// query a raw path carries, and the value of a recorded parameter that is not a Redfish one.
func TestTraceRawQuery(t *testing.T) {
	l := get("/redfish/v1/Systems", 200, jsonType, `{}`)
	l.line.RawPath = "/redfish/v1/Systems?password=P4thSecret"
	l.line.RawQuery = "token=abc123&$select=Name&$filter=Id%20eq%201&$top=2&only"
	l.line.Query = []trace.Param{{Name: "token", Value: ptrText("abc123")}, {Name: "$select", Value: ptrText("Name")}}
	_, _, tr := handled(t, []handLine{l})
	o := tr.Lines[0]
	want := "token=" + redaction(6) + "&$select=Name&$filter=" + redaction(len("Id%20eq%201")) + "&$top=2&only"
	if string(o.RawQuery) != want {
		t.Errorf("rawQuery %q, want %q", o.RawQuery, want)
	}
	if want := "/redfish/v1/Systems?password=" + redaction(10); string(o.RawPath) != want {
		t.Errorf("rawPath %q, want %q", o.RawPath, want)
	}
	if v := o.Query[0].Value; v == nil || string(*v) != redaction(6) {
		t.Errorf("a recorded value of another parameter is %v, want it redacted", v)
	}
	if v := o.Query[1].Value; v == nil || string(*v) != "Name" {
		t.Errorf("$select's value is %v, want it kept", v)
	}
}

func ptrText(s string) *trace.Text { v := trace.Text(s); return &v }

// A form or multipart body is read for credentials, which are then blanked where they echo; a form to the session
// service is still blanked whole and noticed. A field no credential name names is not collected.
func TestTraceFormCredentials(t *testing.T) {
	form := "UserName=formuser1&Password=F0rmPw9x&Note=keepme1"
	part := "--b\r\nContent-Disposition: form-data; name=\"Params\"\r\nContent-Type: application/json\r\n\r\n" +
		`{"Password": "Mult1partPw9", "UserName": "mpuser1"}` + "\r\n--b--\r\n"
	r, out, _ := handled(t, []handLine{
		sent("POST", sessionsURL, "application/x-www-form-urlencoded", form, 400, "", ""),
		sent("POST", accountsURL, "multipart/form-data; boundary=b", part, 400, "", ""),
		get("/redfish/v1/Echo", 200, jsonType, `{"A": "F0rmPw9x", "B": "Mult1partPw9", "C": "keepme1"}`),
	})
	if got := string(readFile(t, filepath.Join(out, "bodies/1.req"))); got != redaction(len(form)) {
		t.Errorf("the form login is %q, want it blanked whole", got)
	}
	doc := jsonOf(t, answerAt(t, out, 3))
	if doc["A"] != redaction(8) || doc["B"] != redaction(12) || doc["C"] != "keepme1" {
		t.Errorf("the echoes are %v: want the form's and the part's passwords blanked, the note kept", doc)
	}
	if !noticed(reportAt(t, out), "trace/bodies/1.req", "not-json") || r.code != 1 {
		t.Errorf("exit %d: the form login has no not-json notice", r.code)
	}
}

// Every string of every written line is swept or scanned: an uncollected shape anywhere in a line is replaced or
// reported, the method among them; a clean line's hashes report nothing.
func TestTraceEveryLeaf(t *testing.T) {
	const mac = "aa:bb:cc:12:34:56"
	dashed := mac
	upload := func(hs []trace.Field) *trace.Body {
		return &trace.Body{Len: 9, SHA256: zeroHash, Type: "multipart/form-data", Reason: trace.ReasonUpload,
			Parts: []trace.Part{{Headers: hs, Len: 4, SHA256: zeroHash, Reason: trace.ReasonUpload}}}
	}
	for name, l := range map[string]trace.Line{
		"request header":  {ReqHeaderList: fields("X-Client", mac)},
		"interim header":  {Interim: []trace.Interim{{Status: 103, Headers: fields("X-Early", mac)}}},
		"trailer":         {Trailers: fields("X-Tail", mac)},
		"query value":     {Query: []trace.Param{{Name: "$select", Value: ptrText(mac)}}},
		"query name":      {Query: []trace.Param{{Name: trace.Text(mac)}}},
		"location":        {RespHeaders: trace.RespFlags{Location: trace.Text("/x/" + mac)}},
		"retry after":     {RespHeaders: trace.RespFlags{RetryAfter: trace.Text(mac)}},
		"content type":    {ReqHeaders: trace.ReqFlags{ContentType: trace.Text("text/plain; boundary=" + mac)}},
		"header name":     {ReqHeaderList: fields(dashed, "v")},
		"method":          {Method: trace.Text(mac)},
		"part header":     {Method: "POST", ReqBody: upload(fields("X-Note", mac))},
		"part header key": {Method: "POST", ReqBody: upload(fields(dashed, "v"))},
	} {
		l.RawPath, l.Path = "/redfish/v1", "/redfish/v1"
		r, out := sanitizeHand(t, handTrace(t, handHost, []handLine{{line: l}}, "", nil), testKey)
		d := string(readFile(t, filepath.Join(out, trace.File)))
		left := strings.Contains(d, mac) || strings.Contains(d, dashed)
		any := func(reportFinding) bool { return true }
		if left && (r.code != 1 || !findingIn(reportAt(t, out), "trace/trace.jsonl", any)) {
			t.Errorf("%s: exit %d, a MAC left with no finding at the trace's lines", name, r.code)
		}
	}
	carried := fieldMap(t)
	serial := pseudonymOf(t, carried, "serial", fieldSN)
	l := get("/redfish/v1/Systems", 200, jsonType, `{"Name": "x"}`)
	l.line.Method = fieldSN
	dir := handTrace(t, handHost, []handLine{l}, "", nil)
	rewriteLine(t, dir, 1, func(b []byte) []byte {
		return bytes.Replace(b, []byte(`"proxy":"tyto record test"`), []byte(`"proxy":"tyto `+fieldSN+`"`), 1)
	})
	r, out := sanitizeHand(t, dir, testKey, "--map-in", carried)
	tr := readTraced(t, out)
	if string(tr.Lines[0].Method) != serial || tr.Header.Proxy != "tyto "+serial {
		t.Errorf("method %q, proxy %q: want the serial swept from both", tr.Lines[0].Method, tr.Header.Proxy)
	}
	if r.code != 0 || len(reportAt(t, out).Findings) != 0 {
		t.Errorf("exit %d, findings %+v: a clean line's hashes are no findings", r.code, reportAt(t, out).Findings)
	}
}

// A sidecar past what a streamed write holds waiting for the disk is sanitized whole.
func TestTraceLargeSidecar(t *testing.T) {
	var b bytes.Buffer
	b.WriteString(`{"Members": [`)
	for b.Len() < 16<<20 {
		b.WriteString(`{"@odata.id": "/redfish/v1/Chassis/1/Sensors/12", "Reading": 1234}, `)
	}
	b.WriteString(`{}]}`)
	r, out, _ := handled(t, []handLine{get("/redfish/v1/Chassis/1/Sensors", 200, jsonType, b.String())})
	if got := answerAt(t, out, 1); r.code != 0 || !bytes.Equal(got, b.Bytes()) {
		t.Errorf("exit %d (%q), %d bytes written of %d", r.code, r.stderr, len(got), b.Len())
	}
}

// The report and the output are the same bytes run after run.
func TestTraceDeterministic(t *testing.T) {
	var ls []handLine
	for i := range 6 {
		d := strconv.Itoa(i)
		l := get("/redfish/v1/x", 200, textType, "mac aa:bb:cc:00:11:3"+d+" and bob@corp.example\n", "X-M",
			"aa:bb:cc:00:11:2"+d)
		l.line.RawQuery = "$select=aa:bb:cc:00:11:22"
		ls = append(ls, l)
	}
	seen, traces := map[string]bool{}, map[string]bool{}
	for range 15 {
		_, out := sanitizeHand(t, handTrace(t, handHost, ls, "", nil), testKey)
		seen[string(readFile(t, filepath.Join(filepath.Dir(out), "report.json")))] = true
		traces[string(readFile(t, filepath.Join(out, trace.File)))] = true
	}
	if len(seen) != 1 || len(traces) != 1 {
		t.Errorf("%d distinct reports and %d distinct traces over 15 runs, want 1 each", len(seen), len(traces))
	}
}

// A run with a capture and a trace reports the trace's review list, counts and bytes with the capture's.
func TestTraceCombinedReport(t *testing.T) {
	in := small(t, nil, jsonAt(sys, `{"Name": "plain"}`))
	lines := func(note string) []handLine {
		return []handLine{
			sent("POST", sessionsURL, jsonType, `{"UserName": "root", "Password": "calvinpw"}`, 201, jsonType, `{}`),
			get("/redfish/v1/Thing", 200, jsonType, `{"Description": "password calvinpw was used", "Note": "`+note+`"}`,
				"X-Auth-Token", "abcdef"),
		}
	}
	run := func(note string) wantReport {
		parent := t.TempDir()
		r := runTraced(t, "--in", in, "--out", filepath.Join(parent, "capture"), "--trace",
			handTrace(t, handHost, lines(note), "", nil), "--trace-out", filepath.Join(parent, "trace"),
			"--key", keyFile(t, testKey), "--report", filepath.Join(parent, "report.json"))
		if r.code != 0 && r.code != 1 {
			t.Fatalf("exit %d (%q)", r.code, r.stderr)
		}
		var rep wantReport
		if err := json.Unmarshal(readFile(t, filepath.Join(parent, "report.json")), &rep); err != nil {
			t.Fatal(err)
		}
		return rep
	}
	a, b, c := run("one"), run("two"), run("one")
	if !slices.ContainsFunc(a.Review, func(r reviewLine) bool { return r.File == "trace/bodies/2.resp" }) {
		t.Errorf("the review list %v lacks the trace's prose", a.Review)
	}
	if a.Counts.Redacted < 1 {
		t.Errorf("counts.redacted is %d, want the trace's redactions counted", a.Counts.Redacted)
	}
	if a.OutputSHA256 == b.OutputSHA256 || a.OutputSHA256 != c.OutputSHA256 {
		t.Errorf("outputSha256 %s, %s, %s: want it to follow the trace's output, and only it", a.OutputSHA256,
			b.OutputSHA256, c.OutputSHA256)
	}
}

// Only a string becomes a secret: a credential-named number is blanked in place and not collected. A secret
// string of digits is swept everywhere, a JSON number equal to it included.
func TestTraceNumericSecrets(t *testing.T) {
	_, out, _ := handled(t, []handLine{
		sent("PATCH", accountsURL+"/2", jsonType, `{"Password": 12345678}`, 200, jsonType, `{}`),
		sent("PATCH", accountsURL+"/3", jsonType, `{"Password": "87654321"}`, 200, jsonType, `{}`),
		get("/redfish/v1/Numbers", 200, jsonType, `{"A": 12345678, "B": 87654321, "C": "id 87654321 here"}`),
	})
	if got := jsonOf(t, readFile(t, filepath.Join(out, "bodies/1.req")))["Password"]; got != redaction(8) {
		t.Errorf("a numeric password is %v, want it blanked in place", got)
	}
	doc := jsonOf(t, answerAt(t, out, 3))
	if doc["A"] != float64(12345678) {
		t.Errorf("a number equal to a numeric password is %v: want it kept, the number never collected", doc["A"])
	}
	if doc["B"] != redaction(8) || doc["C"] != "id "+redaction(8)+" here" {
		t.Errorf("the string secret of digits is left as %v and %v", doc["B"], doc["C"])
	}
}

// A carried map whose account a new run finds as a password is no mismatch: the value is a secret, blanked, and
// left out of the new map.
func TestTraceCarriedSecret(t *testing.T) {
	login := func(user, pw, resp string) handLine {
		return sent("POST", sessionsURL, jsonType, `{"UserName": "`+user+`", "Password": "`+pw+`"}`, 201, jsonType, resp)
	}
	first := handTrace(t, handHost, []handLine{login("first-user1", "Sup3rS3cretPw99", `{}`),
		login("svc-account9", "Sup3rS3cretPw99", `{}`), login("third-user3", "Sup3rS3cretPw99", `{}`)}, "", nil)
	carried := filepath.Join(t.TempDir(), "map")
	if r, _ := sanitizeHand(t, first, testKey, "--emit-map", carried); r.code != 0 && r.code != 1 {
		t.Fatalf("the first run: exit %d (%q)", r.code, r.stderr)
	}
	second := handTrace(t, handHost, []handLine{login("third-user3", "svc-account9",
		`{"UserName": "third-user3", "Other": "first-user1 svc-account9"}`)}, "", nil)
	next := filepath.Join(t.TempDir(), "map")
	r, out := sanitizeHand(t, second, testKey, "--map-in", carried, "--emit-map", next)
	if r.code != 0 && r.code != 1 {
		t.Fatalf("exit %d (%q), want the carried account taken as the secret it now is", r.code, r.stderr)
	}
	nowhere(t, out, []string{"svc-account9"}, filepath.Join(next, identityMapFile))
	if doc := jsonOf(t, answerAt(t, out, 1)); strings.Contains(doc["Other"].(string), "first-user1") {
		t.Errorf("the carried account is left in %q", doc["Other"])
	}
}

// --emit-map stands outside every input and output: inside one it is refused, in the fixed words, and nothing is
// written.
func TestTraceEmitMapPlaced(t *testing.T) {
	const why = "--emit-map must be a new path outside the inputs, the outputs and the report"
	for _, where := range []string{"trace-out", "trace", "metrics-out", "metrics", "out", "trace-out beside a capture"} {
		parent := t.TempDir()
		dir := plainTrace(t)
		prom := writeTemp(t, partMetrics, "# TYPE x gauge\nx 1\n")
		in := small(t, nil, jsonAt(sys, `{"Name": "plain"}`))
		paths := map[string]string{"trace-out": filepath.Join(parent, "trace"), "trace": dir, "metrics": prom,
			"metrics-out": filepath.Join(parent, "m.prom"), "out": filepath.Join(parent, "capture")}
		combined := where == "out" || where == "trace-out beside a capture"
		where, _, _ = strings.Cut(where, " ")
		m := filepath.Join(paths[where], "map")
		if where == "metrics" || where == "metrics-out" {
			m = paths[where] + "/map"
		}
		args := []string{"--trace", dir, "--trace-out", paths["trace-out"], "--metrics", prom, "--metrics-out",
			paths["metrics-out"], "--key", keyFile(t, testKey), "--report", filepath.Join(parent, "report.json"),
			"--emit-map", m}
		if combined {
			args = append(args, "--in", in, "--out", paths["out"])
		}
		r := runTraced(t, args...)
		if r.code != 2 || !strings.Contains(r.stderr, why) {
			t.Errorf("--emit-map inside --%s: exit %d (%q), want 2 with %q", where, r.code, r.stderr, why)
		}
		if _, err := os.Lstat(m); err == nil {
			t.Errorf("--emit-map inside --%s was made", where)
		}
	}
}

// A request's weak secret is blanked in its own answer's trailers and interim headers; in another answer's, prose
// keeps it.
func TestTraceOwnHeaders(t *testing.T) {
	own := sent("POST", sessionsURL, jsonType, `{"UserName": "root", "Password": "calvinx"}`, 400, jsonType, `{}`)
	own.line.Trailers = fields("X-Tail", "pw calvinx")
	own.line.Interim = []trace.Interim{{Status: 103, Headers: fields("X-Early", "pw calvinx")}}
	other := get("/redfish/v1/Other", 200, jsonType, `{}`)
	other.line.Trailers = fields("X-Tail", "pw calvinx")
	other.line.Interim = []trace.Interim{{Status: 103, Headers: fields("X-Early", "pw calvinx")}}
	parts := func() *trace.Body {
		return &trace.Body{Len: 9, SHA256: zeroHash, Type: "multipart/mixed; boundary=b", Reason: trace.ReasonSize,
			Parts: []trace.Part{{Headers: fields("X-Part", "pw calvinx"), Len: 1, SHA256: zeroHash, Reason: trace.ReasonSize}}}
	}
	own.line.RespBody, other.line.RespBody = parts(), parts()
	own.resp, other.resp = nil, nil
	_, _, tr := handled(t, []handLine{own, other})
	want := "pw " + redaction(7)
	a, b := string(tr.Lines[0].Trailers[0].Value), string(tr.Lines[0].Interim[0].Headers[0].Value)
	if a != want || b != want {
		t.Errorf("its own trailer %q and interim header %q, want %q", a, b, want)
	}
	a, b = string(tr.Lines[1].Trailers[0].Value), string(tr.Lines[1].Interim[0].Headers[0].Value)
	if a != "pw calvinx" || b != "pw calvinx" {
		t.Errorf("another answer's trailer %q and interim header %q, want the prose kept", a, b)
	}
	a, b = string(tr.Lines[0].RespBody.Parts[0].Headers[0].Value), string(tr.Lines[1].RespBody.Parts[0].Headers[0].Value)
	if a != want || b != "pw calvinx" {
		t.Errorf("an answer part's header %q of its own and %q of another, want %q and the prose kept", a, b, want)
	}
}

// Coded bodies are read as the capture's are: gzip, x-gzip and deflate, each way, decoded, swept and coded again;
// one with nothing to sweep is left byte for byte. Another coding, a stream cut short and one past the cap are left
// as they were with an encoded notice.
func TestTraceCodedBodies(t *testing.T) {
	carried := fieldMap(t)
	serial := pseudonymOf(t, carried, "serial", fieldSN)
	body := []byte(`{"Note": "unit ` + fieldSN + ` here", "Pad": "` + strings.Repeat("the quick brown fox ", 40) + `"}`)
	clean := []byte(`{"Note": "nothing here", "Pad": "` + strings.Repeat("jumps over the lazy dog ", 40) + `"}`)
	cut := gzipped(t, body, "")
	cut = cut[:len(cut)-4]
	cases := []struct {
		name, coding, read string
		data               []byte
		swept              bool
	}{
		{"gzip", "gzip", "gzip", gzipped(t, body, ""), true},
		{"x-gzip", "x-gzip", "gzip", gzipped(t, body, ""), true},
		{"deflate", "deflate", "deflate", zlibbed(t, body), true},
		{"gzip with nothing to sweep", "gzip", "gzip", gzipped(t, clean, ""), false},
		{"br", "br", "", gzipped(t, body, ""), false},
		{"gzip cut short", "gzip", "", cut, false},
		{"br over plain text", "br", "", body, false},
	}
	var ls []handLine
	for i, c := range cases {
		ls = append(ls, coded("/redfish/v1/Thing/"+strconv.Itoa(i), c.coding, c.data))
	}
	req := sent("POST", "/redfish/v1/Thing", jsonType, "", 200, jsonType, `{}`)
	req.req = gzipped(t, []byte(`{"Password": "Sup3rS3cretPw99", "Note": "`+fieldSN+`"}`), "")
	req.line.ReqHeaderList = fields("Content-Type", jsonType, "Content-Encoding", "gzip")
	ls = append(ls, req)
	r, out := sanitizeHand(t, handTrace(t, handHost, ls, "", nil), testKey, "--map-in", carried)
	if r.code != 1 {
		t.Errorf("exit %d (%q), want 1 for the encoded notices", r.code, r.stderr)
	}
	rep := reportAt(t, out)
	for i, c := range cases {
		got := answerAt(t, out, i+1)
		file := "trace/bodies/" + strconv.Itoa(i+1) + ".resp"
		switch {
		case c.read == "":
			if !bytes.Equal(got, c.data) || !noticed(rep, file, "encoded") {
				t.Errorf("%s: changed %v, notice %v; want it left as it was, noticed", c.name, !bytes.Equal(got, c.data),
					noticed(rep, file, "encoded"))
			}
		case !c.swept:
			if !bytes.Equal(got, c.data) || noticed(rep, file, "encoded") {
				t.Errorf("%s: want it byte for byte, no notice", c.name)
			}
		default:
			decode := gunzipped
			if c.read == "deflate" {
				decode = unzlibbed
			}
			plain, _ := decode(got)
			if want := bytes.ReplaceAll(body, []byte(fieldSN), []byte(serial)); !bytes.Equal(plain, want) ||
				noticed(rep, file, "encoded") {
				t.Errorf("%s: decoded %q, want %q coded again", c.name, plain, want)
			}
		}
	}
	plain, _ := gunzipped(readFile(t, filepath.Join(out, "bodies", strconv.Itoa(len(ls))+".req")))
	if want := `{"Password": "` + redaction(15) + `", "Note": "` + serial + `"}`; string(plain) != want {
		t.Errorf("the coded request is %q, want %q", plain, want)
	}
}

// A user name in any case is an account.
func TestTraceCredentialNames(t *testing.T) {
	_, out, _ := handled(t, []handLine{
		sent("POST", "/redfish/v1/Thing", jsonType, `{"Username": "lower-user9"}`, 200, jsonType, `{}`),
		get("/redfish/v1/Echo", 200, jsonType, `{"E": "by lower-user9"}`),
	})
	doc := jsonOf(t, answerAt(t, out, 2))
	if e, _ := doc["E"].(string); !userForm.MatchString(strings.TrimPrefix(e, "by ")) {
		t.Errorf("E is %q, want the user name swept", e)
	}
}

// A request's credentials are named as an answer's are, in a JSON body, a form, a part and a header, and swept from the
// answers that echo them; a setting's name that holds a credential's word is none.
func TestTraceRequestNames(t *testing.T) {
	const form, multi = "application/x-www-form-urlencoded", "multipart/form-data; boundary=b"
	part := func(typ, name, body string) string {
		return "--b\r\nContent-Disposition: form-data; name=\"" + name + "\"\r\nContent-Type: " + typ + "\r\n\r\n" + body +
			"\r\n--b--\r\n"
	}
	const stays = `"AuthorizationMode": "RvLocalOnly7", "CookieDomain": "RvLocalOnly7", "Bypass": "RvLocalOnly7"`
	for _, name := range []string{"BindPw", "SmtpPass", "AdminPasscode", "RvCredential", "AuthorizationText", "WpaPsk",
		"SessionCookie", "Password"} {
		const value = "rvPlanted80Qz"
		header := get("/redfish/v1", 200, jsonType, `{}`, "X-"+name, value, "X-Bypass", "RvLocalOnly7")
		for what, l := range map[string]handLine{
			"a member": sent("PATCH", "/redfish/v1/Thing", jsonType, `{"Rv": {"`+name+`": ["`+value+`"], `+stays+`}}`, 200,
				jsonType, `{}`),
			"a body cut short": sent("PATCH", "/redfish/v1/Thing", jsonType, `{`+stays+`, "`+name+`": "`+value+`", "Rv`, 200,
				jsonType, `{}`),
			"a form field": sent("POST", "/redfish/v1/Thing", form, name+"="+value+"&Bypass=RvLocalOnly7", 200, jsonType, `{}`),
			"a part": sent("POST", "/redfish/v1/Thing", multi, part(jsonType, "Rv", `{"`+name+`": "`+value+`", `+stays+`}`),
				200, jsonType, `{}`),
			"a part's field": sent("POST", "/redfish/v1/Thing", multi, part(textType, name, value), 200, jsonType, `{}`),
			"a header":       header,
		} {
			_, out, _ := handled(t, []handLine{l, get("/redfish/v1/Echo", 200, jsonType,
				`{"E": "by `+value+`", "S": "RvLocalOnly7"}`)})
			nowhere(t, out, []string{value})
			if doc := jsonOf(t, answerAt(t, out, 2)); doc["E"] != "by "+redaction(len(value)) || doc["S"] != "RvLocalOnly7" {
				t.Errorf("%s, %s: the echoes are %v", what, name, doc)
			}
		}
	}
	// A value too weak to sweep is still redacted in its header.
	_, _, tr := handled(t, []handLine{get("/redfish/v1", 200, jsonType, `{}`, "X-BindPw", "ab1", "X-BindPwMode", "ab2")})
	if hs := tr.Lines[0].ReqHeaderList; string(hs[0].Value) != redaction(3) || string(hs[1].Value) != "ab2" {
		t.Errorf("the headers became %q", hs)
	}
	// A request's own words still count, and a header of an answer is read as one of a request is.
	_, out, tr := handled(t, []handLine{withHeaders(sent("PATCH", "/redfish/v1/Thing", jsonType,
		`{"PasswordPolicy": "rvPlanted82", "KeyId": "rvPlanted83"}`, 200, jsonType, `{}`), "X-Bind-Pw", "ab1",
		"X-Bypass", "ab2")})
	want := `{"PasswordPolicy": "<redacted:11>", "KeyId": "<redacted:11>"}`
	if got := string(readFile(t, filepath.Join(out, "bodies/1.req"))); got != want {
		t.Errorf("the request became %s, want %s", got, want)
	}
	if hs := tr.Lines[0].RespHeaderList; string(hs[1].Value) != redaction(3) || string(hs[2].Value) != "ab2" {
		t.Errorf("the answer's headers became %q", hs)
	}
}

// What a request's body pairs with a credential's name is redacted as what it names is; one held deeper, under such a name
// or in JSON a string holds, is a finding as in an answer.
func TestTraceRequestJudged(t *testing.T) {
	const value = "rvPlanted84Qz"
	_, short, _ := handled(t, []handLine{sent("PATCH", "/redfish/v1/Thing", jsonType, `{"Name":"BindPw","Value":"ab1"}`, 200,
		jsonType, `{"E":"ab1"}`)})
	if got := string(answerAt(t, short, 1)); got != `{"E":"<redacted:3>"}` {
		t.Errorf("a short value paired in a request is echoed as %s", got)
	}
	for what, c := range map[string]struct {
		body, want string
		found      int
	}{
		"a pair": {`{"Rv":[{"Name":"AdminPassword","Value":"` + value + `"},{"Name":"Boot","Value":"RvStays84"}]}`,
			`{"Rv":[{"Name":"AdminPassword","Value":"<redacted:13>"},{"Name":"Boot","Value":"RvStays84"}]}`, 0},
		"a value under a name":    {`{"BindCredentials":{"Value":"` + value + `"}}`, "", 1},
		"JSON held in a string":   {`{"Conf":"{\"BindPw\":\"` + value + `\",\"Mode\":\"RvStays84\"}"}`, "", 1},
		"a pair in such a string": {`{"Conf":"[{\"Name\":\"BindPw\",\"Value\":\"` + value + `\"}]"}`, "", 1},
	} {
		_, out, _ := handled(t, []handLine{sent("PATCH", "/redfish/v1/Thing", jsonType, c.body, 200, jsonType, `{}`)})
		if c.want == "" {
			c.want = c.body
		}
		if got := string(readFile(t, filepath.Join(out, "bodies/1.req"))); got != c.want {
			t.Errorf("%s: the request became %s, want %s", what, got, c.want)
		}
		if at := credentialsAt(reportAt(t, out)); len(at) != c.found {
			t.Errorf("%s: credential findings at %v, want %d", what, at, c.found)
		}
	}
}

// What a coded body holds is collected from it decoded, and swept from the rest of the trace; a body coded in a
// way that is not read gives nothing.
func TestTraceCodedCollected(t *testing.T) {
	const sn, other = "SN-GZONLY-0077", "SN-BRONLY-0078"
	_, out, _ := handled(t, []handLine{
		coded("/redfish/v1/Systems/1", "gzip", gzipped(t, []byte(`{"SerialNumber": "`+sn+`"}`), "")),
		coded("/redfish/v1/Systems/2", "br", []byte(`{"SerialNumber": "`+other+`"}`)),
		get("/redfish/v1/Echo", 404, textType, "no "+sn+" or "+other+"\n"),
	})
	got := string(answerAt(t, out, 3))
	if strings.Contains(got, sn) || !strings.Contains(got, other) {
		t.Errorf("the echo is %q: want the gzip body's serial swept and the br body's left", got)
	}
}

// A request's own secrets are blanked in its own body too: a weak form password, a multipart part's, one whose
// multipart type names no boundary; its user name is swept as an account.
func TestTraceOwnRequest(t *testing.T) {
	const form = "application/x-www-form-urlencoded"
	mp := "--b\r\nContent-Disposition: form-data; name=\"password\"\r\n\r\ncalvin\r\n--b\r\n" +
		"Content-Disposition: form-data; name=\"UpdateParameters\"\r\nContent-Type: application/json\r\n\r\n" +
		`{"Password": "hunter", "Username": "mpuser1"}` + "\r\n--b--\r\n"
	login := sent("POST", "/redfish/v1/Managers/1/Actions/Oem.Login", form, "user=rootuser1&password=calvin", 400,
		textType, "hello calvin rootuser1\n")
	login.line.ReqHeaderList = fields("Content-Type", form)
	const upload = "/redfish/v1/UpdateService/upload"
	for name, l := range map[string]handLine{
		"form":                login,
		"multipart":           sent("POST", upload, "multipart/form-data; boundary=b", mp, 400, "", ""),
		"multipart unbounded": sent("POST", upload, "multipart/form-data", mp, 400, "", ""),
	} {
		_, out, _ := handled(t, []handLine{l})
		for file, data := range files(t, out) {
			for _, v := range []string{"calvin", "hunter", "rootuser1", "mpuser1"} {
				if strings.Contains(string(data), v) {
					t.Errorf("%s: %s holds %q", name, file, v)
				}
			}
		}
	}
}

// pwd, passwd and passphrase name a credential wherever they stand in a name, pass only as the whole name. A
// request body cut short is still read for its credentials, which are blanked.
func TestTraceCredentialParts(t *testing.T) {
	_, out, _ := handled(t, []handLine{
		sent("POST", "/redfish/v1/Thing", jsonType, `{"OldPwd": "pw-one-a", "UserPasswd": "pw-two-b", `+
			`"Passphrase2": "pw-three-c", "Pass": "pw-four-d", "Passive": "keep-five-e", "PassMode": "keep-six-f"}`, 200,
			jsonType, `{}`),
		sent("POST", "/redfish/v1/UpdateService/Actions/UpdateService.SimpleUpdate", jsonType,
			`{"ImageURI": "x", "Password": "cutpw-seven", "PinPassword": 98765, "Extra": `, 400, textType, "no\n"),
		get("/redfish/v1/Echo", 200, jsonType, `{"A": "pw-one-a", "B": "pw-two-b", "C": "pw-three-c", "D": "pw-four-d", `+
			`"E": "keep-five-e", "F": "keep-six-f", "G": "cutpw-seven"}`),
	})
	doc := jsonOf(t, answerAt(t, out, 3))
	for k, v := range map[string]string{"A": "pw-one-a", "B": "pw-two-b", "C": "pw-three-c", "D": "pw-four-d",
		"G": "cutpw-seven"} {
		if doc[k] != redaction(len(v)) {
			t.Errorf("%s is %v, want the credential blanked", k, doc[k])
		}
	}
	if doc["E"] != "keep-five-e" || doc["F"] != "keep-six-f" {
		t.Errorf("E %v, F %v: want values under no credential name kept", doc["E"], doc["F"])
	}
	if cut := string(readFile(t, filepath.Join(out, "bodies/2.req"))); strings.Contains(cut, "cutpw-seven") ||
		strings.Contains(cut, "98765") {
		t.Errorf("the body cut short is %q, want its credentials blanked", cut)
	}
}

// A bare query token is redacted, and a query in the raw path is read as the raw query is: a Redfish parameter,
// written plainly or escaped, keeps its value.
func TestTraceQueryForms(t *testing.T) {
	l := get("/redfish/v1/Systems", 200, jsonType, `{}`)
	l.line.RawPath = "/redfish/v1/Systems?password=InP4th&$select=Name&Sup3rB4re"
	l.line.RawQuery = "$select=Name&Sup3rB4re&only&%24top=2"
	l.line.Query = []trace.Param{{Name: "$select", Value: ptrText("Name")}, {Name: "Sup3rB4re"}, {Name: "only"},
		{Name: "%24top", Value: ptrText("2")}}
	_, _, tr := handled(t, []handLine{l})
	o := tr.Lines[0]
	if want := "$select=Name&" + redaction(9) + "&only&%24top=2"; string(o.RawQuery) != want {
		t.Errorf("rawQuery %q, want %q", o.RawQuery, want)
	}
	if want := "/redfish/v1/Systems?password=" + redaction(6) + "&$select=Name&" + redaction(9); string(o.RawPath) != want {
		t.Errorf("rawPath %q, want %q", o.RawPath, want)
	}
	if n := string(o.Query[1].Name); n != redaction(9) || string(o.Query[2].Name) != "only" {
		t.Errorf("the query's names are %q and %q, want the bare token redacted and only kept", n, o.Query[2].Name)
	}
}

// Request and answer parts each decode in their own place in the budget: coded parts of both sides are read.
func TestTraceCodedParts(t *testing.T) {
	sum := strings.Repeat("ab", 32)
	dir := filepath.Join(t.TempDir(), "hand")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	h := trace.Header{Format: trace.Format, Proxy: "tyto record test", Mode: "local", Label: "hand", Start: now,
		DownstreamSHA256: sum, Upstream: handHost, Intent: "write"}
	w, err := trace.Create(dir, h, 1<<30)
	if err != nil {
		t.Fatal(err)
	}
	coded := fields("Content-Type", jsonType, "Content-Encoding", "gzip")
	reqPart, err := w.Put("bodies/1.req.1", gzipped(t, []byte(`{"Password": "hunter22x", "Note": "`+
		strings.Repeat("pad ", 2000)+`"}`), ""))
	if err != nil {
		t.Fatal(err)
	}
	respPart, err := w.Put("bodies/1.resp.1", gzipped(t, []byte(`{"Note": "an answer part, longer than the other", `+
		`"Other": "`+strings.Repeat("xyz ", 200)+`"}`), ""))
	if err != nil {
		t.Fatal(err)
	}
	l := trace.Line{Seq: 1, Label: "hand", Conn: 1, Method: "POST", RawPath: "/redfish/v1/UpdateService/upload",
		Path: "/redfish/v1/UpdateService/upload", Auth: "none", Status: trace.Status{Code: 200},
		ReqBody: &trace.Body{Len: 900, SHA256: sum, Type: "multipart/form-data; boundary=b", Reason: trace.ReasonUpload,
			Parts: []trace.Part{{Headers: coded, Len: reqPart.Len, SHA256: reqPart.SHA256, File: reqPart.File}}},
		RespBody: &trace.Body{Len: 900, SHA256: sum, Type: "multipart/mixed; boundary=c", Reason: trace.ReasonSize,
			Parts: []trace.Part{{Headers: coded, Len: respPart.Len, SHA256: respPart.SHA256, File: respPart.File}}}}
	if err := w.Add(l); err != nil {
		t.Fatal(err)
	}
	if err := w.Stop(trace.Stop{T: 1}); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	r, out := sanitizeHand(t, dir, testKey)
	plain, err := gunzipped(readFile(t, filepath.Join(out, "bodies/1.req.1")))
	if err != nil || bytes.Contains(plain, []byte("hunter22x")) || !bytes.Contains(plain, []byte(redaction(9))) {
		t.Errorf("the request part decodes to %.80q (%v), want its password blanked", plain, err)
	}
	if r.code != 0 {
		t.Errorf("exit %d (%q), findings %+v; want both parts read", r.code, r.stderr, reportAt(t, out).Findings)
	}
}

const (
	handHost  = "bmc.hand.example"
	jsonType  = "application/json"
	textType  = "text/plain"
	zeroHash  = "0000000000000000000000000000000000000000000000000000000000000000"
	fieldSN   = "SN-FIELD-0001"
	fieldHost = "fieldhost"
)

// basic is a Basic credential for user and password.
func basic(user, pw string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+pw))
}

// get is a GET of p answered with status and a body of type typ.
func get(p string, status int, typ, body string, req ...string) handLine {
	return handLine{line: trace.Line{RawPath: trace.Text(p), Path: trace.Text(p), Status: trace.Status{Code: status},
		ReqHeaderList: fields(req...), RespHeaderList: fields("Content-Type", typ)}, resp: []byte(body), respType: typ}
}

// sent is a request of method to p with a body of type typ, answered with status and a body of type rtyp.
func sent(method, p, typ, body string, status int, rtyp, resp string) handLine {
	hl := handLine{line: trace.Line{Method: trace.Text(method), RawPath: trace.Text(p), Path: trace.Text(p),
		Status: trace.Status{Code: status}}, req: []byte(body), reqType: typ}
	if resp != "" {
		hl.line.RespHeaderList = fields("Content-Type", rtyp)
		hl.resp, hl.respType = []byte(resp), rtyp
	}
	return hl
}

// withHeaders adds response headers, as name and value pairs, to a line.
func withHeaders(hl handLine, pairs ...string) handLine {
	hl.line.RespHeaderList = append(hl.line.RespHeaderList, fields(pairs...)...)
	return hl
}

// handled sanitizes a hand trace of lines alone, with extra flags, and requires an output.
func handled(t *testing.T, lines []handLine, extra ...string) (ran, string, *trace.Trace) {
	t.Helper()
	r, out := sanitizeHand(t, handTrace(t, handHost, lines, "", nil), testKey, extra...)
	if r.code != 0 && r.code != 1 {
		t.Fatalf("exit %d (%q), want an output", r.code, r.stderr)
	}
	return r, out, readTraced(t, out)
}

// nowhere requires no file under out, and no other file named, to hold any of values.
func nowhere(t *testing.T, out string, values []string, others ...string) {
	t.Helper()
	all := files(t, out)
	for _, o := range others {
		all[o] = readFile(t, o)
	}
	for name, data := range all {
		for _, s := range texts(data) {
			for _, v := range values {
				if strings.Contains(s, v) {
					t.Errorf("%s holds %q", name, v)
				}
			}
		}
	}
}

// fieldMap is the identity map of a small capture whose system has the serial fieldSN and the host name fieldHost.
func fieldMap(t *testing.T) string {
	t.Helper()
	in := small(t, nil, jsonAt(sys, `{"SerialNumber": "`+fieldSN+`", "HostName": "`+fieldHost+`"}`))
	dir := filepath.Join(t.TempDir(), "map")
	sanitized(t, in, testKey, "--emit-map", dir)
	return dir
}

// reportAt is the report a hand run wrote beside its trace output.
func reportAt(t *testing.T, out string) wantReport {
	t.Helper()
	var r wantReport
	if err := json.Unmarshal(readFile(t, filepath.Join(filepath.Dir(out), "report.json")), &r); err != nil {
		t.Fatal(err)
	}
	return r
}

// A header secret that also stands as a path segment, and is echoed in a body, is gone from every file, or the run
// reports what it kept.
func TestTracePathToken(t *testing.T) {
	const tok = "tokv1234567890abcdef"
	l := get("/redfish/v1/Download/"+tok+"/fw.log", 200, jsonType, `{"Echo": "`+tok+`"}`, "X-Auth-Token", tok)
	l.line.Path = "/redfish/v1/Download/{id1}/fw.log"
	r, out, _ := handled(t, []handLine{l})
	left := slices.ContainsFunc(slices.Collect(maps.Values(files(t, out))), func(d []byte) bool {
		return bytes.Contains(d, []byte(tok))
	})
	found := slices.ContainsFunc(reportAt(t, out).Findings, func(f reportFinding) bool { return f.File == "trace/trace.jsonl" })
	if left && (r.code != 1 || !found) {
		t.Errorf("exit %d: the token is left with no finding at the trace's lines", r.code)
	}
}

// A collected secret of any strength is blanked where it is a whole JSON string or header value, and anywhere in
// the answer to its own request; another echo of a weak one is listed for review.
func TestTraceWeakSecrets(t *testing.T) {
	mapDir := filepath.Join(t.TempDir(), "map")
	_, out, tr := handled(t, []handLine{
		withHeaders(sent("POST", sessionsURL, jsonType, `{"UserName": "root", "Password": "calvin"}`, 400, jsonType,
			`{"error": {"@Message.ExtendedInfo": [{"Message": "The password calvin is wrong.", "MessageArgs": ["calvin"]}]}}`),
			"X-Reason", "password calvin rejected"),
		sent("PATCH", accountsURL+"/2", jsonType, `{"Password": "changeme-now"}`, 400, textType,
			"password changeme-now too weak\n"),
		withHeaders(get("/redfish/v1/Oem/Note", 200, jsonType,
			`{"Name": "calvin", "Description": "the old password calvin is gone"}`), "X-Last", "calvin"),
	}, "--emit-map", mapDir)
	if v := tr.Lines[0].RespHeaderList[1].Value; v != trace.Text("password "+redaction(6)+" rejected") {
		t.Errorf("a header of its own answer is %q", v)
	}
	if v := tr.Lines[2].RespHeaderList[1].Value; v != trace.Text(redaction(6)) {
		t.Errorf("a whole header value of another answer is %q", v)
	}
	doc := jsonOf(t, sideOf(t, out, tr.Lines[0].RespBody))
	info := at(t, doc, "error", "@Message.ExtendedInfo", 0)
	if m, _ := at(t, info, "Message").(string); m != "The password "+redaction(6)+" is wrong." {
		t.Errorf("its own answer's Message is %q", m)
	}
	if a := at(t, info, "MessageArgs", 0); a != redaction(6) {
		t.Errorf("its own answer's MessageArgs hold %v", a)
	}
	if b := string(sideOf(t, out, tr.Lines[1].RespBody)); b != "password "+redaction(12)+" too weak\n" {
		t.Errorf("its own text answer is %q", b)
	}
	note := jsonOf(t, sideOf(t, out, tr.Lines[2].RespBody))
	if note["Name"] != redaction(6) || note["Description"] != "the old password calvin is gone" {
		t.Errorf("another answer is %v; want the whole string blanked and the prose kept", note)
	}
	if !slices.ContainsFunc(reportAt(t, out).Review, func(r reviewLine) bool {
		return r.File == "trace/bodies/3.resp" && r.Pointer == "/Description"
	}) {
		t.Errorf("the prose that echoes a weak secret is not listed for review: %v", reportAt(t, out).Review)
	}
	nowhere(t, mapDir, []string{"calvin", "changeme-now"})
}

// A value that is a secret and an identifier at once is a secret: blanked everywhere, never in the map. A number
// under a credential name is blanked in place.
func TestTraceSecretIdentifiers(t *testing.T) {
	const (
		same = "ADMIN-same1"
		tok  = "tokv1234567890abcdef"
		num  = "12345678"
	)
	member := sessionsURL + "/" + tok
	create := sent("POST", sessionsURL, jsonType, `{"UserName": "`+same+`", "Password": "`+same+`"}`, 201, jsonType,
		`{"Id": "`+tok+`", "UserName": "`+same+`"}`)
	create.line.RespHeaderList = append(create.line.RespHeaderList, fields("Location", member, "X-Auth-Token", tok)...)
	gone := handLine{line: trace.Line{Method: "DELETE", RawPath: trace.Text(member), Path: sessionsURL + "/{id1}",
		ReqHeaderList: fields("X-Auth-Token", tok)}}
	mapDir := filepath.Join(t.TempDir(), "map")
	_, out, tr := handled(t, []handLine{create,
		sent("POST", accountsURL, jsonType, `{"UserName": "num-user-1", "Password": `+num+`}`, 400, textType,
			"rejected "+num+"\n"),
		get("/redfish/v1/Oem/Echo", 400, textType, "echo "+same+" "+num+" "+tok+"\n"), gone}, "--emit-map", mapDir)
	doc := jsonOf(t, sideOf(t, out, tr.Lines[0].ReqBody))
	if doc["UserName"] != redaction(len(same)) || doc["Password"] != redaction(len(same)) {
		t.Errorf("a user name equal to its password: %v", doc)
	}
	if p := jsonOf(t, sideOf(t, out, tr.Lines[1].ReqBody))["Password"]; p != redaction(len(num)) {
		t.Errorf("a numeric password is %v", p)
	}
	// A number is blanked where it stands, never collected: its echo stays.
	nowhere(t, out, []string{same, tok}, filepath.Join(mapDir, identityMapFile))
}

// The fields no other case plants take the sweep: a body's type, the flagged Content-Type and Retry-After, a query
// parameter's name and the label. A header name is kept, and reported where it keeps an original.
func TestTraceFieldsPlanted(t *testing.T) {
	carried := fieldMap(t)
	serial := pseudonymOf(t, carried, "serial", fieldSN)
	l := get("/redfish/v1/Systems", 200, "text/plain; unit="+fieldSN, "ok\n", "X-"+fieldSN, "v")
	l.line.RawQuery, l.line.Query = trace.Text(fieldSN+"=1"), []trace.Param{{Name: trace.Text(fieldSN)}}
	l.line.ReqHeaders.ContentType = trace.Text("text/plain; unit=" + fieldSN)
	l.line.RespHeaders.RetryAfter = trace.Text("120 " + fieldSN)
	dir := handTrace(t, handHost, []handLine{l}, "", nil)
	p := filepath.Join(dir, trace.File)
	if err := os.WriteFile(p, bytes.ReplaceAll(readFile(t, p), []byte(`"label":"hand"`),
		[]byte(`"label":"hand `+fieldSN+`"`)), 0o600); err != nil {
		t.Fatal(err)
	}
	r, out := sanitizeHand(t, dir, testKey, "--map-in", carried)
	if r.code != 1 {
		t.Fatalf("exit %d (%q), want 1 for the header name it keeps", r.code, r.stderr)
	}
	tr := readTraced(t, out)
	o := tr.Lines[0]
	got := []string{tr.Header.Label, o.Label, string(o.RespBody.Type), string(o.ReqHeaders.ContentType),
		string(o.RespHeaders.RetryAfter), string(o.Query[0].Name), string(o.RawQuery)}
	want := []string{"hand " + serial, "hand " + serial, "text/plain; unit=" + serial, "text/plain; unit=" + serial,
		"120 " + serial, serial, serial + "=" + redaction(1)}
	if !slices.Equal(got, want) {
		t.Errorf("fields %q, want %q", got, want)
	}
	if string(o.ReqHeaderList[0].Name) != "X-"+fieldSN {
		t.Errorf("the header name became %q, want it kept", o.ReqHeaderList[0].Name)
	}
	if !slices.ContainsFunc(reportAt(t, out).Findings, func(f reportFinding) bool {
		return f.File == "trace/trace.jsonl" && f.Kind == "kept"
	}) {
		t.Error("the header name that keeps an original is not reported")
	}
}

// A denied word is a finding wherever the output holds it: a header value, a text sidecar, a metrics label, each
// named by its file. A paired run whose only finding is in the trace exits 1, the capture's output marked.
func TestTraceDenied(t *testing.T) {
	deny := writeTemp(t, "deny.txt", denyWord+"\n")
	header := get("/redfish/v1", 200, jsonType, `{"Name": "plain"}`, "X-Note", denyWord+" rack")
	text := get("/redfish/v1/Busy", 503, textType, denyWord+" down\n")
	for _, c := range []struct {
		name string
		l    handLine
		file string
	}{{"a header value", header, "trace/trace.jsonl"}, {"a text sidecar", text, "trace/bodies/1.resp"}} {
		r, out, _ := handled(t, []handLine{c.l}, "--denylist", deny)
		if r.code != 1 || !slices.ContainsFunc(reportAt(t, out).Findings, func(f reportFinding) bool {
			return f.File == c.file && f.Matcher == "denylist"
		}) {
			t.Errorf("%s: exit %d, findings %+v; want a denylist finding in %s", c.name, r.code, reportAt(t, out).Findings,
				c.file)
		}
	}

	prom := writeTemp(t, partMetrics, "# TYPE x gauge\nx{site=\""+denyWord+"\"} 1\n")
	parent := t.TempDir()
	r := runTraced(t, "--metrics", prom, "--metrics-out", filepath.Join(parent, partMetrics), "--key", keyFile(t, testKey),
		"--report", filepath.Join(parent, "report.json"), "--denylist", deny)
	var rep wantReport
	if err := json.Unmarshal(readFile(t, filepath.Join(parent, "report.json")), &rep); err != nil {
		t.Fatal(err)
	}
	if r.code != 1 || !slices.ContainsFunc(rep.Findings, func(f reportFinding) bool { return f.File == partMetrics }) {
		t.Errorf("a metrics label: exit %d, findings %+v", r.code, rep.Findings)
	}

	in := small(t, nil, jsonAt(sys, `{"Name": "plain"}`))
	parent = t.TempDir()
	r = runTraced(t, "--in", in, "--out", filepath.Join(parent, "capture"), "--trace", handTrace(t, handHost,
		[]handLine{header}, "", nil), "--trace-out", filepath.Join(parent, "trace"), "--key", keyFile(t, testKey),
		"--report", filepath.Join(parent, "report.json"), "--denylist", deny)
	if r.code != 1 {
		t.Errorf("a paired run with a finding in the trace alone: exit %d, want 1", r.code)
	}
}

// A metrics output stays marked beside it when the run exits 1, alone or beside a capture, and loses its marker on a
// clean run. A marker already where the output's would stand is refused, as an output already there is.
func TestTraceMetricsMarked(t *testing.T) {
	deny := writeTemp(t, "deny.txt", denyWord+"\n")
	for _, c := range []struct {
		name            string
		label           string
		capture, marked bool
		want            int
	}{
		{"alone, a finding", denyWord, false, false, 1}, {"alone, clean", "plain", false, false, 0},
		{"beside a capture, a finding", denyWord, true, false, 1}, {"beside a capture, clean", "plain", true, false, 0},
		{"alone, a marker there", "plain", false, true, 2}, {"beside a capture, a marker there", "plain", true, true, 2},
	} {
		prom := writeTemp(t, partMetrics, "# TYPE x gauge\nx{site=\""+c.label+"\"} 1\n")
		parent := t.TempDir()
		if c.marked {
			if err := os.WriteFile(marker.Beside(filepath.Join(parent, partMetrics)), []byte("held\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		args := []string{"--metrics", prom, "--metrics-out", filepath.Join(parent, partMetrics), "--key", keyFile(t, testKey),
			"--report", filepath.Join(parent, "report.json"), "--denylist", deny}
		if c.capture {
			args = append(args, "--in", small(t, nil, jsonAt(sys, `{"Name": "plain"}`)), "--out",
				filepath.Join(parent, "capture"))
		}
		if r := runTraced(t, args...); r.code != c.want {
			t.Errorf("%s: exit %d (%q), want %d", c.name, r.code, r.stderr, c.want)
		}
	}
}

// Credential names are matched without case and in snake case; every value under one is blanked, in an array, a
// number; null stays null. A user name a body alone holds is swept from the rest of the trace. A body that is not
// JSON, to the session service however the target is written or to an account beneath the account service, is
// blanked whole.
func TestTraceCredentialForms(t *testing.T) {
	body := `{"password": "lower-pw-1", "api_key": "snake-key-1", "refresh_token": "snake-tok-1", ` +
		`"ApiKeys": ["key-aaa-1111", "key-bbb-2222"], "PinKey": 12345, "PrivateKey": null, "UserName": "body-only-user9"}`
	_, out, tr := handled(t, []handLine{
		sent("POST", "/redfish/v1/Systems/1/Actions/Oem.Thing", jsonType, body, 400, textType, "hello body-only-user9\n"),
	})
	doc := jsonOf(t, sideOf(t, out, tr.Lines[0].ReqBody))
	want := map[string]any{"password": redaction(10), "api_key": redaction(11), "refresh_token": redaction(11),
		"ApiKeys": []any{redaction(12), redaction(12)}, "PinKey": redaction(5), "PrivateKey": nil}
	for k, v := range want {
		if jsonOfAny(doc[k]) != jsonOfAny(v) {
			t.Errorf("%s is %v, want %v", k, doc[k], v)
		}
	}
	if reply := string(sideOf(t, out, tr.Lines[0].RespBody)); !userForm.MatchString(strings.TrimSpace(
		strings.TrimPrefix(reply, "hello "))) {
		t.Errorf("the answer is %q, want the body's user name swept", reply)
	}
	for _, target := range []string{"https://" + handHost + sessionsURL, "/redfish/v1//SessionService/Sessions",
		"/redfish/v1/%53essionService/Sessions", accountsURL + "/3"} {
		l := sent("POST", target, "application/x-www-form-urlencoded", "user=formuser1&pass=formpass99", 400, "", "")
		if l.line.Path = sessionsURL; strings.HasPrefix(target, accountsURL) {
			l.line.Path = trace.Text(target)
		}
		_, out, tr := handled(t, []handLine{l})
		if got := string(sideOf(t, out, tr.Lines[0].ReqBody)); got != redaction(len("user=formuser1&pass=formpass99")) {
			t.Errorf("%s: the form body is %q, want it blanked whole", target, got)
		}
	}
}

// A bare bearer token, a cookie's value and a Basic credential's password are each blanked where a body or another
// header echoes them.
func TestTraceEchoForms(t *testing.T) {
	const (
		bear = "bear-tok-1234"
		cook = "cook-val-5678"
		pw   = "basic-pw-9012"
	)
	echo := bear + " " + cook + " " + pw
	first := get("/redfish/v1/One", 400, textType, "echo "+echo+"\n", "Authorization", "Bearer "+bear,
		"Cookie", "SID="+cook+"; theme=dark")
	second := get("/redfish/v1/Two", 400, textType, "echo "+echo+"\n", "Authorization", basic("echo-user-1", pw))
	second.line.RespHeaderList = append(second.line.RespHeaderList, fields("X-Echo", echo)...)
	_, out, tr := handled(t, []handLine{first, second})
	nowhere(t, out, []string{bear, cook, pw})
	if v := string(tr.Lines[1].RespHeaderList[1].Value); strings.Count(v, "<redacted:") != 3 {
		t.Errorf("the echoing header is %q, want its three secrets blanked", v)
	}
}

// A body recorded not stored keeps its length and has a zero hash; a part not stored too. A truncated body's sidecar
// is swept, its stored and whole lengths follow, and its hash is zero. No original body's hash is carried.
func TestTraceUnstoredBodies(t *testing.T) {
	h := func(s string) string {
		sum := sha256.Sum256([]byte(s))
		return hex.EncodeToString(sum[:])
	}
	unstored := handLine{line: trace.Line{Method: "POST", RawPath: sessionsURL, Path: sessionsURL,
		ReqBody: &trace.Body{Len: 40, SHA256: h("unstored"), Reason: trace.ReasonSize, Type: jsonType}}}
	upload := handLine{line: trace.Line{Method: "POST", RawPath: "/redfish/v1/UpdateService/upload",
		Path: "/redfish/v1/UpdateService/upload", ReqBody: &trace.Body{Len: 4096, SHA256: h("upload"),
			Reason: trace.ReasonUpload, Type: "multipart/form-data; boundary=b", Parts: []trace.Part{{
				Headers: fields("Content-Disposition", `form-data; name="UpdateFile"`), Len: 4000, SHA256: h("part"),
				Reason: trace.ReasonUpload}}}}}
	cut := "for trunc-user-7 here\n"
	truncated := get("/redfish/v1/Cut", 400, textType, cut, "Authorization", basic("trunc-user-7", "trunc-pw-77"))
	dir := handTrace(t, handHost, []handLine{unstored, upload, truncated}, "", nil)
	rewriteLine(t, dir, 4, func(l []byte) []byte {
		n := len(cut)
		l = bytes.Replace(l, []byte(`"len":`+itoa(n)), []byte(`"len":`+itoa(n+1000)), 1)
		return bytes.Replace(l, []byte(`"stored":`+itoa(n)), []byte(`"stored":`+itoa(n)+`,"truncated":true`), 1)
	})
	in := readTraced(t, dir)
	r, out := sanitizeHand(t, dir, testKey)
	if r.code != 0 && r.code != 1 {
		t.Fatalf("exit %d (%q)", r.code, r.stderr)
	}
	tr := readTraced(t, out)
	if b := tr.Lines[0].ReqBody; b.Len != 40 || b.SHA256 != zeroHash || b.Reason != trace.ReasonSize {
		t.Errorf("a body not stored is %+v, want its length and a zero hash", b)
	}
	if p := tr.Lines[1].ReqBody.Parts[0]; p.Len != 4000 || p.SHA256 != zeroHash {
		t.Errorf("a part not stored is %+v, want its length and a zero hash", p)
	}
	b, was := tr.Lines[2].RespBody, in.Lines[2].RespBody
	side := sideOf(t, out, b)
	if !b.Truncated || b.SHA256 != zeroHash || b.Stored != int64(len(side)) || b.Len-b.Stored != 1000 ||
		bytes.Contains(side, []byte("trunc-user-7")) {
		t.Errorf("a truncated body is %+v holding %q, want it swept, its lengths following, its hash zero", b, side)
	}
	nowhere(t, out, []string{h("unstored"), h("upload"), h("part"), was.SHA256})
}

func itoa(n int) string { return jsonOfAny(n) }

// A trace alone sweeps what its own rules find, though only a JSON answer holds it, and writes its map.
func TestTraceAloneJSON(t *testing.T) {
	values := []string{"SN-ONLYHERE-77", "only-here-host", "11111111-2222-4333-8444-555555555555",
		"only-text-host.example"}
	mapDir := filepath.Join(t.TempDir(), "map")
	_, out, _ := handled(t, []handLine{get("/redfish/v1/Systems/1", 200, jsonType, `{"SerialNumber": "`+values[0]+
		`", "HostName": "`+values[1]+`", "UUID": "`+values[2]+`"}`),
		get("/redfish/v1/Help", 404, textType, "see https://"+values[3]+"/help\n")}, "--emit-map", mapDir)
	nowhere(t, out, values)
	_, lines := identityMapOf(t, mapDir)
	if _, ok := mapEntry(lines, "serial", values[0]); !ok {
		t.Error("the map of a run with no capture lacks the trace's serial")
	}
}

// The metrics text keeps its values, types and the label values it escapes; HELP is swept, other comments dropped.
func TestTraceMetricsText(t *testing.T) {
	carried := fieldMap(t)
	host, serial := pseudonymOf(t, carried, "name", fieldHost), pseudonymOf(t, carried, "serial", fieldSN)
	text := "# HELP x Gauge of " + fieldHost + " serial " + fieldSN + ".\n# TYPE x gauge\n# scraped from " + fieldHost + "\n" +
		"x{host=\"" + fieldHost + "\",note=\"a \\\"quoted\\\" " + fieldSN + "\",brace=\"}" + fieldSN + "\"} 1.5\n" +
		"# TYPE y_total counter\ny_total 5\n"
	want := "# HELP x Gauge of " + host + " serial " + serial + ".\n# TYPE x gauge\n" +
		"x{host=\"" + host + "\",note=\"a \\\"quoted\\\" " + serial + "\",brace=\"}" + serial + "\"} 1.5\n" +
		"# TYPE y_total counter\ny_total 5\n"
	prom := writeTemp(t, partMetrics, text)
	parent := t.TempDir()
	r := runTraced(t, "--metrics", prom, "--metrics-out", filepath.Join(parent, partMetrics), "--key", keyFile(t, testKey),
		"--report", filepath.Join(parent, "report.json"), "--map-in", carried)
	if r.code != 0 && r.code != 1 {
		t.Fatalf("exit %d (%q)", r.code, r.stderr)
	}
	if got := string(readFile(t, filepath.Join(parent, partMetrics))); got != want {
		t.Errorf("the metrics became\n%s\nwant\n%s", got, want)
	}
}

// A metrics output in a git work tree must be a file git ignores, as a capture's output must be, refused in the same
// words before anything is made; outside any work tree it is taken, as "metrics alone" in TestTracePaths shows.
func TestMetricsOutIgnored(t *testing.T) {
	prom := writeTemp(t, partMetrics, "# TYPE x gauge\nx 1\n")
	in := small(t, nil, jsonAt(sys, `{"Name": "plain"}`))
	key := keyFile(t, testKey)
	repo := t.TempDir()
	gitInit(t, repo)
	writtenFile(t, filepath.Join(repo, ".gitignore"), []byte("*.prom\nm/\n"))
	repo, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	for command, run := range map[string][]string{
		"record":  nil,
		"capture": {"--in", in},
	} {
		dir := filepath.Join(repo, command)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		args := func(metricsOut string) []string {
			a := []string{"--key", key, "--metrics", prom, "--metrics-out", metricsOut, "--report",
				filepath.Join(t.TempDir(), "report.json")}
			if run != nil {
				a = append(a, append(slices.Clone(run), "--out", filepath.Join(t.TempDir(), "c"))...)
			}
			return a
		}
		t.Run(command+" sanitize takes a metrics output git ignores", func(t *testing.T) {
			if r := runTraced(t, args(filepath.Join(dir, partMetrics))...); r.code != 0 && r.code != 1 {
				t.Errorf("exit %d (%q), want an output", r.code, r.stderr)
			}
		})
		for what, out := range map[string]string{
			"a file git tracks":                     filepath.Join(dir, "m.txt"),
			"a file only a directory pattern names": filepath.Join(dir, "m"),
		} {
			t.Run(command+" sanitize refuses "+what, func(t *testing.T) {
				r := runTraced(t, args(out)...)
				want := "tyto " + command + " sanitize: " + out + " is not ignored by git\n"
				if r.code != 2 || !strings.HasSuffix(r.stderr, "\n"+want) && r.stderr != want {
					t.Errorf("exit %d, stderr %q; want 2, %q", r.code, r.stderr, want)
				}
				if _, err := os.Lstat(out + "." + marker.Name); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("a marker was made beside the refused output: %v", err)
				}
			})
		}
	}
}

// Each output must stand outside every input and every other output, the report too; with no --report, the report
// stands beside the capture's output, else the trace's, else the metrics'.
func TestTracePaths(t *testing.T) {
	in := small(t, nil, jsonAt(sys, `{"Name": "plain"}`))
	tr := plainTrace(t)
	prom := writeTemp(t, partMetrics, "# TYPE x gauge\nx 1\n")
	key := keyFile(t, testKey)
	parent := t.TempDir()
	for name, args := range map[string][]string{
		"a trace output inside the trace": {"--trace", tr, "--trace-out", filepath.Join(tr, "out")},
		"a trace output inside the capture": {"--in", in, "--out", filepath.Join(parent, "c"), "--trace", tr,
			"--trace-out", filepath.Join(in, "out")},
		"a metrics output inside the trace": {"--trace", tr, "--trace-out", filepath.Join(parent, "t"), "--metrics", prom,
			"--metrics-out", filepath.Join(tr, "m.prom")},
		"a metrics output inside the capture": {"--in", in, "--out", filepath.Join(parent, "c"), "--metrics", prom,
			"--metrics-out", filepath.Join(in, "m.prom")},
		"the capture's output inside the trace": {"--in", in, "--out", filepath.Join(tr, "c"), "--trace", tr,
			"--trace-out", filepath.Join(parent, "t")},
		"the report inside the trace's output": {"--trace", tr, "--trace-out", filepath.Join(parent, "t"),
			"--report", filepath.Join(parent, "t", "report.json")},
		"the report inside the metrics output": {"--metrics", prom, "--metrics-out", filepath.Join(parent, "m"),
			"--report", filepath.Join(parent, "m", "report.json")},
	} {
		if !slices.Contains(args, "--report") {
			args = append(args, "--report", filepath.Join(parent, "report.json"))
		}
		if r := runTraced(t, append([]string{"--key", key}, args...)...); r.code != 2 {
			t.Errorf("%s: exit %d, want 2", name, r.code)
		}
	}
	for name, c := range map[string]struct {
		args   []string
		beside string
	}{
		"beside the capture's": {[]string{"--in", in, "--out", "c", "--trace", tr, "--trace-out", "t"}, "c"},
		"beside the trace's":   {[]string{"--trace", tr, "--trace-out", "t", "--metrics", prom, "--metrics-out", "m"}, "t"},
		"beside the metrics'":  {[]string{"--metrics", prom, "--metrics-out", "m"}, "m"},
	} {
		dir := t.TempDir()
		args := slices.Clone(c.args)
		for i, a := range args {
			if slices.Contains([]string{"c", "t", "m"}, a) {
				args[i] = filepath.Join(dir, a)
			}
		}
		r := runTraced(t, append([]string{"--key", key}, args...)...)
		if _, err := os.Lstat(defaultReport(filepath.Join(dir, c.beside))); (r.code != 0 && r.code != 1) || err != nil {
			t.Errorf("%s: exit %d, report %v", name, r.code, err)
		}
	}
}

// The output's marker is the sanitizer's own, whatever the input's holds; the input's must be there and a regular
// file. A link in place of the marker, the trace file, the trace directory or the metrics file is refused; a file in
// the trace's root that no line names is not carried.
func TestTraceMarkers(t *testing.T) {
	dir := plainTrace(t)
	if err := os.WriteFile(filepath.Join(dir, marker.Name), []byte("note: taken from "+canary+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte(canary), 0o600); err != nil {
		t.Fatal(err)
	}
	r, out := sanitizeHand(t, dir, testKey)
	if r.code != 0 {
		t.Fatalf("an input marker of other bytes: exit %d (%q), want 0", r.code, r.stderr)
	}
	nowhere(t, out, []string{canary})
	if _, err := os.Lstat(filepath.Join(out, "notes.txt")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a file no line names was carried (%v)", err)
	}

	outside := writeTemp(t, "outside", "x\n")
	for name, edit := range map[string]func(dir string) error{
		"the marker a link": func(dir string) error {
			return errors.Join(os.Remove(filepath.Join(dir, marker.Name)), os.Symlink(outside, filepath.Join(dir, marker.Name)))
		},
		"the trace file a link": func(dir string) error {
			moved := filepath.Join(t.TempDir(), trace.File)
			return errors.Join(os.Rename(filepath.Join(dir, trace.File), moved),
				os.Symlink(moved, filepath.Join(dir, trace.File)))
		},
	} {
		dir := plainTrace(t)
		taken(t, dir)
		if err := edit(dir); err != nil {
			t.Fatal(err)
		}
		refusedTrace(t, name, dir)
	}
	link := filepath.Join(t.TempDir(), "trace-link")
	if err := os.Symlink(plainTrace(t), link); err != nil {
		t.Fatal(err)
	}
	refusedTrace(t, "the trace directory a link", link)

	prom := writeTemp(t, partMetrics, "# TYPE x gauge\nx 1\n")
	promLink := filepath.Join(t.TempDir(), "link.prom")
	if err := os.Symlink(prom, promLink); err != nil {
		t.Fatal(err)
	}
	parent := t.TempDir()
	if r := runTraced(t, "--metrics", promLink, "--metrics-out", filepath.Join(parent, "m"), "--key", keyFile(t, testKey),
		"--report", filepath.Join(parent, "report.json")); r.code != 2 {
		t.Errorf("the metrics file a link: exit %d, want 2", r.code)
	}
}

// Lesser rules: a Content-Length that did not give the body's length stays; an input already redacted stays as it
// is; a service-mode trace is taken; secret headers in an interim answer, a trailer and a part are redacted and
// collected.
func TestTraceLesserRules(t *testing.T) {
	t.Run("a Content-Length that is not the body's", func(t *testing.T) {
		l := get("/redfish/v1/Cl", 400, textType, "for cl-user-12 x\n", "Authorization", basic("cl-user-12", "cl-pw-1234"))
		l.line.RespHeaderList = append(l.line.RespHeaderList, fields("Content-Length", "999")...)
		_, out, tr := handled(t, []handLine{l})
		if v := tr.Lines[0].RespHeaderList[1].Value; v != "999" || strings.Contains(string(sideOf(t, out,
			tr.Lines[0].RespBody)), "cl-user-12") {
			t.Errorf("Content-Length %s, want 999 kept while the body changes", v)
		}
	})
	t.Run("an input already redacted", func(t *testing.T) {
		l := sent("POST", sessionsURL, jsonType, `{"Password": "<redacted:9>"}`, 400, "", "")
		l.line.ReqHeaderList = fields("X-Auth-Token", "<redacted:12>")
		_, out, tr := handled(t, []handLine{l})
		if v := tr.Lines[0].ReqHeaderList[0].Value; v != "<redacted:12>" {
			t.Errorf("a redacted header became %q", v)
		}
		if p := jsonOf(t, sideOf(t, out, tr.Lines[0].ReqBody))["Password"]; p != "<redacted:9>" {
			t.Errorf("a redacted property became %v", p)
		}
	})
	t.Run("a service-mode trace", func(t *testing.T) {
		dir := plainTrace(t)
		rewriteLine(t, dir, 1, func(l []byte) []byte {
			return bytes.Replace(l, []byte(`"mode":"local"`), []byte(`"mode":"service"`), 1)
		})
		r, out := sanitizeHand(t, dir, testKey)
		if r.code != 0 || readTraced(t, out).Header.Mode != "service" {
			t.Errorf("exit %d (%q), want a service trace taken", r.code, r.stderr)
		}
	})
	t.Run("secret headers in an interim answer, a trailer and a part", func(t *testing.T) {
		const (
			itok = "interim-tok-123"
			pcok = "part-cookie-456"
			ttok = "trailer-tok-789"
		)
		l := get("/redfish/v1/Up", 400, textType, "echo "+itok+" "+pcok+" "+ttok+"\n")
		l.line.Trailers = fields("X-Auth-Token", ttok)
		l.line.Method = "POST"
		l.line.Interim = []trace.Interim{{Status: 100, Headers: fields("X-Auth-Token", itok)}}
		l.line.ReqBody = &trace.Body{Len: 10, SHA256: zeroHash, Reason: trace.ReasonUpload, Type: "multipart/form-data",
			Parts: []trace.Part{{Headers: fields("Cookie", pcok), Len: 10, SHA256: zeroHash, Reason: trace.ReasonUpload}}}
		_, out, tr := handled(t, []handLine{l})
		o := tr.Lines[0]
		if o.Interim[0].Headers[0].Value != trace.Text(redaction(len(itok))) ||
			o.ReqBody.Parts[0].Headers[0].Value != trace.Text(redaction(len(pcok))) {
			t.Errorf("interim %q and part %q, want both redacted", o.Interim[0].Headers[0].Value,
				o.ReqBody.Parts[0].Headers[0].Value)
		}
		nowhere(t, out, []string{itok, pcok, ttok})
	})
}

// plainTrace is a hand trace of two GETs answered with small JSON bodies, which hold nothing to sanitize.
func plainTrace(t *testing.T) string {
	t.Helper()
	l := func(p string) handLine {
		return handLine{line: trace.Line{RawPath: trace.Text(p), Path: trace.Text(p),
			RespHeaderList: fields("Content-Type", "application/json")}, resp: []byte(`{"Name": "plain"}`),
			respType: "application/json"}
	}
	return handTrace(t, "bmc.hand.example", []handLine{l("/redfish/v1"), l("/redfish/v1/Systems")}, "", nil)
}

// taken requires a copy of the trace at dir to be sanitized cleanly, so that a refusal of dir is its edit's.
func taken(t *testing.T, dir string) {
	t.Helper()
	if r, _ := sanitizeHand(t, copyTree(t, dir), testKey); r.code != 0 {
		t.Fatalf("before the edit: exit %d (%q), want 0", r.code, r.stderr)
	}
}

// refusedTrace runs sanitize on the trace at dir alone and requires exit 2; runTraced holds that nothing was
// written and nothing quoted.
func refusedTrace(t *testing.T, what, dir string) {
	t.Helper()
	if r, _ := sanitizeHand(t, dir, testKey); r.code != 2 {
		t.Errorf("%s: exit %d, want 2 (stderr %q)", what, r.code, r.stderr)
	}
}

// withoutStop removes the trace's last line, its stop, so what is appended stands where a killed run would leave it.
func withoutStop(t *testing.T, dir string) string {
	t.Helper()
	p := filepath.Join(dir, trace.File)
	data := readFile(t, p)
	cut := bytes.LastIndexByte(data[:len(data)-1], '\n') + 1
	if !bytes.HasPrefix(data[cut:], []byte(`{"stop":`)) {
		t.Fatalf("the trace's last line is not its stop")
	}
	if err := os.WriteFile(p, data[:cut], 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// rewriteLine replaces line n (from 1) of the trace in dir.
func rewriteLine(t *testing.T, dir string, n int, edit func([]byte) []byte) {
	t.Helper()
	p := filepath.Join(dir, trace.File)
	lines := bytes.SplitAfter(readFile(t, p), []byte("\n"))
	lines[n-1] = edit(lines[n-1])
	if err := os.WriteFile(p, bytes.Join(lines, nil), 0o600); err != nil {
		t.Fatal(err)
	}
}

// The paired flags come in pairs, name new outputs at rest outside every other, and name a trace and a metrics
// file; anything else is refused before anything is written.
func TestTraceFlags(t *testing.T) {
	in, _ := tracePlanted(t, hostAuthority)
	key := keyFile(t, testKey)
	tr, prom := filepath.Join(in, partTrace), filepath.Join(in, partMetrics)
	parent := t.TempDir()
	existing := filepath.Join(parent, "existing")
	if err := os.Mkdir(existing, 0o700); err != nil {
		t.Fatal(err)
	}
	report := filepath.Join(parent, "report.json")
	capOut := filepath.Join(parent, "capture")
	for name, args := range map[string][]string{
		"a trace alone": {"--trace", tr, "--trace-out", filepath.Join(t.TempDir(), "t")},
		"metrics alone": {"--metrics", prom, "--metrics-out", filepath.Join(t.TempDir(), "m")},
	} {
		r := runTraced(t, append([]string{"--key", key, "--report", filepath.Join(t.TempDir(), "r.json")}, args...)...)
		if r.code != 0 && r.code != 1 {
			t.Errorf("%s: exit %d (%q), want an output", name, r.code, r.stderr)
		}
	}
	const unpaired = "tyto record sanitize: --trace and --trace-out, and --metrics and --metrics-out, are given together\n"
	const noInput = "tyto record sanitize: --trace or --metrics is required\n"
	words := map[string]string{"a trace without its output": unpaired, "a trace output without its trace": unpaired,
		"metrics without their output": unpaired, "a metrics output without metrics": unpaired,
		"a lone trace output": noInput, "a lone metrics output": noInput}
	for name, args := range map[string][]string{
		"a trace without its output": {"--trace", tr},
		"a trace output without its trace": {"--metrics", prom, "--metrics-out", filepath.Join(parent, "m"),
			"--trace-out", filepath.Join(parent, "t")},
		"metrics without their output": {"--metrics", prom},
		"a metrics output without metrics": {"--trace", tr, "--trace-out", filepath.Join(parent, "t"), "--metrics-out",
			filepath.Join(parent, "m")},
		"a lone trace output":        {"--trace-out", filepath.Join(parent, "t")},
		"a lone metrics output":      {"--metrics-out", filepath.Join(parent, "m")},
		"a trace output that exists": {"--trace", tr, "--trace-out", existing},
		"a trace output inside the capture's": {"--in", filepath.Join(in, partCapture), "--out", capOut, "--trace", tr,
			"--trace-out", filepath.Join(capOut, "trace")},
		"a capture given as the trace": {"--trace", filepath.Join(in, partCapture), "--trace-out",
			filepath.Join(parent, "t")},
		"a trace given as the metrics": {"--metrics", tr, "--metrics-out", filepath.Join(parent, "m")},
		"one output for both": {"--trace", tr, "--trace-out", filepath.Join(parent, "o"), "--metrics", prom,
			"--metrics-out", filepath.Join(parent, "o")},
	} {
		r := runTraced(t, append([]string{"--key", key, "--report", report}, args...)...)
		if r.code != 2 {
			t.Errorf("%s: exit %d, want 2 (stderr %q)", name, r.code, r.stderr)
		}
		if want, ok := words[name]; ok && r.stderr != want {
			t.Errorf("%s: stderr %q, want %q", name, r.stderr, want)
		}
	}
}

// A trace is read with the trace reader alone, under its bounds: a line the proxy would not write, a cut last
// line, a missing marker, and sidecars that are not what their lines say are refused, never quoted.
func TestTraceHostile(t *testing.T) {
	t.Run("a plain trace is taken", func(t *testing.T) {
		if r, _ := sanitizeHand(t, plainTrace(t), testKey); r.code != 0 {
			t.Errorf("exit %d (%q), want 0", r.code, r.stderr)
		}
	})
	t.Run("a line that is JSON but not as the proxy writes it", func(t *testing.T) {
		dir := plainTrace(t)
		taken(t, dir)
		rewriteLine(t, dir, 2, func(l []byte) []byte {
			l = bytes.Replace(l, []byte(`"label":"hand"`), []byte(`"label":"`+canary+`"`), 1)
			return append([]byte("{ "), l[1:]...)
		})
		refusedTrace(t, "a spaced line", dir)
	})
	t.Run("a last line cut short", func(t *testing.T) {
		dir := plainTrace(t)
		p := withoutStop(t, dir)
		taken(t, dir)
		// A whole request line, the label a canary, cut before its newline.
		data := readFile(t, p)
		first := bytes.IndexByte(data, '\n') + 1
		line := bytes.Replace(data[first:bytes.IndexByte(data[first:], '\n')+first], []byte(`"label":"hand"`),
			[]byte(`"label":"`+canary+`"`), 1)
		line = bytes.Replace(line, []byte(`{"seq":1,`), []byte(`{"seq":9,`), 1)
		if err := os.WriteFile(p, append(data, line...), 0o600); err != nil {
			t.Fatal(err)
		}
		refusedTrace(t, "a cut line", dir)
	})
	t.Run("no marker", func(t *testing.T) {
		dir := plainTrace(t)
		taken(t, dir)
		if err := os.Remove(filepath.Join(dir, marker.Name)); err != nil {
			t.Fatal(err)
		}
		refusedTrace(t, "no marker", dir)
	})
	sidecar := filepath.Join("bodies", "1.resp")
	for name, edit := range map[string]func(dir string) error{
		"a sidecar missing": func(dir string) error { return os.Remove(filepath.Join(dir, sidecar)) },
		"a sidecar longer than its line says": func(dir string) error {
			return os.WriteFile(filepath.Join(dir, sidecar), []byte(`{"Name": "plain", "X": "`+canary+`"}`), 0o600)
		},
		"a sidecar shorter than its line says": func(dir string) error {
			return os.WriteFile(filepath.Join(dir, sidecar), []byte(`{}`), 0o600)
		},
		"a sidecar that is a link": func(dir string) error {
			outside := writeTemp(t, "outside.json", `{"Name": "`+canary+`"}`)
			return errors.Join(os.Remove(filepath.Join(dir, sidecar)), os.Symlink(outside, filepath.Join(dir, sidecar)))
		},
		"the sidecar directory a link": func(dir string) error {
			moved := filepath.Join(t.TempDir(), "bodies")
			return errors.Join(os.Rename(filepath.Join(dir, "bodies"), moved), os.Symlink(moved, filepath.Join(dir, "bodies")))
		},
		"a sidecar that is a directory": func(dir string) error {
			return errors.Join(os.Remove(filepath.Join(dir, sidecar)), os.Mkdir(filepath.Join(dir, sidecar), 0o700))
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := plainTrace(t)
			taken(t, dir)
			if err := edit(dir); err != nil {
				t.Fatal(err)
			}
			refusedTrace(t, name, dir)
		})
	}
	t.Run("a sidecar over the body cap", func(t *testing.T) {
		const big = 64<<20 + 1
		dir := handTrace(t, "bmc.hand.example", []handLine{{line: trace.Line{RawPath: "/redfish/v1", Path: "/redfish/v1",
			RespBody: &trace.Body{File: "bodies/1.resp", Len: big, Stored: big, SHA256: strings.Repeat("0", 64),
				Type: "application/json"}}}}, "", nil)
		if err := os.Mkdir(filepath.Join(dir, "bodies"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, sidecar), []byte(canary), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Truncate(filepath.Join(dir, sidecar), big); err != nil {
			t.Fatal(err)
		}
		refusedTrace(t, "a big sidecar", dir)
	})
	t.Run("a file beside the sidecars that no line names is not carried", func(t *testing.T) {
		dir := plainTrace(t)
		if err := os.WriteFile(filepath.Join(dir, "bodies", "9.resp"), []byte(canary), 0o600); err != nil {
			t.Fatal(err)
		}
		r, out := sanitizeHand(t, dir, testKey)
		if r.code != 0 && r.code != 1 {
			t.Fatalf("exit %d (%q)", r.code, r.stderr)
		}
		for name, data := range files(t, out) {
			if bytes.Contains(data, []byte(canary)) {
				t.Errorf("%s carries the file no line names", name)
			}
		}
	})
}

// A metrics file that is not exposition text is refused, not copied.
func TestTraceMetricsHostile(t *testing.T) {
	in := filepath.Join(t.TempDir(), partMetrics)
	if err := os.WriteFile(in, []byte("{\""+canary+"\": [1, 2\n\x00\x01"), 0o600); err != nil {
		t.Fatal(err)
	}
	parent := t.TempDir()
	r := runTraced(t, "--metrics", in, "--metrics-out", filepath.Join(parent, partMetrics), "--key", keyFile(t, testKey),
		"--report", filepath.Join(parent, "report.json"))
	if r.code != 2 {
		t.Errorf("exit %d (%q), want 2", r.code, r.stderr)
	}
}

// Every string a trace holds takes the rules: interim answers, trailers, multipart part headers and part sidecars,
// a value that is not UTF-8, and the role. The records that carry no value, gap and stop, are written as they were,
// in their places.
func TestTraceEveryField(t *testing.T) {
	in, _ := tracePlanted(t, hostAuthority)
	carried := filepath.Join(t.TempDir(), "map")
	sanitizePair(t, in, testKey, []string{partCapture}, "--emit-map", carried)
	serial := pseudonymOf(t, carried, "serial", plantedSerial)

	dir := filepath.Join(t.TempDir(), "hand")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	h := trace.Header{Format: trace.Format, Proxy: "tyto record test", Mode: "local", Label: "hand", Start: now,
		DownstreamSHA256: strings.Repeat("ab", 32), Upstream: "bmc.hand.example", Intent: "write"}
	w, err := trace.Create(dir, h, 1<<30)
	if err != nil {
		t.Fatal(err)
	}
	part, err := w.Sidecar("bodies/1.req.1", 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	params := `{"Targets": ["/redfish/v1/Systems/` + plantedSerial + `"], "Password": "part-pw-1"}`
	if _, err := part.Write([]byte(params)); err != nil {
		t.Fatal(err)
	}
	pb, err := part.Close()
	if err != nil {
		t.Fatal(err)
	}
	notUTF8 := "\xff" + fixtures.TraceToken
	selected := trace.Text(plantedSerial)
	l := trace.Line{Seq: 1, Label: "hand", Conn: 1, Method: "POST", Path: "/redfish/v1/UpdateService/upload",
		RawPath: "/redfish/v1/UpdateService/upload", RawQuery: trace.Text("$select=" + plantedSerial),
		Query: []trace.Param{{Name: "$select", Value: &selected}}, Auth: "session", Status: trace.Status{Code: 202},
		ReqHeaderList: fields("Host", "bmc.hand.example", "X-Auth-Token", notUTF8, "X-Note", "\xfe"+plantedSerial),
		Interim:       []trace.Interim{{Status: 100, Headers: fields("X-Interim", "for "+plantedSerial)}},
		Trailers:      fields("X-Auth-Token", fixtures.TraceToken, "X-Trailer-Note", "unit "+plantedSerial),
		ReqBody: &trace.Body{Len: 4096, SHA256: strings.Repeat("1", 64), Type: "multipart/form-data; boundary=b",
			Reason: trace.ReasonUpload, Parts: []trace.Part{
				{Headers: fields("Content-Disposition", `form-data; name="UpdateFile"; filename="`+plantedSerial+`.bin"`),
					Len: 4000, SHA256: strings.Repeat("2", 64), Reason: trace.ReasonUpload},
				{Headers: fields("Content-Disposition", `form-data; name="UpdateParameters"`), Len: pb.Len,
					SHA256: pb.SHA256, File: "bodies/1.req.1"}}}}
	if err := w.Add(l); err != nil {
		t.Fatal(err)
	}
	if err := w.Role("Role-" + plantedSerial); err != nil {
		t.Fatal(err)
	}
	if err := w.Gap(trace.Gap{Lost: 3, From: 0.5, To: 0.75}); err != nil {
		t.Fatal(err)
	}
	if err := w.Stop(trace.Stop{T: 1, Cut: []int{7}}); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	r, out := sanitizeHand(t, dir, testKey, "--map-in", carried)
	if r.code != 0 && r.code != 1 {
		t.Fatalf("exit %d (%q)", r.code, r.stderr)
	}
	for name, data := range files(t, out) {
		for _, s := range texts(data) {
			for _, n := range append(secretForms(t), plantedSerial, "part-pw-1") {
				if holdsFold(s, n) {
					t.Errorf("%s holds %q", name, n)
				}
			}
		}
	}
	tr := readTraced(t, out)
	if len(tr.Lines) != 1 {
		t.Fatalf("%d lines, want 1", len(tr.Lines))
	}
	o := tr.Lines[0]
	want := map[string]string{
		"request X-Auth-Token":     redaction(len(notUTF8)),
		"request X-Note":           "\xfe" + serial,
		"interim X-Interim":        "for " + serial,
		"trailer X-Auth-Token":     redaction(len(fixtures.TraceToken)),
		"trailer X-Trailer-Note":   "unit " + serial,
		"part Content-Disposition": `form-data; name="UpdateFile"; filename="` + serial + `.bin"`,
		"role":                     "Role-" + serial,
		"query $select":            serial,
		"rawQuery":                 "$select=" + serial,
		"part file Password":       redaction(len("part-pw-1")),
		"part file Targets":        "/redfish/v1/Systems/" + serial,
		"stop and gap, as they were": `{"Line":null,"Role":"","Gap":{"lost":3,"from":0.5,"to":0.75},"Stop":null}|` +
			`{"Line":null,"Role":"","Gap":null,"Stop":{"t":1,"cut":[7],"cutMore":0}}`,
	}
	got := map[string]string{"role": tr.Role, "rawQuery": string(o.RawQuery)}
	for _, q := range o.Query {
		if q.Value != nil {
			got["query "+string(q.Name)] = string(*q.Value)
		}
	}
	for _, f := range o.ReqHeaderList {
		got["request "+string(f.Name)] = string(f.Value)
	}
	if len(o.Interim) == 1 && len(o.Interim[0].Headers) == 1 {
		got["interim "+string(o.Interim[0].Headers[0].Name)] = string(o.Interim[0].Headers[0].Value)
	}
	for _, f := range o.Trailers {
		got["trailer "+string(f.Name)] = string(f.Value)
	}
	if o.ReqBody != nil && len(o.ReqBody.Parts) == 2 {
		got["part Content-Disposition"] = string(o.ReqBody.Parts[0].Headers[0].Value)
		p := o.ReqBody.Parts[1]
		data := readFile(t, filepath.Join(out, p.File))
		doc := jsonOf(t, data)
		got["part file Password"], _ = doc["Password"].(string)
		if ts, _ := doc["Targets"].([]any); len(ts) == 1 {
			got["part file Targets"], _ = ts[0].(string)
		}
		h := sha256.Sum256(data)
		sum := hex.EncodeToString(h[:])
		if p.Len != int64(len(data)) || p.SHA256 != sum {
			t.Errorf("the part's line says %d bytes hashed %.12s; its sidecar is %d hashed %.12s", p.Len, p.SHA256,
				len(data), sum)
		}
	}
	var records []string
	for _, rec := range recordsOf(t, out) {
		if strings.Contains(rec, `"Gap":{`) || strings.Contains(rec, `"Stop":{`) {
			records = append(records, rec)
		}
	}
	got["stop and gap, as they were"] = strings.Join(records, "|")
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s: %q, want %q", k, got[k], v)
		}
	}
	if !slices.Equal(recordKinds(t, out, nil), recordKinds(t, dir, nil)) {
		t.Errorf("records %v, want %v", recordKinds(t, out, nil), recordKinds(t, dir, nil))
	}
}

// recordKinds names each record of the trace in dir, in order; with kept, each line among them alone.
func recordKinds(t *testing.T, dir string, kept map[int]bool) []string {
	t.Helper()
	var out []string
	for _, r := range recordsOf(t, dir) {
		var rec struct{ Line *trace.Line }
		if err := json.Unmarshal([]byte(r), &rec); err != nil {
			t.Fatal(err)
		}
		if kept != nil && rec.Line != nil && !kept[rec.Line.Seq] {
			continue
		}
		for _, k := range []string{"Line", "Gap", "Stop"} {
			if strings.Contains(r, `"`+k+`":{`) {
				out = append(out, k)
			}
		}
		if !strings.Contains(r, `"Role":""`) {
			out = append(out, "Role")
		}
	}
	return out
}

// The residual scan reads every sidecar: a denied word in one is a finding at its file, and the trace keeps its
// marker; without it the run is clean.
func TestTraceScanned(t *testing.T) {
	deny := writeTemp(t, "deny.txt", denyWord+"\n")
	for _, c := range []struct {
		body string
		code int
	}{{`{"Name": "plain"}`, 0}, {`{"Name": "` + denyWord + ` rack"}`, 1}} {
		dir := handTrace(t, "bmc.hand.example", []handLine{{line: trace.Line{RawPath: "/redfish/v1", Path: "/redfish/v1",
			RespHeaderList: fields("Content-Type", "application/json")}, resp: []byte(c.body),
			respType: "application/json"}}, "", nil)
		r, out := sanitizeHand(t, dir, testKey, "--denylist", deny)
		if r.code != c.code {
			t.Errorf("%s: exit %d (%q), want %d", c.body, r.code, r.stderr, c.code)
			continue
		}
		rep := readFile(t, filepath.Join(filepath.Dir(out), "report.json"))
		var report wantReport
		if err := json.Unmarshal(rep, &report); err != nil {
			t.Fatal(err)
		}
		hit := slices.ContainsFunc(report.Findings, func(f reportFinding) bool {
			return strings.HasSuffix(f.File, "bodies/1.resp") && f.Pointer == "/Name"
		})
		if hit != (c.code == 1) {
			t.Errorf("%s: findings %+v", c.body, report.Findings)
		}
		if _, err := os.Lstat(filepath.Join(out, marker.Name)); errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s: the trace lost its marker", c.body)
		}
	}
}

// denseTrace writes, as a run held to a decoded cost of most writes one, lines of many headers until the writer
// refuses one, then the stop.
func denseTrace(t *testing.T, most int64) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "dense")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	h := trace.Header{Format: trace.Format, Proxy: "tyto record test", Mode: "local", Label: "hand", Start: now,
		DownstreamSHA256: strings.Repeat("ab", 32), Upstream: "bmc-hand-0013", Intent: "write"}
	w, err := trace.Create(dir, h, 1<<30)
	if err != nil {
		t.Fatal(err)
	}
	w.Limit(trace.Limits{Lines: 1 << 20, Bytes: 1 << 40, Cost: most})
	hs := make([]trace.Field, trace.MaxFields)
	for i := range hs {
		hs[i] = trace.Field{Name: "X-A", Value: "1"}
	}
	seq := 1
	for ; ; seq++ {
		err := w.Add(trace.Line{Seq: seq, T: float64(seq), Label: "hand", Conn: 1, Method: "GET", Path: "/redfish/v1",
			RawPath: "/redfish/v1", Auth: "none", ReqHeaderList: hs, RespHeaderList: []trace.Field{},
			Status: trace.Status{Code: 204}})
		if errors.Is(err, trace.ErrOver) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if seq < 10 {
		t.Fatalf("the writer took %d lines", seq-1)
	}
	if err := w.Stop(trace.Stop{T: float64(seq)}); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return dir
}

func scannedTrace(dir string) error {
	ts, err := sanitize.ScanTrace(dir, "", "", func(trace.Line) bool { return false })
	if err == nil {
		err = ts.Close()
	}
	return err
}

// A trace is bounded by what its lines cost decoded, which sanitize and verify hold whole: a trace a run held to the
// bound writes is taken by both, and refused, before anything is written, under a smaller one.
func TestTraceCost(t *testing.T) {
	const most = 2 << 20
	dir := denseTrace(t, most)
	t.Run("at the bound a run writes to, sanitize and verify take the trace", func(t *testing.T) {
		defer limitTraceCost(t, most)()
		if r, _ := sanitizeHand(t, dir, testKey); r.code != 0 {
			t.Errorf("sanitize: exit %d (%q), want 0", r.code, r.stderr)
		}
		if err := scannedTrace(dir); err != nil {
			t.Errorf("verify's scan: %v", err)
		}
	})
	t.Run("under a smaller bound, both refuse it", func(t *testing.T) {
		defer limitTraceCost(t, most/2)()
		refusedTrace(t, "sanitize", dir)
		if err := scannedTrace(dir); err == nil {
			t.Error("verify's scan took the trace")
		}
	})
}

// A request body that is no text is the client's, so a token header's secret is redacted in it as in text.
func TestTraceRequestBytes(t *testing.T) {
	const secret = "00d0000000000000"
	run := func(req, resp []byte) string {
		l := trace.Line{RawPath: "/", Path: "/", RawQuery: "0", ReqHeaderList: fields("Auth", secret),
			RespHeaderList: fields("Content-Type", "application/json")}
		dir := handTrace(t, "bmc.hand.example", []handLine{{line: l, req: req, resp: resp, reqType: "application/json",
			respType: "application/json"}}, "", nil)
		r, out := sanitizeHand(t, dir, testKey)
		if r.code != 0 && r.code != 1 {
			t.Fatalf("exit %d (%q)", r.code, r.stderr)
		}
		return out
	}
	out := run([]byte(secret+" \xd2"), []byte("0"))
	if got := string(files(t, out)["bodies/1.req"]); strings.Contains(got, secret) || !strings.HasSuffix(got, "\xd2") {
		t.Errorf("the request body that is no text became %q; want the secret redacted, its other bytes kept", got)
	}
}

// A trace's registry, kept verbatim, has a MAC in a pseudonym's form reported, for none is written there; its text
// at a schema's URL is swept, so one is replaced. An entity tag a request carries is no MAC, and stays. A metrics
// label in no pseudonym's form stays a finding.
func TestTraceMarkedShapes(t *testing.T) {
	const etag = `"0E11225A445B"`
	reg := `{"@odata.type": "#MessageRegistry.v1_6_0.MessageRegistry", "Id": "Rv.1.0.0", "Messages": {"Up": ` +
		`{"Message": "on 0E:11:22:5A:44:55"}}}`
	r, out, tr := handled(t, []handLine{get("/redfish/v1/Registries/Rv/Rv.json", 200, jsonType, reg),
		get("/redfish/v1", 200, jsonType, `{"Name": "plain"}`, "If-None-Match", etag),
		get("/redfish/v1/Schemas/Rv.xml", 200, "application/xml", "<x>0E:11:22:5A:44:56</x>")})
	if r.code != 1 || !slices.ContainsFunc(reportAt(t, out).Findings, func(f reportFinding) bool {
		return f.File == "trace/bodies/1.resp" && f.Matcher == "mac"
	}) {
		t.Errorf("exit %d, findings %+v; want the registry's MAC reported", r.code, reportAt(t, out).Findings)
	}
	// A trace's text at a schema's URL is collected and swept, so the pseudonym written there is no finding.
	if strings.Contains(string(answerAt(t, out, 3)), "0E:11:22:5A:44:56") || slices.ContainsFunc(reportAt(t, out).Findings,
		func(f reportFinding) bool { return f.File == "trace/bodies/3.resp" && f.Matcher == "mac" }) {
		t.Errorf("the text became %q, findings %+v; want the MAC replaced and no finding", answerAt(t, out, 3),
			reportAt(t, out).Findings)
	}
	if got := string(tr.Lines[1].ReqHeaderList[0].Value); got != etag {
		t.Errorf("the entity tag became %q", got)
	}

	const mac = "0E:11:22:5B:44:5D"
	parent := t.TempDir()
	prom := writeTemp(t, partMetrics, "# TYPE x gauge\nx{nic=\""+mac+"\"} 1\n")
	r = runTraced(t, "--metrics", prom, "--metrics-out", filepath.Join(parent, partMetrics), "--key", keyFile(t, testKey),
		"--report", filepath.Join(parent, "report.json"))
	if got := string(readFile(t, filepath.Join(parent, partMetrics))); !strings.Contains(got, mac) || r.code != 1 {
		t.Errorf("exited %d, the metrics became %q; want the MAC kept and a finding", r.code, got)
	}
}

// The CORS answer of whether a browser may send credentials holds none, so its word stays wherever else it stands.
func TestTraceCORSCredentials(t *testing.T) {
	const body = `{"Enabled":"true","Note":"is true here"}`
	r, out, tr := handled(t, []handLine{get("/redfish/v1/Systems/1", 200, jsonType, body,
		"Access-Control-Allow-Credentials", "true", "X-Flag", "true")})
	if r.code != 0 {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	if got := string(answerAt(t, out, 1)); got != body {
		t.Errorf("the body became %s", got)
	}
	for _, f := range tr.Lines[0].RespHeaderList {
		if strings.HasPrefix(string(f.Value), "<redacted") {
			t.Errorf("%s became %s", f.Name, f.Value)
		}
	}
}
