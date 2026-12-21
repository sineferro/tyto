// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/credential"
	"github.com/sineferro/tyto/internal/identity"
	"github.com/sineferro/tyto/roost"
	"github.com/sineferro/tyto/testing/fixtures"
)

// ipmiNames are the IPMI dump's files.
var ipmiNames = []string{"fru", "sdr", "sel", "lan-print", "mc-info", "mc-guid"}

// buildAs writes form, planted with plant, to a new path named name.
func buildAs(t *testing.T, form fixtures.Form, name string, plant *fixtures.Plant) (string, fixtures.Manifest) {
	t.Helper()
	out := filepath.Join(t.TempDir(), name)
	m, err := fixtures.Build(mockup, out, form, 1, now, plant)
	if err != nil {
		t.Fatal(err)
	}
	return out, m
}

func readFile(t *testing.T, p string) []byte {
	t.Helper()
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// outputFiles are the files of an output directory but the marker an output with findings keeps.
func outputFiles(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	all := files(t, dir)
	delete(all, "UNSANITIZED")
	return all
}

// namesReported holds that each planted value the input holds as a member name, which the output keeps, has a
// kept finding of its own in the report. A finding shows no original, so values are told apart by count per class.
func namesReported(t *testing.T, m fixtures.Manifest, out string) {
	t.Helper()
	r := reportOf(t, out)
	want := map[identity.Class]int{}
	for _, e := range m {
		if slices.ContainsFunc(e.Positions, func(p fixtures.Position) bool { return p.Key }) {
			want[e.Class]++
		}
	}
	for class, n := range want {
		kept := 0
		for _, f := range r.Findings {
			if keptOf(f, fixtures.Entry{Class: class}) {
				kept++
			}
		}
		if kept < n {
			t.Errorf("%d planted %s values are member names the output keeps, %d kept findings", n, class, kept)
		}
	}
}

// ipmiField is the value of the first "name : value" line of an ipmitool text layout.
func ipmiField(text, name string) (string, bool) {
	for l := range strings.Lines(text) {
		if k, v, ok := strings.Cut(l, ":"); ok && strings.TrimSpace(k) == name {
			return strings.TrimSpace(v), true
		}
	}
	return "", false
}

// plantedIn says whether s holds a notation of any planted value, case aside.
func plantedIn(t *testing.T, m fixtures.Manifest, s string) bool {
	t.Helper()
	for _, e := range m {
		for _, n := range notations(t, e) {
			if strings.Contains(strings.ToLower(s), strings.ToLower(n)) {
				return true
			}
		}
	}
	return false
}

func TestInputs(t *testing.T) {
	t.Run("T-SAN-020", func(t *testing.T) {
		t.Run("a capture directory comes out in its own form, no planted value left", func(t *testing.T) {
			in, m := slimBuild(t)
			requireAllFound(t, m, in)
			out, r := sanitized(t, in, testKey, "--keep-logs")
			sameLines(t, openCapture(t, in), openCapture(t, out))
			left := leftText(t, out, defaultReport(out))
			left["(stdout)"], left["(stderr)"] = []byte(r.stdout), []byte(r.stderr)
			if hits := found(t, m, left); len(hits) > 0 {
				t.Errorf("planted values remain: %v", hits)
			}
			namesReported(t, m, out)
		})
		t.Run("a capture directory drops log entries by default, keeps them with --keep-logs", func(t *testing.T) {
			in, _ := slimBuild(t)
			before := logEntries(t, in)
			if before < 2 {
				t.Fatalf("the input holds %d log entries", before)
			}
			dropped, _ := sanitized(t, in, testKey)
			if n := logEntries(t, dropped); n != 0 || len(reportOf(t, dropped).Drops) == 0 {
				t.Errorf("by default: %d log entries left, %d drops reported; want none left, each reported", n,
					len(reportOf(t, dropped).Drops))
			}
			kept, _ := sanitized(t, in, testKey, "--keep-logs")
			if n := logEntries(t, kept); n != before || len(reportOf(t, kept).Drops) != 0 {
				t.Errorf("with --keep-logs: %d log entries of %d, %d drops; want all, none dropped", n, before,
					len(reportOf(t, kept).Drops))
			}
		})

		credentialHeaders(t)
		credentialParts(t)
		t.Run("the report counts the values redacted in place, and none where there are none", func(t *testing.T) {
			const weak, plain = `{"Description": "see /redfish/v1/x?q=val"}`, `{"Description": "see /redfish/v1/x"}`
			for _, c := range []struct {
				what, in string
				want     int
			}{
				{"a capture directory with a weak query value", small(t, nil, jsonAt("/redfish/v1", weak)), 1},
				{"a capture directory with none", small(t, nil, jsonAt("/redfish/v1", plain)), 0},
				{"IPMI dumps with a community string",
					ipmiDir(t, map[string]string{"lan-print": "SNMP Community String : public\n"}), 1},
				{"IPMI dumps with none", ipmiDir(t, map[string]string{"lan-print": "Subnet Mask : 255.255.255.0\n"}), 0},
				{"IPMI dumps with a community string already redacted",
					ipmiDir(t, map[string]string{"lan-print": "SNMP Community String : <redacted:6>\n"}), 0},
			} {
				out, _ := sanitized(t, c.in, testKey)
				var doc struct {
					Counts struct{ Redacted *int }
				}
				if err := json.Unmarshal(readFile(t, defaultReport(out)), &doc); err != nil || doc.Counts.Redacted == nil {
					t.Errorf("%s: the report counts no values redacted in place (%v)", c.what, err)
				} else if *doc.Counts.Redacted != c.want {
					t.Errorf("%s: %d values redacted in place, want %d", c.what, *doc.Counts.Redacted, c.want)
				}
			}
		})
		t.Run("an input of no format, or of two, is refused", func(t *testing.T) {
			key := keyFile(t, testKey)
			ipmi, _ := ipmiBuild(t)
			if _, r := sanitized(t, ipmi, testKey); r.code != 0 && r.code != 1 {
				t.Fatalf("the IPMI dumps alone: exited %d", r.code)
			}
			capture, _ := slimBuild(t)
			withFru := copyTree(t, capture)
			writtenFile(t, filepath.Join(withFru, "fru"), readFile(t, filepath.Join(ipmi, "fru")))
			refused(t, "a capture directory holding an IPMI dump", "--in", withFru, "--out", filepath.Join(t.TempDir(), "out"),
				"--key", key)
			refused(t, "a text file", "--in", writeTemp(t, "notes.txt", "notes on the rack "+canary+"\n"), "--out",
				filepath.Join(t.TempDir(), "out"), "--key", key)
			plain := t.TempDir()
			writtenFile(t, filepath.Join(plain, "notes.txt"), []byte("notes on the rack "+canary+"\n"))
			refused(t, "a directory of no format", "--in", plain, "--out", filepath.Join(t.TempDir(), "out"), "--key", key)
		})
		t.Run("the IPMI dumps the fixtures build hold no field the sanitizer does not know", func(t *testing.T) {
			ipmi, _ := ipmiBuild(t)
			out, _ := sanitized(t, ipmi, testKey)
			for _, f := range reportOf(t, out).Findings {
				if f.Kind == "notice" && f.Matcher == "field" {
					t.Errorf("%s has a field notice at %s", f.File, f.Pointer)
				}
			}
		})
		runHooked(t, "inputs")
	})

	t.Run("T-SAN-021", func(t *testing.T) {
		ipmi, im := ipmiBuild(t)
		capture, cm := slimBuild(t)
		mapDir := filepath.Join(t.TempDir(), "map")
		redfish, _ := sanitized(t, capture, testKey, "--keep-logs", "--emit-map", mapDir)
		din, dout := openCapture(t, capture), openCapture(t, redfish)
		_, serial := pair(t, cm, din, dout, plantedSerial, "/SerialNumber")
		_, mac := pair(t, cm, din, dout, "02:00:00:A1:B2:C3", "/MACAddress")
		_, addr := pair(t, cm, din, dout, "203.0.113.17", "/Address")
		_, gateway := pair(t, cm, din, dout, "203.0.113.254", "/Gateway")
		_, guid := pair(t, cm, din, dout, "5f1a6c3e-9b2d-4e7f-8a01-c2d3e4f5a6b7", "/UUID")
		fields := []struct{ file, name, planted, want string }{
			{"fru", "Product Serial", plantedSerial, serial},
			{"fru", "Board Serial", plantedSerial, serial},
			{"fru", "Chassis Serial", plantedSerial, serial},
			{"lan-print", "MAC Address", "02:00:00:a1:b2:c3", strings.ToLower(mac)},
			{"lan-print", "IP Address", "203.0.113.17", addr},
			{"lan-print", "Default Gateway IP", "203.0.113.254", gateway},
			{"mc-guid", "System GUID", "5f1a6c3e-9b2d-4e7f-8a01-c2d3e4f5a6b7", strings.ToLower(guid)},
		}
		for _, f := range fields {
			if v, _ := ipmiField(string(readFile(t, filepath.Join(ipmi, f.file))), f.name); v != f.planted {
				t.Fatalf("the input's %s %s is %q, want %q", f.file, f.name, v, f.planted)
			}
		}

		t.Run("classed fields take the Redfish run's pseudonyms through the key alone", func(t *testing.T) {
			out, _ := sanitized(t, ipmi, testKey)
			for _, f := range fields {
				if got, ok := ipmiField(string(readFile(t, filepath.Join(out, f.file))), f.name); !ok || got != f.want {
					t.Errorf("%s %s became %q, want the Redfish run's %q", f.file, f.name, got, f.want)
				}
			}
			for _, name := range ipmiNames {
				a, b := readFile(t, filepath.Join(ipmi, name)), readFile(t, filepath.Join(out, name))
				la, lb := strings.Split(string(a), "\n"), strings.Split(string(b), "\n")
				if len(la) != len(lb) {
					t.Errorf("%s has %d lines, the input %d", name, len(lb), len(la))
					continue
				}
				for i := range la {
					if !plantedIn(t, im, la[i]) && la[i] != lb[i] {
						t.Errorf("%s line %d holds nothing planted and changed: %q", name, i+1, lb[i])
					}
				}
			}
		})

		t.Run("with the Redfish run's map, no planted value is left", func(t *testing.T) {
			out, r := sanitized(t, ipmi, testKey, "--map-in", mapDir)
			left := leftText(t, out, defaultReport(out))
			left["(stdout)"], left["(stderr)"] = []byte(r.stdout), []byte(r.stderr)
			if hits := found(t, im, left); len(hits) > 0 {
				t.Errorf("planted values remain: %v", hits)
			}
			if len(files(t, out)) != len(ipmiNames) {
				t.Errorf("the output holds %d files, want the dump's %d", len(files(t, out)), len(ipmiNames))
			}
		})

		ipmiRules(t, ipmi, mapDir)
		ipmiClassed(t)
	})

	t.Run("T-SAN-257", removedInputs)
}

// ipmiDir is an IPMI directory holding the dumps given, by file name.
func ipmiDir(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "ipmi")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, text := range files {
		writtenFile(t, filepath.Join(dir, name), []byte(text))
	}
	return dir
}

