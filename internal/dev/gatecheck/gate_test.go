// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"fmt"
	"io"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// IDs here are in no gate (T-GCX, T-GCY, T-GCZ9, GCXR): a gate run over ./... must never see a
// gate case from these tests.

func TestExpand(t *testing.T) {
	good := []struct {
		name, in string
		want     []string
	}{
		{"range keeps zero padding", "T-GCX-001..003", []string{"T-GCX-001", "T-GCX-002", "T-GCX-003"}},
		{"range crosses a digit boundary", "T-GCX-009..011", []string{"T-GCX-009", "T-GCX-010", "T-GCX-011"}},
		{"range of one", "T-GCX-004..004", []string{"T-GCX-004"}},
		{"single ID", "T-GCY-056", []string{"T-GCY-056"}},
		{"alphanumeric suite", "T-GCZ9-001..002", []string{"T-GCZ9-001", "T-GCZ9-002"}},
		{"no T- prefix, two-digit width", "GCXR-08..10", []string{"GCXR-08", "GCXR-09", "GCXR-10"}},
	}
	for _, g := range good {
		t.Run(g.name, func(t *testing.T) {
			got, err := Expand(g.in)
			if err != nil {
				t.Fatalf("Expand(%q): %v", g.in, err)
			}
			if !reflect.DeepEqual(got, g.want) {
				t.Fatalf("Expand(%q) = %v, want %v", g.in, got, g.want)
			}
		})
	}
	t.Run("ranges are capped at 10000 IDs", func(t *testing.T) {
		// A typo like T-GCX-00001..99999 would otherwise expand to a gate nobody meant.
		if got, err := Expand("T-GCX-00001..10000"); err != nil || len(got) != 10000 {
			t.Fatalf("10000 IDs: %d, %v", len(got), err)
		}
		if _, err := Expand("T-GCX-00000..10000"); err == nil {
			t.Fatal("10001 IDs accepted")
		}
	})
	t.Run("malformed entries are refused", func(t *testing.T) {
		for _, bad := range []string{
			"", " T-GCX-001", "T-GCX-", "T-GCX-0a1", "t-gcx-001", "GCX", "T--001", "T-GCX-001 T-GCX-002",
			"T-GCX-001–003", // en dash, as pasted from rendered Markdown
			"T-GCX-005..002",
			"T-GCX-001..T-GCX-003",
			"T-GCX-1..003",
			"T-GCX-001..",
			"T-GCX-001...003",
		} {
			if got, err := Expand(bad); err == nil {
				t.Errorf("Expand(%q) = %v, want an error", bad, got)
			}
		}
	})
}

