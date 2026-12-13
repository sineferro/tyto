// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sineferro/tyto/internal/format/trace"
	"github.com/sineferro/tyto/internal/identity"
	"github.com/sineferro/tyto/internal/scan"
	"github.com/sineferro/tyto/sanitize"
	"github.com/sineferro/tyto/testing/fixtures"
)

func FuzzWaivers(f *testing.F) {
	good := waivers(waiverLine{"bodies/31.json", "/ResidueMac", 0, "mac", "", 0, "test residue"})
	extra := `{"file": "a", "pointer": "/x", "offset": 0, "matcher": "mac", "reason": "r", "extra": 1}` + "\n"
	cred := `{"file": "a", "pointer": "/x", "offset": 0, "matcher": "credential", "name": "VncPwd", "length": 8, "reason": "r"}`
	for _, s := range []string{good, `{"waivers": 1}` + "\n", good + extra, good + "{} {}\n", "", "umbrellacorp\n\n  Site-7 \n",
		"\x00\xff", good + cred + "\n"} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		if w, err := sanitize.ParseWaivers([]byte(good)); err != nil || len(w) != 1 || w[0].Pointer != "/ResidueMac" {
			t.Fatalf("a good waiver file gave %+v, %v", w, err)
		}
		if w, err := sanitize.ParseWaivers(data); err == nil {
			if len(data) > 1<<20 {
				t.Fatalf("a waiver file of %d bytes was read", len(data))
			}
			var again bytes.Buffer
			again.WriteString(`{"waivers": 2}` + "\n")
			for _, x := range w {
				line, _ := json.Marshal(x)
				again.Write(append(line, '\n'))
			}
			if back, err := sanitize.ParseWaivers(again.Bytes()); err != nil || !reflect.DeepEqual(back, w) {
				t.Fatalf("waivers %+v do not read back: %+v, %v", w, back, err)
			}
		}
		if words, err := sanitize.ParseDenylist(data); err == nil {
			if len(data) > 1<<20 {
				t.Fatalf("a denylist of %d bytes was read", len(data))
			}
			for _, w := range words {
				if w == "" || strings.TrimSpace(w) != w || strings.Contains(w, "\n") {
					t.Fatalf("the denylist %q gave the word %q", data, w)
				}
			}
		}
	})
}

var (
	fuzzNamesOnce sync.Once
	fuzzNames     map[string]bool
)

// shippedNames is the vendored vocabulary, read once.
func shippedNames(t *testing.T) map[string]bool {
	t.Helper()
	fuzzNamesOnce.Do(func() { _, _, fuzzNames = vocabulary(t) })
	return fuzzNames
}

// fuzzRun sanitizes a capture of the bodies given, and holds what every run must: no exit but 0, 1 or 2; an
// output no larger than a small multiple of the input; every pointer the report shows made only of segments the
// vocabulary allows; and none of the originals given in one.
func fuzzRun(t *testing.T, originals []string, rs ...served) (string, ran) {
	t.Helper()
	in := small(t, nil, rs...)
	size := 0
	for _, r := range rs {
		size += len(r.url) + len(r.body)
	}
	out := t.TempDir() + "/out"
	r := runCommand(t, "--in", in, "--out", out, "--key", keyFile(t, testKey))
	switch r.code {
	case 2:
		return "", r
	case 0, 1:
	default:
		t.Fatalf("exited %d (stderr %q)", r.code, r.stderr)
	}
	total := 0
	for _, data := range files(t, out) {
		total += len(data)
	}
	if total > 8*size+1<<20 {
		t.Errorf("an input of %d bytes gave an output of %d", size, total)
	}
	names := shippedNames(t)
	report := reportOf(t, out)
	var shown []string
	for _, f := range report.Findings {
		if strings.HasPrefix(f.File, "bodies/") {
			shown = append(shown, f.Pointer)
		}
	}
	for _, e := range report.Review {
		shown = append(shown, e.Pointer)
	}
	for _, x := range report.Findings {
		if x.SHA256 != wantPlaceSum(x.File, x.Pointer, x.Offset, x.Matcher, x.Kind) {
			t.Errorf("finding %+v: its hash is not of its place", x)
		}
	}
	for _, p := range shown {
		for _, seg := range strings.Split(strings.TrimPrefix(p, "/"), "/") {
			if p != "" && !segmentShown(names, seg) {
				t.Errorf("the pointer %q shows %q", p, seg)
			}
		}
		for _, o := range originals {
			if len(o) >= 4 && !names[o] && strings.Contains(p, o) {
				t.Errorf("the pointer %q shows the original %q", p, o)
			}
		}
	}
	return out, r
}

