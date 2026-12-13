// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/version"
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
