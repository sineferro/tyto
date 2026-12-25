// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sineferro/roost/program/version"
)

const passing = `{"Action":"run","Package":"m/p","Test":"TestStub"}
{"Action":"run","Package":"m/p","Test":"TestStub/T-GCX-001"}
{"Action":"pass","Package":"m/p","Test":"TestStub/T-GCX-001","Elapsed":0}
{"Action":"run","Package":"m/p","Test":"TestStub/T-GCX-002"}
{"Action":"pass","Package":"m/p","Test":"TestStub/T-GCX-002","Elapsed":0}
{"Action":"pass","Package":"m/p","Test":"TestStub","Elapsed":0}
{"Action":"pass","Package":"m/p","Elapsed":0}
`

func gatesFile(t *testing.T, body string) string {
	t.Helper()
	return gatesIn(t, "m", body)
}

// gatesIn is a gates file beside the go.mod of a module of that name.
func gatesIn(t *testing.T, module, body string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module "+module+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "gates.txt")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func runGate(args []string, stdin string) (code int, stdout, stderr string) {
	var o, e bytes.Buffer
	code = run(args, strings.NewReader(stdin), &o, &e)
	return code, o.String(), e.String()
}

func listed(stdout, id string, status Status) bool {
	for _, l := range strings.Split(stdout, "\n") {
		if strings.Contains(l, id) && strings.Contains(l, string(status)) {
			return true
		}
	}
	return false
}

// The summaries of the runs that check nothing.
const (
	refusedInput = "the input is not go test -json, no gate case checked"
	usageError   = "a usage error, no gate case checked"
)

