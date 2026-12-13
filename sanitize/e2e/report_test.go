// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/identity"
	"github.com/sineferro/tyto/testing/fixtures"
)

// treeHash is the output's hash as the report defines it: the SHA-256 of one line per file, sorted by path,
// of its path, a NUL, its SHA-256 in hex and a newline.
func treeHash(t *testing.T, dir string) string {
	t.Helper()
	all := files(t, dir)
	var b strings.Builder
	for _, name := range slices.Sorted(maps.Keys(all)) {
		b.WriteString(name + "\x00" + sum(string(all[name])) + "\n")
	}
	return sum(b.String())
}

func gitOut(t *testing.T, dir string, args ...string) (string, error) {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).Output()
	return string(out), err
}

func certOf(t *testing.T, m fixtures.Manifest) string {
	t.Helper()
	for _, e := range m {
		if e.Class == identity.Cert {
			return e.Value
		}
	}
	t.Fatal("no certificate is planted")
	return ""
}

// changedPerType counts, per resource type, the strings that differ between each input body and the body at its
// place in an output that kept every line.
func changedPerType(t *testing.T, din, dout *capdir.Dir) map[string]int {
	t.Helper()
	sameLines(t, din, dout)
	out := map[string]int{}
	for i, r := range din.Requests {
		if r.Body == nil || !strings.HasSuffix(r.Body.File, ".json") {
			continue
		}
		a, b := bodyOf(t, din, i), bodyOf(t, dout, i)
		typ, _ := valueAt(decoded(t, a), "/@odata.type")
		name, _ := typ.(string)
		name = name[strings.LastIndex(name, ".")+1:]
		ra, _ := strs(a)
		rb, _ := strs(b)
		for k := range min(len(ra), len(rb)) {
			var da, db string
			_ = json.Unmarshal([]byte(ra[k]), &da)
			_ = json.Unmarshal([]byte(rb[k]), &db)
			if da != db && name != "" {
				out[name]++
			}
		}
	}
	return out
}

// miniMockup is a service with one system whose identifiers are known: two serials, a UUID, a host name and an
// address; the capture adds its target, a name.
func miniMockup(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for path, body := range map[string]string{
		"": `{"@odata.id": "/redfish/v1", "@odata.type": "#ServiceRoot.v1_5_0.ServiceRoot",` +
			` "Systems": {"@odata.id": "/redfish/v1/Systems"}, "SessionService": {"@odata.id": "/redfish/v1/SessionService"}}`,
		"SessionService": `{"@odata.id": "/redfish/v1/SessionService", "@odata.type": "#SessionService.v1_1_8.SessionService",` +
			` "Sessions": {"@odata.id": "/redfish/v1/SessionService/Sessions"}}`,
		"SessionService/Sessions": `{"@odata.id": "/redfish/v1/SessionService/Sessions",` +
			` "@odata.type": "#SessionCollection.SessionCollection", "Members": []}`,
		"Systems": `{"@odata.id": "/redfish/v1/Systems", "@odata.type": "#ComputerSystemCollection.ComputerSystemCollection",` +
			` "Members": [{"@odata.id": "/redfish/v1/Systems/1"}]}`,
		"Systems/1": `{"@odata.id": "/redfish/v1/Systems/1", "@odata.type": "#ComputerSystem.v1_29_0.ComputerSystem",` +
			` "Id": "1", "SerialNumber": "SN-7731-AB", "AssetTag": "AT-55821", "UUID": "7f1a6c3e-1b2d-4e7f-8a01-c2d3e4f5a6b8",` +
			` "HostName": "minihost", "Oem": {"Lab": {"Address": "10.20.30.40"}}}`,
	} {
		if err := os.MkdirAll(filepath.Join(dir, path), 0o700); err != nil {
			t.Fatal(err)
		}
		writtenFile(t, filepath.Join(dir, path, "index.json"), []byte(body))
	}
	return dir
}

var (
	macShape  = regexp.MustCompile(`(?i)[0-9a-f]{2}(?:[:-][0-9a-f]{2})+`)
	uuidShape = regexp.MustCompile(`(?i)\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`)
	ipv4Shape = regexp.MustCompile(`\b[0-9]{1,3}(?:\.[0-9]{1,3}){3}\b`)
	ipv6Shape = regexp.MustCompile(`(?i)[0-9a-f:]*::[0-9a-f:]*|(?:[0-9a-f]{1,4}:){7}[0-9a-f]{1,4}`)
	mailShape = regexp.MustCompile(`[A-Za-z0-9._%+-]+@([A-Za-z0-9.-]+\.[A-Za-z]+)`)
	pairRun   = regexp.MustCompile(`(?i)^[0-9a-f]{2}(?::[0-9a-f]{2}){7,}$`)
)

