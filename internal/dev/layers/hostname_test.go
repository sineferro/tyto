// SPDX-License-Identifier: BSD-3-Clause

package layers

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// unwalked are the top-level directories that hold no package of the module.
var unwalked = []string{"captures", "docs", ".git"}

// kept returns the directories of the work tree at root that hold a file git tracks or would take, which leaves out every
// directory git ignores: raw data can sit at any ignored path. It is nil where root is no work tree, and then all are kept.
func kept(root string) (map[string]bool, error) {
	cmd := exec.Command("git", "-C", root, "ls-files", "-z", "--cached", "--others", "--exclude-standard")
	out, err := cmd.Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	dirs := map[string]bool{".": true}
	for _, f := range strings.Split(string(out), "\x00") {
		for d := path.Dir(f); !dirs[d]; d = path.Dir(d) {
			dirs[d] = true
		}
	}
	return dirs, nil
}

// skipped reports whether the walk from root leaves the directory dir out.
func skipped(root, dir string, keep map[string]bool) bool {
	rel, _ := filepath.Rel(root, dir)
	name := filepath.Base(dir)
	return dir != root && (slices.Contains(unwalked, name) && filepath.Dir(dir) == root || name == "testdata" ||
		strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") || keep != nil && !keep[filepath.ToSlash(rel)])
}

// goFiles calls visit with every Go file of the module at root that the walk reaches, and the module-relative directory it is
// in, which is "" for the module root.
func goFiles(root string, visit func(file, dir string) error) error {
	keep, err := kept(root)
	if err != nil {
		return err
	}
	return filepath.WalkDir(root, func(file string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if skipped(root, file, keep) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(file, ".go") {
			return nil
		}
		rel, _ := filepath.Rel(root, filepath.Dir(file))
		return visit(file, strings.TrimPrefix(filepath.ToSlash(rel), "."))
	})
}

// hostName names the rule a file breaks by holding the name of the program that runs a host, in any case, or "" when it
// breaks none: only the package that runs one, and what composes a node, know it.
func hostName(from string, src []byte) string {
	barred := within(from, "controller") || within(from, "view") || within(from, "operator") ||
		within(from, "machine") && !within(from, "machine/vm")
	if barred && strings.Contains(strings.ToLower(string(src)), "qemu") {
		return "only its own package knows it by name"
	}
	return ""
}

// namesHost lists the Go files under root that hold the name where hostName bars it, and the packages it read.
func namesHost(root string) (broken, read []string, err error) {
	err = goFiles(root, func(file, dir string) error {
		src, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		read = append(read, dir)
		if rule := hostName(dir, src); rule != "" {
			broken = append(broken, file+" names the host's virtual machine: "+rule)
		}
		return nil
	})
	return broken, read, err
}

// What the layers may import is .golangci.yml's to say. A comment that names the program is no import, so this reads the text.
func TestHostIsNamedByItsPackageAlone(t *testing.T) {
	broken, read, err := namesHost("../../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range broken {
		t.Error(b)
	}
	for _, layer := range []string{"machine", "controller", "view/https", "view/ipmi", "operator"} {
		if !slices.Contains(read, layer) {
			t.Errorf("package %s was not found, so its text went unchecked", layer)
		}
	}
}

func TestHostNameRule(t *testing.T) {
	t.Run("T-HOST-005", func(t *testing.T) {
		for _, c := range []struct {
			from, text string
			broken     bool
		}{
			{"machine/vm", "qemu-system", false},
			{"machine/vm/efivars", "QEMU", false},
			{"node", "QEMU", false},
			{"machine", "qemu", true},
			{"machine/backend", "QEMU", true},
			{"machine/vmx", "QEMU", true},
			{"controller", "Qemu", true},
			{"view/ipmi", "qemu", true},
			{"operator", "QEMU", true},
			{"operator", "a virtual machine", false},
		} {
			if rule := hostName(c.from, []byte("package p\n\n// "+c.text+"\n")); (rule != "") != c.broken {
				t.Errorf("%s with text %q breaks %q, want broken %v", c.from, c.text, rule, c.broken)
			}
		}
	})
}

// The walk leaves out a directory git ignores, since raw data can sit at any ignored path, and reads the rest of the tree.
func TestIgnoredIsNotRead(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	root := t.TempDir()
	if out, err := exec.Command("git", "-C", root, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	for _, dir := range []string{"raw/machine", "machine"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, dir, "p.go"), []byte("package p // qemu\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("/raw/\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	broken, read, err := namesHost(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(broken) != 1 || !slices.Equal(read, []string{"machine"}) {
		t.Errorf("the walk read %v and reported %v; want the tracked package alone", read, broken)
	}
}