// ipmiClassed holds the community string a secret, Extra fields serials, a field read at its first colon, the
// event log swept and its shapes and the sensor table's collected, and a field of a name not known to be safe noted.
func ipmiClassed(t *testing.T) {
	t.Run("community, Extra and tight-colon fields are classed; SEL is swept; an unknown field is noted", func(t *testing.T) {
		in := ipmiDir(t, map[string]string{
			"fru": " Chassis Extra         : RACK12-SITEQ-TAG4471\n Product Extra : owner rvjsmith host rvbmc7\n" +
				" Board Serial:WM23S7Q00412\n Board Product         : Example Board\n",
			"lan-print": "SNMP Community String   : s3cretcomm9\nSubnet Mask             : 255.255.255.0\n",
			"sel": "   1 | 01/02/2026 | 10:00:00 | Event | board WM23S7Q00412 at 203.0.113.61 nic 0E:11:22:33:44:c6" +
				" | Asserted\n",
			"sdr": "Aux MAC          | 0E:11:22:33:44:c7 | ok\n",
		})
		out, r := sanitized(t, in, testKey)
		if r.code != 0 {
			t.Errorf("exited %d, want 0: the sensor table's MAC is collected", r.code)
		}
		if left := remaining(t, out, r, "RACK12-SITEQ-TAG4471", "rvjsmith", "rvbmc7", "WM23S7Q00412", "s3cretcomm9",
			"203.0.113.61", "0E:11:22:33:44:c6", "0E:11:22:33:44:c7"); len(left) > 0 {
			t.Errorf("%q remain", left)
		}
		const community = "SNMP Community String   : <redacted:11>\n"
		if g := string(readFile(t, filepath.Join(out, "lan-print"))); !strings.HasPrefix(g, community) {
			t.Errorf("the community string line became %q", g)
		}
		report := reportOf(t, out)
		if findingIn(report, "lan-print", func(f reportFinding) bool { return f.Kind == "notice" }) ||
			findingIn(report, "fru", func(f reportFinding) bool { return f.Kind == "notice" }) {
			t.Errorf("a known field has a notice: %+v", report.Findings)
		}
		if findingIn(report, "sdr", func(f reportFinding) bool { return f.Matcher == "mac" }) {
			t.Error("the sensor table's MAC is reported, not collected")
		}
		odd := ipmiDir(t, map[string]string{"fru": " Board Custom Data     : RVODD12345\n Board Product : Example\n"})
		out, r = sanitized(t, odd, testKey)
		f := placesIn(reportOf(t, out), "fru", "/0")
		if r.code != 1 || len(f) != 1 || f[0].Kind != "notice" || f[0].Matcher != "field" {
			t.Errorf("an unknown field: exit %d, findings %+v; want 1 and a field notice at its line", r.code, f)
		}
		if len(placesIn(reportOf(t, out), "fru", "/1")) != 0 {
			t.Error("a known field is reported")
		}
	})
	t.Run("a weak community string is redacted in its field and left where it stands as a word; a strong one is swept",
		func(t *testing.T) {
			lan := "SNMP Community String   : Static\nIP Address Source       : Static Address\n" +
				"Community String        : c0mmStr0ng9\nSet in Progress         : c0mmStr0ng9\n"
			out, _ := sanitized(t, ipmiDir(t, map[string]string{"lan-print": lan}), testKey)
			want := "SNMP Community String   : <redacted:6>\nIP Address Source       : Static Address\n" +
				"Community String        : <redacted:11>\nSet in Progress         : <redacted:11>\n"
			if g := string(readFile(t, filepath.Join(out, "lan-print"))); g != want {
				t.Errorf("lan-print became %q, want %q", g, want)
			}
			echo, r := sanitized(t, ipmiDir(t, map[string]string{"lan-print": "SNMP Community String : s3cretcomm9\n" +
				"Note public s3cretcomm9 here\n"}), testKey)
			if v := runVerify(t, "--in", echo); r.code != 0 || v.code != 0 {
				t.Errorf("a strong secret echoed on a line of no field: sanitize %d, verify %d (%q); want 0 and 0", r.code,
					v.code, v.stderr)
			}
			again, _ := sanitized(t, ipmiDir(t, map[string]string{"lan-print": want}), testKey)
			if g := string(readFile(t, filepath.Join(again, "lan-print"))); g != want {
				t.Errorf("sanitized again, lan-print became %q, want it as it was", g)
			}
		})
}

