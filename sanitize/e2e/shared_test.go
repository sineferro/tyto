// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/format/trace"
	"github.com/sineferro/tyto/internal/marker"
)

// The trace and the capture directory are read by the same rules: where one path was stricter, the other follows.

// noticeIn says whether the report has a notice of matcher in file.
func noticeIn(r wantReport, file, matcher string) bool {
	return findingIn(r, file, func(f reportFinding) bool { return f.Kind == "notice" && f.Matcher == matcher })
}

// held says whether any file under out holds v, decoded strings included.
func held(t *testing.T, out, v string) bool {
	t.Helper()
	for _, data := range files(t, out) {
		if slices.ContainsFunc(texts(data), func(s string) bool { return strings.Contains(s, v) }) {
			return true
		}
	}
	return false
}

// A string that starts as JSON but is not read as JSON, broken or too deep, is noticed in a trace's answer as in a
// capture's body; one read whole has its values replaced and no notice.
func TestEmbeddedNoticed(t *testing.T) {
	const sn, host = "SN-EMB-0001", "embhost01"
	inner := `{"SerialNumber": "` + sn + `", "HostName": "` + host + `"}`
	deep := `{"A": ` + quoted(`{"B": `+quoted(inner)+`}`) + `}`
	for _, c := range []struct {
		name, blob string
		notice     bool
	}{
		{"broken", inner[:len(inner)-1], true},
		{"too deep", deep, true},
		{"read whole", inner, false},
		{"no JSON", "plain " + sn, false},
	} {
		body := `{"SerialNumber": "` + sn + `", "Oem": {"Blob": ` + quoted(c.blob) + `}}`
		t.Run(c.name+" in a trace", func(t *testing.T) {
			r, out, _ := handled(t, []handLine{get(sys, 200, jsonType, body)})
			rep := reportAt(t, out)
			if got := noticeIn(rep, "trace/bodies/1.resp", "embedded"); got != c.notice || c.notice && r.code != 1 {
				t.Errorf("exit %d, embedded notice %v; want %v", r.code, got, c.notice)
			}
			if !c.notice && (held(t, out, sn) || held(t, out, host)) {
				t.Error("a value of JSON read whole is left")
			}
		})
		t.Run(c.name+" in a capture", func(t *testing.T) {
			out, _ := sanitized(t, small(t, nil, jsonAt(sys, body)), testKey)
			if got := noticeIn(reportOf(t, out), fileOf(t, out, sys), "embedded"); got != c.notice {
				t.Errorf("embedded notice %v; want %v", got, c.notice)
			}
		})
	}
}

