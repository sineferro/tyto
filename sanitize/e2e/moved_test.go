// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/sanitize"
)

const malformedLine = "tyto capture sanitize: a flag or an argument is unknown or malformed: see tyto capture sanitize --help\n"

// moved are the settings of the file alone, each with a value the file may give.
var moved = []struct{ name, value string }{
	{"denylist", "deny.txt"}, {"waivers", "waivers.txt"}, {"keep-logs", "true"}, {"replace-oui", "true"},
	{"time-shift", "1h"}, {"drop-etags", "true"}, {"max-input", strconv.FormatInt(5<<30, 10)},
	{"max-body", strconv.FormatInt(128<<20, 10)},
}

func TestMovedFlagsAreRefused(t *testing.T) {
	in, _ := slimBuild(t)
	key := keyFile(t, testKey)
	dir := t.TempDir()
	for _, f := range moved {
		t.Run(f.name, func(t *testing.T) {
			out := filepath.Join(dir, f.name)
			var stdout, stderr strings.Builder
			args := []string{"--in", in, "--out", out, "--key", key, "--" + f.name + "=" + f.value}
			if err := invoked(sanitize.Env{Stdout: &stdout, Stderr: &stderr}, args...); exit.Code(err) != 2 ||
				stderr.String() != malformedLine || !absent(t, out) {
				t.Errorf("--%s: exit %d, stderr %q; want 2, %q and no output", f.name, exit.Code(err), stderr.String(),
					malformedLine)
			}
		})
	}
	t.Run("the line without them runs", func(t *testing.T) {
		out := filepath.Join(dir, "control")
		if r := runCommand(t, "--in", in, "--out", out, "--key", key); r.code != 0 && r.code != 1 {
			t.Errorf("exit %d, want 0 or 1 (stderr %q)", r.code, r.stderr)
		}
	})
}
