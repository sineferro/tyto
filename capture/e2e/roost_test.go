// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/roost"
)

// aRoost is a new roost, at a path that names the test, so a capture that recorded it would show.
func aRoost(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "roost-of-the-test")
	if err := roost.Init(dir); err != nil {
		t.Fatal(err)
	}
	return dir
}

// refusedFor holds when a command line exited code with an error naming why.
func refusedFor(t *testing.T, got ran, code int, why string) {
	t.Helper()
	if got.code != code || !strings.Contains(got.stderr, "tyto capture: ") || !strings.Contains(got.stderr, why) {
		t.Errorf("exit %d, stderr %q; want %d and the error %q", got.code, got.stderr, code, why)
	}
}

func TestRoostSetting(t *testing.T) {
	t.Run("a roost named, by flag or environment, is read, and nothing of it is recorded", func(t *testing.T) {
		withCredentials(t)
		dir := aRoost(t)
		for _, args := range [][]string{{"--roost", dir}, nil} {
			if args == nil {
				t.Setenv("TYTO_ROOST", dir)
			}
			out := filepath.Join(t.TempDir(), "out")
			got := command(t, cliArgs(t, "https://"+refusingAddr(t), "plat", append([]string{"--out", out}, args...)...)...)
			if got.code != 3 {
				t.Fatalf("%q: exited %d, want 3: the run went on to the unreachable target (stderr %q)", args, got.code,
					got.stderr)
			}
			j, err := capdir.ReadJournal(out)
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := j.Settings["roost"]; ok {
				t.Errorf("%q: the journal records the roost", args)
			}
			err = filepath.WalkDir(out, func(path string, d fs.DirEntry, err error) error {
				if err != nil || d.IsDir() {
					return err
				}
				data, err := os.ReadFile(path)
				if err == nil && bytes.Contains(data, []byte("roost-of-the-test")) {
					t.Errorf("%q: %s names the roost", args, path)
				}
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
		}
	})
	t.Run("a roost not there is a usage error, and one that is not a roost refused, naming nothing of it", func(t *testing.T) {
		withCredentials(t)
		b := serve(t, nil)
		out := filepath.Join(t.TempDir(), "out")
		absent := filepath.Join(t.TempDir(), "HUNTER2")
		got := command(t, cliArgs(t, "https://"+b.Addr(), "plat", "--out", out, "--roost", absent)...)
		refusedFor(t, got, 2, "--roost names no directory")
		unmarked := t.TempDir()
		if err := os.WriteFile(filepath.Join(unmarked, "roost.yaml"), []byte("HUNTER2: x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("TYTO_ROOST", unmarked)
		got2 := command(t, cliArgs(t, "https://"+b.Addr(), "plat", "--out", out)...)
		refusedFor(t, got2, 4, "--roost is refused: roost.yaml has an unknown version")
		if strings.Contains(got.stderr+got2.stderr, "HUNTER2") {
			t.Errorf("the refusals quote the roost: %q, %q", got.stderr, got2.stderr)
		}
		nothingReached(t, b, out)
	})
	t.Run("a resume may name a roost, which is read as on a first run", func(t *testing.T) {
		withCredentials(t)
		notCapture := t.TempDir()
		args := []string{"--resume", notCapture, "--target", "https://" + refusingAddr(t)}
		if got := command(t, append(args, "--roost", aRoost(t))...); got.code != 2 ||
			strings.Contains(got.stderr, "cannot be given with --resume") {
			t.Errorf("a resume naming a roost: exit %d, stderr %q; want the roost taken, the directory refused", got.code,
				got.stderr)
		}
		refusedFor(t, command(t, append(args, "--roost", filepath.Join(t.TempDir(), "absent"))...), 2,
			"--roost names no directory")
		refusedFor(t, command(t, append(args, "--note", "x")...), 2, "--note cannot be given with --resume")
	})
}