// FuzzSchemaBodies fuzzes a body served both live and as a schema document.
func FuzzSchemaBodies(f *testing.F) {
	for _, s := range []string{
		`{"$schema": "x", "SerialNumber": {"description": "The unit serial text"}, "default": 9988776650}`,
		`{"$id": "x", "Description": "y", "SerialNumber": "RVSER32101", "@odata.type": "#ComputerSystem.v1_0_0.ComputerSystem"}`,
		`{"SerialNumber": "RVSER32102", "@odata.id": "/redfish/v1/Systems/1/b", "$schema": "x"}`,
		`{"$id": "x", "Nested": {"@odata.id": "/y"}, "SerialNumber": {"description": "t"}}`,
		`{"Password": {"type": "plain", "Value": "rvpw31secret"}}`, `{"type": "x", "Password": "p", "SerialNumber": "s"}`,
		`{"Oem": {"E": {"Password": {"` + `\` + `u0074ype": "RvEscapedText"}}}}`,
		`{"RvAccessToken": "Automatic", "enum": ["Automatic"], "enumDescriptions": {"Automatic": "Automatic."}}`,
		`{"RvAccessToken": "AUTOMATIC", "ControlMode": "Automatic"}`} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, body string) {
		if !json.Valid([]byte(body)) {
			return
		}
		fuzzRun(t, nil, jsonAt(sys, `{"SerialNumber": "RVSER32199"}`), jsonAt(sys+"/x", body),
			jsonAt("/redfish/v1/Schemas/X.json", body))
	})
}

// FuzzEmbeddedJSON fuzzes the text of a string that may hold JSON, escapes, spaces, arrays and depth.
func FuzzEmbeddedJSON(f *testing.F) {
	bs := `\`
	for _, s := range []string{
		`{"LicenseId": "RVLIC0077",  "Signature": "UExBTlRFRC1MSUNFTlNFLVNJR05BVFVSRS1FTUJFRERFRC0wMDAx",` +
			` "SerialNumber": "RVSER21801"}`,
		`{"Signature": "UExBTlRFRC1MSUNFTlNFLVNJR05BVFVSRS1FTUJFRERFRC0w` + bs + `/RVSIG1", "SerialNumber": "RVSER` + bs +
			`u00391805", "Password": "rv` + bs + `"pw91806"}`,
		` {"SerialNumber": "RVSER21810"}`, `[{"SerialNumber": "RVSER21811"}]`,
		`{"Next": "{\"Inner\": \"{\\\"SerialNumber\\\": \\\"RVSER21803\\\"}\"}"}`, `{"Signature": broken`} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, inner string) {
		body, err := json.Marshal(map[string]any{"Oem": map[string]any{"Rv": map[string]string{"LicenseData": inner}}})
		if err != nil {
			return
		}
		fuzzRun(t, nil, jsonAt(sys, string(body)))
	})
}