func TestRun(t *testing.T) {
	t.Run("every gate case passed: exit 0, nothing listed but the summary", func(t *testing.T) {
		code, out, errOut := runGate([]string{gatesFile(t, "GCX ./p: T-GCX-001..002\n")}, passing)
		if want := "gatecheck " + version.String() + ": 2 of 2 gate cases passed\n"; code != 0 || out != want {
			t.Fatalf("exit %d, stdout %q (stderr %q); want 0 and %q", code, out, errOut, want)
		}
	})
	t.Run("problems: exit 1, each listed, passes not listed", func(t *testing.T) {
		code, out, _ := runGate([]string{gatesFile(t, "GCX ./p: T-GCX-001..003\nGCY ./p: T-GCY-001\n")}, passing)
		if code != 1 {
			t.Fatalf("exit %d, want 1", code)
		}
		for _, id := range []string{"T-GCX-003", "T-GCY-001"} {
			if !listed(out, id, Missing) {
				t.Errorf("stdout %q does not list %s missing", out, id)
			}
		}
		for _, id := range []string{"T-GCX-001", "T-GCX-002"} {
			if strings.Contains(out, id) {
				t.Errorf("stdout %q lists %s, which passed", out, id)
			}
		}
	})
	t.Run("problems come in suite name order, so runs compare line for line", func(t *testing.T) {
		_, out, _ := runGate([]string{gatesFile(t, "GCY ./p: T-GCY-001\nGCX ./p: T-GCX-003\n")}, passing)
		if i, j := strings.Index(out, "T-GCX-003"), strings.Index(out, "T-GCY-001"); i < 0 || j < 0 || i > j {
			t.Fatalf("stdout %q, want T-GCX-003 (suite GCX) before T-GCY-001 (suite GCY)", out)
		}
	})
	t.Run("-suite checks that suite only", func(t *testing.T) {
		g := gatesFile(t, "GCX ./p: T-GCX-001..002\nGCY ./p: T-GCY-001\n")
		if code, out, _ := runGate([]string{"-suite", "GCX", g}, passing); code != 0 {
			t.Fatalf("-suite GCX: exit %d, want 0; stdout %q", code, out)
		}
		if code, _, _ := runGate([]string{"-suite", "GCY", g}, passing); code != 1 {
			t.Fatalf("-suite GCY: exit %d, want 1", code)
		}
		g = gatesFile(t, "GCX ./p: T-GCX-001\nGCY ./p: T-GCX-002\nGCZ ./p: T-GCZ-001\n")
		code, out, _ := runGate([]string{"-suite", "GCX", "-suite", "GCY", g}, passing)
		if code != 0 || out != wantSummary(2, 2) {
			t.Fatalf("two suites of three: exit %d, stdout %q; want 0 and the cases of both", code, out)
		}
	})
	t.Run("a failed case is listed with the errors its tests reported, so the gate keeps why", func(t *testing.T) {
		out := func(test, typ, line string) string {
			return `{"Action":"output","Package":"m/p","Test":"` + test + `","Output":"` + line + `\n","OutputType":"` + typ +
				`"}` + "\n"
		}
		run := `{"Action":"run","Package":"m/p","Test":"TestStub"}
{"Action":"run","Package":"m/p","Test":"TestStub/T-GCX-001"}
{"Action":"run","Package":"m/p","Test":"TestStub/T-GCX-001/a"}
` + out("TestStub/T-GCX-001/a", "", "        x_test.go:7: a log") +
			`{"Action":"pass","Package":"m/p","Test":"TestStub/T-GCX-001/a"}
{"Action":"run","Package":"m/p","Test":"TestStub/T-GCX-001/b"}
` + out("TestStub/T-GCX-001/b", "error", "        x_test.go:9: got 3,") +
			out("TestStub/T-GCX-001/b", "error-continue", "            want 4") +
			out("TestStub/T-GCX-001/b", "frame", "--- FAIL: b") + `{"Action":"fail","Package":"m/p","Test":"TestStub/T-GCX-001/b"}
{"Action":"fail","Package":"m/p","Test":"TestStub/T-GCX-001"}
{"Action":"run","Package":"m/p","Test":"TestStub/T-GCX-002"}
` + out("TestStub/T-GCX-002", "", "    y_test.go:1: a log") + `{"Action":"pass","Package":"m/p","Test":"TestStub/T-GCX-002"}
{"Action":"fail","Package":"m/p","Test":"TestStub"}
{"Action":"fail","Package":"m/p"}
`
		code, got, _ := runGate([]string{gatesFile(t, "GCX ./p: T-GCX-001..002\n")}, run)
		want := wantLines("1 of 2 gate cases passed, 1 failed", "T-GCX-001\tfail",
			"T-GCX-001\tfail\tx_test.go:9: got 3,", "T-GCX-001\tfail\t    want 4")
		if code != 1 || got != want {
			t.Fatalf("exit %d, stdout %q; want 1 and %q", code, got, want)
		}
	})
	t.Run("the errors of a failed case are listed up to a bound, in lines of a bounded length", func(t *testing.T) {
		run := `{"Action":"run","Package":"m/p","Test":"TestStub"}
{"Action":"run","Package":"m/p","Test":"TestStub/T-GCX-001"}
`
		for range 2 * maxErrLines {
			run += `{"Action":"output","Package":"m/p","Test":"TestStub/T-GCX-001","Output":"    x_test.go:9: ` +
				strings.Repeat("w", 2*maxErrLine) + `\n","OutputType":"error"}` + "\n"
		}
		run += `{"Action":"fail","Package":"m/p","Test":"TestStub/T-GCX-001"}
{"Action":"fail","Package":"m/p","Test":"TestStub"}
{"Action":"fail","Package":"m/p"}
`
		_, got, _ := runGate([]string{gatesFile(t, "GCX ./p: T-GCX-001\n")}, run)
		lines := strings.Split(strings.TrimSuffix(got, "\n"), "\n")
		if len(lines) != maxErrLines+2 {
			t.Fatalf("stdout has %d lines, want the case's, %d of its errors and the summary", len(lines), maxErrLines)
		}
		for _, l := range lines[1 : len(lines)-1] {
			if d := strings.TrimPrefix(l, "T-GCX-001\tfail\t"); len(d) != maxErrLine {
				t.Errorf("an error line is listed %d bytes long, want cut to %d", len(d), maxErrLine)
			}
		}
	})
	t.Run("input that is not go test -json: exit 1, the summary saying so", func(t *testing.T) {
		code, out, _ := runGate([]string{gatesFile(t, "GCX ./p: T-GCX-001\n")}, "FAIL\tp [build failed]\n")
		if want := "gatecheck " + version.String() + ": " + refusedInput + "\n"; code != 1 || out != want {
			t.Fatalf("exit %d, stdout %q; want 1 and %q", code, out, want)
		}
	})
	t.Run("usage errors: exit 2", func(t *testing.T) {
		valid := gatesFile(t, "GCX ./p: T-GCX-001\n")
		for name, args := range map[string][]string{
			"no arguments":       {},
			"two gates files":    {valid, valid},
			"unreadable file":    {filepath.Join(t.TempDir(), "absent.txt")},
			"invalid gates file": {gatesFile(t, "GCX ./p: nonsense\n")},
			"empty gates file":   {gatesFile(t, "")},
			"unknown suite":      {"-suite", "NOPE", valid},
			"unknown flag":       {"-x", valid},
		} {
			if code, out, _ := runGate(args, passing); code != 2 || out != "gatecheck "+version.String()+": "+usageError+"\n" {
				t.Errorf("%s: exit %d, stdout %q; want 2 and the summary of a usage error", name, code, out)
			}
		}
	})
}