// The log entries of a trace are dropped by default as a capture's are: an entry's line and an untyped member's
// go, the collection keeps no member, nothing is collected from them and the report lists the drops. --keep-logs
// keeps them.
func TestTraceLogsDropped(t *testing.T) {
	const (
		entries = "/redfish/v1/Managers/1/LogServices/Log1/Entries"
		e1, e2  = entries + "/1", entries + "/2"
	)
	lines := []handLine{
		get(entries, 200, jsonType, `{"@odata.type": "#LogEntryCollection.LogEntryCollection", "Members": [{"@odata.id": "`+
			e1+`"}, {"@odata.id": "`+e2+`"}], "Members@odata.count": 2}`),
		get(e1, 200, jsonType, `{"@odata.type": "#LogEntry.v1_22_0.LogEntry", "Oem": {"SerialNumber": "SN-LOG-0001"}}`),
		get(e2, 200, jsonType, `{"Message": "untyped", "Oem": {"SerialNumber": "SN-LOG-0002"}}`),
		get(sys, 200, jsonType, `{"SerialNumber": "SN-LIVE-0001"}`),
	}
	paths := func(tr *trace.Trace) []string {
		var out []string
		for _, l := range tr.Lines {
			out = append(out, string(l.RawPath))
		}
		return out
	}
	t.Run("dropped by default", func(t *testing.T) {
		mapDir := filepath.Join(t.TempDir(), "map")
		_, out, tr := handled(t, lines, "--emit-map", mapDir)
		if got := paths(tr); !slices.Equal(got, []string{entries, sys}) {
			t.Errorf("lines %q; want the collection and the system alone", got)
		}
		coll := jsonOf(t, sideOf(t, out, tr.Lines[0].RespBody))
		if m, _ := coll["Members"].([]any); len(m) != 0 || coll["Members@odata.count"] != float64(0) {
			t.Errorf("the collection is %v; want no member", coll)
		}
		var drops []string
		for _, d := range reportAt(t, out).Drops {
			drops = append(drops, d.URL)
		}
		if !slices.Equal(drops, []string{e1, e2}) {
			t.Errorf("drops %q; want both entries", drops)
		}
		if held(t, mapDir, "SN-LOG-0001") || held(t, mapDir, "SN-LOG-0002") || !held(t, mapDir, "SN-LIVE-0001") {
			t.Error("the map holds what a dropped entry held, or misses the system's serial")
		}
	})
	t.Run("a coded collection past what a first read holds", func(t *testing.T) {
		var b bytes.Buffer
		zw := gzip.NewWriter(&b)
		fmt.Fprintf(zw, `{"@odata.type": "#LogEntryCollection.LogEntryCollection", "Description": "%s", "Members":`+
			` [{"@odata.id": "%s"}], "Members@odata.count": 1}`, strings.Repeat("x", 1<<20+1), e1)
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		_, out, tr := handled(t, []handLine{coded(entries, "gzip", b.Bytes()), lines[1], lines[3]})
		if got := paths(tr); !slices.Equal(got, []string{entries, sys}) {
			t.Errorf("lines %q; want the collection and the system alone", got)
		}
		zr, err := gzip.NewReader(bytes.NewReader(sideOf(t, out, tr.Lines[0].RespBody)))
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(zr)
		if err != nil {
			t.Fatal(err)
		}
		if m, _ := jsonOf(t, body)["Members"].([]any); len(m) != 0 {
			t.Errorf("the coded collection keeps %d members; want none", len(m))
		}
	})
	t.Run("kept with --keep-logs", func(t *testing.T) {
		mapDir := filepath.Join(t.TempDir(), "map")
		_, out, tr := handled(t, lines, "--keep-logs", "--emit-map", mapDir)
		if got := paths(tr); !slices.Equal(got, []string{entries, e1, e2, sys}) {
			t.Errorf("lines %q; want every line", got)
		}
		coll := jsonOf(t, sideOf(t, out, tr.Lines[0].RespBody))
		if coll["Members@odata.count"] != float64(2) || len(reportAt(t, out).Drops) != 0 {
			t.Errorf("the collection is %v and drops %v; want both members and no drop", coll, reportAt(t, out).Drops)
		}
		if !held(t, mapDir, "SN-LOG-0001") || !held(t, mapDir, "SN-LOG-0002") {
			t.Error("the map misses what a kept entry held")
		}
	})
}

// A capture redacts any header whose name holds token, auth, cookie or session, as a trace does, and sweeps an
// echo of its value; a challenge keeps its scheme, and any other header its value.
func TestCaptureSecretHeaders(t *testing.T) {
	secrets := map[string]string{
		"X-Session-Key":   "SessK3yValue0123456789ab",
		"X-Api-Token":     "ApiT0kenValue98765432xyz",
		"X-Session-Id":    "a1b2c3d4e5",
		"X-Subject-Token": "SubjT0kenValue1234567qrs",
	}
	hs := [][2]string{{"Content-Type", "application/json"}, {"WWW-Authenticate", `Digest realm="bmc", nonce="Ch4llNonce01"`},
		{"Authentication-Info", `nextnonce="NxtN0nce0123456789abcd"`}, {"X-Benign", "plain value"}}
	for _, k := range slices.Sorted(maps.Keys(secrets)) {
		hs = append(hs, [2]string{k, secrets[k]})
	}
	body := `{"Name": "x", "Oem": {"Echo": "` + secrets["X-Api-Token"] + `"}}`
	out, r := sanitized(t, small(t, nil, served{sys, body, hs}), testKey)
	d := openCapture(t, out)
	got := map[string]string{}
	for _, h := range d.Requests[lineOf(t, d, sys)].RespHeaders {
		got[h[0]] = h[1]
	}
	for k, v := range secrets {
		if got[k] != redaction(len(v)) {
			t.Errorf("%s is %q; want it redacted", k, got[k])
		}
	}
	if w := got["WWW-Authenticate"]; !strings.HasPrefix(w, "Digest realm=") || strings.Contains(w, "Ch4llNonce01") {
		t.Errorf("the challenge is %q; want its scheme kept and its nonce gone", w)
	}
	if w := got["Authentication-Info"]; w != `nextnonce="`+redaction(22)+`"` {
		t.Errorf("the authentication info is %q; want its parameter named and its value gone", w)
	}
	if got["X-Benign"] != "plain value" {
		t.Errorf("a header that holds no secret became %q", got["X-Benign"])
	}
	if left := remaining(t, out, r, secrets["X-Api-Token"]); len(left) > 0 {
		t.Errorf("the echo of a secret header is left: %q", left)
	}
}