// FuzzFreeText fuzzes a shape member's text: MAC labels and MAC(...), padded addresses, HD( GUIDs, URLs.
func FuzzFreeText(f *testing.F) {
	for _, s := range []string{"PXE (MAC 02:00:00:D1:E2:F1) IPv4 203.0.113.101",
		"PciRoot(0x0)/Pci(0x1C,0x0)/MAC(001122334455,0x1)/MAC(AABBCCDDEEFA,0x1)",
		"a mac:0A1B2C3D4E71 b Mac=0A1B2C3D4E72 c HWaddr:0A1B2C3D4E73", "Port 203.000.113.131",
		"HD(2,GPT,6b3a0c5e-1d2f-4a8b-9c7d-0e1f2a3b4c6e,0x800,0x100)", strings.Repeat("HD(", 300),
		"see https://rvu1:rvp1secret@rvhostc1.example:8443/x?token=rvtokc1&sig=rvsigc1 now",
		"//rvu5:rvp5secret@rvsmbc5/share", "203.0.113.166:/export/x", "http://[2001:db8:8000::c4]:8080/x", "Slot 1: /dev/sda",
		"via 203.000.113.087/24", "Uri(ftp://u:p,w@rvpun9.example) MAC( 0A1B2C5A4D63 ) fd12::11:22:33:44:55:66"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, text string) {
		body, err := json.Marshal(map[string]any{"DisplayName": text, "Image": text, "MessageArgs": []string{text}})
		if err != nil {
			return
		}
		fuzzRun(t, nil, jsonAt(sys, string(body)))
	})
}

// FuzzPointerMask fuzzes a member name above a finding, in a live body and a verbatim one: a pointer shows it only
// as the vocabulary allows, never as an index, and never an original.
func FuzzPointerMask(f *testing.F) {
	for _, s := range []string{"Status", "RvExtra", "804193726551", "@RVSER44001", "Members@odata.count",
		"Members@rvhost44.example", "#ComputerSystem.Reset", "#RvVendor.Reset", "#System.Reset", "Status@odata.id",
		"Members@Redfish.Alias", "RVSER12345", "a/b~c", ""} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, name string) {
		body, err := json.Marshal(map[string]any{"SerialNumber": "RVSER12345", "AssetTag": name,
			name: map[string]string{"Description": "0E:11:22:33:44:55"}})
		if err != nil {
			return
		}
		// A verbatim document keeps the shape below the name, so its scan finding sits under the name.
		schema, err := json.Marshal(map[string]any{name: map[string]string{"target": "0E:11:22:33:44:56"}})
		if err != nil {
			return
		}
		out, _ := fuzzRun(t, []string{name, "RVSER12345"}, jsonAt(sys, string(body)), jsonAt(shapeSchema, string(schema)))
		if out == "" {
			return
		}
		for _, x := range reportOf(t, out).Findings {
			seg, _, _ := strings.Cut(strings.TrimPrefix(x.Pointer, "/"), "/")
			if x.Kind == "scan" && strings.HasSuffix(x.Pointer, "/Description") && maskedSegment.MatchString(seg) &&
				!strings.HasPrefix(seg, "<match>") {
				t.Errorf("the member name %q shows as the index %q", name, seg)
			}
		}
	})
}

// FuzzWaiverFields fuzzes one field of a version 2 waiver: any field but the five is refused.
func FuzzWaiverFields(f *testing.F) {
	for _, s := range []string{"sha256", "kind", "extra", "reason", "offset", "", "name", "length"} {
		f.Add(s)
	}
	allowed := map[string]bool{"file": true, "pointer": true, "offset": true, "matcher": true, "reason": true}
	f.Fuzz(func(t *testing.T, field string) {
		entry := map[string]any{"file": "bodies/1.json", "pointer": "/<match>", "offset": 0, "matcher": "mac", "reason": "r"}
		if !allowed[field] {
			entry[field] = "x"
		}
		line, err := json.Marshal(entry)
		if err != nil {
			return
		}
		w, err := sanitize.ParseWaivers([]byte(`{"waivers": 2}` + "\n" + string(line) + "\n"))
		switch {
		case allowed[field] && (err != nil || len(w) != 1):
			t.Errorf("a waiver of the five fields was refused: %v", err)
		case !allowed[field] && err == nil:
			t.Errorf("a waiver with the field %q was read", field)
		}
	})
}

