// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/version"
	"github.com/sineferro/tyto/testing/roostrun"
)

// The summaries of the runs that read a results file or find nothing to check.
const refusedResults = "the input is not a scenario run, no gate case checked"

// resLine is one line of gaterun's -json output.
func resLine(scenario, machine, status, why string, own bool) string {
	row := map[string]any{"scenario": scenario, "status": status}
	if machine != "" {
		row["machine"] = machine
		row["own"] = own
	}
	if why != "" {
		row["why"] = why
	}
	b, err := json.Marshal(row)
	if err != nil {
		panic(err)
	}
	return string(b)
}

func resPass(scenario, machine string) string { return resLine(scenario, machine, "pass", "", false) }

// counted is the lines with the count line a whole run ends them with.
func counted(lines ...string) string {
	return strings.Join(append(lines, fmt.Sprintf(`{"results":%d}`, len(lines))), "\n") + "\n"
}

// resultsFile is a gaterun results file of the lines, counted.
func resultsFile(t *testing.T, lines ...string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "results.jsonl")
	if err := os.WriteFile(p, []byte(counted(lines...)), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func wantLines(summary string, lines ...string) string {
	var b strings.Builder
	for _, l := range lines {
		b.WriteString(l + "\n")
	}
	return b.String() + "gatecheck " + version.String() + ": " + summary + "\n"
}

// manyNames is n distinct scenario names.
func manyNames(n int) string {
	var names []string
	for i := range n {
		names = append(names, fmt.Sprintf("s%d", i))
	}
	return strings.Join(names, " ")
}

func TestParseCaseLines(t *testing.T) {
	t.Run("a package line and case lines of one suite", func(t *testing.T) {
		in := "# c\nMODEL ./a ./b: T-GCX-001..002\nMODEL T-GCX-010: one two\nMODEL T-GCX-011: two\nOTHER T-GCY-001: z\n"
		got, err := ParseGates(strings.NewReader(in))
		if err != nil {
			t.Fatal(err)
		}
		m := got["MODEL"]
		if got, want := strings.Join(m.IDs, " "), "T-GCX-001 T-GCX-002 T-GCX-010 T-GCX-011"; got != want {
			t.Errorf("IDs %q, want %q", got, want)
		}
		if strings.Join(m.Dirs, " ") != "./a ./b" {
			t.Errorf("Dirs %v, want ./a ./b", m.Dirs)
		}
		c := m.Cases
		if len(c) != 2 || strings.Join(c["T-GCX-010"], " ") != "one two" || strings.Join(c["T-GCX-011"], " ") != "two" {
			t.Errorf("Cases %v, want the two case lines only", m.Cases)
		}
	})
	t.Run("a suite of case lines alone has no package, and the package line may come last", func(t *testing.T) {
		in := "OTHER T-GCY-001: z\nOTHER T-GCY-002: y\nLATE T-GCZ-001: a\nLATE ./p: T-GCZ-002\n"
		got, err := ParseGates(strings.NewReader(in))
		if err != nil {
			t.Fatal(err)
		}
		if o := got["OTHER"]; len(o.Dirs) != 0 || strings.Join(o.IDs, " ") != "T-GCY-001 T-GCY-002" || len(o.Cases) != 2 {
			t.Errorf("OTHER = %+v", o)
		}
		if l := got["LATE"]; strings.Join(l.IDs, " ") != "T-GCZ-001 T-GCZ-002" || strings.Join(l.Dirs, " ") != "./p" ||
			len(l.Cases) != 1 {
			t.Errorf("LATE = %+v", l)
		}
	})
	t.Run("a package-only suite carries no cases", func(t *testing.T) {
		got, err := ParseGates(strings.NewReader("GCX ./p: T-GCX-001\n"))
		if err != nil || len(got["GCX"].Cases) != 0 {
			t.Errorf("ParseGates = %+v, %v; want no Cases", got, err)
		}
	})
	t.Run("32 scenarios and a name of 128 characters are accepted", func(t *testing.T) {
		names := strings.Fields(manyNames(32))
		long := "a" + strings.Repeat("b.", 63) + "c"
		if len(long) != 128 {
			t.Fatalf("test name has %d characters", len(long))
		}
		in := "G T-GCX-001: " + strings.Join(names, " ") + "\nG T-GCX-002: " + long + " A.b_c\n"
		got, err := ParseGates(strings.NewReader(in))
		if err != nil || len(got["G"].Cases["T-GCX-001"]) != 32 || got["G"].Cases["T-GCX-002"][0] != long {
			t.Errorf("ParseGates = %+v, %v", got, err)
		}
	})
	refused := map[string]string{
		"no scenario":                     "G T-GCX-001:",
		"only blanks after the colon":     "G T-GCX-001:   ",
		"a range":                         "G T-GCX-001..002: s",
		"an instance suffix":              "G T-GCX-001#01: s",
		"a lowercase id":                  "G t-gcx-001: s",
		"33 scenarios":                    "G T-GCX-001: " + manyNames(33),
		"a name of 129 characters":        "G T-GCX-001: a" + strings.Repeat("b", 128),
		"a name starting with a dot":      "G T-GCX-001: .s",
		"a name starting with a dash":     "G T-GCX-001: -s",
		"a name with a slash":             "G T-GCX-001: a/b",
		"a comma list":                    "G T-GCX-001: a, b",
		"a name that is not ASCII":        "G T-GCX-001: caf\u00e9",
		"a name twice":                    "G T-GCX-001: a b a",
		"no colon":                        "G T-GCX-001 a",
		"two ids":                         "G T-GCX-001 T-GCX-002: a",
		"an id and a package":             "G T-GCX-001 ./p: a",
		"an id in a package line first":   "G ./p: T-GCX-001\nG T-GCX-001: a",
		"an id in a package line after":   "G T-GCX-001: a\nG ./p: T-GCX-001",
		"an id in a range of a package":   "G T-GCX-001: a\nG ./p: T-GCX-000..002",
		"an id on two case lines":         "G T-GCX-001: a\nG T-GCX-001: b",
		"an id in two suites":             "G T-GCX-001: a\nH T-GCX-001: b",
		"an id in a package of a suite":   "G T-GCX-001: a\nH ./p: T-GCX-001",
		"two package lines of one suite":  "G ./p: T-GCX-001\nG ./q: T-GCX-002",
		"two package lines around a case": "G ./p: T-GCX-001\nG T-GCX-003: a\nG ./q: T-GCX-002",
	}
	for name, in := range refused {
		t.Run("refused: "+name, func(t *testing.T) {
			got, err := ParseGates(strings.NewReader("# one\n" + in + "\n"))
			if err == nil {
				t.Fatalf("ParseGates(%q) = %+v, want an error", in, got)
			}
			if !strings.HasPrefix(err.Error(), "line 2") && !strings.HasPrefix(err.Error(), "line 3") &&
				!strings.HasPrefix(err.Error(), "line 4") {
				t.Errorf("error %q does not name its line", err)
			}
		})
	}
}

func TestScenarioCases(t *testing.T) {
	const gates = "GCX T-GCX-001: s1 s2\n"
	judge := func(t *testing.T, gatesBody string, lines ...string) (int, string) {
		t.Helper()
		code, out, errs := runGate([]string{"-scenarios", resultsFile(t, lines...), gatesFile(t, gatesBody)}, "")
		if errs != "" {
			t.Logf("stderr %q", errs)
		}
		return code, out
	}
	t.Run("every scenario passing on a machine passes the case: exit 0, nothing listed", func(t *testing.T) {
		code, out := judge(t, gates, resPass("s1", "a"), resPass("s2", "a"), resPass("s2", "b"))
		if code != 0 || out != wantSummary(1, 1) {
			t.Errorf("exit %d, stdout %q; want 0 and the case passed", code, out)
		}
	})
	t.Run("a machine failing fails the case, naming scenario, machine and why", func(t *testing.T) {
		code, out := judge(t, gates, resPass("s1", "a"), resPass("s2", "a"),
			resLine("s2", "b", "fail", "step 3 request 0 check 1: equals", false))
		want := wantLines("0 of 1 gate cases passed, 1 failed", "T-GCX-001\tfail",
			"T-GCX-001\tfail\tscenario=s2 machine=b: step 3 request 0 check 1: equals")
		if code != 1 || out != want {
			t.Errorf("exit %d, stdout %q; want 1 and %q", code, out, want)
		}
	})
	t.Run("n/a on every machine fails the case; n/a beside a pass does not", func(t *testing.T) {
		code, out := judge(t, gates, resPass("s1", "a"), resLine("s2", "a", "n/a", "needs", false),
			resLine("s2", "b", "n/a", "roles", false))
		want := wantLines("0 of 1 gate cases passed, 1 failed", "T-GCX-001\tfail",
			"T-GCX-001\tfail\tscenario=s2: passed on no machine")
		if code != 1 || out != want {
			t.Errorf("exit %d, stdout %q; want 1 and %q", code, out, want)
		}
		code, out = judge(t, gates, resPass("s1", "a"), resLine("s1", "b", "n/a", "needs", false), resPass("s2", "a"))
		if code != 0 || out != wantSummary(1, 1) {
			t.Errorf("n/a and pass: exit %d, stdout %q; want 0 and the case passed", code, out)
		}
	})
	t.Run("a pending machine makes the case pending, and a pending case fails the run", func(t *testing.T) {
		code, out := judge(t, gates, resPass("s1", "a"), resPass("s2", "a"),
			resLine("s2", "b", "pending", "client unfetched", false))
		want := wantLines("0 of 1 gate cases passed, 1 pending", "T-GCX-001\tpending",
			"T-GCX-001\tpending\tscenario=s2 machine=b: client unfetched")
		if code != 1 || out != want {
			t.Errorf("exit %d, stdout %q; want 1 and %q", code, out, want)
		}
	})
	t.Run("a scenario with no line, or an absent line, is missing, each saying which", func(t *testing.T) {
		for why, lines := range map[string][]string{
			"no result": {resPass("s1", "a")},
			"absent":    {resPass("s1", "a"), `{"scenario":"s2","status":"absent"}`},
		} {
			code, out := judge(t, gates, lines...)
			want := wantLines("0 of 1 gate cases passed", "T-GCX-001\tmissing", "T-GCX-001\tmissing\tscenario=s2: "+why)
			if code != 1 || out != want {
				t.Errorf("%s: exit %d, stdout %q; want 1 and %q", why, code, out, want)
			}
		}
	})
	t.Run("fail outranks missing, missing outranks pending, pending outranks pass", func(t *testing.T) {
		pend := resLine("s1", "a", "pending", "client unfetched", false)
		bad := resLine("s1", "a", "fail", "no start bundle", false)
		for name, c := range map[string]struct {
			lines []string
			want  Status
		}{
			"fail beside pending":    {[]string{bad, resLine("s2", "a", "pending", "x", false)}, Fail},
			"fail beside absent":     {[]string{bad}, Fail},
			"pending beside pass":    {[]string{pend, resPass("s2", "a")}, Pending},
			"pending beside absent":  {[]string{pend, `{"scenario":"s2","status":"absent"}`}, Missing},
			"pending beside no line": {[]string{pend}, Missing},
			"fail and pass on one scenario": {[]string{resPass("s1", "a"), resLine("s1", "b", "fail", "x", false),
				resPass("s2", "a")}, Fail},
			"pending and pass on one scenario": {[]string{resPass("s1", "a"), resLine("s1", "b", "pending", "x", false),
				resPass("s2", "a")}, Pending},
			"fail and pending on one scenario": {[]string{resLine("s1", "b", "pending", "x", false),
				resLine("s1", "a", "fail", "x", false), resPass("s2", "a")}, Fail},
		} {
			_, out := judge(t, gates, c.lines...)
			if !listed(out, "T-GCX-001", c.want) {
				t.Errorf("%s: stdout %q; want the case %s", name, out, c.want)
			}
		}
	})
	t.Run("results for scenarios no case names are ignored", func(t *testing.T) {
		code, out := judge(t, gates, resPass("s1", "a"), resPass("s2", "a"), resLine("other", "a", "fail", "x", false))
		if code != 0 || out != wantSummary(1, 1) {
			t.Errorf("exit %d, stdout %q; want 0 and the case passed", code, out)
		}
	})
	t.Run("detail lines come in line order of scenarios, then machine name", func(t *testing.T) {
		_, out := judge(t, "GCX T-GCX-001: s2 s1\n", resLine("s1", "b", "fail", "w1", false),
			resLine("s1", "a", "fail", "w2", false), resLine("s2", "z", "fail", "w3", false))
		want := wantLines("0 of 1 gate cases passed, 1 failed", "T-GCX-001\tfail", "T-GCX-001\tfail\tscenario=s2 machine=z: w3",
			"T-GCX-001\tfail\tscenario=s1 machine=a: w2", "T-GCX-001\tfail\tscenario=s1 machine=b: w1")
		if out != want {
			t.Errorf("stdout %q, want %q", out, want)
		}
	})
	t.Run("a result with no why gives a detail line without one", func(t *testing.T) {
		_, out := judge(t, gates, resLine("s1", "a", "fail", "", false), resPass("s2", "a"))
		if !strings.Contains(out, "T-GCX-001\tfail\tscenario=s1 machine=a\n") {
			t.Errorf("stdout %q, want a bare detail line", out)
		}
	})
	t.Run("roost's own is marked exactly where a result is", func(t *testing.T) {
		_, out := judge(t, gates, resLine("s1", "a", "fail", "w", true), resPass("s2", "a"))
		want := wantLines("0 of 1 gate cases passed, 1 failed", "T-GCX-001\tfail (roost's own)",
			"T-GCX-001\tfail\tscenario=s1 machine=a: w (roost's own)")
		if out != want {
			t.Errorf("stdout %q, want %q", out, want)
		}
		_, out = judge(t, gates, resLine("s1", "a", "fail", "w", false), resPass("s2", "a"))
		if strings.Contains(out, "roost's own") {
			t.Errorf("stdout %q marks a result that is not the roost's own", out)
		}
	})
	t.Run("-suite narrows the cases judged", func(t *testing.T) {
		g := "GCX T-GCX-001: s1\nGCY T-GCY-001: s2\n"
		r := resultsFile(t, resPass("s1", "a"))
		file := gatesFile(t, g)
		if code, out, _ := runGate([]string{"-suite", "GCX", "-scenarios", r, file}, ""); code != 0 || out != wantSummary(1, 1) {
			t.Errorf("-suite GCX: exit %d, stdout %q; want 0", code, out)
		}
		code, out, _ := runGate([]string{"-suite", "GCY", "-scenarios", r, file}, "")
		if code != 1 || !listed(out, "T-GCY-001", Missing) {
			t.Errorf("-suite GCY: exit %d, stdout %q; want 1 and the case missing", code, out)
		}
	})
	t.Run("a go-pinned case beside case lines is judged from the go run alone", func(t *testing.T) {
		g := "GCX ./p: T-GCX-001\nGCX T-GCX-002: s1\n"
		r := resultsFile(t, resLine("s1", "a", "fail", "x", false))
		code, out, _ := runGate([]string{"-scenarios", r, gatesFile(t, g)}, pkgRun("m/p", "T-GCX-001"))
		if code != 1 || listed(out, "T-GCX-001", Pass) || strings.Contains(out, "T-GCX-001") || !listed(out, "T-GCX-002", Fail) {
			t.Errorf("exit %d, stdout %q; want 1, T-GCX-002 failing and T-GCX-001 not listed", code, out)
		}
		code, out, _ = runGate([]string{"-scenarios", resultsFile(t, resPass("s1", "a")), gatesFile(t, g)}, pkgRun("m/p"))
		if code != 1 || !listed(out, "T-GCX-001", Missing) || strings.Contains(out, "T-GCX-002") {
			t.Errorf("exit %d, stdout %q; want 1, T-GCX-001 missing from the go run and T-GCX-002 passing", code, out)
		}
	})
	t.Run("the go run must still be a go test run beside case lines", func(t *testing.T) {
		code, out, _ := runGate([]string{"-scenarios", resultsFile(t, resPass("s1", "a")), gatesFile(t, "GCX T-GCX-001: s1\n")},
			"FAIL\tp [build failed]\n")
		if code != 1 || out != wantLines(refusedInput) {
			t.Errorf("exit %d, stdout %q; want 1 and the refusal", code, out)
		}
	})
}

func TestLeftover(t *testing.T) {
	g := gatesFile(t, "GCX T-GCX-001: s1\nGCX ./p: T-GCX-002\n")
	pass := resultsFile(t, resPass("s1", "a"))
	t.Run("a go subtest of a scenario-carried id is a leftover, and the case stays passed", func(t *testing.T) {
		code, out, _ := runGate([]string{"-scenarios", pass, g}, pkgRun("m/p", "T-GCX-001", "T-GCX-002"))
		want := wantLines("2 of 2 gate cases passed", "T-GCX-001\t"+string(Leftover))
		if code != 1 || out != want {
			t.Errorf("exit %d, stdout %q; want 1 and %q", code, out, want)
		}
	})
	t.Run("it is neither a duplicate nor elsewhere, however often and wherever it ran", func(t *testing.T) {
		in := pkgRun("m/p", "T-GCX-001", "T-GCX-001#01", "T-GCX-002") + pkgRun("m/q", "T-GCX-001")
		_, out, _ := runGate([]string{"-scenarios", pass, g}, in)
		if !listed(out, "T-GCX-001", Leftover) || listed(out, "T-GCX-001", Duplicate) || listed(out, "T-GCX-001", Elsewhere) {
			t.Errorf("stdout %q; want a leftover only", out)
		}
	})
	t.Run("the case's own status still comes from the scenarios", func(t *testing.T) {
		bad := resultsFile(t, resLine("s1", "a", "fail", "x", false))
		_, out, _ := runGate([]string{"-scenarios", bad, g}, pkgRun("m/p", "T-GCX-001", "T-GCX-002"))
		if !listed(out, "T-GCX-001", Leftover) || !listed(out, "T-GCX-001", Fail) || strings.Contains(out, "T-GCX-002") ||
			!strings.HasSuffix(out, "1 of 2 gate cases passed, 1 failed\n") {
			t.Errorf("stdout %q; want a leftover and a failure for T-GCX-001", out)
		}
	})
	t.Run("a run with no such subtest has none, and the id is not missing", func(t *testing.T) {
		code, out, _ := runGate([]string{"-scenarios", pass, g}, pkgRun("m/p", "T-GCX-002"))
		if code != 0 || out != wantSummary(2, 2) {
			t.Errorf("exit %d, stdout %q; want 0 and both passed", code, out)
		}
	})
}

func TestExternal(t *testing.T) {
	const gates = "GCX T-GCX-001: s1 s2\n"
	ext := func(t *testing.T, gatesBody string, lines ...string) (int, string) {
		t.Helper()
		args := []string{"-external", "-scenarios", resultsFile(t, lines...), gatesFile(t, gatesBody)}
		code, out, _ := runGate(args, "garbage, never read")
		return code, out
	}
	t.Run("a pass is listed with its machines", func(t *testing.T) {
		code, out := ext(t, gates, resPass("s1", "b"), resPass("s2", "a"), resPass("s2", "b"),
			resLine("s1", "c", "n/a", "x", false))
		want := wantLines("1 of 1 gate cases passed, 0 not run on a roost", "T-GCX-001\tpass\tmachines=a,b")
		if code != 0 || out != want {
			t.Errorf("exit %d, stdout %q; want 0 and %q", code, out, want)
		}
	})
	t.Run("a pass of the roost's own scenario is marked", func(t *testing.T) {
		_, out := ext(t, gates, resPass("s1", "a"), resLine("s2", "a", "pass", "", true))
		if !strings.Contains(out, "T-GCX-001\tpass\tmachines=a (roost's own)\n") {
			t.Errorf("stdout %q; want the pass marked", out)
		}
	})
	t.Run("absent scenarios are pending, exit 0", func(t *testing.T) {
		code, out := ext(t, gates, `{"scenario":"s1","status":"absent"}`, `{"scenario":"s2","status":"absent"}`)
		want := wantLines("0 of 1 gate cases passed, 1 pending, 0 not run on a roost", "T-GCX-001\tpending",
			"T-GCX-001\tpending\tscenario=s1: absent", "T-GCX-001\tpending\tscenario=s2: absent")
		if code != 0 || out != want {
			t.Errorf("exit %d, stdout %q; want 0 and %q", code, out, want)
		}
	})
	t.Run("one held and one absent is pending, exit 0", func(t *testing.T) {
		if code, out := ext(t, gates, resPass("s1", "a"), `{"scenario":"s2","status":"absent"}`); code != 0 ||
			!listed(out, "T-GCX-001", Pending) {
			t.Errorf("exit %d, stdout %q; want 0 and pending", code, out)
		}
	})
	t.Run("a scenario the results hold no line of is missing, exit 1: absence is said, never inferred", func(t *testing.T) {
		code, out := ext(t, gates, resPass("s1", "a"))
		want := wantLines("0 of 1 gate cases passed, 0 not run on a roost", "T-GCX-001\tmissing",
			"T-GCX-001\tmissing\tscenario=s2: no result")
		if code != 1 || out != want {
			t.Errorf("exit %d, stdout %q; want 1 and %q", code, out, want)
		}
		if code, out := ext(t, gates); code != 1 || !listed(out, "T-GCX-001", Missing) {
			t.Errorf("no results: exit %d, stdout %q; want 1 and missing", code, out)
		}
	})
	t.Run("a pending machine is pending, exit 0", func(t *testing.T) {
		code, out := ext(t, gates, resPass("s1", "a"), resLine("s2", "a", "pending", "client unfetched", false))
		if code != 0 || !listed(out, "T-GCX-001", Pending) {
			t.Errorf("exit %d, stdout %q; want 0 and pending", code, out)
		}
	})
	t.Run("a failure is exit 1, held with another absent too", func(t *testing.T) {
		code, out := ext(t, gates, resLine("s1", "a", "fail", "x", false), resPass("s2", "a"))
		if code != 1 || !listed(out, "T-GCX-001", Fail) {
			t.Errorf("held failing: exit %d, stdout %q; want 1 and fail", code, out)
		}
		code, out = ext(t, gates, resLine("s1", "a", "fail", "x", false), `{"scenario":"s2","status":"absent"}`)
		if code != 1 || !listed(out, "T-GCX-001", Fail) || listed(out, "T-GCX-001", Pending) {
			t.Errorf("failing and absent: exit %d, stdout %q; want 1 and fail", code, out)
		}
	})
	t.Run("n/a on every machine is a failure", func(t *testing.T) {
		code, out := ext(t, gates, resLine("s1", "a", "n/a", "x", false), resPass("s2", "a"))
		if code != 1 || !listed(out, "T-GCX-001", Fail) {
			t.Errorf("exit %d, stdout %q; want 1 and fail", code, out)
		}
	})
	t.Run("package lines are not judged, only counted as not run on a roost", func(t *testing.T) {
		g := "GCX ./nowhere: T-GCX-001..003\nGCX T-GCX-010: s1\n"
		code, out := ext(t, g, resPass("s1", "a"))
		want := wantLines("1 of 1 gate cases passed, 3 not run on a roost", "T-GCX-010\tpass\tmachines=a")
		if code != 0 || out != want {
			t.Errorf("exit %d, stdout %q; want 0 and %q", code, out, want)
		}
	})
	t.Run("-suite narrows the count", func(t *testing.T) {
		g := "GCX ./p: T-GCX-001\nGCY ./p: T-GCY-001..002\nGCY T-GCY-010: s1\n"
		r := resultsFile(t, resPass("s1", "a"))
		_, out, _ := runGate([]string{"-external", "-suite", "GCX", "-scenarios", r, gatesFile(t, g)}, "")
		if want := wantLines("0 of 0 gate cases passed, 1 not run on a roost"); out != want {
			t.Errorf("stdout %q, want %q", out, want)
		}
	})
	t.Run("a package line outside any module is a usage error; case lines alone are not", func(t *testing.T) {
		r := resultsFile(t, resPass("s1", "a"))
		bare := func(body string) string {
			p := filepath.Join(t.TempDir(), "gates.txt")
			if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			return p
		}
		code, out, _ := runGate([]string{"-external", "-scenarios", r, bare("GCX ./p: T-GCX-001\nGCX T-GCX-002: s1\n")}, "")
		if code != 2 || out != "gatecheck "+version.String()+": "+usageError+"\n" {
			t.Errorf("package line: exit %d, stdout %q; want 2 and a usage error", code, out)
		}
		if code, out, _ := runGate([]string{"-external", "-scenarios", r, bare("GCX T-GCX-002: s1\n")}, ""); code != 0 ||
			!listed(out, "T-GCX-002", Pass) {
			t.Errorf("case lines alone: exit %d, stdout %q; want 0 and a pass", code, out)
		}
	})
	t.Run("-external needs the results", func(t *testing.T) {
		for _, body := range []string{gates, "GCX ./p: T-GCX-001\n"} {
			if code, _, _ := runGate([]string{"-external", gatesFile(t, body)}, ""); code != 2 {
				t.Errorf("%q: exit %d, want 2", body, code)
			}
		}
	})
}

func TestScenarioUsage(t *testing.T) {
	g := gatesFile(t, "GCX T-GCX-001: s1\nGCX ./p: T-GCX-002\n")
	r := resultsFile(t, resPass("s1", "a"))
	usage := "gatecheck " + version.String() + ": " + usageError + "\n"
	for name, args := range map[string][]string{
		"case lines and no results":  {g},
		"an unreadable results file": {"-scenarios", filepath.Join(t.TempDir(), "absent.jsonl"), g},
		"-names with a suite":        {"-names", "-suite", "GCX", g},
		"-names with -external":      {"-names", "-external", g},
		"-names with -scenarios":     {"-names", "-scenarios", r, g},
		"-names with -packages":      {"-names", "-packages", g},
		"-names and no file":         {"-names"},
		"-packages with -external":   {"-packages", "-external", g},
		"-packages with -scenarios":  {"-packages", "-scenarios", r, g},
		"-external with no file":     {"-external", "-scenarios", r},
		"-by is gone":                {"-by", "machine", g},
		"-select is gone":            {"-select", g},
		"two files with the results": {"-scenarios", r, g, g},
	} {
		if code, out, _ := runGate(args, ""); code != 2 || out != usage {
			t.Errorf("%s: exit %d, stdout %q; want 2 and a usage error", name, code, out)
		}
	}
	t.Run("-scenarios beside a file of package lines only is read and ignored", func(t *testing.T) {
		code, out, _ := runGate([]string{"-scenarios", r, gatesFile(t, "GCX ./p: T-GCX-001\n")}, pkgRun("m/p", "T-GCX-001"))
		if code != 0 || out != wantSummary(1, 1) {
			t.Errorf("exit %d, stdout %q; want 0 and the case passed", code, out)
		}
	})
}

func TestNames(t *testing.T) {
	a := gatesIn(t, "m", "GCX T-GCX-001: zeta alpha\nGCX ./p: T-GCX-002\nGCY T-GCY-001: alpha mid\n")
	b := gatesIn(t, "m", "GCZ T-GCZ-001: beta zeta\n")
	none := gatesIn(t, "m", "GCX ./p: T-GCX-001\n")
	t.Run("the sorted union of the case lines, on one line", func(t *testing.T) {
		code, out, errs := runGate([]string{"-names", a, b}, "")
		if want := "alpha beta mid zeta\n"; code != 0 || out != want || errs != "" {
			t.Errorf("exit %d, stdout %q, stderr %q; want 0 and %q", code, out, errs, want)
		}
	})
	t.Run("a file without case lines prints an empty line", func(t *testing.T) {
		if code, out, _ := runGate([]string{"-names", none}, ""); code != 0 || out != "\n" {
			t.Errorf("exit %d, stdout %q; want 0 and an empty line", code, out)
		}
	})
	t.Run("an invalid file is a usage error", func(t *testing.T) {
		code, out, _ := runGate([]string{"-names", a, gatesFile(t, "GCX: nonsense\n")}, "")
		if code != 2 || strings.Contains(out, "alpha") {
			t.Errorf("exit %d, stdout %q; want 2", code, out)
		}
	})
}

// fixture is the runner's own results fixture, the one file both ends of the format are held to.
var fixture = filepath.Join("..", "..", "..", "testing", "roostrun", "testdata", "scenario-results.jsonl")

func TestReadScenarioRun(t *testing.T) {
	const gates = "GCX T-GCX-001: s1\n"
	run := func(t *testing.T, body string) (int, string) {
		t.Helper()
		p := filepath.Join(t.TempDir(), "results.jsonl")
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		code, out, _ := runGate([]string{"-scenarios", p, gatesFile(t, gates)}, "")
		return code, out
	}
	refusal := wantLines(refusedResults)
	t.Run("the fixture is read: the failing, pending and absent lines", func(t *testing.T) {
		g := gatesFile(t, "GCX T-GCX-001: gofish\nGCX T-GCX-002: gofish-boot\nGCX T-GCX-003: bmclib-power\nGCX T-GCX-004: x\n")
		code, out, _ := runGate([]string{"-scenarios", fixture, g}, "")
		want := wantLines("1 of 4 gate cases passed, 1 pending, 1 failed",
			"T-GCX-002\tfail", "T-GCX-002\tfail\tscenario=gofish-boot machine=boot: step 3 request 0 check 1: equals",
			"T-GCX-003\tpending", "T-GCX-003\tpending\tscenario=bmclib-power machine=pair: client unfetched",
			"T-GCX-004\tmissing", "T-GCX-004\tmissing\tscenario=x: absent")
		if code != 1 || out != want {
			t.Errorf("exit %d, stdout %q; want 1 and %q", code, out, want)
		}
	})
	t.Run("a file with no line, or a count of none, holds no result: every scenario is missing", func(t *testing.T) {
		for _, body := range []string{"", "\n \n", `{"results":0}` + "\n"} {
			if code, out := run(t, body); code != 1 || !listed(out, "T-GCX-001", Missing) ||
				!strings.Contains(out, "scenario=s1: no result") {
				t.Errorf("%q: exit %d, stdout %q; want 1 and missing", body, code, out)
			}
		}
	})
	t.Run("blank lines are skipped, and a final line needs no newline", func(t *testing.T) {
		body := "\n" + resPass("s1", "a") + "\n\n  \n" + resPass("s1", "b") + "\n" + `{"results":2}`
		if code, out := run(t, body); code != 0 || out != wantSummary(1, 1) {
			t.Errorf("exit %d, stdout %q; want 0", code, out)
		}
	})
	good := resPass("s1", "a")
	absent := `{"scenario":"s1","status":"absent"}`
	longWhy := `{"scenario":"s1","machine":"a","status":"fail","why":"` + strings.Repeat("w", 1025) + `"}`
	for name, body := range map[string]string{
		"not JSON":                    counted("ok"),
		"a JSON array":                counted("[]"),
		"a truncated object":          counted(`{"scenario":"s1","machine":"a","status":"pass"`),
		"trailing text":               counted(good + " x"),
		"an unknown field":            counted(`{"scenario":"s1","machine":"a","status":"pass","extra":1}`),
		"a key in other case":         counted(`{"Scenario":"s1","machine":"a","status":"pass"}`),
		"an unknown status":           counted(`{"scenario":"s1","machine":"a","status":"ok"}`),
		"no status":                   counted(`{"scenario":"s1","machine":"a"}`),
		"a status in other case":      counted(`{"scenario":"s1","machine":"a","status":"Pass"}`),
		"no scenario":                 counted(`{"machine":"a","status":"pass"}`),
		"a bad scenario name":         counted(`{"scenario":"a/b","machine":"a","status":"pass"}`),
		"no machine on a result":      counted(`{"scenario":"s1","status":"pass"}`),
		"a bad machine name":          counted(`{"scenario":"s1","machine":"-a","status":"pass"}`),
		"a machine on an absent line": counted(`{"scenario":"s1","machine":"a","status":"absent"}`),
		"a duplicate pair":            counted(good, good),
		"a duplicate absent":          counted(absent, absent),
		"absent and a machine":        counted(absent, good),
		"a why that is not ASCII":     counted(`{"scenario":"s1","machine":"a","status":"fail","why":"caf\u00e9"}`),
		"a why with a newline":        counted(`{"scenario":"s1","machine":"a","status":"fail","why":"a\nb"}`),
		"a why with a delete":         counted(`{"scenario":"s1","machine":"a","status":"fail","why":"a\u007fb"}`),
		"a long why":                  counted(longWhy),
		"a status that is a number":   counted(`{"scenario":"s1","machine":"a","status":1}`),
		"a line over 1 MiB":           counted(strings.Repeat(" ", 1<<20) + good),
		"a bad line after good ones":  counted(good, "ok"),
		"no count line":               good + "\n",
		"a count too low":             good + "\n" + `{"results":0}` + "\n",
		"a count too high":            good + "\n" + `{"results":2}` + "\n",
		"a count first":               `{"results":0}` + "\n" + counted(good),
		"a line after the count":      counted(good) + good + "\n",
		"two counts":                  counted(good) + `{"results":1}` + "\n",
		"a count that is a string":    good + "\n" + `{"results":"1"}` + "\n",
		"a count that is a fraction":  good + "\n" + `{"results":1.0}` + "\n",
		"a count that is null":        `{"results":null}` + "\n",
		"a count in other case":       good + "\n" + `{"Results":1}` + "\n",
		"a count with another field":  good + "\n" + `{"results":1,"own":false}` + "\n",
	} {
		if code, out := run(t, body); code != 1 || out != refusal {
			t.Errorf("%s: exit %d, stdout %q; want 1 and %q", name, code, out, refusal)
		}
	}
	t.Run("a why of 1024 bytes and a line of 1 MiB are read", func(t *testing.T) {
		long := `{"scenario":"s1","machine":"a","status":"pass","why":"` + strings.Repeat("w", 1024) + `"}`
		if code, out := run(t, counted(long)); code != 0 || out != wantSummary(1, 1) {
			t.Errorf("long why: exit %d, stdout %q; want 0", code, out)
		}
		pad := strings.Repeat(" ", 1<<20-len(good))
		if code, out := run(t, counted(pad+good)); code != 0 || out != wantSummary(1, 1) {
			t.Errorf("1 MiB line: exit %d, stdout %q; want 0", code, out)
		}
		count := `{"results":1}`
		if code, out := run(t, good+"\n"+strings.Repeat(" ", 1<<20-len(count))+count); code != 0 || out != wantSummary(1, 1) {
			t.Errorf("1 MiB last line with no newline: exit %d, stdout %q; want 0", code, out)
		}
	})
	t.Run("65536 lines are read and 65537 are refused", func(t *testing.T) {
		var b strings.Builder
		for i := range 65535 {
			fmt.Fprintf(&b, `{"scenario":"s1","machine":"m%d","status":"pass"}`+"\n", i)
		}
		if code, out := run(t, b.String()+`{"results":65535}`+"\n"); code != 0 || out != wantSummary(1, 1) {
			t.Errorf("65536 lines: exit %d, stdout %q; want 0", code, out)
		}
		if code, out := run(t, b.String()+"\n"+`{"results":65535}`+"\n"); code != 1 || out != refusal {
			t.Errorf("65537 lines: exit %d, stdout %q; want 1 and the refusal", code, out)
		}
	})
	t.Run("64 MiB are read and one byte more is refused", func(t *testing.T) {
		const mib = 1 << 20
		pad := func(line string) string { return strings.Repeat(" ", mib-1-len(line)) + line + "\n" }
		var b strings.Builder
		for i := range 63 {
			b.WriteString(pad(fmt.Sprintf(`{"scenario":"s1","machine":"m%d","status":"pass"}`, i)))
		}
		b.WriteString(pad(`{"results":63}`))
		if code, out := run(t, b.String()); code != 0 || out != wantSummary(1, 1) {
			t.Errorf("64 MiB: exit %d, stdout %q; want 0", code, out)
		}
		b.WriteString(" ")
		if code, out := run(t, b.String()); code != 1 || out != refusal {
			t.Errorf("64 MiB and a byte: exit %d, stdout %q; want 1 and the refusal", code, out)
		}
	})
}

// The runner's lines, of every status, are what the reader reads, and a run of them ends in the count it reads.
func TestReadsRunnerLines(t *testing.T) {
	rs := []roostrun.Result{
		{Scenario: "s1", Machine: "a", Status: roostrun.Pass},
		{Scenario: "s1", Machine: "b", Status: roostrun.NotApplicable, Why: "needs or roles", Own: true},
		{Scenario: "s2", Machine: "a", Status: roostrun.Fail, Why: "step 0 request 0 check 0: \"equals\" <&>"},
		{Scenario: "s3", Machine: "a", Status: roostrun.Pending, Why: "client unfetched"},
		{Scenario: "s4", Status: roostrun.Absent},
	}
	var b bytes.Buffer
	for _, r := range rs {
		b.Write(roostrun.Line(r))
	}
	whole := b.String() + string(roostrun.Count(len(rs), "", "", nil))
	run, _, err := ReadScenarioRun(strings.NewReader(whole))
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rs {
		got := run[r.Scenario]
		i := slices.IndexFunc(got, func(g ScenarioResult) bool { return g.Machine == r.Machine })
		if i < 0 || string(got[i].Status) != r.Status.String() || got[i].Why != r.Why || got[i].Own != r.Own {
			t.Errorf("%+v read as %+v", r, got)
		}
	}
	if _, _, err := ReadScenarioRun(strings.NewReader(b.String())); err == nil {
		t.Error("the lines without their count were read")
	}
}