// A body whose root names a JSON Schema is verbatim only where schemas are served; elsewhere it is sanitized as a
// resource with a notice, on both paths.
func TestSchemaRootPlaced(t *testing.T) {
	const sn, host = "SN-ROOT-0001", "roothost01"
	live := `{"$schema": "x", "SerialNumber": "` + sn + `", "HostName": "` + host + `"}`
	const schemaURL = "/redfish/v1/Schemas/RvRoot.v1_0_0.json"
	schema := `{"$schema": "x", "title": "RvRoot", "SerialNumber": {"description": "d"}}`
	t.Run("a capture", func(t *testing.T) {
		out, r := sanitized(t, small(t, nil, jsonAt(sys, live), jsonAt(schemaURL, schema)), testKey)
		rep := reportOf(t, out)
		if left := remaining(t, out, r, sn, host); len(left) > 0 || !noticeIn(rep, fileOf(t, out, sys), "schema") {
			t.Errorf("left %q, notice %v; want the values replaced and a notice", left,
				noticeIn(rep, fileOf(t, out, sys), "schema"))
		}
		if got := string(bodyFor(t, out, schemaURL)); got != schema || noticeIn(rep, fileOf(t, out, schemaURL), "schema") {
			t.Errorf("the served schema became %q, or was noticed", got)
		}
	})
	t.Run("a trace", func(t *testing.T) {
		r, out, tr := handled(t, []handLine{get(sys, 200, jsonType, live), get(schemaURL, 200, jsonType, schema)})
		rep := reportAt(t, out)
		if held(t, out, sn) || held(t, out, host) || !noticeIn(rep, "trace/bodies/1.resp", "schema") || r.code != 1 {
			t.Errorf("exit %d, notice %v; want the values replaced and a notice", r.code,
				noticeIn(rep, "trace/bodies/1.resp", "schema"))
		}
		if got := string(sideOf(t, out, tr.Lines[1].RespBody)); got != schema || noticeIn(rep, "trace/bodies/2.resp", "schema") {
			t.Errorf("the served schema became %q, or was noticed", got)
		}
	})
}

// A trace's answer that is not text is swept as its bytes, as a capture's body is, with its notice: an original or
// secret it holds is replaced, a shape no rule found is a finding, and an echo of a weak secret is listed for review;
// one with no echo is not listed.
func TestTraceBinarySwept(t *testing.T) {
	const tok = "Tok3nValue0123456789abcd"
	login := sent("POST", sessionsURL, jsonType, `{"UserName": "root", "Password": "calvin"}`, 400, jsonType, `{}`)
	binary := func(text string) handLine {
		bin := append([]byte{0xff, 0xfe, 0x00, 0x80}, []byte(text+" \xff")...)
		return handLine{line: trace.Line{RawPath: "/redfish/v1/dump", Path: "/redfish/v1/dump",
			ReqHeaderList: fields("X-Auth-Token", tok), RespHeaderList: fields("Content-Type", "application/octet-stream")},
			resp: bin, respType: "application/octet-stream"}
	}
	reviewed := func(rep wantReport) bool {
		return slices.ContainsFunc(rep.Review, func(r reviewLine) bool { return r.File == "trace/bodies/2.resp" })
	}
	t.Run("an echo", func(t *testing.T) {
		text := "unit " + fieldSN + " tok " + tok + " pw calvin mac aa:bb:cc:12:34:56 at https://binhost77.example/fw"
		r, out, tr := handled(t, []handLine{login, binary(text)}, "--map-in", fieldMap(t))
		got := sideOf(t, out, tr.Lines[1].RespBody)
		if bytes.Contains(got, []byte(fieldSN)) || bytes.Contains(got, []byte(tok)) || bytes.Contains(got, []byte("binhost77")) ||
			!bytes.HasPrefix(got, []byte{0xff, 0xfe}) {
			t.Errorf("the answer is %q; want its bytes kept and the serial, token and host swept", got)
		}
		rep := reportAt(t, out)
		if !findingIn(rep, "trace/bodies/2.resp", func(f reportFinding) bool {
			return f.Matcher == "not-json" && strings.Contains(f.Context, "swept as its bytes")
		}) || !reviewed(rep) || r.code != 1 || !findingIn(rep, "trace/bodies/2.resp", func(f reportFinding) bool {
			return f.Kind == "scan" && f.Matcher == "mac"
		}) {
			t.Errorf("exit %d, findings %+v, review %+v; want the bytes' notice, the MAC and the echo listed", r.code,
				rep.Findings, rep.Review)
		}
	})
	t.Run("no echo", func(t *testing.T) {
		_, out, _ := handled(t, []handLine{login, binary("unit nothing")})
		if reviewed(reportAt(t, out)) {
			t.Error("an answer with no echo is listed for review")
		}
	})
}

