// SPDX-License-Identifier: BSD-3-Clause

package command

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/sineferro/roost/program/exit"
	"github.com/sineferro/tyto/emulated"
)

// fwRun runs tyto with args and gives its exit and both streams.
func fwRun(args ...string) (int, string, string) {
	var out, errs bytes.Buffer
	code := Run(context.Background(), args, nil, strings.NewReader(""), &out, &errs)
	return code, out.String(), errs.String()
}

// probeArgs is a directory, a small image in it, and the arguments that probe the image.
func probeArgs(t *testing.T) (dir, image string, base []string) {
	t.Helper()
	dir = t.TempDir()
	image = filepath.Join(dir, "image")
	if err := os.WriteFile(image, bytes.Repeat([]byte{1}, 4096), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir, image, []string{"fw", "probe", "--machine", "ast2600-evb", "--image", image, "--no-sandbox"}
}

// playedProbes tests the command around runs that are played, which only the tagged build can do.
var playedProbes func(t *testing.T, base []string)

func TestProbeCommand(t *testing.T) {
	dir, image, base := probeArgs(t)
	missing := []string{"--emulator", filepath.Join(dir, "no-qemu")}
	t.Run("T-EMUC-094", func(t *testing.T) {
		t.Run("an emulator that is missing exits 1 with the report and file written", func(t *testing.T) {
			out := filepath.Join(shortDir(t), "out")
			code, stdout, stderr := fwRun(append(append(base, missing...), "--out", out)...)
			if code != 1 || !strings.Contains(stdout, "qemu     did not start") || !strings.Contains(stdout, "kind: Emulation") {
				t.Fatalf("exit %d\n%s\n%s", code, stdout, stderr)
			}
			for name, want := range map[string]string{"report.txt": "furthest stage: qemu", "emulation.yaml": "kind: Emulation",
				"console.log": ""} {
				if b, err := os.ReadFile(filepath.Join(out, name)); err != nil || !strings.Contains(string(b), want) {
					t.Errorf("%s: %q, %v", name, b, err)
				}
			}
			if left, err := filepath.Glob(filepath.Join(out, "probe-run-*")); err != nil || len(left) != 0 {
				t.Errorf("left %v", left)
			}
			t.Run("and a second run into the same directory is refused, what is there unchanged", func(t *testing.T) {
				before, _ := os.ReadFile(filepath.Join(out, "report.txt"))
				code, _, stderr := fwRun(append(append(base, missing...), "--out", out)...)
				after, _ := os.ReadFile(filepath.Join(out, "report.txt"))
				if code != 2 || !strings.Contains(stderr, "--out") || !bytes.Equal(before, after) {
					t.Errorf("exit %d: %s", code, stderr)
				}
			})
		})
		t.Run("an --out too long for the run's socket exits 2 and says so", func(t *testing.T) {
			out := filepath.Join(shortDir(t), strings.Repeat("o", 100))
			code, _, stderr := fwRun(append(append(base, missing...), "--out", out)...)
			if code != 2 || !strings.Contains(stderr, "unix socket") || !strings.Contains(stderr, "short") {
				t.Errorf("exit %d: %s", code, stderr)
			}
		})
		for _, c := range []struct {
			name, says string
			args       []string
		}{
			{"a flag it has not", "unknown", []string{"--nope"}},
			{"an argument", "unknown", []string{"extra"}},
			{"a bound that is no duration", "unknown", []string{"--within", "soon"}},
			{"a bound over 30 minutes", "--within is above 0 and at most 30m", []string{"--within", "1h"}},
			{"a sandbox flag that is neither", "true or false", []string{"--no-sandbox=maybe"}},
			{"a memory of nothing", "--memory", []string{"--memory", "0"}},
			{"a memory that is no size", "--memory", []string{"--memory", "much"}},
			{"an emulation file that is not there", "--emulation", []string{"--emulation", filepath.Join(dir, "none.yaml")}},
			{"an emulation file that is none", "--emulation", []string{"--emulation", image}},
			{"an image that is not there", "image", []string{"--image", filepath.Join(dir, "none")}},
			{"an emulation file of a chip that is not played", "--emulation: /recipes/0/i2c/0/chip: a clock chip that tyto",
				[]string{"--emulation", unplayed(t)}},
			{"an emulation file over its bound", "--emulation", []string{"--emulation", overBound(t)}},
			{"an emulation file that is a pipe", "--emulation", []string{"--emulation", pipe(t)}},
		} {
			t.Run(c.name+" exits 2", func(t *testing.T) {
				code, _, stderr := fwRun(append(append(base, missing...), c.args...)...)
				if code != 2 || !strings.Contains(stderr, c.says) || strings.Contains(stderr, "unix socket") {
					t.Errorf("exit %d: %s", code, stderr)
				}
			})
		}
		for _, c := range []struct {
			name string
			args []string
		}{{"no machine", []string{"fw", "probe", "--image", image}}, {"no image", []string{"fw", "probe", "--machine", "x"}}} {
			t.Run(c.name+" exits 2", func(t *testing.T) {
				if code, _, stderr := fwRun(c.args...); code != 2 || !strings.Contains(stderr, "required") {
					t.Errorf("exit %d: %s", code, stderr)
				}
			})
		}
		t.Run("a run that is refused leaves no console file behind", func(t *testing.T) {
			out := shortDir(t)
			fwRun(append(base, "--out", out, "--image", filepath.Join(dir, "none"))...)
			if left, err := os.ReadDir(out); err != nil || len(left) != 0 {
				t.Errorf("%d entries are left, %v", len(left), err)
			}
		})
		t.Run("what the caller gave is a usage error, and anything else internal", func(t *testing.T) {
			for _, err := range []error{emulated.ErrImage, emulated.ErrImageSize, emulated.ErrWriteBound, emulated.ErrSettings,
				emulated.ErrDirectory, emulated.ErrSocketPath, emulated.ErrStorage, emulated.ErrInUse, emulated.ErrDefaults,
				emulated.ErrVersion, emulated.ErrNoADC} {
				if code := exit.Code(probeFailed(err)); code != 2 {
					t.Errorf("%v: exit %d", err, code)
				}
			}
			if code := exit.Code(probeFailed(errors.New("x"))); code != 5 {
				t.Errorf("exit %d", code)
			}
		})
		t.Run("a short path is asked for only where a socket's path was too long, and a full disk is named", func(t *testing.T) {
			hints := map[error]string{emulated.ErrSocketPath: "short path", emulated.ErrStorage: "temporary directory full?"}
			for err, want := range hints {
				if got := probeFailed(err).Error(); !strings.Contains(got, want) {
					t.Errorf("%v: %q", err, got)
				}
			}
			for _, err := range []error{emulated.ErrDirectory, emulated.ErrStorage} {
				if got := probeFailed(err).Error(); strings.Contains(got, "short path") {
					t.Errorf("%v: %q", err, got)
				}
			}
		})
		t.Run("off Linux a sandboxed run is refused with the flag that allows it", func(t *testing.T) {
			for _, goos := range []string{"darwin", "freebsd"} {
				err := probeSandbox(goos, false)
				if err == nil || exit.Code(err) != 2 || !strings.Contains(err.Error(), "--no-sandbox") {
					t.Errorf("%s: %v", goos, err)
				}
			}
			if err := errors.Join(probeSandbox("darwin", true), probeSandbox("linux", false)); err != nil {
				t.Errorf("refused: %v", err)
			}
		})
		if playedProbes != nil {
			playedProbes(t, base)
		}
	})
}

// unplayed is an emulation file whose board has a chip that tyto does not play.
func unplayed(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "unplayed.yaml")
	if err := os.WriteFile(path, []byte("apiVersion: roost/v1\nkind: Emulation\nrecipes:\n  - machine: {type: m}\n"+
		"    storage: [{as: flash, size: 1MiB}]\n    network: [{port: eth0, serves: true}]\n"+
		"    i2c: [{bus: b, address: 0x51, kind: clock, chip: ds1338}]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// overBound is an emulation file that is valid up to the size one may have, and longer than it.
func overBound(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "over.yaml")
	text := "apiVersion: roost/v1\nkind: Emulation\nrecipes:\n  - {machine: {type: a}, storage: [{as: flash, size: 32KiB}], " +
		"network: [{port: eth0, serves: true}]}\n" + strings.Repeat("#", 1<<20)
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func pipe(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "pipe")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// shortDir is a directory for an --out of a real run, whose forward is a socket below it.
func shortDir(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("", "fw")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	return d
}
