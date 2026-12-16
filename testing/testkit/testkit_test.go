// SPDX-License-Identifier: BSD-3-Clause

package testkit

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const child = "TYTO_TEST_ISOLATED_CHILD"

// TestMain is the child too: it runs Isolated and prints the TYTO_ variables left.
func TestMain(m *testing.M) {
	if os.Getenv(child) != "" {
		os.Exit(Isolated(func() int {
			for _, kv := range os.Environ() {
				if strings.HasPrefix(kv, "TYTO_") {
					os.Stdout.WriteString(kv + "\n")
				}
			}
			return 0
		}))
	}
	os.Exit(m.Run())
}

func TestIsolatedStripsTytoVariables(t *testing.T) {
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), child+"=1", "TYTO_ROOST=x", "TYTO_USER=u", "TYTO_TESTX=x", "TYTO_TEST_KEPT=y", "OTHER=z")
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Fields(string(out))
	slices.Sort(got)
	if want := []string{child + "=1", "TYTO_TEST_KEPT=y"}; !slices.Equal(got, want) {
		t.Errorf("TYTO_ variables left %q, want %q", got, want)
	}
}

func TestOpenFiles(t *testing.T) {
	t.Run("a file is among them while it is open, and not once it is closed", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "held")
		f, err := os.Create(path)
		Must(t, err)
		// The kernel names a file by its resolved path, and TMPDIR may lead through a link.
		path, err = filepath.EvalSymlinks(path)
		Must(t, err)
		held := func() bool { return slices.Contains(slices.Collect(maps.Values(OpenFiles(t))), path) }
		if !held() {
			t.Errorf("%s is open and not among the open files", path)
		}
		Must(t, f.Close())
		if held() {
			t.Errorf("%s is closed and among the open files", path)
		}
	})
}