// An echo of a weak secret in another line's path or header value is listed for review at that line's record, as
// the scan numbers them: the header first.
func TestTraceWeakInLines(t *testing.T) {
	login := sent("POST", sessionsURL, jsonType, `{"UserName": "root", "Password": "calvin"}`, 400, jsonType, `{}`)
	inLines := func(rep wantReport) bool {
		return slices.Contains(rep.Review, reviewLine{"trace/trace.jsonl", "/3"})
	}
	for _, c := range []struct {
		name string
		line handLine
		want bool
	}{
		{"a path", get("/redfish/v1/Oem/calvin/x", 200, jsonType, `{}`), true},
		{"a header", withHeaders(get(sys, 200, jsonType, `{}`), "X-Note", "was calvin"), true},
		{"none", withHeaders(get(sys, 200, jsonType, `{}`), "X-Note", "was here"), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, out, _ := handled(t, []handLine{login, c.line})
			if got := inLines(reportAt(t, out)); got != c.want {
				t.Errorf("listed %v, want %v: %+v", got, c.want, reportAt(t, out).Review)
			}
		})
	}
}

// A trace's Content-Length is the number it reads as, so one written with leading zeros follows its body.
func TestTraceLengthNumber(t *testing.T) {
	body := `{"HostName": "` + fieldHost + `"}`
	for _, written := range []string{strconv.Itoa(len(body)), "00" + strconv.Itoa(len(body))} {
		t.Run(written, func(t *testing.T) {
			l := withHeaders(get(sys, 200, jsonType, body), "Content-Length", written)
			_, out, tr := handled(t, []handLine{l}, "--map-in", fieldMap(t))
			n := len(sideOf(t, out, tr.Lines[0].RespBody))
			if n == len(body) {
				t.Fatal("the sweep did not change the body's length")
			}
			for _, h := range tr.Lines[0].RespHeaderList {
				if h.Name == "Content-Length" && string(h.Value) != strconv.Itoa(n) {
					t.Errorf("Content-Length %s for %d bytes", h.Value, n)
				}
			}
		})
	}
}

// A waiver a trace's scan used is not listed unused in a run with an input; one no scan used is.
func TestTraceWaiversUsed(t *testing.T) {
	trc := handTrace(t, handHost, []handLine{get(sys, 200, textType, "plain text answer")}, "", nil)
	in := small(t, nil, jsonAt(sys, `{"Name": "x"}`))
	run := func(extra ...string) (ran, wantReport) {
		base := t.TempDir()
		rep := filepath.Join(base, "report.json")
		r := runTraced(t, append([]string{"--in", in, "--out", filepath.Join(base, "o"), "--trace", trc, "--trace-out",
			filepath.Join(base, "t"), "--key", keyFile(t, testKey), "--report", rep}, extra...)...)
		var doc wantReport
		if err := json.Unmarshal(readFile(t, rep), &doc); err != nil {
			t.Fatal(err)
		}
		return r, doc
	}
	_, first := run()
	var ws []waiverLine
	for _, f := range first.Findings {
		ws = append(ws, waiverFor(f, "test"))
	}
	if !slices.ContainsFunc(ws, func(w waiverLine) bool { return strings.HasPrefix(w.File, "trace/") }) {
		t.Fatalf("no finding in the trace to waive: %+v", first.Findings)
	}
	stray := waiverLine{"trace/bodies/9.resp", "", 0, "not-json", "", 0, "test"}
	r, rep := run("--waivers", writeTemp(t, "w.txt", waivers(append(ws, stray)...)))
	if r.code != 0 || !slices.Equal(rep.UnusedWaivers, []waiverLine{stray}) {
		t.Errorf("exit %d, unused %+v; want only the waiver no scan used", r.code, rep.UnusedWaivers)
	}
}