// FuzzCaptureDirInput fuzzes the files of a marked capture directory that a run decodes, requests.jsonl, links.jsonl
// and volatile.json, beside the body its first line names: sanitize and verify each read it within the bounds, or
// refuse it quoting nothing.
func FuzzCaptureDirInput(f *testing.F) {
	key := fuzzKey(f)
	type files struct{ requests, links, volatile string }
	of := func(dir string) files {
		read := func(name string) string {
			data, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil {
				f.Fatal(err)
			}
			return string(data)
		}
		return files{read("requests.jsonl"), read("links.jsonl"), read("volatile.json")}
	}
	good := []files{
		of(amplifier{lines: 2, req: 3, resp: 2, links: 2}.write(f)),
		of(amplifier{volatile: volatileOf(f, 4<<10)}.write(f)),
	}
	for _, g := range good {
		f.Add([]byte(g.requests), []byte(g.links), []byte(g.volatile))
	}
	base := good[0]
	for _, s := range []files{
		of(amplifier{lines: 1, resp: lineHeaders + 1}.write(f)),
		{base.requests + `{"seq":9,"phase":"crawl","reqHeaders":[["X-A","` + canary + `"`, base.links, base.volatile},
		{base.requests, `{"from":"` + canary + `","action":"none"}`, base.volatile},
		{base.requests, base.links, `{"complete":false,"resources":[` + strings.Repeat("{},", 300) + "{}]}\n"},
		{base.requests, base.links, `{"complete":false,"resources":[{"url":"` + canary + `"}]}`},
		{"", "", ""},
	} {
		f.Add([]byte(s.requests), []byte(s.links), []byte(s.volatile))
	}
	f.Fuzz(func(t *testing.T, requests, links, volatile []byte) {
		in := amplifier{}.write(t)
		for name, data := range map[string][]byte{"requests.jsonl": requests, "links.jsonl": links,
			"volatile.json": volatile} {
			writtenFile(t, filepath.Join(in, name), data)
		}
		size := len(requests) + len(links) + len(volatile)
		r := sanitizeFuzzed(t, size, in, "--key", key)
		mustAccept(t, slices.Contains(good, files{string(requests), string(links), string(volatile)}), r)
		v := runCommand(t, "verify", "--in", in)
		if v.code != 0 && v.code != 1 && v.code != 2 {
			t.Fatalf("verify exited %d (stderr %q)", v.code, v.stderr)
		}
		if text := v.text(); v.code == 2 && (strings.Contains(text, canary) || len(text) > 4<<10) {
			t.Fatalf("verify's refusal quotes its input: %q", text)
		}
	})
}

// fuzzKey is the key file every fuzzed run reads, written once.
func fuzzKey(f *testing.F) string {
	f.Helper()
	p := filepath.Join(f.TempDir(), "sanitize.key")
	if err := os.WriteFile(p, testKey, 0o600); err != nil {
		f.Fatal(err)
	}
	return p
}

// fuzzedRun is one sanitize run over fuzzed input: what it printed, its exit code, and where it wrote.
type fuzzedRun struct {
	ran
	out, report string
}

// sanitizeFuzzed runs tyto capture sanitize on in, writing to a new path, and holds what every run over any input keeps:
// no internal error, allocations bounded by the input's size, and a refusal that writes nothing and quotes nothing.
func sanitizeFuzzed(t *testing.T, size int, in string, extra ...string) fuzzedRun {
	t.Helper()
	out := filepath.Join(t.TempDir(), "out")
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	r := runCommand(t, append([]string{"--in", in, "--out", out}, extra...)...)
	runtime.ReadMemStats(&after)
	if r.code != 0 && r.code != 1 && r.code != 2 {
		t.Fatalf("exited %d on an input of %d bytes (stderr %q)", r.code, size, r.stderr)
	}
	if grown := after.TotalAlloc - before.TotalAlloc; grown > 256<<20+256*uint64(size) {
		t.Fatalf("%d bytes allocated for an input of %d bytes", grown, size)
	}
	if r.code == 2 {
		if !absent(t, out) || !absent(t, defaultReport(out)) {
			t.Fatal("a refusal wrote its output or report")
		}
		if text := r.text(); strings.Contains(text, canary) || len(text) > 4<<10 {
			t.Fatalf("a refusal quotes its input: %q", text)
		}
	}
	return fuzzedRun{r, out, defaultReport(out)}
}

