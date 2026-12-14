// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/record"
	"github.com/sineferro/tyto/testing/testkit"
)

func TestMovedFlagsAreRefused(t *testing.T) {
	b := serveStub(t, script(), newDriven())
	for _, f := range [][2]string{{"ca", "ca.pem"}, {"path-rules", "rules.yaml"}, {"max-auth-failures", "2"},
		{"drain", "5s"}, {"mode", "local"}} {
		t.Run(f[0], func(t *testing.T) {
			out := outPath(t)
			var stderr strings.Builder
			args := recordArgs(b.Addr(), out, "--intent", "write", "--listen", testkit.Loopback(), "--"+f[0], f[1])
			err := invoked(context.Background(), record.Env{Stdout: &lockedBuffer{}, Stderr: &stderr}, args...)
			const want = "tyto record: a flag or an argument is unknown or malformed: see tyto record --help\n"
			if exit.Code(err) != 2 || stderr.String() != want {
				t.Errorf("--%s: exit %d, stderr %q; want 2 and %q", f[0], exit.Code(err), stderr.String(), want)
			}
			untouched(t, out)
		})
	}
	if n := len(b.Events()); n != 0 {
		t.Errorf("the refused lines reached the upstream %d times", n)
	}
	t.Run("--insecure-upstream stays a flag, and is no key of the file", func(t *testing.T) {
		file := filepath.Join(t.TempDir(), "record.yaml")
		if err := os.WriteFile(file, []byte("insecure-upstream: true\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		refusedCommand(t, b, outPath(t), "--config", file)
	})
}

func TestFileKeysAreRead(t *testing.T) {
	b := serveStub(t, script(), newDriven())
	for name, y := range map[string]string{"a rule file that is not there": "path-rules: /nonexistent/rules\n",
		"a CA file that is not there": "ca: /nonexistent/ca.pem\n", "an unknown key": "mode: local\n"} {
		t.Run(name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "record.yaml")
			if err := os.WriteFile(file, []byte(y), 0o600); err != nil {
				t.Fatal(err)
			}
			refusedCommand(t, b, outPath(t), "--config", file)
		})
	}
}

func TestDebugFromTheFile(t *testing.T) {
	b := serveStub(t, script(), newDriven())
	for y, want := range map[string]bool{"debug: true\n": true, "debug: True\n": true, "debug: 1\n": true,
		"debug: false\n": false} {
		t.Run(y, func(t *testing.T) {
			out := outPath(t)
			file := filepath.Join(t.TempDir(), "record.yaml")
			testkit.Must(t, os.WriteFile(file, []byte(y), 0o600))
			inv, _ := serveCommand(t, recordArgs(b.Addr(), out, "--intent", "write", "--config", file)...)
			inv.stopped(t, 0)
			if _, err := os.Lstat(filepath.Join(out, record.DebugFile)); (err == nil) != want {
				t.Errorf("%q: a debug log is there: %v, want %v", y, err == nil, want)
			}
		})
	}
	for _, y := range []string{"debug: yes\n", "debug: bogus\n", "debug: \"\"\n"} {
		t.Run("refused "+y, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "record.yaml")
			testkit.Must(t, os.WriteFile(file, []byte(y), 0o600))
			refusedCommand(t, b, outPath(t), "--config", file)
		})
	}
}
