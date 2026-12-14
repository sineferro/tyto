// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/version"
)

// roostWith is a roost directory whose scenarios directory holds a file for each name.
func roostWith(t *testing.T, names ...string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "scenarios"), 0o750); err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		if err := os.WriteFile(filepath.Join(dir, "scenarios", n+".yaml"), []byte("x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestSurvey(t *testing.T) {
	absent := func(s string) string { return `{"scenario":"` + s + `","status":"absent"}` }
	survey := func(t *testing.T, roost string, gates []string, lines ...string) (int, string) {
		t.Helper()
		args := append([]string{"-survey", "-roost", roost, "-scenarios", resultsFile(t, lines...)}, gates...)
		code, out, _ := runGate(args, "")
		return code, out
	}
	t.Run("a survey lists passed, lacked and unnamed scenarios", func(t *testing.T) {
		g := gatesFile(t, "GCX T-GCX-001: s1 s2\nGCX T-GCX-002: s3\nGCY T-GCY-001: s2 s9\n")
		roost := roostWith(t, "s1", "s3", "own1", "own2")
		code, out := survey(t, roost, []string{g}, resPass("s1", "a"), resPass("s3", "a"), absent("s2"), absent("s9"))
		want := wantLines("survey: 2 scenarios passed, 2 cases lacking scenarios, 2 scenarios no gates file names",
			"passed\ts1", "passed\ts3",
			"lacks\tT-GCX-001\ts2",
			"lacks\tT-GCY-001\ts2 s9",
			"unnamed\town1", "unnamed\town2")
		if code != 0 || out != want {
			t.Errorf("exit %d, stdout %q; want 0 and %q", code, out, want)
		}
	})
	t.Run("a scenario that failed, or that no machine passed, is not listed passed", func(t *testing.T) {
		g := gatesFile(t, "GCX T-GCX-001: s1 s2 s3\n")
		_, out := survey(t, roostWith(t, "s1", "s2", "s3"), []string{g},
			resPass("s1", "a"), resLine("s1", "b", "fail", "x", false),
			resLine("s2", "a", "n/a", "x", false), resPass("s3", "a"))
		want := wantLines("survey: 1 scenarios passed, 0 cases lacking scenarios, 0 scenarios no gates file names", "passed\ts3")
		if out != want {
			t.Errorf("stdout %q, want %q", out, want)
		}
	})
	t.Run("a scenario a gates file names is not unnamed, whichever file names it", func(t *testing.T) {
		a := gatesFile(t, "GCX T-GCX-001: s1\n")
		b := gatesFile(t, "GCY T-GCY-001: s2\n")
		_, out := survey(t, roostWith(t, "s1", "s2", "s3"), []string{a, b}, resPass("s1", "a"), resPass("s2", "a"))
		bad := strings.Contains(out, "unnamed\ts1") || strings.Contains(out, "unnamed\ts2")
		if want := "unnamed\ts3\n"; !strings.Contains(out, want) || bad {
			t.Errorf("stdout %q, want only s3 unnamed", out)
		}
	})
	t.Run("a roost with nothing to say says none of each, with or without a scenarios directory", func(t *testing.T) {
		g := gatesFile(t, "GCX T-GCX-001: s1\n")
		for _, roost := range []string{roostWith(t), t.TempDir()} {
			code, out := survey(t, roost, []string{g}, absent("s1"))
			want := wantLines("survey: 0 scenarios passed, 1 cases lacking scenarios, 0 scenarios no gates file names",
				"lacks\tT-GCX-001\ts1")
			if code != 0 || out != want {
				t.Errorf("exit %d, stdout %q; want 0 and %q", code, out, want)
			}
		}
	})
	t.Run("usage errors: no roost, no results, no gates file, other modes", func(t *testing.T) {
		g := gatesFile(t, "GCX T-GCX-001: s1\n")
		r := resultsFile(t, resPass("s1", "a"))
		for name, args := range map[string][]string{
			"no roost":       {"-survey", "-scenarios", r, g},
			"no results":     {"-survey", "-roost", t.TempDir(), g},
			"no gates file":  {"-survey", "-roost", roostWith(t), "-scenarios", r},
			"with -external": {"-survey", "-external", "-roost", roostWith(t), "-scenarios", r, g},
			"with -suite":    {"-survey", "-suite", "GCX", "-roost", roostWith(t), "-scenarios", r, g},
			"roost alone":    {"-roost", roostWith(t), "-scenarios", r, g},
		} {
			if code, out, _ := runGate(args, ""); code != 2 || out != "gatecheck "+version.String()+": "+usageError+"\n" {
				t.Errorf("%s: exit %d, stdout %q; want 2 and the summary of a usage error", name, code, out)
			}
		}
	})
}