// A run of the paired inputs alone prints where its report is, and what it kept, as a run with an input does.
func TestPairedSummary(t *testing.T) {
	r, out, _ := handled(t, []handLine{get(sys, 200, jsonType, `{"Oem": {"`+fieldSN+`": {}}}`)}, "--map-in", fieldMap(t))
	report := filepath.Join(filepath.Dir(out), "report.json")
	if !strings.Contains(r.stdout, "tyto record sanitize: report "+report+"\n") ||
		!strings.Contains(r.stdout, `tyto record sanitize: kept serial in "trace/bodies/1.resp"`) {
		t.Errorf("stdout %q; want the report and the kept serial", r.stdout)
	}
}

// A run of the paired inputs alone draws its pseudonyms as a run with an input does: a serial pseudonym the scan
// would report is drawn again.
func TestPairedReported(t *testing.T) {
	const serial = "12345678-1234-1234-1234-123456789012"
	body := `{"SerialNumber": "` + serial + `"}`
	r, out, tr := handled(t, []handLine{get(sys, 200, jsonType, body)})
	got, _ := jsonOf(t, sideOf(t, out, tr.Lines[0].RespBody))["SerialNumber"].(string)
	if r.code != 0 || got == serial || regexp.MustCompile(`[0-9]`).MatchString(got) {
		t.Errorf("exit %d, the serial became %q; want a pseudonym the scan never reports", r.code, got)
	}
}