// untouched says whether the run collected no original and redacted nothing in place, so its output must be its
// input byte for byte.
func untouched(t *testing.T, report string) bool {
	t.Helper()
	var doc struct {
		Counts struct {
			Classes  map[string]int
			Redacted *int
		}
	}
	if err := json.Unmarshal(readFile(t, report), &doc); err != nil {
		t.Fatalf("the report does not parse: %v", err)
	}
	if doc.Counts.Redacted == nil {
		t.Fatal("the report does not count the values redacted in place")
	}
	return len(doc.Counts.Classes) == 0 && *doc.Counts.Redacted == 0
}

// mustAccept fails a run of a seed that is well formed and was refused.
func mustAccept(t *testing.T, good bool, r fuzzedRun) {
	t.Helper()
	if good && r.code == 2 {
		t.Fatalf("a well-formed input was refused (stderr %q)", r.stderr)
	}
}

func FuzzIPMIInput(f *testing.F) {
	key := fuzzKey(f)
	type pair struct{ fru, lan string }
	good := []pair{
		{"FRU Device Description : Builtin FRU Device (ID 0)\n Product Serial        : PSER-0001A\n",
			"IP Address              : 203.0.113.17\nMAC Address             : 02:00:00:a1:b2:c3\n"},
		{" Board Product         : Model X   ", "Set in Progress         : Set Complete\n"},
	}
	for _, p := range good {
		f.Add([]byte(p.fru), []byte(p.lan))
	}
	f.Add([]byte("\x00"+canary+"\n"), []byte("IP Address : 203.0.113.17\n"))
	f.Add([]byte("Product Serial: "+canary+"\n"), []byte("x\x00y"))
	f.Add([]byte(""), []byte(""))
	f.Fuzz(func(t *testing.T, fru, lan []byte) {
		in := filepath.Join(t.TempDir(), "ipmi")
		if err := os.Mkdir(in, 0o700); err != nil {
			t.Fatal(err)
		}
		writtenFile(t, filepath.Join(in, "fru"), fru)
		writtenFile(t, filepath.Join(in, "lan-print"), lan)
		r := sanitizeFuzzed(t, len(fru)+len(lan), in, "--key", key)
		mustAccept(t, slices.Contains(good, pair{string(fru), string(lan)}), r)
		if bytes.IndexByte(fru, 0) >= 0 || bytes.IndexByte(lan, 0) >= 0 {
			if r.code != 2 {
				t.Fatalf("a binary dump was sanitized: exited %d", r.code)
			}
			return
		}
		if r.code == 2 {
			return
		}
		for name, data := range map[string][]byte{"fru": fru, "lan-print": lan} {
			got := readFile(t, filepath.Join(r.out, name))
			if bytes.Count(got, []byte("\n")) != bytes.Count(data, []byte("\n")) {
				t.Fatalf("%s: %d lines became %d", name, bytes.Count(data, []byte("\n")), bytes.Count(got, []byte("\n")))
			}
			if untouched(t, r.report) && !bytes.Equal(got, data) {
				t.Fatalf("%s with nothing to replace did not come out byte for byte", name)
			}
		}
		if n := len(outputFiles(t, r.out)); n != 2 {
			t.Fatalf("the output holds %d files, want the two dumps", n)
		}
	})
}

