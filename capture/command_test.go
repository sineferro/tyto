// SPDX-License-Identifier: BSD-3-Clause

package capture_test

import (
	"io"
	"testing"

	"github.com/sineferro/tyto/capture"
	"github.com/sineferro/tyto/internal/exit"
)

// $USER is nearly always set, and is no account of the BMC's: a caller that names no program has neither it nor $PASSWORD
// read.
func TestCredentialsNeedAProgram(t *testing.T) {
	env := capture.Env{Stdout: io.Discard, Stderr: io.Discard, Getenv: func(name string) (string, bool) {
		t.Errorf("%s was read", name)
		return "someone", true
	}}
	err := capture.Main(t.Context(), env, map[string]string{"target": "https://127.0.0.1:1", "label": "plat",
		"raw": "true", "out": t.TempDir() + "/out"})
	if exit.Code(err) != int(exit.Internal) {
		t.Errorf("Main = %v, want it refused as internal", err)
	}
}
