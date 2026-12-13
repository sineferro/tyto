// SPDX-License-Identifier: BSD-3-Clause

//go:build !testhooks

package e2e_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sineferro/tyto/testing/testkit"
)

// fixedFromFile is whether this build lets a settings file set the limits that no flag and no key sets.
const fixedFromFile = false

// needFixed skips a test that sets the limits that no flag and no key sets, which only the test build allows.
func needFixed(t *testing.T) {
	t.Helper()
	t.Skip("the limits no flag and no key sets are the test build's to set")
}

// The release build takes no file's word for a limit that is no flag and no key.
func TestFixedSettingsAreRefusedFromTheFile(t *testing.T) {
	b := serveStub(t, script(), newDriven())
	for _, key := range []string{"max-auth-failures: 2\n", "drain: 5s\n"} {
		file := filepath.Join(t.TempDir(), "record.yaml")
		testkit.Must(t, os.WriteFile(file, []byte(key), 0o600))
		refusedCommand(t, b, outPath(t), "--config", file)
	}
}
