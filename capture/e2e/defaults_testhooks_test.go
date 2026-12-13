// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import "testing"

// The hooks build lets the file set them, so a test can have a run with no back-off.
func TestFixedSettingsFromTheFile(t *testing.T) {
	for _, f := range fixed {
		t.Run(f.name, func(t *testing.T) {
			if j := journaled(t, "--config", writeConfig(t, f.name+": "+f.value+"\n")); j[f.name] != f.value {
				t.Errorf("the journal records %s %q, want %q", f.name, j[f.name], f.value)
			}
		})
	}
}