// A run of the paired inputs alone refuses an --emit-map it cannot place before it reads its inputs, and takes
// away the map, and only that, when it fails.
func TestPairedEmitMap(t *testing.T) {
	t.Run("placed first", func(t *testing.T) {
		bad := t.TempDir()
		if err := os.WriteFile(filepath.Join(bad, trace.File), []byte("not a trace\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		base := t.TempDir()
		r := runTraced(t, "--trace", bad, "--trace-out", filepath.Join(base, "t"), "--key", keyFile(t, testKey),
			"--emit-map", filepath.Join(bad, "map"))
		if r.code != 2 || !strings.Contains(r.stderr, "--emit-map must be a new path") {
			t.Errorf("exit %d, %q; want the map refused first", r.code, r.stderr)
		}
	})
	t.Run("cleaned up", func(t *testing.T) {
		trc := handTrace(t, handHost, []handLine{get(sys, 200, jsonType, `{"MACAddress": "aa:bb:cc:12:34:56"}`)}, "", nil)
		first := filepath.Join(t.TempDir(), "map")
		if r := runTraced(t, "--trace", trc, "--trace-out", filepath.Join(t.TempDir(), "t"), "--key", keyFile(t, testKey),
			"--emit-map", first); r.code != 0 && r.code != 1 {
			t.Fatalf("exit %d: %q", r.code, r.stderr)
		}
		base := t.TempDir()
		r := runTraced(t, "--trace", trc, "--trace-out", filepath.Join(base, "t"), "--key", keyFile(t, testKey),
			"--map-in", first, "--replace-oui", "--emit-map", filepath.Join(base, "a", "b", "map"))
		if left := entries(t, filepath.Join(base, "a", "b")); r.code != 2 || len(left) != 0 ||
			absent(t, filepath.Join(base, "a", "b")) {
			t.Errorf("exit %d, %v: want a refusal that leaves the directories it made empty, and no map", r.code, left)
		}
	})
}

// outputLines is the report's hash of the files under dir, each named after prefix, the root marker left out
// when skipMarker.
func outputLines(t *testing.T, dir, prefix string, skipMarker bool) []string {
	t.Helper()
	var lines []string
	for name, data := range files(t, dir) {
		if skipMarker && name == marker.Name {
			continue
		}
		lines = append(lines, prefix+name+"\x00"+sum(string(data))+"\n")
	}
	return lines
}

// Both kinds of run name a trace output's files trace/... in the report's hash, its marker left out.
func TestTraceOutputHash(t *testing.T) {
	trc := handTrace(t, handHost, []handLine{get(sys, 200, textType, "plain text answer")}, "", nil)
	want := func(lines []string) string {
		slices.Sort(lines)
		return sum(strings.Join(lines, ""))
	}
	t.Run("the paired inputs alone", func(t *testing.T) {
		r, out := sanitizeHand(t, trc, testKey)
		got := reportAt(t, out).OutputSHA256
		if r.code != 1 || got != want(outputLines(t, out, "trace/", true)) {
			t.Errorf("exit %d, hash %s; want the trace's files under trace/, the marker out", r.code, got)
		}
	})
	t.Run("with an input", func(t *testing.T) {
		base := t.TempDir()
		o, to, rep := filepath.Join(base, "o"), filepath.Join(base, "t"), filepath.Join(base, "report.json")
		r := runTraced(t, "--in", small(t, nil, jsonAt(sys, `{"Name": "x"}`)), "--out", o, "--trace", trc, "--trace-out", to,
			"--key", keyFile(t, testKey), "--report", rep)
		var doc wantReport
		if err := json.Unmarshal(readFile(t, rep), &doc); err != nil {
			t.Fatal(err)
		}
		lines := append(outputLines(t, o, "", false), outputLines(t, to, "trace/", true)...)
		if r.code != 1 || doc.OutputSHA256 != want(lines) {
			t.Errorf("exit %d, hash %s; want the trace's files under trace/, the marker out", r.code, doc.OutputSHA256)
		}
	})
}

// credentialNote is all a credential finding's context may say.
var credentialNote = regexp.MustCompile(`^a (string of [0-9]+ bytes (under a credential-like name no rule classes(; (no ` +
	`attribute registry found|registry lacks the attribute|registry types it (Enumeration|String|Integer|Boolean|Password|` +
	`other)|value not listed|registry bound passed|registry copies disagree))?|a registry gives as a password's value)|` +
	`number of [0-9]+ digits under a credential-like name no rule classes)$`)

// FuzzScanBody fuzzes one body served at one place, in a capture and as a trace's answer: neither run fails, and the
// one body scan both share gives the trace's answer every notice it gives the capture's body. A trace's is read with
// no rule exempting any of it, so it may have more. A credential finding's context gives a length and nothing of the body.
func FuzzScanBody(f *testing.F) {
	inner := `{"SerialNumber": "SN-EMB-0001", "HostName": "embhost01"}`
	for _, s := range []string{
		`{"SerialNumber": "SN-EMB-0001", "Oem": {"Blob": ` + quoted(inner[:len(inner)-1]) + `}}`,
		`{"Oem": {"Blob": ` + quoted(`{"A": `+quoted(`{"B": `+quoted(inner)+`}`)+`}`) + `}}`,
		`{"Oem": {"Blob": ` + quoted(inner) + `}}`,
		`{"$schema": "x", "SerialNumber": "SN-ROOT-0001", "HostName": "roothost01"}`,
		`{"$id": "x", "title": "RvRoot", "SerialNumber": {"description": "d"}}`,
		`{"@odata.type": "#MessageRegistry.v1_6_0.MessageRegistry", "Messages": {}}`,
		`{"Attributes": {"IpmiPwd": "pwd-fz-1", "Keys": ["k-fz-2"], "AdminPassword": "pw-fz-3", "KeyType": "SSH"}}`,
		`{"Oem": {"V": {"BootPwd": 73019428, "ApiKey": {"Value": "k-fz-4"}}}}`,
		`{"RegistryEntries": {"Attributes": [{"Type": "Password", "CurrentValue": "pw-fz-5"}]}}`,
		`{"@odata.type": "#AttributeRegistry.v1_3_8.AttributeRegistry", "Id": "RvFz.v1_0_0", "RegistryEntries": ` +
			`{"Attributes": [{"AttributeName": "RvSetupPwdLock", "Type": "Enumeration", "Value": [{"ValueName": "Locked"}]}]}}`,
		`{"@odata.type": "#Bios.v1_2_0.Bios", "AttributeRegistry": "RvFz.v1_0_0", "Attributes": {"RvSetupPwdLock": "Locked"}}`,
		`{"@odata.type": "#Bios.v1_2_0.Bios", "Attributes": {"RvSetupPwdLock": "Locked", "RvList": {"RvBootPwd": "Locked"}}}`,
		`{"Oem": {"Rv": {"RvAccessToken": "Automatic"}}, "ControlMode": "Automatic", "enum": ["Automatic"]}`,
		"\xff\xfe\x00\x80unit SN-FIELD-0001 mac aa:bb:cc:12:34:56 \xff", "plain text answer", "",
	} {
		for at := range 4 {
			f.Add(uint8(at), []byte(s))
		}
	}
	urls := []string{sys, "/redfish/v1/Schemas/RvRoot.v1_0_0.json", "/redfish/v1/Registries/Rv.1.0.0.json",
		"/redfish/v1/Managers/1/Oem/RvSchema"}
	notices := func(r wantReport, file string) []string {
		var out []string
		for _, x := range r.Findings {
			if x.File == file && x.Kind == "notice" && x.Matcher != "registry" && !slices.Contains(out, x.Matcher) {
				out = append(out, x.Matcher)
			}
		}
		slices.Sort(out)
		return out
	}
	f.Fuzz(func(t *testing.T, at uint8, body []byte) {
		url := urls[int(at)%len(urls)]
		hs := [][2]string{{"Content-Type", "application/json"}}
		out := filepath.Join(t.TempDir(), "out")
		cr := runCommand(t, "--in", small(t, nil, served{url, string(body), hs}), "--out", out, "--key",
			keyFile(t, testKey), "--keep-logs")
		tr, tout := sanitizeHand(t, handTrace(t, handHost, []handLine{get(url, 200, jsonType, string(body))}, "", nil),
			testKey, "--keep-logs")
		if cr.code > 2 || tr.code > 2 {
			t.Fatalf("exit %d and %d (%q, %q)", cr.code, tr.code, cr.stderr, tr.stderr)
		}
		if cr.code == 2 || tr.code == 2 || len(body) == 0 {
			return
		}
		for _, x := range reportOf(t, out).Findings {
			if x.Matcher == "credential" && !credentialNote.MatchString(x.Context) {
				t.Errorf("a credential finding's context is %q, not the fixed words and a length", x.Context)
			}
		}
		got, want := notices(reportAt(t, tout), "trace/bodies/1.resp"), notices(reportOf(t, out), fileOf(t, out, url))
		if slices.ContainsFunc(want, func(m string) bool { return !slices.Contains(got, m) }) {
			t.Errorf("the trace's notices %q, the capture's %q", got, want)
		}
	})
}

// A credential value of digits alone, at least 16 of them, is an echoed secret on both paths: redacted in its header
// and swept from a body that echoes it. One of 15 is redacted in its header alone.
func TestDigitCredentials(t *testing.T) {
	const long, short = "7301942856123498", "730194285612349"
	for _, c := range []struct {
		name, header, value string
		swept               bool
	}{
		{"a 16-digit cookie", "Cookie", long, true},
		{"a 16-digit token", "X-Auth-Token", long, true},
		{"a 15-digit cookie", "Cookie", short, false},
	} {
		hv := c.value
		if c.header == "Cookie" {
			hv = "sid=" + c.value
		}
		body := `{"Echo": "` + c.value + `", "Note": "id ` + c.value + ` here"}`
		t.Run(c.name+" in a trace", func(t *testing.T) {
			_, out, tr := handled(t, []handLine{get("/redfish/v1/x", 200, jsonType, `{}`, c.header, hv),
				get(sys, 200, jsonType, body)})
			if got := string(tr.Lines[0].ReqHeaderList[0].Value); got != redaction(len(hv)) {
				t.Errorf("the %s header is %q; want it redacted", c.header, got)
			}
			if got := held(t, out, c.value); got == c.swept {
				t.Errorf("the echo is left %v; want it swept %v", got, c.swept)
			}
		})
		t.Run(c.name+" in a capture", func(t *testing.T) {
			name := c.header
			if name == "Cookie" {
				name = "Set-Cookie"
			}
			hs := [][2]string{{"Content-Type", "application/json"}, {name, hv}}
			out, r := sanitized(t, small(t, nil, served{sys, body, hs}), testKey)
			d := openCapture(t, out)
			for _, h := range d.Requests[lineOf(t, d, sys)].RespHeaders {
				if h[0] == name && h[1] != redaction(len(hv)) {
					t.Errorf("the %s header is %q; want it redacted", name, h[1])
				}
			}
			if left := remaining(t, out, r, c.value); (len(left) > 0) == c.swept {
				t.Errorf("the echo is left %q; want it swept %v", left, c.swept)
			}
		})
	}
}
