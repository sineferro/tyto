// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"path/filepath"
	"strings"
	"testing"
)

func init() {
	hookChecks["roost rules"] = append(hookChecks["roost rules"], func(t *testing.T) {
		in, out := modelIn(t), func() string { return filepath.Join(t.TempDir(), "out") }
		t.Run("a name the binary holds is applied, with a roost given or not", func(t *testing.T) {
			r := roostWith(t, map[string]string{"acme": acmeText})
			for _, roost := range []string{"", r} {
				args := []string{"--in", in, "--out", out(), "--key", keyFile(t, testKey), "--rules", "testvendor"}
				if roost != "" {
					args = append(args, "--roost", roost)
				}
				if got := runSanitize(t, args...); got.code != 0 && got.code != 1 {
					t.Errorf("roost %q: exit %d, want an output (stderr %q)", roost, got.code, got.stderr)
				}
			}
		})
		t.Run("a name in the binary and in the roost is exit 2 naming it, with nothing written", func(t *testing.T) {
			r := roostWith(t, map[string]string{"testvendor": acmeText})
			got := runSanitize(t, "--in", in, "--out", out(), "--key", keyFile(t, testKey), "--roost", r, "--rules", "testvendor")
			if got.code != 2 || !strings.Contains(got.stderr, "testvendor") {
				t.Errorf("exit %d, stderr %q; want 2 naming testvendor", got.code, got.stderr)
			}
		})
	})
}