func FuzzIdentityMapInput(f *testing.F) {
	key := fuzzKey(f)
	in := filepath.Join(f.TempDir(), "capture")
	if _, err := fixtures.Build(mockup, in, fixtures.CaptureDir, 1, now, nil); err != nil {
		f.Fatal(err)
	}
	captureSize := 0
	filepath.WalkDir(in, func(p string, d os.DirEntry, err error) error {
		if info, ierr := os.Lstat(p); err == nil && ierr == nil && info.Mode().IsRegular() {
			captureSize += int(info.Size())
		}
		return err
	})
	head := func(id string) string {
		h, _ := json.Marshal(map[string]any{"identityMap": 1, "keyId": id, "sanitizer": "fuzz",
			"created": "2026-12-01T10:00:00Z"})
		return string(h) + "\n"
	}
	// A map line is read only with the pseudonym this run draws for it.
	drawn, err := identity.Pseudonyms(testKey, []identity.Original{{Class: identity.Serial, Value: "S-PLANTED-0001"}},
		identity.Options{Reported: func(t string) bool { return len(scan.Text(t, false)) > 0 }})
	if err != nil {
		f.Fatal(err)
	}
	line := `{"class": "serial", "original": "S-PLANTED-0001", "pseudonym": "` + drawn[0] + `"}` + "\n"
	good := []string{head(wantKeyID(testKey)), head(wantKeyID(testKey)) + line}
	for _, s := range good {
		f.Add([]byte(s))
	}
	for _, s := range []string{head("") + line, head(wantKeyID(otherKey)) + line, head(wantKeyID(testKey)) + "{" + canary + "\n",
		head(wantKeyID(testKey)) + `{"class": "bogus", "original": "` + canary + `", "pseudonym": "x"}` + "\n", "", "{}\n"} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		dir := filepath.Join(t.TempDir(), "map")
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		writtenFile(t, filepath.Join(dir, identityMapFile), data)
		r := sanitizeFuzzed(t, captureSize+len(data), in, "--key", key, "--map-in", dir)
		mustAccept(t, slices.Contains(good, string(data)), r)
		if r.code == 2 {
			return
		}
		first, _, _ := bytes.Cut(data, []byte("\n"))
		var h mapHeader
		dec := json.NewDecoder(bytes.NewReader(first))
		dec.DisallowUnknownFields()
		if dec.Decode(&h) != nil || h.IdentityMap != 1 || h.KeyID != wantKeyID(testKey) || len(data) > 64<<20 {
			t.Fatalf("a map with the header %q, of %d bytes, was read", first, len(data))
		}
	})
}

// Only a capture directory and a directory of IPMI dumps are inputs: a regular file, a layout's files and any mix
// of two forms are refused, whatever they hold.
func FuzzDetection(f *testing.F) {
	key := fuzzKey(f)
	marks := []string{"capture.json", "requests.jsonl", "index.json", "fru", "sdr"}
	const asFile = 1 << 5
	goodFru, goodRoot := " Product Serial        : PSER-0001A\n", `{"@odata.id": "/redfish/v1"}`
	f.Add(uint8(1<<3), []byte(goodFru))
	f.Add(uint8(1<<2), []byte(goodRoot))
	f.Add(uint8(1<<0|1<<2), []byte(`{"Note": "`+canary+`"}`))
	f.Add(uint8(1<<2|1<<3), []byte(canary))
	f.Add(uint8(1<<0|1<<1|1<<4), []byte("{}\n"))
	f.Add(uint8(0), []byte(canary))
	f.Add(uint8(asFile), []byte("FORMAT VERSION 1\nAPI ENDPOINT /redfish/v1\n200\nContent-Length 2\n\n{}\n"))
	f.Add(uint8(asFile), []byte("API ENDPOINT /redfish/v1\n200\nContent-Length 2\n\n{}\n"))
	f.Add(uint8(asFile), []byte("# /redfish/v1\n"+goodRoot+"\n"))
	f.Fuzz(func(t *testing.T, mask uint8, data []byte) {
		in := filepath.Join(t.TempDir(), "input")
		forms := map[string]bool{}
		if mask&asFile != 0 {
			writtenFile(t, in, data)
		} else {
			if err := os.Mkdir(in, 0o700); err != nil {
				t.Fatal(err)
			}
			for i, name := range marks {
				if mask&(1<<i) != 0 {
					writtenFile(t, filepath.Join(in, name), data)
					if form := map[string]string{"capture.json": "capture", "fru": "ipmi", "sdr": "ipmi"}[name]; form != "" {
						forms[form] = true
					}
				}
			}
		}
		r := sanitizeFuzzed(t, len(data), in, "--key", key)
		if len(forms) != 1 && r.code != 2 {
			t.Fatalf("an input of %d forms was sanitized: exited %d", len(forms), r.code)
		}
		mustAccept(t, mask == 1<<3 && string(data) == goodFru, r)
	})
}