// longerRun says whether the match at loc continues, past a separator, into more letters or digits: a run of
// pairs longer than a MAC's, which the colon-run rule judges.
func longerRun(s string, loc []int) bool {
	alnum := func(c byte) bool { return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }
	return loc[0] >= 2 && strings.IndexByte(":-", s[loc[0]-1]) >= 0 && alnum(s[loc[0]-2]) ||
		loc[1]+1 < len(s) && strings.IndexByte(":-", s[loc[1]]) >= 0 && alnum(s[loc[1]+1])
}

// keptName is a property the keep set covers, which the residual scan does not read inside.
func keptName(name string) bool {
	return strings.HasSuffix(name, "Version") || slices.Contains([]string{"Model", "PartNumber", "SparePartNumber",
		"SoftwareId", "UefiSignatureOwner", "SignatureString"}, name)
}

// notIdentifying is an address no one is identified by: the zero address, loopback, broadcast, multicast or a
// mask.
func notIdentifying(a netip.Addr) bool {
	if a == netip.AddrFrom4([4]byte{}) || a == netip.AddrFrom16([16]byte{}) || a.IsLoopback() || a.IsMulticast() ||
		a == netip.MustParseAddr("255.255.255.255") {
		return true
	}
	if a.Is4() {
		b := a.As4()
		v := uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])
		return v != 0 && ^v&(^v+1) == 0
	}
	return false
}

// unreserved lists the identifier shapes in a string that fall outside the pseudonyms' reserved forms and every
// exemption.
func unreserved(s string) []string {
	var bad []string
	for _, loc := range macShape.FindAllStringIndex(s, -1) {
		m, d := s[loc[0]:loc[1]], strings.ToLower(hexDigits(s[loc[0]:loc[1]]))
		if len(d) == 12 && d[6:8] != "5a" && d != "000000000000" && d != "ffffffffffff" && !longerRun(s, loc) {
			bad = append(bad, m)
		}
	}
	for _, m := range uuidShape.FindAllString(s, -1) {
		d := strings.ToLower(hexDigits(m))
		if !strings.HasPrefix(d, "5a5a5a5a") && strings.Trim(d, "0") != "" && strings.Trim(d, "f") != "" {
			bad = append(bad, m)
		}
	}
	for _, m := range ipv4Shape.FindAllString(s, -1) {
		if a, err := netip.ParseAddr(m); err == nil && !inReserved(m) && !notIdentifying(a) {
			bad = append(bad, m)
		}
	}
	for _, m := range ipv6Shape.FindAllString(s, -1) {
		if pairRun.MatchString(m) {
			continue
		}
		a, err := netip.ParseAddr(m)
		if err == nil && a.Is6() && !netip.MustParsePrefix("2001:db8::/33").Contains(a) && !notIdentifying(a) {
			bad = append(bad, m)
		}
	}
	for _, m := range mailShape.FindAllStringSubmatch(s, -1) {
		domain := strings.ToLower(m[1])
		if !strings.HasSuffix(domain, ".invalid") && !strings.HasPrefix(domain, "odata.") &&
			!strings.HasPrefix(domain, "redfish.") && !strings.HasPrefix(domain, "message.") {
			bad = append(bad, m[0])
		}
	}
	return bad
}

// shapesOutside scans every JSON document of a sanitized tree as a reader would, skipping the keep set, the ETag
// headers and members, and certificates.
func shapesOutside(t *testing.T, dir string) []string {
	t.Helper()
	var bad []string
	var walk func(where, name string, v any)
	walk = func(where, name string, v any) {
		switch v := v.(type) {
		case map[string]any:
			for k, e := range v {
				if !strings.HasPrefix(k, "@") {
					for _, b := range unreserved(k) {
						bad = append(bad, where+": "+b)
					}
				}
				walk(where, k, e)
			}
		case []any:
			if len(v) == 2 {
				if h, ok := v[0].(string); ok && slices.Contains([]string{"ETag", "If-Match", "If-None-Match"}, h) {
					return
				}
			}
			for _, e := range v {
				walk(where, name, e)
			}
		case string:
			if keptName(name) || name == "ETag" || name == "@odata.etag" || name == "CertificateString" ||
				name == "Fingerprint" {
				return
			}
			for _, b := range unreserved(v) {
				bad = append(bad, where+" "+name+": "+b)
			}
		}
	}
	for file, data := range files(t, dir) {
		if file == "UNSANITIZED" || !strings.HasSuffix(file, ".json") && !strings.HasSuffix(file, ".jsonl") {
			continue
		}
		dec := json.NewDecoder(strings.NewReader(string(data)))
		for {
			var v any
			if err := dec.Decode(&v); err != nil {
				break
			}
			walk(file, "", v)
		}
	}
	return bad
}