// ev is one go test -json event; kv are further fields, in pairs.
func ev(action, pkg, test, output, outputType string, kv ...string) string {
	e := map[string]string{"Action": action, "Package": pkg, "Test": test, "Output": output, "OutputType": outputType}
	for i := 0; i+1 < len(kv); i += 2 {
		e[kv[i]] = kv[i+1]
	}
	for k, v := range e {
		if v == "" {
			delete(e, k)
		}
	}
	b, err := json.Marshal(e)
	if err != nil {
		panic(err)
	}
	return string(b) + "\n"
}

func TestFailed(t *testing.T) {
	failedSummary := func(s string) string { return "gatecheck " + version.String() + ": " + s + "\n" }
	t.Run("a run that failed nothing: exit 0 and the summary alone", func(t *testing.T) {
		if code, out, _ := runGate([]string{"-failed"}, passing); code != 0 || out != failedSummary("the run failed nothing") {
			t.Fatalf("exit %d, stdout %q; want 0 and the summary of a run that failed nothing", code, out)
		}
	})
	t.Run("a run that holds no package is refused, as one that ended before its first is no run that failed nothing",
		func(t *testing.T) {
			for name, in := range map[string]string{"empty": "", "blank": "\n\n", "cut in its first event": passing[:20],
				"cut after a build": ev("build-output", "", "", "# m/r\n", "", "ImportPath", "m/r") +
					ev("build-fail", "", "", "", "", "ImportPath", "m/r")} {
				code, out, errOut := runGate([]string{"-failed"}, in)
				if code != 1 || out != failedSummary(refusedInput) || errOut == "" {
					t.Errorf("%s: exit %d, stdout %q, stderr %q; want 1, the summary of a refused input and why", name, code,
						out, errOut)
				}
			}
		})
	t.Run("every test that failed of itself is listed with its errors, a gate case or not, and the package", func(t *testing.T) {
		run := ev("run", "m/p", "TestA", "", "") + ev("run", "m/p", "TestA/T-GCX-001", "", "") +
			ev("output", "m/p", "TestA/T-GCX-001", "    x_test.go:3: got 3,\n", "error") +
			ev("output", "m/p", "TestA/T-GCX-001", "        want 4\n", "error-continue") +
			ev("fail", "m/p", "TestA/T-GCX-001", "", "") +
			ev("run", "m/p", "TestA/b", "", "") + ev("pass", "m/p", "TestA/b", "", "") +
			ev("fail", "m/p", "TestA", "", "") + ev("run", "m/p", "TestB", "", "") +
			ev("output", "m/p", "TestB", "    y_test.go:8: a log\n", "") + ev("fail", "m/p", "TestB", "", "") +
			ev("output", "m/p", "", "FAIL\tm/p\t0.1s\n", "frame") + ev("fail", "m/p", "", "", "") +
			ev("run", "m/q", "TestC", "", "") + ev("pass", "m/q", "TestC", "", "") + ev("pass", "m/q", "", "", "")
		code, out, _ := runGate([]string{"-failed"}, run)
		want := "m/p\tTestA/T-GCX-001\tfail\n" + "m/p\tTestA/T-GCX-001\tfail\tx_test.go:3: got 3,\n" +
			"m/p\tTestA/T-GCX-001\tfail\t    want 4\n" + "m/p\tTestB\tfail\n" +
			failedSummary("the run failed 2 tests in 1 package")
		if code != 1 || out != want {
			t.Fatalf("exit %d, stdout %q; want 1 and %q", code, out, want)
		}
	})
	t.Run("a panic is listed by its package, from its first line, bounded", func(t *testing.T) {
		run := ev("run", "m/p", "TestA", "", "") + ev("run", "m/p", "TestA/s", "", "") + ev("fail", "m/p", "TestA/s", "", "") +
			ev("output", "m/p", "TestA", "goroutine noise before\n", "") +
			ev("output", "m/p", "TestA", "panic: test timed out after 1s\n", "")
		for range 2 * maxErrLines {
			run += ev("output", "m/p", "TestA", "\t"+strings.Repeat("s", 2*maxErrLine)+"\n", "")
		}
		run += ev("fail", "m/p", "TestA", "", "") + ev("fail", "m/p", "", "", "")
		code, out, _ := runGate([]string{"-failed"}, run)
		lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
		if code != 1 || len(lines) != 2+maxErrLines+1 || lines[0] != "m/p\tTestA/s\tfail" || lines[1] != "m/p\tpanic" ||
			lines[2] != "m/p\tpanic\tpanic: test timed out after 1s" {
			t.Fatalf("exit %d, stdout %q; want 1, the test, the panic from its first line and %d lines of it", code, out,
				maxErrLines)
		}
		for _, l := range lines[3 : len(lines)-1] {
			if d := strings.TrimPrefix(l, "m/p\tpanic\t"); len(d) != maxErrLine {
				t.Errorf("a line of the panic is listed %d bytes long, want cut to %d", len(d), maxErrLine)
			}
		}
	})
	t.Run("a package that did not build is listed with what the build said", func(t *testing.T) {
		const path = "m/r [m/r.test]"
		run := ev("build-output", "", "", "# m/r [m/r.test]\n", "", "ImportPath", path) +
			ev("build-output", "", "", "r/a_test.go:3:27: undefined: x\n", "", "ImportPath", path) +
			ev("build-fail", "", "", "", "", "ImportPath", path) +
			ev("output", "m/r", "", "FAIL\tm/r [build failed]\n", "frame") + ev("fail", "m/r", "", "", "", "FailedBuild", path)
		code, out, _ := runGate([]string{"-failed"}, run)
		want := "m/r\tbuild failed\n" + "m/r\tbuild failed\t# m/r [m/r.test]\n" +
			"m/r\tbuild failed\tr/a_test.go:3:27: undefined: x\n" + failedSummary("the run failed 0 tests in 1 package")
		if code != 1 || out != want {
			t.Fatalf("exit %d, stdout %q; want 1 and %q", code, out, want)
		}
	})
	t.Run("a package that failed with no failed test, panic or build is listed with the last of its output", func(t *testing.T) {
		run := ev("run", "m/p", "TestA", "", "") + ev("pass", "m/p", "TestA", "", "")
		for i := range 2 * maxErrLines {
			run += ev("output", "m/p", "", fmt.Sprintf("line %d\n", i), "")
		}
		run += ev("output", "m/p", "", "FAIL\tm/p\t0.1s\n", "frame") + ev("fail", "m/p", "", "", "")
		code, out, _ := runGate([]string{"-failed"}, run)
		want := "m/p\tfailed\n"
		for i := maxErrLines; i < 2*maxErrLines; i++ {
			want += fmt.Sprintf("m/p\tfailed\tline %d\n", i)
		}
		if want += failedSummary("the run failed 0 tests in 1 package"); code != 1 || out != want {
			t.Fatalf("exit %d, stdout %q; want 1 and %q", code, out, want)
		}
	})
	t.Run("a package whose stream stops before its result is listed as having none, as its test cut off is", func(t *testing.T) {
		run := ev("run", "m/p", "TestA", "", "")
		code, out, _ := runGate([]string{"-failed"}, run)
		want := "m/p\tTestA\tno result\n" + "m/p\tno result\n" + failedSummary("the run failed 1 test in 1 package")
		if code != 1 || out != want {
			t.Fatalf("exit %d, stdout %q; want 1 and %q", code, out, want)
		}
	})
	t.Run("failed tests are listed up to a bound, and how many more there were", func(t *testing.T) {
		var run string
		for i := range maxErrLines + 3 {
			name := fmt.Sprintf("Test%03d", i)
			run += ev("run", "m/p", name, "", "") + ev("fail", "m/p", name, "", "")
		}
		run += ev("fail", "m/p", "", "", "")
		code, out, _ := runGate([]string{"-failed"}, run)
		lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
		if code != 1 || len(lines) != maxErrLines+2 || lines[maxErrLines] != "and 3 more failed tests" ||
			lines[maxErrLines-1] != fmt.Sprintf("m/p\tTest%03d\tfail", maxErrLines-1) {
			t.Fatalf("exit %d, stdout %q; want 1, the first %d failed tests and the 3 more counted", code, out, maxErrLines)
		}
	})
	t.Run("-failed takes no gates file and no other mode", func(t *testing.T) {
		for _, args := range [][]string{{"-failed", gatesFile(t, "GCX ./p: T-GCX-001\n")}, {"-failed", "-names"}} {
			if code, out, _ := runGate(args, passing); code != 2 || out != failedSummary(usageError) {
				t.Errorf("%q: exit %d, stdout %q; want 2 and the summary of a usage error", args, code, out)
			}
		}
	})
}
