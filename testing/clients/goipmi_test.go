// SPDX-License-Identifier: BSD-3-Clause

package clients_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sineferro/tyto/testing/gopin"
)

// TestGoIPMI runs the tests of the module that holds internal/ipmi to go-ipmi, in place, since they read this one. They
// are skipped where their modules cannot be fetched, which only their build needs.
//
// The module replaces this one by the tree, so a bump of a dependency here asks it for newer indirect versions. Go runs
// on a copy of its go.mod and go.sum and may raise those, leaving the tree as it is; go-ipmi itself stays at the version
// the module pins.
func TestGoIPMI(t *testing.T) {
	modfile := filepath.Join(t.TempDir(), "go.mod")
	for _, name := range []string{"go.mod", "go.sum"} {
		data, err := os.ReadFile(filepath.Join("goipmi", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(filepath.Dir(modfile), name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	run := func(name string, args ...string) ([]byte, error) {
		cmd := exec.CommandContext(t.Context(), "go", append([]string{name}, args...)...)
		cmd.Dir = "goipmi"
		cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=-mod=mod", "GOTOOLCHAIN=local")
		out, err := cmd.Output()
		var failed *exec.ExitError
		if errors.As(err, &failed) {
			return nil, fmt.Errorf("go %s: %w\n%s%s", name, err, out, failed.Stderr)
		}
		return out, err
	}
	const module = "github.com/bougou/go-ipmi"
	// go mod edit reads the file and resolves nothing, so it needs no network.
	edited, err := run("mod", "edit", "-json", "-modfile="+modfile)
	if err != nil {
		t.Fatal(err)
	}
	var pin struct {
		Require []struct{ Path, Version string }
	}
	if err := json.Unmarshal(edited, &pin); err != nil {
		t.Fatal(err)
	}
	var pinned string
	for _, r := range pin.Require {
		if r.Path == module {
			pinned = r.Version
		}
	}
	if pinned == "" {
		t.Fatalf("goipmi/go.mod does not require %s", module)
	}
	if _, err := run("test", "-modfile="+modfile, "-c", "-o", filepath.Join(t.TempDir(), "goipmi.test"), "."); err != nil {
		if gopin.Unreachable(err) {
			t.Skipf("the pinned go-ipmi cannot be fetched: %v", err)
		}
		t.Fatal(err)
	}
	listed, err := run("list", "-modfile="+modfile, "-m", "-f", "{{.Version}}", module)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(listed)); got != pinned {
		t.Fatalf("go-ipmi moved from the pin %s to %s", pinned, got)
	}
	if _, err := run("test", "-modfile="+modfile, "-count=1", "."); err != nil {
		t.Error(err)
	}
}