func TestReport(t *testing.T) {
	t.Run("T-SAN-060", func(t *testing.T) {
		in, _ := residueBuild(t)
		din := openCapture(t, in)
		mini := filepath.Join(t.TempDir(), "mini")
		if _, err := fixtures.Build(miniMockup(t), mini, fixtures.CaptureDir, 1, now, nil); err != nil {
			t.Fatal(err)
		}
		out, _ := sanitized(t, in, testKey, "--denylist", writeTemp(t, "deny.txt", denyWord+"\n"))
		r := reportOf(t, out)
		for _, class := range []string{"serial", "uuid", "mac", "ip", "name", "account", "cert"} {
			if r.Counts.Classes[class] == 0 {
				t.Errorf("no count for class %s: %v", class, r.Counts.Classes)
			}
		}
		if len(r.Drops) == 0 {
			t.Error("no drops listed, though log entries were dropped")
		}
		all := files(t, out)
		if len(r.Findings) < len(residues) {
			t.Errorf("%d findings, want one per residue at least", len(r.Findings))
		}
		for _, f := range r.Findings {
			_, ok := all[f.File]
			whole := f.Pointer == "" && !json.Valid(all[f.File])
			if !ok || !strings.HasPrefix(f.Pointer, "/") && !whole {
				t.Errorf("finding %+v does not name an output file and a pointer, or a body that is not JSON", f)
			}
		}
		if !slices.ContainsFunc(r.Rules, func(x ruleFile) bool { return x.Name == "base" && x.Version >= 1 }) {
			t.Errorf("rule files %+v; want base and its version", r.Rules)
		}
		if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(r.OutputSHA256) {
			t.Errorf("output hash %q", r.OutputSHA256)
		}
		// An output body keeps its input's file.
		chassis := din.Requests[lineOf(t, din, chassisURL)].Body.File
		// The OEM names above them and the vendor's own names are no DMTF member names, so both show alike.
		for _, ptr := range []string{"/Oem/<match>/<match>"} {
			if !slices.Contains(r.Review, reviewLine{chassis, ptr}) {
				t.Errorf("the review list %+v lacks %s %s", r.Review, chassis, ptr)
			}
		}
		t.Run("strings changed per resource type", func(t *testing.T) {
			kept, _ := sanitized(t, in, testKey, "--keep-logs")
			want := changedPerType(t, din, openCapture(t, kept))
			// The mockup's certificate names a host "manager", an enum value of the vocabulary: a word, swept only
			// where it was classed, so the type Manager shows as it is.
			if want["ComputerSystem"] == 0 || want["Manager"] == 0 || !maps.Equal(reportOf(t, kept).Counts.Types, want) {
				t.Errorf("counts per type %v, want %v", reportOf(t, kept).Counts.Types, want)
			}
		})
		t.Run("distinct originals per class, for a capture whose identifiers are known", func(t *testing.T) {
			out, _ := sanitized(t, mini, testKey, "--keep-logs")
			got := reportOf(t, out).Counts
			if want := map[string]int{"serial": 2, "uuid": 1, "name": 2, "ip": 1, "session": 1}; !maps.Equal(got.Classes, want) {
				t.Errorf("counts per class %v, want %v", got.Classes, want)
			}
			// The system's five strings, in the three bodies capture reads it in: the host phase's two and the crawl's.
			if want := changedPerType(t, openCapture(t, mini), openCapture(t, out)); want["ComputerSystem"] != 15 ||
				!maps.Equal(got.Types, want) {
				t.Errorf("counts per type %v, want %v", got.Types, want)
			}
		})
	})

	t.Run("T-SAN-061", func(t *testing.T) {
		// An e-mail address, which no collection takes: a MAC beside the serial would be collected.
		const near = "ops@rv-near.example"
		p := planted()
		p.Edits = append(p.Edits,
			fixtures.Add{Path: "/redfish/v1/Chassis/1U", Member: "Replaceable",
				JSON: `"` + plantedSerial + " " + near + `"`})
		in, m := buildLeak(t, p)
		requireAllFound(t, m, in)
		out, _ := sanitized(t, in, testKey)
		d := openCapture(t, out)
		var serial string
		for i, r := range d.Requests {
			if r.Body != nil && strings.HasPrefix(r.URL, "/redfish/v1/Systems/") && strings.Count(r.URL, "/") == 4 {
				serial = stringAt(t, bodyAt(t, d, i), "/SerialNumber")
				break
			}
		}
		if serial == "" || serial == plantedSerial {
			t.Fatalf("the system serial became %q", serial)
		}
		f, ok := findingAt(reportOf(t, out), bodyHolding(t, out, "Replaceable"), "/Replaceable")
		if !ok || !strings.Contains(f.Context, serial) || !strings.Contains(f.Context, "<match>") ||
			strings.Contains(f.Context, near) {
			t.Errorf("finding %+v (%v); want its neighbourhood shown as sanitized, holding %q, the match hidden", f, ok,
				serial)
		}
		report, err := os.ReadFile(defaultReport(out))
		if err != nil {
			t.Fatal(err)
		}
		if hits := found(t, m, map[string][]byte{"(report)": report}); len(hits) > 0 {
			t.Errorf("the report holds planted values: %v", hits)
		}
		hiddenMatches(t)
	})

	t.Run("T-SAN-062", func(t *testing.T) {
		in, _ := bareBuild(t)
		out, _ := sanitized(t, in, testKey)
		if len(files(t, out)) < 100 {
			t.Fatal("the output is nearly empty")
		}
		if got, want := reportOf(t, out).OutputSHA256, treeHash(t, out); got != want {
			t.Errorf("the report's output hash %q, the tree's %q", got, want)
		}
	})

	t.Run("T-SAN-063", func(t *testing.T) {
		in, _ := bareBuild(t)
		repo := t.TempDir()
		gitInit(t, repo)
		writtenFile(t, filepath.Join(repo, ".gitignore"), []byte("/sanitized/\n/sanitized.sanitize-report.json\n"))
		out := filepath.Join(repo, "sanitized")
		r := runSanitize(t, "--in", in, "--out", out, "--key", keyFile(t, testKey))
		if r.code != 0 && r.code != 1 {
			t.Fatalf("exited %d (stderr %q)", r.code, r.stderr)
		}
		want := "tyto capture sanitize: report " + defaultReport(out) +
			"\ntyto capture sanitize: review the report before sharing the output\n"
		if r.stdout != want {
			t.Errorf("stdout %q, want %q", r.stdout, want)
		}
		entries, err := os.ReadDir(repo)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		if want := []string{".git", ".gitignore", "sanitized", "sanitized.sanitize-report.json"}; !slices.Equal(names, want) {
			t.Errorf("the work tree holds %q, want %q", names, want)
		}
		if head, err := gitOut(t, repo, "rev-parse", "-q", "--verify", "HEAD"); err == nil {
			t.Errorf("a commit was made: %s", head)
		}
		if staged, err := gitOut(t, repo, "ls-files"); err != nil || staged != "" {
			t.Errorf("files were staged: %q (%v)", staged, err)
		}
		if parent, err := os.ReadDir(filepath.Dir(in)); err != nil || len(parent) != 1 {
			t.Errorf("the input's directory holds %d entries after the run, want the input alone", len(parent))
		}
	})

	t.Run("T-SAN-064", func(t *testing.T) {
		const back = "02:00:00:A1:B2:C3"
		in, _ := slimBuild(t)
		own := slimWaivers(t)
		out, r := sanitized(t, in, testKey, "--waivers", own)
		if r.code != 0 || len(reportOf(t, out).UnusedWaivers) != 0 {
			t.Fatalf("the sanitize run exited %d, %d of the fixture's own findings missing; want exactly its own",
				r.code, len(reportOf(t, out).UnusedWaivers))
		}
		t.Run("a residue added to the fixture is not among its own findings", func(t *testing.T) {
			leaked := copyTree(t, in)
			insertMembers(t, leaked, "/redfish/v1", [2]string{"PowerState", "mail ops@rv-leak.example"})
			out, r := sanitized(t, leaked, testKey, "--waivers", own)
			file := openCapture(t, out).Requests[0].Body.File
			if f, ok := findingAt(reportOf(t, out), file, "/PowerState"); r.code != 1 || !ok || f.Waived {
				t.Errorf("exited %d, finding %+v (%v); want the residue reported, unwaived", r.code, f, ok)
			}
		})
		if v := runVerify(t, "--in", out, "--waivers", own); v.code != 0 {
			t.Errorf("verify of a clean tree exited %d, want 0 (stderr %q)", v.code, v.stderr)
		}
		dirty := copyTree(t, out)
		insertMembers(t, dirty, "/redfish/v1", [2]string{"IndicatorLED", back})
		file := openCapture(t, dirty).Requests[0].Body.File
		v := runVerify(t, "--in", dirty, "--waivers", own)
		if v.code != 1 || !strings.Contains(v.stderr, file) || !strings.Contains(v.stderr, "/IndicatorLED") {
			t.Errorf("verify with a planted value put back exited %d, said %q; want 1, naming %s and /IndicatorLED",
				v.code, v.text(), file)
		}
		if strings.Contains(strings.ToLower(v.text()), strings.ToLower(back)) {
			t.Error("verify quoted the value it found")
		}
		t.Run("originals put back in classified properties and a header are reported", func(t *testing.T) {
			classified := copyTree(t, out)
			d := openCapture(t, classified)
			mac := fileLine(t, d, bodyHolding(t, classified, "MACAddress"))
			set := func(member, value string) func([]byte) []byte {
				re := regexp.MustCompile(`"` + member + `"\s*:\s*"[^"]*"`)
				return func(b []byte) []byte {
					if !re.Match(b) {
						t.Fatalf("no %s to put an original back into", member)
					}
					return []byte(re.ReplaceAllLiteralString(string(b), `"`+member+`": "`+value+`"`))
				}
			}
			editBody(t, classified, mac, set("MACAddress", back))
			editBody(t, classified, 0, set("UUID", "5f1a6c3e-9b2d-4e7f-8a01-c2d3e4f5a6b7"))
			k := headerAt(t, d.Requests[0], "Server")
			editLine(t, classified, 0, func(line string) string {
				return regexp.MustCompile(`\["Server","[^"]*"\]`).ReplaceAllLiteralString(line,
					`["Server","bmcweb/2.14 (`+back+`)"]`)
			})
			v := runVerify(t, "--in", classified, "--waivers", own)
			if v.code != 1 {
				t.Errorf("exited %d, want 1", v.code)
			}
			for _, place := range [][2]string{{d.Requests[mac].Body.File, "/MACAddress"}, {file, "/UUID"},
				{"requests.jsonl", fmt.Sprintf("/0/respHeaders/%d/1", k)}} {
				if !strings.Contains(v.stderr, place[0]) || !strings.Contains(v.stderr, place[1]) {
					t.Errorf("verify said %q; want %s %s reported", v.stderr, place[0], place[1])
				}
			}
		})
		t.Run("verify reads a denylist and waivers, writes nothing, and refuses what is not a capture", func(t *testing.T) {
			worded := copyTree(t, out)
			insertMembers(t, worded, "/redfish/v1", [2]string{"PowerState", "Umbrellacorp"}, [2]string{"IndicatorLED", back})
			deny := writeTemp(t, "deny.txt", denyWord+"\n")
			both := writeTemp(t, "both.jsonl", waivers(append(slimPinned(t),
				waiverLine{file, "/PowerState", 0, "denylist", "", 0, "r"},
				waiverLine{file, "/IndicatorLED", 0, "mac", "", 0, "r"})...))
			before := map[string]map[string]entry{}
			for _, dir := range []string{filepath.Dir(worded), filepath.Dir(deny), filepath.Dir(both)} {
				before[dir] = snapshot(t, dir)
			}
			if v := runVerify(t, "--in", worded, "--denylist", deny, "--waivers", own); v.code != 1 ||
				!strings.Contains(v.stderr, "/PowerState") {
				t.Errorf("with the denylist: exited %d, said %q; want /PowerState reported", v.code, v.stderr)
			}
			upper := writeTemp(t, "upper.txt", strings.ToUpper(denyWord)+"\n")
			if v := runVerify(t, "--in", worded, "--denylist", upper); !strings.Contains(v.stderr, "/PowerState") {
				t.Errorf("with the denylist in capitals: said %q; want /PowerState reported", v.stderr)
			}
			if v := runVerify(t, "--in", worded); strings.Contains(v.stderr, "/PowerState") {
				t.Errorf("with no denylist, the word was reported: %q", v.stderr)
			}
			if v := runVerify(t, "--in", worded, "--denylist", deny, "--waivers", both); v.code != 0 {
				t.Errorf("every finding waived: exited %d, want 0 (stderr %q)", v.code, v.stderr)
			}
			for dir, b := range before {
				sameSnapshot(t, "the directory "+dir, b, snapshot(t, dir))
			}
			if v := runVerify(t, "--in", t.TempDir()); v.code != 2 {
				t.Errorf("verify of a directory that is not a capture exited %d, want 2", v.code)
			}
		})
		if k := runVerify(t, "--in", out, "--key", keyFile(t, testKey)); k.code != 2 {
			t.Errorf("verify given a key exited %d, want 2: it takes none", k.code)
		}
		waiversAgree(t)
	})

	t.Run("T-SAN-066", func(t *testing.T) {
		in, m := plantedBuild(t)
		fixture := pinnedWaivers(t)
		out, r := sanitized(t, in, testKey, "--waivers", fixture)
		if r.code != 0 || len(reportOf(t, out).UnusedWaivers) != 0 {
			t.Fatalf("the sanitize run exited %d, want a clean tree", r.code)
		}
		var text strings.Builder
		for _, data := range files(t, out) {
			for _, s := range texts(data) {
				text.WriteString(s + "\n")
			}
		}
		for what, pattern := range map[string]string{
			"a uuid pseudonym":     `(?i)5a5a5a5a-[0-9a-f]{4}-`,
			"a mac pseudonym":      `(?i)02:00:00:5a:[0-9a-f]{2}:[0-9a-f]{2}`,
			"an ip pseudonym":      `(192\.0\.2|198\.51\.100)\.[0-9]+`,
			"a name pseudonym":     `host-[0-9a-f]{8}`,
			"a recorded body hash": `"sha256":"[0-9a-f]{64}"`,
			"an ETag":              `"ETag","\\"[0-9a-f]{24}\\""`,
			"a redaction token":    `<redacted:[0-9]+>`,
			"a regenerated cert":   `-----BEGIN CERTIFICATE-----`,
			"an e-mail pseudonym":  `user-[0-9a-f]{8}@dom-[0-9a-f]{8}\.invalid`,
			"a long Redfish path":  `"@odata\.id":\s*"[^"]*[A-Za-z0-9+/]{40}`,
		} {
			if !regexp.MustCompile(pattern).MatchString(text.String()) {
				t.Fatalf("the clean tree holds no %s to exempt", what)
			}
		}
		if bad := shapesOutside(t, out); len(bad) > 0 {
			t.Errorf("the clean tree holds identifier shapes outside the reserved forms: %q", bad)
		}
		if v := runVerify(t, "--in", out, "--waivers", fixture); v.code != 0 {
			t.Errorf("verify of a clean tree exited %d, want 0 (stderr %q)", v.code, v.stderr)
		}
		hex31 := "0123456789abcdefABCDEF012345678"
		base39 := strings.Repeat("zQ7", 13)
		hex64 := strings.Repeat("0123456789abcdef", 4)
		_, der := plantedCert(t)
		leaf := sha256.Sum256(der)
		fingerprint := strings.ToUpper(colonPairs(hex.EncodeToString(leaf[:])))
		reported := [][2]string{
			{"MacColon", "0E:11:22:33:44:55"}, {"MacDash", "0e-11-22-33-44-56"}, {"MacDots", "0e11.2233.4457"},
			{"Ipv4Out", "198.18.7.9"}, {"Ipv6Out", "2001:db8:8000::99"}, {"UuidOut", "6c1b0a3e-1f2d-4c5b-9a8e-7d6c5b4a3f2e"},
			{"MailOut", "ops@residue-mail.example"}, {"HexLong", hex31 + "9"}, {"BaseLong", base39 + "z"},
			{"BaseSlashed", "signature " + base39[:21] + "/" + base39[:19]}, {"CertOrig", certOf(t, m)},
			{"HexSixtyFour", hex64}, {"sha256", hex64}, {"MailMixed", "ops@real.example x.invalid"},
			{"RedactedNear", "<redacted:9> 0E:11:22:33:44:57"}, {"NearNetOne", "192.0.3.9"}, {"NearNetTwo", "198.51.101.9"},
			{"OddMask", "255.0.255.0"}, {"ColonRun", "00:11:22:33:44:55:66:77:88"},
			{"DuidBack", "00:01:00:01:2C:3D:4E:5F:02:00:00:A1:B2:C4"},
			{"FingerprintBack", fingerprint}, {"MailInInvalid", "x@a.invalid.example"},
			{"ColonEight", "00:11:22:33:44:55:66:77:"}, {"DashEight", "00-11-22-33-44-55-66-77"},
			{"LeftRun", "Q7:0E:11:22:33:44:5C"},
		}
		clean := openCapture(t, out)
		ownCert := regenerated(t, stringAt(t, bodyAt(t, clean, lineOf(t, clean, certURL)), "/CertificateString"))
		own := sha256.Sum256(ownCert.Raw)
		quiet := [][2]string{{"HexShort", hex31}, {"BaseShort", base39}, {"MailInvalid", "user-0a1b2c3d@dom-4e5f6a7b.invalid"},
			{"ZeroMac", "00:00:00:00:00:00"}, {"UuidInRun", "06c1b0a3e-1f2d-4c5b-9a8e-7d6c5b4a3f2e0"},
			{"OwnPrintBare", hex.EncodeToString(own[:])}, {"ColonSeven", "00:11:22:33:44:55:66:"},
			{"BaseNoUpper", strings.Repeat("zq7", 14)}, {"BaseNoDigit", strings.Repeat("zQx", 14)},
			{"BaseNoLower", strings.Repeat("ZQ7", 14)}, {"@odata.etag", `W/"0123456789abcdef0123456789abcdef"`}}
		if len(hex31) != 31 || len(base39) != 39 || len(base39[:21]+"/"+base39[:19]) != 41 {
			t.Fatal("the controls are not 31, 39 and 41 characters")
		}
		dirty := copyTree(t, out)
		// Each value an element of one DMTF-named array, so each is shown at its own index; the two whose member
		// name is the stimulus go in copies of their own, since an unknown name shows as <match>.
		var args []string
		var hashed, tagged [2]string
		for _, r := range append(slices.Clone(reported), quiet...) {
			switch r[0] {
			case "sha256":
				hashed = r
			case "@odata.etag":
				tagged = r
			default:
				args = append(args, r[1])
			}
		}
		reported = slices.DeleteFunc(reported, func(r [2]string) bool { return r[0] == "sha256" })
		quiet = slices.DeleteFunc(quiet, func(r [2]string) bool { return r[0] == "@odata.etag" })
		insertArray(t, dirty, "/redfish/v1", residueArray, args)
		for _, c := range []struct {
			member [2]string
			want   int
		}{{hashed, 1}, {tagged, 0}} {
			alone := copyTree(t, out)
			insertMembers(t, alone, "/redfish/v1", c.member)
			if v := runVerify(t, "--in", alone, "--waivers", fixture); v.code != c.want {
				t.Errorf("%s alone: verify exited %d, want %d (%q)", c.member[0], v.code, c.want, v.stderr)
			}
		}
		d := openCapture(t, dirty)
		file := d.Requests[0].Body.File
		k := headerAt(t, d.Requests[0], "Cache-Control")
		editLine(t, dirty, 0, func(line string) string {
			line = replaceOnce(t, line, `"url":"/redfish/v1/"`, `"url":"/redfish/v1/?node=0E:11:22:33:44:60"`)
			return replaceOnce(t, line, `["Cache-Control","no-store"]`, `["Cache-Control","`+hex64[:32]+`"]`)
		})
		editLine(t, dirty, 2, func(line string) string {
			return replaceOnce(t, line, `["X-Auth-Token","<redacted:32>"]]`,
				`["X-Auth-Token","<redacted:32>"],["X-Trace","0E:11:22:33:44:61"]]`)
		})
		// A Location header is a path, so a long run broken by / in it is no finding.
		loc := slices.IndexFunc(d.Requests, func(r capdir.Request) bool { return len(header(r.RespHeaders, "Location")) > 0 })
		if loc < 0 {
			t.Fatal("no line has a Location header")
		}
		lk := headerAt(t, d.Requests[loc], "Location")
		editLine(t, dirty, loc, func(line string) string {
			old, _ := json.Marshal(d.Requests[loc].RespHeaders[lk])
			return replaceOnce(t, line, string(old), `["Location","/redfish/v1/`+base39[:21]+"/"+base39[:19]+`"]`)
		})
		probes, err := os.ReadFile(filepath.Join(dirty, "probes.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		target := `"target":"` + d.Probes[0].Target + `"`
		writtenFile(t, filepath.Join(dirty, "probes.jsonl"), []byte(replaceOnce(t, string(probes), target,
			`"target":"`+d.Probes[0].Target+`/0E-11-22-33-44-62"`)))
		vol := d.Volatile
		ri := slices.IndexFunc(vol.Resources, func(r capdir.Refetch) bool { return len(r.Changes) > 0 })
		if ri < 0 {
			t.Fatal("no volatile.json resource has changes")
		}
		ci := len(vol.Resources[ri].Changes) - 1
		vol.Resources[ri].Changes[ci].Pointer += "/0E:11:22:33:44:63"
		data, err := json.Marshal(vol)
		if err != nil {
			t.Fatal(err)
		}
		writtenFile(t, filepath.Join(dirty, "volatile.json"), append(data, '\n'))
		slashed := base39[:21] + "/" + base39[:19]
		insertMembers(t, dirty, "/redfish/v1/Registries/Base.1.5.0.json",
			[2]string{"RegistryUri", "https://registry.example/" + slashed})
		insertMembers(t, dirty, "/redfish/v1/odata", [2]string{"OdataUri", "https://odata.example/" + slashed})
		openCapture(t, dirty)
		v := runVerify(t, "--in", dirty, "--waivers", fixture)
		if v.code != 1 || !strings.Contains(v.stderr, file) {
			t.Errorf("verify exited %d, said %q; want 1, naming %s", v.code, v.text(), file)
		}
		for i, r := range reported {
			if !strings.Contains(v.stderr, argAt(i)) {
				t.Errorf("%s, at %s, was not reported", r[0], argAt(i))
			}
		}
		for _, place := range [][2]string{{"requests.jsonl", fmt.Sprintf("/0/respHeaders/%d/1", k)},
			{"requests.jsonl", "/0/url"}, {"requests.jsonl", "/2/reqHeaders/2/1"}, {"probes.jsonl", "/0/target"},
			{"volatile.json", fmt.Sprintf("/resources/%d/changes/%d/pointer", ri, ci)}} {
			if !strings.Contains(v.stderr, place[0]) || !strings.Contains(v.stderr, place[1]) {
				t.Errorf("%s %s was not reported", place[0], place[1])
			}
		}
		dd := openCapture(t, dirty)
		for _, q := range []string{fmt.Sprintf("/%d/respHeaders/%d/1", loc, lk),
			dd.Requests[lineOf(t, dd, "/redfish/v1/Registries/Base.1.5.0.json")].Body.File,
			dd.Requests[lineOf(t, dd, "/redfish/v1/odata")].Body.File} {
			if strings.Contains(v.stderr, q) {
				t.Errorf("%s, a run broken by / in a path, was reported", q)
			}
		}
		for j, q := range quiet {
			if strings.Contains(v.stderr, argAt(len(reported)+j)) {
				t.Errorf("%s, which nothing should report, was reported", q[0])
			}
		}
		lower := strings.ToLower(v.text())
		for _, r := range append(reported, [2]string{"header", hex64[:32]}) {
			value := r[1]
			if lines := strings.Split(value, "\n"); len(lines) > 1 {
				value = lines[1]
			}
			if strings.Contains(lower, strings.ToLower(value)) {
				t.Errorf("verify quoted the value at /%s", r[0])
			}
		}
		certificateArmour(t)
	})

	t.Run("T-SAN-067", func(t *testing.T) {
		in, _ := residueBuild(t)
		deny := writeTemp(t, "deny.txt", denyWord+"\n")
		first, _ := sanitized(t, in, testKey, "--denylist", deny)
		file := bodyHolding(t, first, residueMark)
		exact := residues[:4]
		placed := func(member string) waiverLine {
			f, ok := findingAt(reportOf(t, first), file, "/"+member)
			if !ok {
				t.Fatalf("/%s is not reported", member)
			}
			return waiverFor(f, "test residue")
		}
		var lines []waiverLine
		for _, r := range exact {
			lines = append(lines, placed(r.member))
		}
		miss := func(member, reason string, edit func(*waiverLine)) waiverLine {
			w := placed(member)
			w.Reason = reason
			edit(&w)
			return w
		}
		misses := []waiverLine{
			miss(residues[4].member, "off by file", func(w *waiverLine) { w.File = "bodies/999999.json" }),
			miss(residues[5].member, "off by pointer", func(w *waiverLine) { w.Pointer += "X" }),
			miss(residues[6].member, "off by offset", func(w *waiverLine) { w.Offset++ }),
			miss(residues[7].member, "off by matcher", func(w *waiverLine) { w.Matcher += "x" }),
			{"capture.json", "/nothing", 0, "mac", "", 0, "matches nothing"},
		}
		out, r := sanitized(t, in, testKey, "--denylist", deny, "--waivers",
			writeTemp(t, "waivers.jsonl", waivers(append(lines, misses...)...)))
		if r.code != 1 {
			t.Errorf("exited %d, want 1 for the findings near misses leave", r.code)
		}
		report := reportOf(t, out)
		for _, res := range residues {
			f, ok := findingAt(report, file, "/"+res.member)
			wantWaived := slices.Contains(exact, res)
			if !ok || f.Waived != wantWaived {
				t.Errorf("%s: finding %+v (%v); want waived %v", res.member, f, ok, wantWaived)
			}
		}
		for _, miss := range misses {
			if !slices.Contains(report.UnusedWaivers, miss) {
				t.Errorf("the entry that waives nothing, %+v, is not listed: %+v", miss, report.UnusedWaivers)
			}
		}
		for name, data := range map[string]string{
			"another version":   `{"waivers": 3}` + "\n",
			"the first version": strings.Replace(waivers(lines...), `{"waivers": 2}`, `{"waivers": 1}`, 1),
			"an unknown field": waivers(lines...) + `{"file": "capture.json", "pointer": "/x", "offset": 0, "matcher": "mac",` +
				` "reason": "r", "extra": 1}` + "\n",
			"a hash of the text": waivers(lines...) + `{"file": "capture.json", "pointer": "/x", "offset": 0, "matcher": "mac",` +
				` "sha256": "` + sum("x") + `", "reason": "r"}` + "\n",
			"no header": `{"file": "capture.json", "pointer": "/x", "offset": 0, "matcher": "mac", "reason": "r"}` + "\n",
			"data after an entry": waivers(lines...) + `{"file": "capture.json", "pointer": "/x", "offset": 0,` +
				` "matcher": "mac", "reason": "r"} {}` + "\n",
			"over 1 MiB": waivers(slices.Repeat(lines[:1], 1<<20/(len(waivers(lines[:1]...))-len(waivers()))+1)...),
		} {
			refused(t, name, "--in", in, "--out", filepath.Join(t.TempDir(), "out"), "--key", keyFile(t, testKey),
				"--denylist", deny, "--waivers", writeTemp(t, "waivers.jsonl", data))
		}
		refused(t, "a waiver file that cannot be read", "--in", in, "--out", filepath.Join(t.TempDir(), "out"),
			"--key", keyFile(t, testKey), "--denylist", deny, "--waivers", t.TempDir())
	})
}
