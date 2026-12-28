// SPDX-License-Identifier: BSD-3-Clause

package local_test

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sineferro/tyto/testing/local"
)

// added are the files of tyto's test roost, and the directories of them, that roost's has not.
var added = []string{
	"machines/card.yaml",
	"platforms/card",
	"scenarios/card-boot.yaml",
	"scenarios/card-mode.yaml",
	"scenarios/fault-links.yaml",
	"scenarios/os-install.yaml",
	"scenarios/other-controller.yaml",
	"scenarios/other-numbers.yaml",
	"scenarios/port-link.yaml",
	"scenarios/secure-boot.yaml",
	"scenarios/stored-list.yaml",
	"scenarios/update-restarts.yaml",
}

// The rest of tyto's test roost is a copy of roost's, so that a clone holds one that is whole. The release that go.mod requires
// is the one to match: in a workspace, a change of roost's that is not released is no fault here.
func TestRoostIsRoosts(t *testing.T) {
	// go test sees no file that another program reads, so this has it run the test again for another release.
	for _, f := range []string{"go.mod", "go.sum"} {
		if _, err := os.ReadFile(filepath.Join("..", "..", f)); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.CommandContext(t.Context(), "go", "mod", "download", "-json", "github.com/sineferro/roost")
	cmd.Env = append(os.Environ(), "GOWORK=off")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go mod download: %v\n%s", err, out)
	}
	var module struct{ Dir string }
	if err := json.Unmarshal(out, &module); err != nil {
		t.Fatal(err)
	}

	mockup := filepath.Join("testing", "testdata", "dmtf")
	if theirs, ours := files(t, filepath.Join(module.Dir, mockup)), files(t, filepath.Join("..", "..", mockup)); len(ours) == 0 ||
		!maps.EqualFunc(theirs, ours, bytes.Equal) {
		t.Error("the DMTF mockup is not as roost's: change it there, and take the release")
	}
	theirs, ours := files(t, filepath.Join(module.Dir, "testing", "roost")), files(t, local.TestRoostDir())
	for name, body := range theirs {
		if got, ok := ours[name]; !ok {
			t.Errorf("%s is in roost's test roost and not in tyto's", name)
		} else if !bytes.Equal(got, body) {
			t.Errorf("%s is not as in roost's test roost: change it there, and take the release", name)
		}
	}
	for name := range ours {
		if _, ok := theirs[name]; !ok && !within(added, name) {
			t.Errorf("%s is not in roost's test roost: remove it, or list it as tyto's own", name)
		}
	}
	for _, a := range added {
		if holds(theirs, a) || !holds(ours, a) {
			t.Errorf("%s is listed as tyto's own, and roost has it or tyto has not", a)
		}
	}
}

// files are the files below dir by their paths in it.
func files(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	tree, out := os.DirFS(dir), map[string][]byte{}
	if err := fs.WalkDir(tree, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		out[name], err = fs.ReadFile(tree, name)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func within(entries []string, name string) bool {
	for _, e := range entries {
		if name == e || strings.HasPrefix(name, e+"/") {
			return true
		}
	}
	return false
}

func holds(files map[string][]byte, entry string) bool {
	for name := range files {
		if within([]string{entry}, name) {
			return true
		}
	}
	return false
}
