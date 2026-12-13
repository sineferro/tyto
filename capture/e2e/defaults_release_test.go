// SPDX-License-Identifier: BSD-3-Clause

//go:build !testhooks

package e2e_test

import (
	"path/filepath"
	"testing"
)

// The release build takes no file's word for a setting that is no flag and no key: each is refused, and the journal
// records the default.
func TestFixedSettingsAreTheDefaults(t *testing.T) {
	withCredentials(t)
	b := serve(t, nil)
	for i, f := range fixed {
		out := filepath.Join(t.TempDir(), "out")
		got := command(t, rawArgs(b.Addr(), out, "--config", writeConfig(t, f.name+": "+f.value+"\n"))...)
		if got.code != 2 || len(b.Log()) != 0 {
			t.Errorf("%d %s: exit %d, %d requests sent; want 2 and none (stderr %q)", i, f.name, got.code, len(b.Log()),
				got.stderr)
		}
	}
	j := journaled(t)
	for name, want := range map[string]string{"backoff-base": "5s", "backoff-cap": "5m0s", "retries": "3", "error-run": "5",
		"relogin-window": "1m0s", "latency-factor": "1", "health-fails": "3", "max-unhealthy": "10m0s",
		"probe-timeout": "4m30s", "pass2-changes": "10000"} {
		if j[name] != want {
			t.Errorf("the journal records %s %q, want %q", name, j[name], want)
		}
	}
}