// repoSuites is the repository's gates file name, parsed.
func repoSuites(t *testing.T, name string) map[string]Suite {
	t.Helper()
	f, err := os.Open("../../../testing/gates/" + name)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	got, err := ParseGates(f)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// repoGates is the cases of each suite of the repository's gates file name.
func repoGates(t *testing.T, name string) map[string][]string {
	t.Helper()
	return idsOf(repoSuites(t, name))
}

func idsOf(suites map[string]Suite) map[string][]string {
	out := map[string][]string{}
	for name, s := range suites {
		out[name] = s.IDs
	}
	return out
}

func TestParseGates(t *testing.T) {
	t.Run("suites, comments, blank lines and ranges", func(t *testing.T) {
		in := "# header\n\nGCX ./a ./b/c: T-GCX-001..002, T-GCX-200\nGCY  ./a:  T-GCY-056\n  # indented comment\n"
		got, err := ParseGates(strings.NewReader(in))
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]Suite{
			"GCX": {IDs: []string{"T-GCX-001", "T-GCX-002", "T-GCX-200"}, Dirs: []string{"./a", "./b/c"}},
			"GCY": {IDs: []string{"T-GCY-056"}, Dirs: []string{"./a"}},
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("ParseGates() = %v, want %v", got, want)
		}
	})
	t.Run("a line of any length", func(t *testing.T) {
		ids, err := Expand("T-GCX-0001..9000")
		if err != nil {
			t.Fatal(err)
		}
		long := "GCX ./a: " + strings.Join(ids, ", ")
		got, err := ParseGates(strings.NewReader("# header\n" + long + "\nGCY ./a: T-GCY-001\n"))
		if err != nil || len(got["GCX"].IDs) != 9000 || got["GCX"].IDs[8999] != "T-GCX-9000" || len(got["GCY"].IDs) != 1 {
			t.Fatalf("a %d-byte line: ParseGates = %d GCX IDs, %v", len(long), len(got["GCX"].IDs), err)
		}
		got, err = ParseGates(strings.NewReader("# header\n" + long + ", nonsense\n"))
		if err == nil || !strings.Contains(err.Error(), "line 2") {
			t.Fatalf("a long line ending in a bad entry: ParseGates = %v, %v; want an error at line 2", got, err)
		}
	})
	t.Run("the repository's gates file parses", func(t *testing.T) {
		got := repoGates(t, "tools.txt")
		for _, suite := range []string{"STUB", "CAP", "SAN"} {
			if len(got[suite]) == 0 {
				t.Errorf("suite %s has no cases", suite)
			}
		}
		// The recording proxy and the cases that need its traces are gated elsewhere.
		if r, ok := got["REC"]; ok {
			t.Errorf("REC = %v, want no REC suite", r)
		}
		// 001..007, 200..212, 214..218 and 220..222.
		if s := got["STUB"]; len(s) != 28 || s[0] != "T-STUB-001" || slices.Contains(s, "T-STUB-213") ||
			slices.Contains(s, "T-STUB-219") || s[27] != "T-STUB-222" {
			t.Errorf("STUB = %v, want 28 cases from T-STUB-001 to T-STUB-222 without T-STUB-213 and T-STUB-219", s)
		}
		// 001..006, 010..023, 030..037, 040..056, 060..064, 070..081 and 200..273.
		if c := got["CAP"]; len(c) != 136 || c[0] != "T-CAP-001" || !slices.Contains(c, "T-CAP-077") || c[131] != "T-CAP-269" ||
			c[135] != "T-CAP-273" {
			t.Errorf("CAP = %v, want 136 cases from T-CAP-001 to T-CAP-273", c)
		}
		// 001..012, 020..023, 030..036, 040..051, 060..064, 066..067, 208, 210..245 and 247..292.
		trace := []string{"T-SAN-037", "T-SAN-065", "T-SAN-200", "T-SAN-207"}
		if s := got["SAN"]; len(s) != 125 || s[0] != "T-SAN-001" || !slices.Contains(s, "T-SAN-022") || s[124] != "T-SAN-292" ||
			slices.ContainsFunc(trace, func(c string) bool { return slices.Contains(s, c) }) {
			t.Errorf("SAN = %v, want 125 cases from T-SAN-001 to T-SAN-292 without the trace cases", s)
		}
		// 001..029, 031..145.
		if r := got["ROOSTKIT"]; len(r) != 144 || r[0] != "T-ROOST-001" || slices.Contains(r, "T-ROOST-030") ||
			r[143] != "T-ROOST-145" {
			t.Errorf("ROOSTKIT = %v, want 144 cases from T-ROOST-001 to T-ROOST-145 without T-ROOST-030", r)
		}
	})
	t.Run("the repository's replay gates file parses", func(t *testing.T) {
		got := repoGates(t, "replay.txt")
		want := []string{"T-REPLAY-020", "T-REPLAY-021", "T-REPLAY-022", "T-REPLAY-023", "T-REPLAY-024", "T-REPLAY-025",
			"T-REPLAY-026", "T-REPLAY-027", "T-REPLAY-028", "T-REPLAY-029", "T-REPLAY-040", "T-REPLAY-041", "T-REPLAY-042",
			"T-REPLAY-043", "T-REPLAY-044", "T-REPLAY-045", "T-REPLAY-046", "T-REPLAY-060", "T-REPLAY-061", "T-REPLAY-062",
			"T-REPLAY-063", "T-REPLAY-064", "T-REPLAY-065", "T-REPLAY-066", "T-REPLAY-067", "T-REPLAY-068", "T-REPLAY-069",
			"T-REPLAY-070", "T-REPLAY-071", "T-REPLAY-072", "T-REPLAY-080", "T-REPLAY-081", "T-REPLAY-082", "T-REPLAY-083",
			"T-REPLAY-084", "T-REPLAY-085", "T-REPLAY-086", "T-REPLAY-087", "T-REPLAY-088", "T-REPLAY-106", "T-REPLAY-107",
			"T-REPLAY-121", "T-REPLAY-200", "T-REPLAY-202", "T-REPLAY-203", "T-REPLAY-204", "T-REPLAY-207", "T-REPLAY-212",
			"T-REPLAY-213", "T-REPLAY-214", "T-REPLAY-215", "T-REPLAY-217", "T-REPLAY-218", "T-REPLAY-219"}
		if len(got) != 3 || !slices.Equal(got["REPLAY"], want) {
			t.Errorf("suites %v, want REPLAY holding %v, IMPORT and FAULTS", got, want)
		}
		faults := []string{"T-REPLAY-104", "T-REPLAY-105", "T-REPLAY-150", "T-REPLAY-151",
			"T-REPLAY-152", "T-REPLAY-201", "T-REPLAY-209", "T-REPLAY-210", "T-REPLAY-211", "T-REPLAY-220", "T-REPLAY-221",
			"T-REPLAY-222"}
		if !slices.Equal(slices.Sorted(slices.Values(got["FAULTS"])), faults) {
			t.Errorf("FAULTS = %v, want %v", got["FAULTS"], faults)
		}
		carried := map[string][]string{"T-REPLAY-104": {"relay-pins"}, "T-REPLAY-151": {"status-fault"},
			"T-REPLAY-209": {"relay-status-fault"}, "T-REPLAY-210": {"relay-report-pins"}}
		if c := repoSuites(t, "replay.txt")["FAULTS"].Cases; !reflect.DeepEqual(c, carried) {
			t.Errorf("FAULTS case lines %v, want %v", c, carried)
		}
		// T-CAP-082, 001..011, 208, 216 and 223.
		if s := got["IMPORT"]; len(s) != 15 || s[0] != "T-CAP-082" || s[11] != "T-REPLAY-011" || s[13] != "T-REPLAY-216" ||
			s[14] != "T-REPLAY-223" {
			t.Errorf("IMPORT = %v, want 15 cases from T-CAP-082 to T-REPLAY-223", s)
		}
	})
	t.Run("the repository's model gates files parse", func(t *testing.T) {
		// 001..007, 010, 011, 020..024, 030..032, 040..042, 050, 051, 060..062, 070..079,
		// 082..093, 200..250, 261..265, 286..299, 303..323, 325..364, 372, 373, 375, 376..386, 389..391, 405..412, 414..422,
		// 423..434, 393..403, 437..455, 457..459 and 435, 436; 070, 071, 082..085, 200, 213, 261..265, 286..288, 292, 295,
		// 300..302, 324, 371, 387, 388, 392, 404, 413, 435, 436 and 456 are case lines.
		model := repoGates(t, "model.txt")
		if a := model["ACCT"]; !slices.Equal(a, []string{"T-ACCT-001", "T-ACCT-002"}) {
			t.Errorf("ACCT = %v, want T-ACCT-001 and T-ACCT-002", a)
		}
		if u := model["UPDATE"]; !slices.Equal(u, []string{"T-UPDATE-001", "T-UPDATE-002"}) {
			t.Errorf("UPDATE = %v, want T-UPDATE-001 and T-UPDATE-002", u)
		}
		if a := model["ACTION"]; !slices.Equal(a, []string{"T-ACTION-001", "T-ACTION-002"}) {
			t.Errorf("ACTION = %v, want T-ACTION-001..002", a)
		}
		if l := model["LOAD"]; !slices.Equal(l, []string{"T-LOAD-001", "T-LOAD-002", "T-LOAD-003", "T-LOAD-004", "T-LOAD-005",
			"T-LOAD-006"}) {
			t.Errorf("LOAD = %v, want T-LOAD-001..006", l)
		}
		if m := model["MODEL"]; len(model) != 7 || len(m) != 281 || m[0] != "T-MODEL-001" || !slices.Contains(m, "T-MODEL-265") ||
			slices.Contains(m, "T-MODEL-012") || !slices.Contains(m, "T-MODEL-093") || slices.Contains(m, "T-MODEL-094") ||
			!slices.Contains(m, "T-MODEL-316") || !slices.Contains(m, "T-MODEL-376") || !slices.Contains(m, "T-MODEL-391") ||
			!slices.Contains(m, "T-MODEL-339") || !slices.Contains(m, "T-MODEL-340") || !slices.Contains(m, "T-MODEL-352") ||
			!slices.Contains(m, "T-MODEL-348") || !slices.Contains(m, "T-MODEL-353") || !slices.Contains(m, "T-MODEL-364") ||
			!slices.Contains(m, "T-MODEL-405") ||
			!slices.Contains(m, "T-MODEL-371") || !slices.Contains(m, "T-MODEL-375") || !slices.Contains(m, "T-MODEL-374") ||
			!slices.Contains(m, "T-MODEL-365") || !slices.Contains(m, "T-MODEL-370") ||
			!slices.Contains(m, "T-MODEL-423") || !slices.Contains(m, "T-MODEL-426") || !slices.Contains(m, "T-MODEL-427") ||
			!slices.Contains(m, "T-MODEL-434") || !slices.Contains(m, "T-MODEL-418") ||
			!slices.Contains(m, "T-MODEL-416") || !slices.Contains(m, "T-MODEL-413") ||
			!slices.Contains(m, "T-MODEL-393") || !slices.Contains(m, "T-MODEL-403") || !slices.Contains(m, "T-MODEL-437") ||
			!slices.Contains(m, "T-MODEL-435") || !slices.Contains(m, "T-MODEL-436") ||
			!slices.Contains(m, "T-MODEL-447") || !slices.Contains(m, "T-MODEL-455") || !slices.Contains(m, "T-MODEL-456") ||
			!slices.Contains(m, "T-MODEL-457") || !slices.Contains(m, "T-MODEL-460") ||
			!slices.Contains(m, "T-MODEL-461") || !slices.Contains(m, "T-MODEL-462") ||
			!slices.Contains(m, "T-MODEL-463") {
			t.Errorf("suites %v, want ACCT, ATTEST, SETTING, UPDATE, ACTION, LOAD, and MODEL with 281 cases from T-MODEL-001 to "+
				"T-MODEL-463 without T-MODEL-012", model)
		}
		if s := model["SETTING"]; !slices.Equal(s, []string{"T-SETTING-001", "T-SETTING-002", "T-SETTING-003"}) {
			t.Errorf("SETTING = %v, want T-SETTING-001 to T-SETTING-003", s)
		}
		if a := model["ATTEST"]; !slices.Equal(a, []string{"T-ATTEST-001", "T-ATTEST-002", "T-ATTEST-003"}) {
			t.Errorf("ATTEST = %v, want T-ATTEST-001 to T-ATTEST-003", a)
		}
		cases := repoSuites(t, "model.txt")["MODEL"].Cases
		if len(cases) != 34 || !slices.Equal(cases["T-MODEL-262"], []string{"relay-not-ready", "relay-reset-type"}) ||
			!slices.Equal(cases["T-MODEL-295"], []string{"client-ac-loss"}) ||
			!slices.Equal(cases["T-MODEL-300"], []string{"tool-golden"}) || cases["T-MODEL-303"] != nil ||
			!slices.Equal(cases["T-MODEL-387"], []string{"desync-boot-order"}) ||
			!slices.Equal(cases["T-MODEL-388"], []string{"desync-power-on"}) ||
			!slices.Equal(cases["T-MODEL-324"], []string{"level-act"}) ||
			!slices.Equal(cases["T-MODEL-371"], []string{"self-level"}) ||
			!slices.Equal(cases["T-MODEL-413"], []string{"level-steps"}) ||
			!slices.Equal(cases["T-MODEL-392"], []string{"checks-long", "checks-short"}) ||
			!slices.Equal(cases["T-MODEL-404"], []string{"client-ac-scheduled"}) ||
			!slices.Equal(cases["T-MODEL-435"], []string{"surface-crash"}) ||
			!slices.Equal(cases["T-MODEL-436"], []string{"surface-load"}) ||
			!slices.Equal(cases["T-MODEL-456"], []string{"downgrade-blocked"}) ||
			!slices.Equal(cases["T-MODEL-460"], []string{"sessions-kept"}) ||
			!slices.Equal(cases["T-MODEL-461"], []string{"boot-target-kept"}) ||
			!slices.Equal(cases["T-MODEL-462"], []string{"own-account-deleted"}) {
			t.Errorf("MODEL case lines %v, want 34 with T-MODEL-262 carried by relay-not-ready and relay-reset-type", cases)
		}
	})
	t.Run("the repository's telemetry gates file parses", func(t *testing.T) {
		got := repoGates(t, "telemetry.txt")
		if len(got) != 3 {
			t.Errorf("suites %v, want TELEM, FAULT and EVENT", got)
		}
		if tl := got["TELEM"]; !slices.Equal(tl, []string{"T-TELEM-001", "T-TELEM-002", "T-TELEM-003", "T-TELEM-004",
			"T-TELEM-005", "T-TELEM-006", "T-TELEM-007"}) {
			t.Errorf("TELEM = %v, want T-TELEM-001 to T-TELEM-007", tl)
		}
		faults := repoSuites(t, "telemetry.txt")["FAULT"]
		if !slices.Equal(faults.IDs, []string{"T-FAULT-001", "T-FAULT-004", "T-FAULT-005", "T-FAULT-006", "T-FAULT-007",
			"T-FAULT-008", "T-FAULT-009", "T-FAULT-010", "T-FAULT-011", "T-FAULT-002", "T-FAULT-003"}) ||
			!slices.Equal(faults.Cases["T-FAULT-002"], []string{"fault-absent", "fault-condition", "fault-freeze", "fault-hold",
				"fault-link", "fault-range"}) || !slices.Equal(faults.Cases["T-FAULT-003"], []string{"fault-misseat"}) {
			t.Errorf("FAULT = %+v, want T-FAULT-001 and T-FAULT-004 to T-FAULT-011 in Go, and "+
				"T-FAULT-002 and T-FAULT-003 carried by the fault scenarios", faults)
		}
		events := repoSuites(t, "telemetry.txt")["EVENT"]
		if !slices.Equal(events.IDs, []string{"T-EVENT-001", "T-EVENT-002", "T-EVENT-003", "T-EVENT-004", "T-EVENT-006",
			"T-EVENT-007", "T-EVENT-005"}) || !slices.Equal(events.Cases["T-EVENT-005"], []string{"event-absent"}) {
			t.Errorf("EVENT = %+v, want T-EVENT-005 carried by event-absent and the rest in Go", events)
		}
	})
	t.Run("the suites that run node's cases run its composition tests too", func(t *testing.T) {
		for file, names := range map[string][]string{"replay.txt": {"REPLAY"}, "model.txt": {"MODEL"}} {
			suites := repoSuites(t, file)
			for _, name := range names {
				if dirs := suites[name].Dirs; !slices.Contains(dirs, "./node") || !slices.Contains(dirs, "./node/e2e") {
					t.Errorf("%s %s runs %v, want ./node and ./node/e2e", file, name, dirs)
				}
			}
		}
	})
	t.Run("the repository's proxy gates file parses", func(t *testing.T) {
		got := repoGates(t, "proxy.txt")
		// 001..008, 010..014, 020..024, 026..028, 040..047, 050..054, 056, 200..201, 203..206, 210..214, 220..224, 230
		// and 232..239.
		if r := got["REC"]; len(got) != 3 || len(r) != 60 || r[0] != "T-REC-001" || r[59] != "T-REC-239" ||
			!slices.Contains(r, "T-REC-007") || !slices.Contains(r, "T-REC-206") || !slices.Contains(r, "T-REC-224") ||
			!slices.Contains(r, "T-REC-056") || slices.Contains(r, "T-REC-055") || slices.Contains(r, "T-REC-202") ||
			slices.Contains(r, "T-REC-231") {
			t.Errorf("suites %v, want REC holding 60 cases from T-REC-001 to T-REC-239, STUB and SAN", got)
		}
		// The synthetic trace's case, which the tools' file leaves out.
		if s := got["STUB"]; !slices.Equal(s, []string{"T-STUB-213"}) {
			t.Errorf("STUB = %v, want T-STUB-213 alone", s)
		}
		// The sanitizer's trace cases.
		if s := got["SAN"]; !slices.Equal(s, []string{"T-SAN-037", "T-SAN-065", "T-SAN-200", "T-SAN-201", "T-SAN-202",
			"T-SAN-203", "T-SAN-204", "T-SAN-205", "T-SAN-206", "T-SAN-207"}) {
			t.Errorf("SAN = %v, want T-SAN-037, 065 and 200..207", s)
		}
	})
	t.Run("the repository's IPMI gates file parses", func(t *testing.T) {
		got := repoSuites(t, "ipmi.txt")
		if s := got["IPMI"]; len(got) != 1 ||
			!slices.Equal(s.Dirs, []string{"./view/ipmi", "./node", "./testing/roostrun"}) ||
			!slices.Equal(s.IDs, []string{"T-IPMI-001", "T-IPMI-002", "T-IPMI-003", "T-IPMI-004", "T-IPMI-005",
				"T-IPMI-006", "T-IPMI-007", "T-IPMI-008", "T-IPMI-010", "T-IPMI-011", "T-IPMI-012", "T-IPMI-013", "T-IPMI-014",
				"T-IPMI-015", "T-IPMI-020", "T-IPMI-021", "T-IPMI-022", "T-IPMI-023", "T-IPMI-024", "T-IPMI-025",
				"T-IPMI-026", "T-IPMI-027", "T-IPMI-030", "T-IPMI-031", "T-IPMI-032", "T-IPMI-033",
				"T-IPMI-034", "T-IPMI-040", "T-IPMI-041", "T-IPMI-042", "T-IPMI-043", "T-IPMI-044",
				"T-IPMI-050", "T-IPMI-051", "T-IPMI-052", "T-IPMI-060", "T-IPMI-061", "T-IPMI-062", "T-IPMI-063",
				"T-IPMI-070", "T-IPMI-071", "T-IPMI-072", "T-IPMI-073", "T-IPMI-080", "T-IPMI-081", "T-IPMI-082",
				"T-IPMI-091", "T-IPMI-092"}) {
			t.Errorf("suites %v, want IPMI alone, of 001..008, 010..015, 020..027, 030..034, 040..044, 050..052, 060..063, "+
				"070..073, 080..082, 091 and 092 in ./view/ipmi, ./node and ./testing/roostrun", got)
		}
	})
	t.Run("the repository's host gates files parse", func(t *testing.T) {
		host := repoSuites(t, "host.txt")
		ids := []string{"T-HOST-001", "T-HOST-002", "T-HOST-003", "T-HOST-004", "T-HOST-005", "T-HOST-006", "T-HOST-012",
			"T-HOST-015", "T-HOST-016", "T-HOST-018", "T-HOST-019", "T-HOST-022", "T-HOST-023", "T-HOST-024", "T-HOST-031",
			"T-HOST-032", "T-HOST-033", "T-HOST-034", "T-HOST-035", "T-HOST-040", "T-HOST-042", "T-HOST-043", "T-HOST-047",
			"T-HOST-049", "T-HOST-050", "T-HOST-051", "T-HOST-055", "T-HOST-056", "T-HOST-060", "T-HOST-061", "T-HOST-062",
			"T-HOST-072", "T-HOST-070", "T-HOST-071"}
		dirs := []string{"./internal/dev/layers", "./machine", "./machine/vm", "./machine/vm/efivars", "./node", "./serve",
			"./testing/roostrun"}
		journeys := []string{"host-provision", "host-run", "client-power", "client-reset-force-on",
			"client-reset-force-restart", "client-reset-force-restart-power", "client-reset-graceful-restart",
			"client-reset-graceful-shutdown", "client-reset-power-cycle", "client-boot", "client-boot-held",
			"client-continuous", "boot-override", "virtual-media", "ipmi-power", "ipmi-boot", "bmclib-power", "bmclib-boot",
			"bmclib-media", "gofish-power", "gofish-boot", "gofish-media"}
		want := map[string][]string{"T-HOST-070": journeys, "T-HOST-071": {"host-provision"}}
		if h := host["HOST"]; len(host) != 1 || !slices.Equal(h.IDs, ids) || !slices.Equal(h.Dirs, dirs) ||
			!reflect.DeepEqual(h.Cases, want) {
			t.Errorf("suites %+v, want HOST alone, of %v in %v, with T-HOST-070 carried by the journeys and T-HOST-071 by "+
				"host-provision", host, ids, dirs)
		}
		vm := repoSuites(t, "host-vm.txt")
		ids = []string{"T-HOST-010", "T-HOST-011", "T-HOST-013", "T-HOST-014", "T-HOST-017", "T-HOST-020", "T-HOST-021",
			"T-HOST-030", "T-HOST-036", "T-HOST-041", "T-HOST-044", "T-HOST-045", "T-HOST-046", "T-HOST-048", "T-HOST-052",
			"T-HOST-053", "T-HOST-054", "T-HOST-080", "T-HOST-081", "T-HOST-082"}
		if h := vm["HOST"]; len(vm) != 1 || !slices.Equal(h.IDs, ids) || !slices.Equal(h.Dirs, []string{"./node/e2e"}) ||
			len(h.Cases) != 0 {
			t.Errorf("suites %+v, want HOST alone, of %v in ./node/e2e, with no case lines", vm, ids)
		}
	})
	t.Run("the repository's emulated controller gates files parse", func(t *testing.T) {
		ids := func(prefix string, ns ...int) []string {
			var out []string
			for _, n := range ns {
				out = append(out, fmt.Sprintf("%s-%03d", prefix, n))
			}
			return out
		}
		unit := repoSuites(t, "emulated.txt")
		want := ids("T-EMUC", 1, 2, 3, 4, 5, 6, 7, 8, 9, 11, 12, 14, 15, 17, 20, 23, 25, 26, 28, 29, 33, 34, 35, 44, 45, 46, 51,
			54, 56, 57, 61, 62, 63, 65, 66, 67, 68, 70, 71, 90, 91, 92, 93, 94, 104, 105, 106, 107, 108, 115, 116, 117, 118, 119,
			120, 121, 131, 132, 133, 134, 135, 136, 137, 138, 139, 140, 141, 142, 143, 144, 150, 151, 152, 153, 154, 155, 156,
			157, 158, 159, 162, 163, 164, 165, 166, 167, 169, 180, 181, 182, 183, 184, 185, 186, 187, 16)
		dirs := []string{"./emulated", "./emulated/endpoint", "./emulated/ffs", "./emulated/i2c", "./emulated/mctp",
			"./emulated/probe", "./internal/cli/command", "./machine", "./node", "./platform"}
		cases := map[string][]string{"T-EMUC-016": {"connection-faults"}}
		if e := unit["EMUC"]; len(unit) != 1 || !slices.Equal(e.IDs, want) || !slices.Equal(e.Dirs, dirs) ||
			!reflect.DeepEqual(e.Cases, cases) {
			t.Errorf("suites %+v, want EMUC alone, of %v in %v, with %v", unit, want, dirs, cases)
		}
		live := repoSuites(t, "emulated-live.txt")
		for name, s := range map[string]struct {
			ids, dirs []string
		}{
			"SDK": {ids("T-EMUC", 10, 13, 21, 22, 24, 30, 31, 32, 40, 41, 42, 43, 50, 52, 53, 60, 95),
				[]string{"./emulated", "./emulated/probe", "./node"}},
			"CATALINA": {ids("T-EMUC", 27, 36, 55, 58, 122), []string{"./node"}},
			"ROMULUS":  {ids("T-EMUC", 101, 102, 103), []string{"./node"}},
			"GB200NVL": {ids("T-EMUC", 130), []string{"./node"}},
			"CPLD":     {ids("T-EMUC", 168), []string{"./node"}},
		} {
			if got := live[name]; !slices.Equal(got.IDs, s.ids) || !slices.Equal(got.Dirs, s.dirs) || len(got.Cases) != 0 {
				t.Errorf("suite %s is %+v, want %v in %v, with no case lines", name, got, s.ids, s.dirs)
			}
		}
		if len(live) != 5 {
			t.Errorf("%d suites of live cases, want one for each journey that has a case", len(live))
		}
	})
	t.Run("invalid files are refused", func(t *testing.T) {
		for name, in := range map[string]string{
			"empty file":            "",
			"no colon":              "GCX ./p T-GCX-001\n",
			"empty suite name":      ": T-GCX-001\n",
			"suite name with space": "G X ./p: T-GCX-001\n",
			"empty list":            "GCX ./p:\n",
			"empty entry":           "GCX ./p: T-GCX-001,, T-GCX-002\n",
			"bad entry":             "GCX ./p: T-GCX-001, nonsense\n",
			"repeated suite":        "GCX ./p: T-GCX-001\nGCX ./p: T-GCX-002\n",
			"repeated ID":           "GCX ./p: T-GCX-001..003, T-GCX-002\n",
			"ID in two suites":      "GCX ./p: T-GCX-001\nGCY ./p: T-GCX-001\n",
			"text after a comment":  "GCX ./p: T-GCX-001\nGCY ./p: T-GCY-001 # T-GCY-002\n",
		} {
			if got, err := ParseGates(strings.NewReader(in)); err == nil {
				t.Errorf("%s: ParseGates(%q) = %v, want an error", name, in, got)
			}
		}
	})
	t.Run("a package directory is a clean ./ path, once a line, and a line has one", func(t *testing.T) {
		for _, ok := range []string{"GCX ./node: T-GCX-001\n", "GCX ./node ./serve: T-GCX-001\n",
			"GCX ./a/b ./a/c: T-GCX-001\n", "GCX ./a/b.c ./a/..d: T-GCX-001\n"} {
			if _, err := ParseGates(strings.NewReader(ok)); err != nil {
				t.Errorf("ParseGates(%q): %v", ok, err)
			}
		}
		for name, line := range map[string]string{
			"no package":            "NODE: T-GCX-001",
			"no ./":                 "NODE node: T-GCX-001",
			"a parent":              "NODE ./a/../b: T-GCX-001",
			"the module root":       "NODE ./: T-GCX-001",
			"the module root's dot": "NODE ./.: T-GCX-001",
			"an absolute path":      "NODE /abs: T-GCX-001",
			"a doubled slash":       "NODE ./a//b: T-GCX-001",
			"a trailing slash":      "NODE ./a/: T-GCX-001",
			"a dot segment":         "NODE ./a/./b: T-GCX-001",
			"a package twice":       "NODE ./n ./n: T-GCX-001",
			"a package above":       "NODE ./../a: T-GCX-001",
			"an absolute after ./":  "NODE .//abs: T-GCX-001",
			"a wildcard":            "NODE ./a/...: T-GCX-001",
			"a bare wildcard":       "NODE ./...: T-GCX-001",
			"a star":                "NODE ./a*: T-GCX-001",
			"a question mark":       "NODE ./a?: T-GCX-001",
			"a bracket":             "NODE ./a[b]: T-GCX-001",
		} {
			_, err := ParseGates(strings.NewReader("# one\n" + line + "\n"))
			if err == nil || !strings.Contains(err.Error(), "line 2") {
				t.Errorf("%s: ParseGates(%q) = %v, want an error at line 2", name, line, err)
			}
		}
	})
}