// mapChecks holds a carried map refused when its lines are no collection's or its pseudonyms not this run's draw,
// and read when they are.
func mapChecks(t *testing.T) {
	t.Run("a map line no collection makes, or a pseudonym another draw made, is refused; this run's is read", func(t *testing.T) {
		in := small(t, nil, jsonAt(sys, `{"MACAddress": "0E:11:22:33:44:e1", "SerialNumber": "RVSER23001",`+
			` "AssetTag": 778899001}`))
		a := filepath.Join(t.TempDir(), "a")
		sanitized(t, in, testKey, "--replace-oui", "--emit-map", a)
		if _, r := sanitized(t, in, testKey, "--replace-oui", "--map-in", a); r.code != 0 {
			t.Errorf("the map with its own options: exit %d, want 0", r.code)
		}
		refuse := func(what, mapDir string, extra ...string) {
			t.Helper()
			out := filepath.Join(t.TempDir(), "out")
			r := runSanitize(t, append([]string{"--in", in, "--out", out, "--key", keyFile(t, testKey), "--map-in", mapDir},
				extra...)...)
			if r.code != 2 || !absent(t, out) {
				t.Errorf("%s: exit %d, output written %v; want 2 and nothing written", what, r.code, !absent(t, out))
			}
		}
		refuse("the map read without its --replace-oui", a)
		line := func(l string) func(head, rest []byte) []byte {
			return func(head, rest []byte) []byte { return append(append(head, '\n'), l+"\n"...) }
		}
		for what, l := range map[string]string{
			"a pseudonym edited":      `{"class":"serial","original":"RVSER23001","pseudonym":"TOTALLYDIFFERENT"}`,
			"a placeholder original":  `{"class":"name","original":"redfish","pseudonym":"host-00000001"}`,
			"an address that is none": `{"class":"ip","original":"not-an-ip","pseudonym":"192.0.2.1"}`,
			"a MAC that is none":      `{"class":"mac","original":"zz","pseudonym":"02:00:00:5a:00:01"}`,
			"a UUID that is none":     `{"class":"uuid","original":"nope","pseudonym":"5a5a5a5a-0000-4000-8000-000000000001"}`,
			"one original twice": `{"class":"serial","original":"RVSER23001","pseudonym":"X"}` + "\n" +
				`{"class":"serial","original":"RVSER23001","pseudonym":"X"}`,
			"a number with a prefix": `{"class":"serial","original":"12345e5","pseudonym":"4e5","prefix":"12345e",` +
				`"number":true}`,
			"a number that is none":         `{"class":"serial","original":"12x","pseudonym":"34","number":true}`,
			"a number of a class not drawn": `{"class":"mac","original":"12","pseudonym":"34","number":true}`,
		} {
			refuse(what, mapVariant(t, a, line(l)), "--replace-oui")
		}
	})
}

