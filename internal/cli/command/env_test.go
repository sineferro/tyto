// SPDX-License-Identifier: BSD-3-Clause

package command

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sineferro/tyto/testing/testkit"
)

// TestMain keeps the caller's TYTO_ variables from the runs of Main.
func TestMain(m *testing.M) { os.Exit(testkit.Isolated(m.Run)) }

// runWith runs tyto with the environment given, as name=value pairs, and returns the exit code and standard error.
func runWith(t *testing.T, environ []string, args ...string) (code int, stderr string) {
	t.Helper()
	var out, errs bytes.Buffer
	code = Run(context.Background(), args, environ, nil, &out, &errs)
	return code, errs.String()
}

func staleLine(name, path string) string {
	return path + ": " + name + " is set, and " + path + " reads no such variable: unset it\n"
}

func TestStaleVariable(t *testing.T) {
	t.Run("a variable no command reads is refused, named and never its value, before anything is made", func(t *testing.T) {
		out := filepath.Join(t.TempDir(), "out")
		for _, c := range []struct {
			path string
			args []string
		}{
			{"tyto capture", []string{"capture", "--target", "https://127.0.0.1:1", "--label", "p", "--out", out}},
			{"tyto capture sanitize", []string{"capture", "sanitize"}},
			{"tyto capture verify", []string{"capture", "verify"}},
			{"tyto record sanitize", []string{"record", "sanitize"}},
			{"tyto serve", []string{"serve"}}, {"tyto record", []string{"record"}},
			{"tyto record verify", []string{"record", "verify", "x"}},
			{"tyto record summarize", []string{"record", "summarize", "x"}},
			{"tyto roost init", []string{"roost", "init", out}}, {"tyto roost check", []string{"roost", "check", out}},
		} {
			code, stderr := runWith(t, []string{"TYTO_MAX_BODY=HUNTER2"}, c.args...)
			if want := staleLine("TYTO_MAX_BODY", c.path); code != 2 || stderr != want {
				t.Errorf("%s: exit %d, stderr %q; want 2 and %q", c.path, code, stderr, want)
			}
		}
		if _, err := os.Lstat(out); !os.IsNotExist(err) {
			t.Errorf("a refused run made the output: %v", err)
		}
	})
	t.Run("a name that another command reads is no refusal: capture's settings stay exported for every command",
		func(t *testing.T) {
			dir := t.TempDir()
			exported := []string{"TYTO_ROOST=" + dir, "TYTO_KEY=" + dir, "TYTO_USER=u", "TYTO_PASSWORD=p",
				"TYTO_ADMIN_TOKEN=HUNTER2", "TYTO_ROOST_REVISION=r"}
			for _, args := range [][]string{{"serve"}, {"record"}, {"fw", "probe"}, {"roost", "init"}, {"roost", "check", dir}} {
				code, stderr := runWith(t, exported, args...)
				if strings.Contains(stderr, "reads no such variable") {
					t.Errorf("%q: exit %d, stderr %q; want the command's own", args, code, stderr)
				}
				if code, stderr = runWith(t, append([]string{"TYTO_ROOTS=" + dir}, exported...), args...); code != 2 ||
					!strings.Contains(stderr, ": TYTO_ROOTS is set, and ") || strings.Contains(stderr, "more") {
					t.Errorf("%q with a misspelt name: exit %d, stderr %q; want it alone refused", args, code, stderr)
				}
			}
		})
	t.Run("the ipmitool shim refuses none: it passes the environment to ipmitool, as serve's harness set it", func(t *testing.T) {
		dir := t.TempDir()
		tool := filepath.Join(dir, "ipmitool")
		if err := os.WriteFile(tool, []byte("#!/bin/sh\nexit 7\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		code, stderr := runWith(t, []string{"TYTO_ADMIN_TOKEN=HUNTER2"}, "record", "ipmi", "--log", filepath.Join(dir, "log"),
			"--ipmitool", tool, "chassis")
		if code != 7 || stderr != "" {
			t.Errorf("exit %d, stderr %q; want ipmitool's 7 and nothing", code, stderr)
		}
	})
	t.Run("no variable set leaves the tool's own first refusal", func(t *testing.T) {
		code, stderr := runWith(t, nil, "capture", "--label", "p")
		if want := "tyto capture: --target is required\n"; code != 2 || stderr != want {
			t.Errorf("exit %d, stderr %q; want 2 and %q", code, stderr, want)
		}
	})
	t.Run("the names tyto once derived from a flag are refused where they were read", func(t *testing.T) {
		for _, name := range []string{"TYTO_CONFIG", "TYTO_RESUME", "TYTO_RAW", "TYTO_OUT", "TYTO_ACCOUNTS", "TYTO_MOCKUP_AUTH",
			"TYTO_FAMILY", "TYTO_MODEL"} {
			for _, path := range [][]string{{"capture"}, {"capture", "sanitize"}, {"record", "sanitize"}, {"serve"}} {
				verb := strings.Join(path, " ")
				code, stderr := runWith(t, []string{name + "=x"}, path...)
				if want := staleLine(name, "tyto "+verb); code != 2 || stderr != want {
					t.Errorf("%s with %s: exit %d, stderr %q; want 2 and %q", verb, name, code, stderr, want)
				}
			}
		}
	})
	t.Run("the names a verb reads are read, not refused", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "absent")
		code, stderr := runWith(t, []string{"TYTO_ROOST=" + missing}, "capture", "--target", "https://127.0.0.1:1",
			"--label", "p")
		if want := "tyto capture: --roost names no directory\n"; code != 2 || stderr != want {
			t.Errorf("capture with TYTO_ROOST: exit %d, stderr %q; want 2 and %q", code, stderr, want)
		}
		code, stderr = runWith(t, []string{"TYTO_ROOST=" + missing}, "serve", "--replay", "x")
		if want := "tyto serve: --roost names no directory\n"; code != 2 || stderr != want {
			t.Errorf("serve with TYTO_ROOST: exit %d, stderr %q; want 2 and %q", code, stderr, want)
		}
		_, unkeyed := runWith(t, nil, "capture", "sanitize", "--in", t.TempDir())
		code, keyed := runWith(t, []string{"TYTO_KEY=" + missing}, "capture", "sanitize", "--in", t.TempDir())
		if code != 2 || keyed == unkeyed || strings.Contains(keyed, "TYTO_KEY") {
			t.Errorf("sanitize with TYTO_KEY: exit %d, stderr %q, as without it %q; want its key read and refused", code, keyed,
				unkeyed)
		}
		code, stderr = runWith(t, []string{"TYTO_ROOST=" + missing}, "capture", "verify")
		if want := "tyto capture verify: --in is required\n"; code != 2 || stderr != want {
			t.Errorf("capture verify with TYTO_ROOST: exit %d, stderr %q; want the run's own: %q", code, stderr, want)
		}
		code, stderr = runWith(t, []string{"TYTO_ROOST=" + missing}, "capture", "sanitize")
		const wantIn = "tyto capture sanitize: --in is required: a trace or metrics file alone is sanitized by " +
			"tyto record sanitize\n"
		if want := wantIn; code != 2 || stderr != want {
			t.Errorf("capture sanitize with TYTO_ROOST: exit %d, stderr %q; want the run's own: %q", code, stderr, want)
		}
		code, stderr = runWith(t, []string{"TYTO_ROOST=" + missing}, "record", "sanitize")
		if want := "tyto record sanitize: --trace or --metrics is required\n"; code != 2 || stderr != want {
			t.Errorf("record sanitize with TYTO_ROOST: exit %d, stderr %q; want the run's own: %q", code, stderr, want)
		}
		trace := []string{"record", "sanitize", "--trace", t.TempDir(), "--trace-out", filepath.Join(t.TempDir(), "o")}
		_, unkeyed = runWith(t, nil, trace...)
		code, keyed = runWith(t, []string{"TYTO_KEY=" + missing}, trace...)
		if code != 2 || keyed == unkeyed || strings.Contains(keyed, "TYTO_KEY") {
			t.Errorf("record sanitize with TYTO_KEY: exit %d, stderr %q, as without it %q; want its key read and refused",
				code, keyed, unkeyed)
		}
	})
	t.Run("a name is printed only when it is plain", func(t *testing.T) {
		const unnamed = "tyto capture: a TYTO_ variable is set whose name tyto never uses: unset it\n"
		for _, name := range []string{"TYTO_" + strings.Repeat("A", 60), "TYTO_ab-c", "TYTO_a"} {
			if code, stderr := runWith(t, []string{name + "=HUNTER2"}, "capture"); code != 2 || stderr != unnamed {
				t.Errorf("%q: exit %d, stderr %q; want 2 and %q", name, code, stderr, unnamed)
			}
		}
		if code, stderr := runWith(t, []string{"TYTO_ABC=HUNTER2"}, "capture"); stderr != staleLine("TYTO_ABC", "tyto capture") ||
			code != 2 {
			t.Errorf("TYTO_ABC: exit %d, stderr %q; want it named", code, stderr)
		}
		_, stderr := runWith(t, []string{"TYTO_" + strings.Repeat("A", 59) + "=x"}, "capture")
		if strings.Contains(stderr, "never uses") {
			t.Errorf("a name of 64 bytes: stderr %q; want it named", stderr)
		}
	})
	t.Run("the first in byte order is named, and how many more are set", func(t *testing.T) {
		_, stderr := runWith(t, []string{"TYTO_B=1", "TYTO_A=1", "TYTO_C=1"}, "capture")
		const want = "tyto capture: TYTO_A is set, and tyto capture reads no such variable: unset it, and 2 more\n"
		if stderr != want {
			t.Errorf("stderr %q, want %q", stderr, want)
		}
		_, stderr = runWith(t, []string{"TYTO_A=1", "TYTO_A=2"}, "capture")
		if strings.Contains(stderr, "more") {
			t.Errorf("one name set twice: stderr %q; want no count", stderr)
		}
	})
	t.Run("the test lanes' prefix is exempt, with its underscore", func(t *testing.T) {
		code, stderr := runWith(t, []string{"TYTO_TEST_ANYTHING=x"}, "capture", "--label", "p")
		if want := "tyto capture: --target is required\n"; code != 2 || stderr != want {
			t.Errorf("TYTO_TEST_ANYTHING: exit %d, stderr %q; want the tool's own refusal", code, stderr)
		}
		if code, stderr = runWith(t, []string{"TYTO_TESTX=x"}, "capture"); stderr != staleLine("TYTO_TESTX", "tyto capture") {
			t.Errorf("TYTO_TESTX: exit %d, stderr %q; want it refused", code, stderr)
		}
	})
	t.Run("help, the version and completion are no runs", func(t *testing.T) {
		stale := []string{"TYTO_MAX_BODY=x"}
		for _, args := range [][]string{{"capture", "--help"}, {"help", "capture"}, {"--version"}, {"completion", "bash"},
			{"roost"}} {
			if code, stderr := runWith(t, stale, args...); code != 0 || stderr != "" {
				t.Errorf("%q: exit %d, stderr %q; want 0 and nothing", args, code, stderr)
			}
		}
		if code, _ := runWith(t, stale, "capture"); code != 2 {
			t.Errorf("a run with the variable: exit %d, want 2", code)
		}
	})
	t.Run("arguments past what a command takes are refused before the variable", func(t *testing.T) {
		for _, path := range []string{"roost check", "roost compare", "roost init", "serve"} {
			args := append(strings.Fields(path), "HUNTER2", "HUNTER2")
			_, stderr := runWith(t, []string{"TYTO_MAX_BODY=x"}, args...)
			want := "tyto " + path + ": a flag or an argument is unknown or malformed: see tyto " + path + " --help\n"
			if stderr != want {
				t.Errorf("%s: stderr %q, want %q", path, stderr, want)
			}
		}
	})
	t.Run("a flag the verb does not know keeps its own words, and the check comes after the parse", func(t *testing.T) {
		_, stderr := runWith(t, []string{"TYTO_MAX_BODY=x"}, "capture", "--HUNTER2")
		if want := "tyto capture: a flag or an argument is unknown or malformed: see tyto capture --help\n"; stderr != want {
			t.Errorf("stderr %q, want %q", stderr, want)
		}
	})
}