// resultsOf is the status of each case of a run, in whichever package it ran.
func resultsOf(r io.Reader) (map[string]Status, error) {
	run, err := ReadRun(r)
	if err != nil {
		return nil, err
	}
	return run.Results(func(string) bool { return true }), nil
}

func readFixture(t *testing.T, name string) map[string]Status {
	t.Helper()
	f, err := os.Open("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	got, err := resultsOf(f)
	if err != nil {
		t.Fatalf("ReadResults(%s): %v", name, err)
	}
	return got
}

func expectExactly(t *testing.T, got, want map[string]Status) {
	t.Helper()
	for id, w := range want {
		if got[id] != w {
			t.Errorf("%s: status %q, want %q", id, got[id], w)
		}
	}
	for id, s := range got {
		if _, ok := want[id]; !ok {
			t.Errorf("unexpected entry %s = %q", id, s)
		}
	}
}

func TestReadResults(t *testing.T) {
	// The fixtures are real go test -json output from testdata/runfx; its README regenerates them.
	t.Run("statuses from a real run", func(t *testing.T) {
		expectExactly(t, readFixture(t, "run.json"), map[string]Status{
			"T-GCX-001":  Pass,
			"T-GCX-002":  Fail,
			"T-GCX-003":  Pending,
			"T-GCX-004":  Skip,
			"T-GCX-005":  Pending, // the parent passes over a pending child
			"T-GCX-006":  Skip,    // the parent passes over a skipped child
			"T-GCX-007":  Duplicate,
			"T-GCX-009":  Pass, // PENDING in a log line of a passing test
			"T-GCX-010":  Pass,
			"T-GCX-011":  Duplicate, // fails in package a, passes in package b
			"T-GCX-012":  Fail,      // fail outranks pending
			"T-GCX-013":  Pending,   // pending outranks skip
			"T-GCX-014":  Skip,      // PENDING inside the skip message, not at its start
			"T-GCX-015":  Skip,      // PENDING in an earlier log line, not in the skip message
			"T-GCX-040":  Pass,
			"T-GCX-041":  Fail,      // the panic
			"T-GCY-053":  Duplicate, // two tests in one package
			"T-GCX-070":  Fail,      // passed, then its package failed with no failing test
			"T-GCZ9-001": Pass,
			"GCXR-50":    Pass,
			// Absent: T-GCX-030 (its package fails to build), T-GCX-042 (the panic ended the package
			// first), T-GCX-020 and T-GCX-021 (only inside longer names).
		})
	})
	t.Run("a case cut off without a result is a failure, and so is every case of a stream cut off", func(t *testing.T) {
		// T-GCX-040 passed, but the package never ended, so the stream proves nothing about it.
		expectExactly(t, readFixture(t, "run-truncated.json"), map[string]Status{
			"T-GCX-040": Fail,
			"T-GCX-041": Fail,
		})
	})
	t.Run("a stream that is not go test -json is refused", func(t *testing.T) {
		for _, in := range []string{"ok  \tpkg\t0.1s\n", "{}\n", `{"Action":7}` + "\n"} {
			if got, err := resultsOf(strings.NewReader(in)); err == nil {
				t.Errorf("ReadResults(%q) = %v, want an error", in, got)
			}
		}
	})
	t.Run("hand-written streams", func(t *testing.T) {
		const (
			runCase    = `{"Action":"run","Package":"p","Test":"TestX/T-GCX-001"}`
			passCase   = `{"Action":"pass","Package":"p","Test":"TestX/T-GCX-001"}`
			failCase   = `{"Action":"fail","Package":"p","Test":"TestX/T-GCX-001"}`
			runChild   = `{"Action":"run","Package":"p","Test":"TestX/T-GCX-001/one"}`
			passChild  = `{"Action":"pass","Package":"p","Test":"TestX/T-GCX-001/one"}`
			logChild   = `{"Action":"output","Package":"p","Test":"TestX/T-GCX-001/one","Output":"x\n"}`
			runOther   = `{"Action":"run","Package":"p","Test":"TestX/T-GCX-001/two"}`
			failOther  = `{"Action":"fail","Package":"p","Test":"TestX/T-GCX-001/two"}`
			pkgPass    = `{"Action":"pass","Package":"p"}`
			pkgFail    = `{"Action":"fail","Package":"p"}`
			otherRun   = `{"Action":"run","Package":"q","Test":"TestY/T-GCX-002"}`
			otherPass  = `{"Action":"pass","Package":"q","Test":"TestY/T-GCX-002"}`
			otherEnded = `{"Action":"pass","Package":"q"}`
		)
		for name, c := range map[string]struct {
			lines []string
			want  Status
		}{
			"a case whose child ran and passed":      {[]string{runCase, runChild, passChild, passCase, pkgPass}, Pass},
			"a child seen only in output is missing": {[]string{runCase, logChild, passCase, pkgPass}, Missing},
			// Go keeps a "/" inside a subtest's own name, so its path splits into steps that never ran themselves.
			"a passing child whose name holds a slash": {[]string{runCase,
				`{"Action":"run","Package":"p","Test":"TestX/T-GCX-001/HTTP/1.0"}`,
				`{"Action":"pass","Package":"p","Test":"TestX/T-GCX-001/HTTP/1.0"}`, passCase, pkgPass}, Pass},
			"a case cut off after its child passed": {[]string{runCase, runChild, passChild, pkgPass}, Fail},
			"a case failing on its own beside a passing child": {[]string{runCase, runChild, passChild, failCase, pkgFail},
				Fail},
			"a failing child beside a passing one": {[]string{runCase, runChild, passChild, runOther, failOther, failCase,
				pkgFail}, Fail},
			"a passing case whose package ended":            {[]string{runCase, passCase, pkgPass}, Pass},
			"a passing case whose package never ended":      {[]string{runCase, passCase}, Fail},
			"a case with events but no run, package ended":  {[]string{logChild, passCase, pkgPass}, Missing},
			"a passing case beside another package's close": {[]string{runCase, passCase, otherRun, otherPass, otherEnded}, Fail},
		} {
			got, err := resultsOf(strings.NewReader(strings.Join(c.lines, "\n") + "\n"))
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if got["T-GCX-001"] != c.want {
				t.Errorf("%s: T-GCX-001 = %q, want %q", name, got["T-GCX-001"], c.want)
			}
		}
	})
}

func TestCheck(t *testing.T) {
	t.Run("every non-pass is a problem, in gate order", func(t *testing.T) {
		results := map[string]Status{
			"T-GCX-001": Pass, "T-GCX-002": Fail, "T-GCX-003": Pending,
			"T-GCX-004": Skip, "T-GCX-006": Duplicate, "T-GCX-007": Missing,
		}
		gate := []string{"T-GCX-007", "T-GCX-001", "T-GCX-002", "T-GCX-003", "T-GCX-004", "T-GCX-005", "T-GCX-006"}
		got := Check(gate, results)
		want := []Problem{
			{"T-GCX-007", Missing}, {"T-GCX-002", Fail}, {"T-GCX-003", Pending},
			{"T-GCX-004", Skip}, {"T-GCX-005", Missing}, {"T-GCX-006", Duplicate},
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("Check() = %v, want %v", got, want)
		}
	})
}
