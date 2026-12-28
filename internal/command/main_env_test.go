// SPDX-License-Identifier: BSD-3-Clause

package command

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sineferro/roost/testing/testkit"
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
			{"tyto serve", []string{"serve"}}, {"tyto roost check", []string{"roost", "check", out}},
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
				"TYTO_ADMIN_TOKEN=HUNTER2", "TYTO_ADMIN_READ_TOKEN=HUNTER3", "TYTO_ROOST_REVISION=r"}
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
	t.Run("the names tyto once derived from a flag are refused where they were read", func(t *testing.T) {
		for _, name := range []string{"TYTO_CONFIG", "TYTO_RESUME", "TYTO_RAW", "TYTO_OUT", "TYTO_ACCOUNTS", "TYTO_MOCKUP_AUTH",
			"TYTO_FAMILY", "TYTO_MODEL"} {
			code, stderr := runWith(t, []string{name + "=x"}, "serve")
			if want := staleLine(name, "tyto serve"); code != 2 || stderr != want {
				t.Errorf("serve with %s: exit %d, stderr %q; want 2 and %q", name, code, stderr, want)
			}
		}
	})
	t.Run("the names serve reads are read, not refused", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "absent")
		code, stderr := runWith(t, []string{"TYTO_ROOST=" + missing}, "serve", "--replay", "x")
		if want := "tyto serve: --roost names no directory\n"; code != 2 || stderr != want {
			t.Errorf("serve with TYTO_ROOST: exit %d, stderr %q; want 2 and %q", code, stderr, want)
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
}

// Who has gone over to the program roost has its ROOST_ variables set: a command that both have says that tyto takes none.
func TestRoostsVariables(t *testing.T) {
	const (
		key   = "tyto: warning: no effect from ROOST_KEY: tyto reads TYTO_KEY\n"
		roost = "tyto: warning: no effect from ROOST_ROOST: tyto reads TYTO_ROOST\n"
	)
	t.Chdir(t.TempDir())
	for _, c := range []struct {
		command string
		environ []string
		want    string
	}{
		{"capture sanitize", []string{"ROOST_KEY=HUNTER2"}, key},
		{"capture sanitize", []string{"ROOST_KEY=HUNTER2", "TYTO_KEY=k"}, ""},
		{"serve", []string{"ROOST_ROOST=HUNTER2"}, roost},
		{"serve", []string{"ROOST_ROOST=HUNTER2", "TYTO_ROOST=r"}, ""},
		{"roost check", []string{"ROOST_ROOST=HUNTER2"}, roost},
		{"roost compare", []string{"ROOST_ROOST=HUNTER2"}, roost},
	} {
		_, stderr := runWith(t, c.environ, strings.Fields(c.command)...)
		if got, _, _ := strings.Cut(stderr, "tyto "+c.command+": "); got != c.want {
			t.Errorf("%s with %q: warned %q, want %q", c.command, c.environ, got, c.want)
		}
	}
}