func TestSecretsAreTheEnvironmentsAlone(t *testing.T) {
	t.Run("a credential on the command line or in the file is refused", func(t *testing.T) {
		code, stderr := runWith(t, nil, "capture", "--password", "HUNTER2")
		if want := "tyto capture: a flag or an argument is unknown or malformed: see tyto capture --help\n"; code != 2 ||
			stderr != want {
			t.Errorf("--password: exit %d, stderr %q; want 2 and %q", code, stderr, want)
		}
		file := filepath.Join(t.TempDir(), "c.yaml")
		if err := os.WriteFile(file, []byte("password: HUNTER2\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		code, stderr = runWith(t, nil, "capture", "--target", "https://127.0.0.1:1", "--label", "p", "--config", file)
		if code != 2 || !strings.Contains(stderr, "password is a credential: set TYTO_PASSWORD in the environment") ||
			strings.Contains(stderr, "HUNTER2") {
			t.Errorf("password in the file: exit %d, stderr %q; want 2 and the credential's words", code, stderr)
		}
	})
	t.Run("the credentials in the environment are read", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "absent")
		code, stderr := runWith(t, []string{"TYTO_USER=u", "TYTO_PASSWORD=p"}, "capture", "--target", "https://127.0.0.1:1",
			"--label", "p", "--out", missing, "--roost", missing)
		if want := "tyto capture: --roost names no directory\n"; code != 2 || stderr != want {
			t.Errorf("exit %d, stderr %q; want them read and not refused: %q", code, stderr, want)
		}
	})
}
