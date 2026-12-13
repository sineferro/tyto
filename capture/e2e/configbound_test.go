// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConfigFileBound(t *testing.T) {
	// sized is a settings file of n bytes: one setting, then a comment.
	sized := func(n int) string {
		const note = "note: from the file\n"
		return note + "#" + strings.Repeat("x", n-len(note)-2) + "\n"
	}
	t.Run("a settings file a byte past 1 MiB is a usage error and leaves no output", func(t *testing.T) {
		withCredentials(t)
		out := filepath.Join(t.TempDir(), "out")
		got := command(t, rawArgs(refusingAddr(t), out, "--config", writeConfig(t, sized(1<<20+1)))...)
		if got.code != 2 || !strings.Contains(got.stderr, "--config names no regular file of at most 1 MiB that can be read") {
			t.Errorf("exit %d, stderr %q; want 2 naming --config", got.code, got.stderr)
		}
		if _, err := os.Stat(out); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("the output directory: %v; want none", err)
		}
	})
}