// secretLike says whether v is long and plain enough that it can only appear in an output as itself, and is an
// echoed secret: 16 letters and digits or more, a digit among them, so digits alone or letters with digits.
func secretLike(v string) bool {
	return len(v) >= 16 && strings.Trim(v, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789") == "" &&
		strings.ContainsAny(v, "0123456789")
}

// whole says whether s holds v as a token of its own, which is all a sweep takes for v.
func whole(s, v string) bool {
	for i := 0; ; {
		j := strings.Index(s[i:], v)
		if j < 0 {
			return false
		}
		a, b := i+j, i+j+len(v)
		if (a == 0 || !plainByte(s[a-1])) && (b == len(s) || !plainByte(s[b])) {
			return true
		}
		i = a + 1
	}
}

func plainByte(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// printable is s with every byte a header or a path may not hold dropped, which the trace writer would refuse.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x21 || r > 0x7e {
			return -1
		}
		return r
	}, s)
}

// Any trace line is refused or sanitized: a secret in a token header is absent anywhere in the answer to its own
// request, or reported where an answer that is no text holds it, and nowhere else as a token of its own.
func FuzzTraceSweep(f *testing.F) {
	f.Add("/redfish/v1/Systems", "a=b", "X-Auth-Token", "Tok3nValue0123456789abcd", []byte(`{"Name": "x"}`),
		[]byte(`{"Echo": "Tok3nValue0123456789abcd", "Host": "`+plantedHost+`"}`))
	f.Add("/redfish/v1/SessionService/Sessions", "", "Cookie", "sid=Cook1eValue0123456789ab; x=y",
		[]byte(`{"UserName": "root", "Password": "Pa55word0123456789xyz"}`), []byte("Pa55word0123456789xyz\n"))
	f.Add("/x", "q", "Content-Type", "text/plain", []byte("\x00\xff"), []byte(canary))
	f.Add("/redfish/v1/x", "", "X-Auth-Token", "Tok3nValue0123456789abcd", []byte(`{}`),
		[]byte(`{"prefixTok3nValue0123456789abcd": 1, "B": "Tok3nValue0123456789abcdSUFFIX", "C": 1Tok3nValue0123456789abcd}`))
	f.Add("/redfish/v1/x", "", "X-Auth-Token", "1234567890123456", []byte(`{}`), []byte(`{"A": 912345678901234567}`))
	f.Add("/redfish/v1/x", "", "X-Auth-Token", "Tok3nValue0123456789abcd", []byte(`{}`),
		[]byte("\xd5xTok3nValue0123456789abcdy\xff"))
	f.Fuzz(func(t *testing.T, path, query, name, value string, req, resp []byte) {
		path, query, name, value = printable(path), printable(query), printable(name), printable(value)
		if !strings.HasPrefix(path, "/") || name == "" {
			t.Skip()
		}
		l := trace.Line{RawPath: trace.Text(path), Path: trace.Text(path), RawQuery: trace.Text(query),
			ReqHeaderList: fields(name, value), RespHeaderList: fields("Content-Type", "application/json")}
		dir := handTrace(t, "bmc.hand.example", []handLine{{line: l, req: req, resp: resp, reqType: "application/json",
			respType: "application/json"}}, "", nil)
		r, out := sanitizeHand(t, dir, testKey)
		if r.code > 2 {
			t.Fatalf("exit %d (%q)", r.code, r.stderr)
		}
		if r.code == 2 || !secretLike(value) || !secretHeader(name) {
			return
		}
		// A header's name is kept as it is, an original in it reported kept, so the lines are read without it then.
		kept := findingIn(reportAt(t, out), "trace/trace.jsonl", func(f reportFinding) bool { return f.Matcher == "kept-secret" })
		// An answer is swept, as text or as its bytes, so none holds its own request's secret.
		for file, data := range files(t, out) {
			text := string(data)
			if file == trace.File && kept && strings.Contains(name, value) {
				text = strings.ReplaceAll(text, strconv.Quote(name), `""`)
			}
			if file == "bodies/1.resp" && strings.Contains(text, value) || whole(text, value) {
				t.Errorf("%s holds the secret of the %s header", file, name)
			}
		}
		for _, f := range readTraced(t, out).Lines[0].RespHeaderList {
			if strings.Contains(string(f.Value), value) {
				t.Errorf("its own answer's header %q holds the secret of the %s header", f.Name, name)
			}
		}
	})
}