// outputPaths holds the checks on where an output may go: a default output or staging area inside the input refused,
// a refused run's map parents removed, a report at the destination refused.
func outputPaths(t *testing.T) {
	key := keyFile(t, testKey)
	t.Run("a default output or staging area inside the input is refused before anything is written", func(t *testing.T) {
		for name, files := range map[string]map[string]string{
			"a capture directory": {"capture.json": "{}"}, "an IPMI directory": {"fru": " Board Product : X\n"},
		} {
			in := filepath.Join(outsideTrees(t), "input")
			if err := os.Mkdir(in, 0o700); err != nil {
				t.Fatal(err)
			}
			for f, text := range files {
				writtenFile(t, filepath.Join(in, f), []byte(text))
			}
			held := filepath.Join(in, "roost")
			if err := roost.Init(held); err != nil {
				t.Fatal(err)
			}
			before := snapshot(t, in)
			if r := runCommand(t, "--in", in, "--key", key, "--roost", held); r.code != 2 {
				t.Errorf("%s holding the roost: exit %d, want 2", name, r.code)
			}
			sameSnapshot(t, name, before, snapshot(t, in))
		}
		in := ipmiDir(t, map[string]string{"fru": " Board Product : X\n"})
		if r := runCommand(t, "--in", in, "--key", key, "--roost", aRoost(t)); r.code != 0 {
			t.Errorf("IPMI dumps run from beside them: exit %d, want 0 (stderr %q)", r.code, r.stderr)
		}
	})
	t.Run("a default output refuses an input holding the staging area or the default output", func(t *testing.T) {
		repo := aRoost(t)
		for _, sub := range []string{"raw", "sanitized"} {
			in := filepath.Join(repo, "captures", sub)
			if err := os.MkdirAll(filepath.Dir(in), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(small(t, nil, jsonAt("/redfish/v1", `{"Id": "RootService"}`)), in); err != nil {
				t.Fatal(err)
			}
			before := snapshot(t, in)
			if r := runCommand(t, "--in", in, "--key", key, "--roost", repo); r.code != 2 {
				t.Errorf("an input at captures/%s, default output: exit %d, want 2 (stderr %q)", sub, r.code, r.stderr)
			}
			sameSnapshot(t, sub, before, snapshot(t, in))
		}
	})
	t.Run("an explicit output stages nothing, so a run from inside the input is allowed", func(t *testing.T) {
		in := ipmiDir(t, map[string]string{"fru": " Board Product : X\n"})
		t.Chdir(in)
		out := filepath.Join(outsideTrees(t), "out")
		if r := runCommand(t, "--in", ".", "--out", out, "--key", key); r.code != 0 {
			t.Errorf("an explicit output run from inside the input: exit %d, want 0 (stderr %q)", r.code, r.stderr)
		}
		if absent(t, out) {
			t.Error("the explicit output was not made")
		}
	})
	t.Run("a refused run removes its map, keeps the empty parents; a report at the destination is refused", func(t *testing.T) {
		base := outsideTrees(t)
		bad := small(t, nil, jsonAt("/redfish/v1", `{}`))
		writtenFile(t, filepath.Join(bad, "requests.jsonl"), []byte("not a line\n"))
		maps := filepath.Join(base, "maps")
		if r := runSanitize(t, "--in", bad, "--out", filepath.Join(base, "o"), "--key", key, "--emit-map",
			filepath.Join(maps, "a", "b", "map")); r.code != 2 || !absent(t, filepath.Join(maps, "a", "b", "map")) ||
			len(entries(t, filepath.Join(maps, "a", "b"))) != 0 {
			t.Errorf("exit %d; want 2, the map gone and its parents empty", r.code)
		}
		kept := filepath.Join(base, "kept")
		if err := os.Mkdir(kept, 0o700); err != nil {
			t.Fatal(err)
		}
		if r := runSanitize(t, "--in", bad, "--out", filepath.Join(base, "o"), "--key", key, "--emit-map",
			filepath.Join(kept, "map")); r.code != 2 || absent(t, kept) {
			t.Errorf("exit %d; want 2 and the directory that was there kept", r.code)
		}
		repo := aRoost(t)
		if err := os.MkdirAll(filepath.Join(repo, "captures", "sanitized"), 0o700); err != nil {
			t.Fatal(err)
		}
		in := small(t, nil, jsonAt("/redfish/v1", `{}`))
		report := filepath.Join(repo, "captures", "sanitized", filepath.Base(in))
		if r := runCommand(t, "--in", in, "--key", key, "--roost", repo, "--report", report); r.code != 2 || !absent(t, report) {
			t.Errorf("a report at the destination: exit %d; want 2 and nothing written", r.code)
		}
	})
}

// verifyPlaces are the places verify printed findings at.
func verifyPlaces(stderr string) []string {
	var out []string
	for l := range strings.Lines(stderr) {
		if rest, ok := strings.CutPrefix(strings.TrimSuffix(l, "\n"), "tyto capture verify: finding in "); ok {
			out = append(out, rest)
		}
	}
	slices.Sort(out)
	return out
}

// everyFormVerified holds sanitize and verify agreeing on every input form: both clean, or both reporting the same
// residual at the same places.
func everyFormVerified(t *testing.T) {
	t.Run("sanitize and verify agree on every form: exit 0 clean, exit 1 at the same places with a residual", func(t *testing.T) {
		doc := func(extra string) string { return `{"@odata.id": "/redfish/v1", "Description": "nic` + extra + `"}` }
		inputs := map[string]func(extra string) string{
			"a capture directory": func(x string) string { return small(t, nil, jsonAt("/redfish/v1", doc(x))) },
			"an IPMI directory": func(x string) string {
				return ipmiDir(t, map[string]string{"fru": " Board Product : X\n", "sdr": "Aux | nic" + x + " | ok\n"})
			},
		}
		for name, make := range inputs {
			for _, c := range []struct {
				extra string
				want  int
				// An e-mail address, which no collection takes, is the residual: a MAC would be collected.
			}{{"", 0}, {" ops@rv-forms.example", 1}} {
				out, r := sanitized(t, make(c.extra), testKey)
				var places []string
				for _, f := range reportOf(t, out).Findings {
					if !f.Waived && f.Kind != "kept" {
						places = append(places, fmt.Sprintf("%q at %q", f.File, f.Pointer))
					}
				}
				slices.Sort(places)
				v := runVerify(t, "--in", out)
				if r.code != c.want || v.code != c.want || !slices.Equal(places, verifyPlaces(v.stderr)) {
					t.Errorf("%s with %q: sanitize %d at %q, verify %d at %q; want %d at the same places", name, c.extra,
						r.code, places, v.code, verifyPlaces(v.stderr), c.want)
				}
			}
		}
	})
}

// stagedInputs holds an input that is itself in staging read like any other: by sanitize, default output or not,
// and by verify.
func stagedInputs(t *testing.T) {
	t.Run("an input inside captures/raw is sanitized and verified; staging is refused only inside the input", func(t *testing.T) {
		key := keyFile(t, testKey)
		repo := aRoost(t)
		raw := filepath.Join(repo, "captures", "raw")
		if err := os.MkdirAll(raw, 0o700); err != nil {
			t.Fatal(err)
		}
		in := filepath.Join(raw, "x")
		if err := os.Rename(small(t, nil, jsonAt(sys, `{"Description": "mail ops5@rv-staged.example"}`)), in); err != nil {
			t.Fatal(err)
		}
		if r := runCommand(t, "--in", in, "--key", key, "--roost", repo); r.code != 1 {
			t.Errorf("a capture in staging, default output: exit %d, want 1 (stderr %q)", r.code, r.stderr)
		}
		clean := filepath.Join(raw, "y")
		if err := os.Rename(small(t, nil, jsonAt(sys, `{"Description": "x"}`)), clean); err != nil {
			t.Fatal(err)
		}
		if v := runVerify(t, "--in", clean); v.code != 0 {
			t.Errorf("verify of a capture in staging: exit %d, want 0 (stderr %q)", v.code, v.stderr)
		}
	})
}

// jsonWith is a JSON response carrying the response headers given, as name and value pairs after its content type.
func jsonWith(url, body string, pairs ...string) served {
	r := jsonAt(url, body)
	for i := 0; i < len(pairs); i += 2 {
		r.headers = append(r.headers, [2]string{pairs[i], pairs[i+1]})
	}
	return r
}

// headersAt is the response headers of the line of url in out, in order, but for the content type.
func headersAt(t *testing.T, out, url string) [][2]string {
	t.Helper()
	d := openCapture(t, out)
	return slices.DeleteFunc(slices.Clone(d.Requests[lineOf(t, d, url)].RespHeaders), func(h [2]string) bool {
		return h[0] == "Content-Type"
	})
}

func redactedOf(v string) string { return fmt.Sprintf("<redacted:%d>", len(v)) }

// redactedCount is the report's count of the values redacted in place.
func redactedCount(t *testing.T, out string) int {
	t.Helper()
	var doc struct {
		Counts struct{ Redacted int }
	}
	if err := json.Unmarshal(readFile(t, defaultReport(out)), &doc); err != nil {
		t.Fatal(err)
	}
	return doc.Counts.Redacted
}

// credentialHeaders holds a capture directory's credential headers redacted in place and counted, their values swept
// where they echo; a header that carries none is as it was.
func credentialHeaders(t *testing.T) {
	t.Run("credential headers are redacted in place and swept where they echo; others stay", func(t *testing.T) {
		sysDoc := `{"@odata.id": "/redfish/v1/Systems/1", "Description": "token tokQ7fK2mZp9 cookie cookieA8dj3kq"}`
		in := small(t, nil, jsonAt("/redfish/v1", `{"@odata.id": "/redfish/v1"}`),
			jsonWith("/redfish/v1/Systems/1", sysDoc, "X-Auth-Token", "tokQ7fK2mZp9",
				"Set-Cookie", "SESSIONID=cookieA8dj3kq; Path=/", "Authorization", "Basic YWRtaW46aHVudGVyMg==",
				"X-Benign", "plain value"))
		out, r := sanitized(t, in, testKey)
		want := [][2]string{{"X-Auth-Token", redactedOf("tokQ7fK2mZp9")},
			{"Set-Cookie", redactedOf("SESSIONID=cookieA8dj3kq; Path=/")},
			{"Authorization", redactedOf("Basic YWRtaW46aHVudGVyMg==")}, {"X-Benign", "plain value"}}
		if got := headersAt(t, out, "/redfish/v1/Systems/1"); !slices.Equal(got, want) {
			t.Errorf("the headers became %q, want %q", got, want)
		}
		g := stringAt(t, bodyFor0(t, out, "/redfish/v1/Systems/1"), "/Description")
		if g != "token <redacted:12> cookie <redacted:13>" {
			t.Errorf("the echoes became %q", g)
		}
		if n := redactedCount(t, out); n != 3 {
			t.Errorf("counts.redacted %d, want the three headers counted, the echoes being swept", n)
		}
		if left := remaining(t, out, r, "tokQ7fK2mZp9", "cookieA8dj3kq", "YWRtaW46aHVudGVyMg"); len(left) > 0 {
			t.Errorf("%q remain", left)
		}
	})
	t.Run("every credential header and challenge parameter values are redacted; schemes and others stay",
		func(t *testing.T) {
			in := small(t, nil, jsonAt("/redfish/v1", `{"@odata.id": "/redfish/v1"}`),
				jsonWith("/redfish/v1/Systems/1",
					`{"@odata.id": "/redfish/v1/Systems/1", "Description": "nonce nonceP4x8Vh csrf csrfW9t4Kd2p"}`,
					"Cookie", "SESSIONID=ck7Rq2LmZx", "Proxy-Authorization", "Basic cHJveHk6cGFzc3dk",
					"X-CSRF-Token", "csrfW9t4Kd2p", "WWW-Authenticate", `Digest realm="rlmT6b2Xq", nonce="nonceP4x8Vh", qop=auth`,
					"Proxy-Authenticate", `Basic realm="pxyR7m3Lw"`, "X-Benign", "plain value"))
			out, r := sanitized(t, in, testKey)
			want := [][2]string{{"Cookie", redactedOf("SESSIONID=ck7Rq2LmZx")},
				{"Proxy-Authorization", redactedOf("Basic cHJveHk6cGFzc3dk")}, {"X-CSRF-Token", redactedOf("csrfW9t4Kd2p")},
				{"WWW-Authenticate", `Digest realm="<redacted:9>", nonce="<redacted:11>", qop=<redacted:4>`},
				{"Proxy-Authenticate", `Basic realm="<redacted:9>"`}, {"X-Benign", "plain value"}}
			if got := headersAt(t, out, "/redfish/v1/Systems/1"); !slices.Equal(got, want) {
				t.Errorf("the headers became %q, want %q", got, want)
			}
			g := stringAt(t, bodyFor0(t, out, "/redfish/v1/Systems/1"), "/Description")
			if g != "nonce <redacted:11> csrf <redacted:12>" {
				t.Errorf("the echoes became %q", g)
			}
			if left := remaining(t, out, r, "ck7Rq2LmZx", "cHJveHk6cGFzc3dk", "csrfW9t4Kd2p", "rlmT6b2Xq", "nonceP4x8Vh",
				"pxyR7m3Lw"); len(left) > 0 {
				t.Errorf("%q remain", left)
			}
		})
}

// bodyFor0 is the decoded JSON body of the line of url in out.
func bodyFor0(t *testing.T, out, url string) any { return decoded(t, bodyFor(t, out, url)) }

// credentialParts holds that a cookie's attributes and a challenge's realm are redacted in their header and nothing
// more: a path, a system's id, a model or a host name equal to one stays as the rest of the run makes it.
func credentialParts(t *testing.T) {
	t.Run("cookie attributes and a realm are redacted in place, never swept through the capture", func(t *testing.T) {
		const host = "bmc-rack12-node7.corp.example.com"
		root := `{"@odata.id": "/redfish/v1", "Product": "SYN-Unit Q7700",` +
			` "Systems": {"@odata.id": "/redfish/v1/Systems/Synthetic.Node.01"}}`
		system := `{"@odata.id": "/redfish/v1/Systems/Synthetic.Node.01", "Id": "Synthetic.Node.01", "Model": "SYN-Unit Q7700"}`
		manager := `{"@odata.id": "/redfish/v1/Managers/1", "HostName": "` + host + `"}`
		in := small(t, nil, jsonWith("/redfish/v1", root, "WWW-Authenticate", `Basic realm="SYN-Unit Q7700"`,
			"Set-Cookie", "sid=abc; Domain=Synthetic.Node.01; Path=/redfish/v1",
			"Proxy-Authenticate", `Digest realm="`+host+`", nonce="n0nceQ7v2Lx"`),
			jsonAt("/redfish/v1/Systems/Synthetic.Node.01", system), jsonAt("/redfish/v1/Managers/1", manager))
		out, r := sanitized(t, in, testKey)
		want := [][2]string{{"WWW-Authenticate", `Basic realm="<redacted:14>"`}, {"Set-Cookie", "<redacted:51>"},
			{"Proxy-Authenticate", `Digest realm="<redacted:33>", nonce="<redacted:11>"`}}
		if got := headersAt(t, out, "/redfish/v1"); !slices.Equal(got, want) {
			t.Errorf("the headers became %q, want %q", got, want)
		}
		d := openCapture(t, out)
		if d.Requests[0].URL != "/redfish/v1" || d.Requests[1].URL != "/redfish/v1/Systems/Synthetic.Node.01" {
			t.Errorf("the paths became %q and %q", d.Requests[0].URL, d.Requests[1].URL)
		}
		sysOut := bodyFor0(t, out, "/redfish/v1/Systems/Synthetic.Node.01")
		if stringAt(t, sysOut, "/Id") != "Synthetic.Node.01" || stringAt(t, sysOut, "/Model") != "SYN-Unit Q7700" {
			t.Errorf("the system became %v", sysOut)
		}
		h := stringAt(t, bodyFor0(t, out, "/redfish/v1/Managers/1"), "/HostName")
		if h == host || strings.HasPrefix(h, "<redacted:") || h == "" {
			t.Errorf("the host name became %q, want a pseudonym", h)
		}
		if left := remaining(t, out, r, host, "n0nceQ7v2Lx"); len(left) > 0 {
			t.Errorf("%q remain", left)
		}
		if n := redactedCount(t, out); n != 4 {
			t.Errorf("counts.redacted %d, want the cookie and the three challenge values", n)
		}
	})
	t.Run("a credential equal to a path segment, an Id or a vocabulary value is redacted in place, not swept; a token is",
		func(t *testing.T) {
			system := `{"@odata.id": "/redfish/v1/Systems/Node7Blade2", "Id": "Node7Blade2", "Manufacturer": "Contoso9 Corp",` +
				` "Members": [{"@odata.id": "/redfish/v1/Chassis/Rack4Shelf9"}, {"Id": "Slot5Card3"}],` +
				` "Description": "seen tokQ7fK2mZp9"}`
			in := small(t, nil, jsonWith("/redfish/v1", `{"@odata.id": "/redfish/v1"}`, "Set-Cookie", "sid=Node7Blade2; Path=/",
				"Cookie", "a=Rack4Shelf9; b=Contoso9 Corp; c=Slot5Card3; d=Bmc8Unit4", "X-Auth-Token", "tokQ7fK2mZp9"),
				jsonAt("/redfish/v1/Systems/Node7Blade2", system), jsonAt("/redfish/v1/Managers/Bmc8Unit4", `{}`))
			out, r := sanitized(t, in, testKey)
			for _, h := range headersAt(t, out, "/redfish/v1") {
				if !credential.Marked(h[1]) {
					t.Errorf("%s became %q, want it redacted", h[0], h[1])
				}
			}
			d := openCapture(t, out)
			sysOut := bodyFor0(t, out, "/redfish/v1/Systems/Node7Blade2")
			text := string(bodyFor(t, out, "/redfish/v1/Systems/Node7Blade2"))
			if d.Requests[1].URL != "/redfish/v1/Systems/Node7Blade2" || stringAt(t, sysOut, "/Id") != "Node7Blade2" ||
				stringAt(t, sysOut, "/Manufacturer") != "Contoso9 Corp" || !strings.Contains(text, "/Chassis/Rack4Shelf9") ||
				!strings.Contains(text, `"Slot5Card3"`) || d.Requests[2].URL != "/redfish/v1/Managers/Bmc8Unit4" {
				t.Errorf("the system became %s at %s", text, d.Requests[1].URL)
			}
			if g := stringAt(t, sysOut, "/Description"); g != "seen <redacted:12>" {
				t.Errorf("the token's echo became %q", g)
			}
			if left := remaining(t, out, r, "tokQ7fK2mZp9"); len(left) > 0 {
				t.Errorf("%q remain", left)
			}
		})
}

// logEntries counts the log entry resources of a capture directory's lines, repeats included: those whose body's
// @odata.type names the LogEntry type.
func logEntries(t *testing.T, dir string) int {
	t.Helper()
	d := openCapture(t, dir)
	n := 0
	for i, r := range d.Requests {
		if r.Body == nil {
			continue
		}
		var doc struct {
			Type string `json:"@odata.type"`
		}
		if json.Unmarshal(bodyOf(t, d, i), &doc) == nil && doc.Type[strings.LastIndex(doc.Type, ".")+1:] == "LogEntry" {
			n++
		}
	}
	return n
}

// leftText is what an output is searched in for planted values, its report included: every string but member names,
// which the output keeps and reports; and the names of its files.
func leftText(t *testing.T, out, report string) map[string][]byte {
	t.Helper()
	all := files(t, out)
	all["(report)"] = readFile(t, report)
	left := withoutNames(t, all)
	for name := range files(t, out) {
		left["(name) "+name] = []byte(name)
	}
	return left
}

// removedRefusal is the one line a run refuses an input of a form the sanitizer no longer reads with.
const removedRefusal = "tyto capture sanitize: --in is no capture directory or IPMI directory"

// removedVerifyRefusal is the same line of verify's.
const removedVerifyRefusal = "tyto capture verify: --in is no capture directory or IPMI directory"

// refusedRemoved holds in, which is none of the inputs the sanitizer reads, refused by sanitize and by verify: exit 2
// and the one line, whatever key or output was given, with nothing written, no staging made and the input as it was.
// Neither run quotes the input: runSanitize and runVerify hold the rest.
func refusedRemoved(t *testing.T, what, in string) {
	t.Helper()
	key := keyFile(t, testKey)
	out := filepath.Join(t.TempDir(), "out")
	r := runSanitize(t, "--in", in, "--out", out, "--key", key)
	if r.code != 2 || strings.TrimSpace(r.stderr) != removedRefusal || !absent(t, out) || !absent(t, defaultReport(out)) {
		t.Errorf("%s: sanitize exit %d (stderr %q), want 2 and %q with nothing written", what, r.code, r.stderr,
			removedRefusal)
	}
	repo := aRoost(t)
	before := snapshot(t, repo)
	r = runCommand(t, "--in", in, "--key", key, "--roost", repo)
	if r.code != 2 || strings.TrimSpace(r.stderr) != removedRefusal {
		t.Errorf("%s: a default run exit %d (stderr %q), want 2 and %q", what, r.code, r.stderr, removedRefusal)
	}
	sameSnapshot(t, what+": the work tree", before, snapshot(t, repo))
	v := runVerify(t, "--in", in)
	if v.code != 2 || strings.TrimSpace(v.stderr) != removedVerifyRefusal || quotesInput(v.text()) {
		t.Errorf("%s: verify exit %d (stderr %q), want 2 and %q", what, v.code, v.stderr, removedVerifyRefusal)
	}
}

// removedInputs holds that the sanitizer reads a capture directory and IPMI dumps and nothing else: a raw dump of
// either version, a mockup layout and a single file are refused, and a file only one of them has names no form.
func removedInputs(t *testing.T) {
	const record = "API ENDPOINT /redfish/v1\n200\nContent-Length 2\n\n{}\n"
	trailer := "API Endpoints parsed: ['/redfish/v1', '" + canary + " 10.77.1.2']\n"
	dumpFile := func(text string) string { return writtenFile(t, filepath.Join(t.TempDir(), "dump.txt"), []byte(text)) }
	dump, rest := dumpFile("FORMAT VERSION 1\n"+record), dumpFile(record)
	layout := layoutOnly(t)
	single := writtenFile(t, filepath.Join(t.TempDir(), "single.txt"),
		[]byte(`{"@odata.id": "/redfish/v1", "Note": "`+canary+`"}`))
	t.Run("a raw dump, a version 1 raw dump, a mockup layout, a single file and a dump with a trailer are refused by "+
		"sanitize and verify", func(t *testing.T) {
		for what, in := range map[string]string{"a raw dump": rest, "a version 1 raw dump": dump,
			"a mockup layout": layout, "a single file": single,
			"a version 0 dump with a trailer": dumpFile(record + trailer),
			"a version 1 dump with a trailer": dumpFile("FORMAT VERSION 1\n" + record + trailer)} {
			refusedRemoved(t, what, in)
		}
	})
	t.Run("a capture directory and an IPMI directory are read: exit 0 and clean, by sanitize and by verify", func(t *testing.T) {
		clean := small(t, nil, jsonAt("/redfish/v1", `{"Id": "RootService"}`))
		for what, in := range map[string]string{"a capture directory": clean,
			"an IPMI directory": ipmiDir(t, map[string]string{"fru": " Board Product : X\n"})} {
			out, r := sanitized(t, in, testKey)
			if v := runVerify(t, "--in", out); r.code != 0 || v.code != 0 {
				t.Errorf("%s: sanitize exit %d (%q), verify of its output %d (%q); want 0 and 0", what, r.code, r.stderr, v.code,
					v.stderr)
			}
			if v := runVerify(t, "--in", in); v.code != 0 {
				t.Errorf("%s: verify exit %d (%q), want 0", what, v.code, v.stderr)
			}
		}
	})
	t.Run("an index.json names no form: beside a capture's or IPMI dumps' files it is counted and left out", func(t *testing.T) {
		clean := copyTree(t, small(t, nil, jsonAt("/redfish/v1", `{"Id": "RootService"}`)))
		for what, in := range map[string]string{"a capture directory": clean,
			"IPMI dumps": ipmiDir(t, map[string]string{"fru": " Board Product : X\n"})} {
			writtenFile(t, filepath.Join(in, "index.json"), []byte(`{"Note": "`+canary+`"}`))
			out, r := sanitized(t, in, testKey)
			if _, carried := files(t, out)["index.json"]; carried || reportOf(t, out).Ignored != 1 || r.code != 0 {
				t.Errorf("%s with an index.json: exit %d, carried %v, ignored %d; want 0, left out and counted", what, r.code,
					carried, reportOf(t, out).Ignored)
			}
		}
		refusedRemoved(t, "a directory holding only an index.json", layoutOnly(t))
	})
}

// layoutOnly is a directory of nothing but a layout's root resource.
func layoutOnly(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "layout")
	writtenFile(t, filepath.Join(mkdirs(t, dir), "index.json"), []byte(`{"@odata.id": "/redfish/v1", "Note": "`+canary+`"}`))
	return dir
}

// A field of a class holds what is not of it: it is no original, and the run goes on. Two spellings of one MAC are one
// in the report's count.
func TestIPMIFieldsOfAClass(t *testing.T) {
	in := ipmiDir(t, map[string]string{"lan-print": "IP Address : not-an-ip\nMAC Address : not-a-mac\nGateway IP : 127.0.0.1\n" +
		"Gateway MAC : 02:00:00:A1:B2:C3\nBackup Gateway MAC : 02-00-00-a1-b2-c3\n"})
	out, _ := sanitized(t, in, testKey)
	got := string(readFile(t, filepath.Join(out, "lan-print")))
	for _, kept := range []string{"IP Address : not-an-ip", "MAC Address : not-a-mac", "Gateway IP : 127.0.0.1"} {
		if !strings.Contains(got, kept) {
			t.Errorf("the output lost %q: %q", kept, got)
		}
	}
	if strings.Contains(got, "A1:B2:C3") || strings.Contains(strings.ToLower(got), "a1-b2-c3") {
		t.Errorf("the output keeps a MAC: %q", got)
	}
	if n := reportOf(t, out).Counts.Classes["mac"]; n != 1 {
		t.Errorf("the report counts %d MACs, want the one", n)
	}
}
