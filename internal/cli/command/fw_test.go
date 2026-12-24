// SPDX-License-Identifier: BSD-3-Clause

package command

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sineferro/tyto/emulated"
	"github.com/sineferro/tyto/emulated/probe"
	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/internal/qemu/qemutest"
)

// fwRun runs tyto with args and gives its exit and both streams.
func fwRun(args ...string) (int, string, string) {
	var out, errs bytes.Buffer
	code := Run(context.Background(), args, nil, strings.NewReader(""), &out, &errs)
	return code, out.String(), errs.String()
}

func TestProbeCommand(t *testing.T) {
	dir := t.TempDir()
	image := filepath.Join(dir, "image")
	if err := os.WriteFile(image, bytes.Repeat([]byte{1}, 4096), 0o600); err != nil {
		t.Fatal(err)
	}
	base := []string{"fw", "probe", "--machine", "ast2600-evb", "--image", image, "--no-sandbox"}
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
			{"a bound over 30 minutes", "bound", []string{"--within", "1h"}},
			{"a sandbox flag that is neither", "true or false", []string{"--no-sandbox=maybe"}},
			{"a memory of nothing", "--memory", []string{"--memory", "0"}},
			{"a memory that is no size", "--memory", []string{"--memory", "much"}},
			{"an emulation file that is not there", "--emulation", []string{"--emulation", filepath.Join(dir, "none.yaml")}},
			{"an emulation file that is none", "--emulation", []string{"--emulation", image}},
			{"an image that is not there", "image", []string{"--image", filepath.Join(dir, "none")}},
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
		t.Run("a service root that answered exits 0, and one that did not, or an interrupted run, 1", func(t *testing.T) {
			answered := &probe.Report{Reached: []probe.Reached{{Stage: probe.StageRedfish}}}
			silent := &probe.Report{Reached: []probe.Reached{{Stage: probe.StageLogin}}}
			stopped := &probe.Report{Reached: answered.Reached, Interrupted: true}
			if code := exit.Code(probeExit(answered)); code != 0 {
				t.Errorf("answered: exit %d", code)
			}
			if code := exit.Code(probeExit(silent)); code != 1 {
				t.Errorf("not answered: exit %d", code)
			}
			if err := probeExit(stopped); exit.Code(err) != 1 || !strings.Contains(err.Error(), "interrupted") {
				t.Errorf("interrupted: %v", err)
			}
		})
		answered := []probe.Reached{{Stage: probe.StageRedfish}}
		t.Run("a run that answered exits 0 and leaves its three files in --out", func(t *testing.T) {
			out := filepath.Join(shortDir(t), "out")
			fakeProbe(t, func(cfg probe.Config) *probe.Report {
				if cfg.Dir != out {
					t.Errorf("run in %q", cfg.Dir)
				}
				_, _ = cfg.Console.Write([]byte("console text"))
				if !cfg.NoSandbox {
					t.Error("--no-sandbox is not passed on")
				}
				return &probe.Report{Reached: answered, End: probe.StageRedfish}
			})
			code, stdout, stderr := fwRun(append(base, "--out", out)...)
			if code != 0 || !strings.Contains(stdout, "furthest stage: redfish\nstage at the end: redfish\n") {
				t.Fatalf("exit %d\n%s\n%s", code, stdout, stderr)
			}
			for name, want := range map[string]string{"report.txt": "console: " + filepath.Join(out, "console.log"),
				"emulation.yaml": "kind: Emulation", "console.log": "console text"} {
				if b, err := os.ReadFile(filepath.Join(out, name)); err != nil || !strings.Contains(string(b), want) {
					t.Errorf("%s: %q, %v", name, b, err)
				}
			}
			b, err := os.ReadFile(filepath.Join(out, "report.txt"))
			if err != nil || strings.Contains(string(b), "last messages") {
				t.Errorf("report.txt: %q, %v", b, err)
			}
		})
		t.Run("an --out that is there, or whose parents are not, is taken", func(t *testing.T) {
			fakeProbe(t, func(probe.Config) *probe.Report { return &probe.Report{Reached: answered} })
			for _, out := range []string{shortDir(t), filepath.Join(shortDir(t), "a", "b")} {
				if code, _, stderr := fwRun(append(base, "--out", out)...); code != 0 {
					t.Errorf("%s: exit %d: %s", out, code, stderr)
				}
			}
		})
		t.Run("an --out that holds a report or an emulation file alone is refused before the run", func(t *testing.T) {
			fakeProbe(t, func(probe.Config) *probe.Report {
				t.Error("the probe ran")
				return &probe.Report{}
			})
			for _, name := range []string{"report.txt", "emulation.yaml"} {
				out := shortDir(t)
				if err := os.WriteFile(filepath.Join(out, name), nil, 0o600); err != nil {
					t.Fatal(err)
				}
				if code, _, stderr := fwRun(append(base, "--out", out)...); code != 2 || !strings.Contains(stderr, "already") {
					t.Errorf("%s: exit %d: %s", name, code, stderr)
				}
			}
		})
		t.Run("a run that is refused leaves no console file behind", func(t *testing.T) {
			out := shortDir(t)
			fwRun(append(base, "--out", out, "--image", filepath.Join(dir, "none"))...)
			if left, err := os.ReadDir(out); err != nil || len(left) != 0 {
				t.Errorf("%d entries are left, %v", len(left), err)
			}
		})
		t.Run("the run has the recipe of the emulation file, the first of those by level", func(t *testing.T) {
			const recipe = "  - {levels: [%q], machine: {type: %s}, storage: [{as: flash, size: 32KiB}], " +
				"network: [{port: eth0, serves: true}]}\n"
			path := filepath.Join(t.TempDir(), "e.yaml")
			text := "apiVersion: tyto/v1\nkind: Emulation\nrecipes:\n" + fmt.Sprintf(recipe, "1", "first") +
				fmt.Sprintf(recipe, "2", "second")
			if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
			var got string
			fakeProbe(t, func(cfg probe.Config) *probe.Report {
				if cfg.Recipe != nil {
					got = cfg.Recipe.Machine.Type
				}
				return &probe.Report{Reached: answered}
			})
			if code, _, stderr := fwRun(append(base, "--emulation", path)...); code != 0 || got != "first" {
				t.Errorf("exit %d, the recipe of %q: %s", code, got, stderr)
			}
		})
		t.Run("a signal to end or hang up stops the run as an interrupt does", func(t *testing.T) {
			was := probeRun
			t.Cleanup(func() { probeRun = was })
			for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGHUP} {
				probeRun = func(ctx context.Context, _ probe.Config) (*probe.Report, error) {
					if err := syscall.Kill(os.Getpid(), sig); err != nil {
						return nil, err
					}
					select {
					case <-ctx.Done():
					case <-time.After(qemutest.Failsafe):
						t.Errorf("%v did not stop the run", sig)
					}
					return &probe.Report{Reached: answered, Interrupted: ctx.Err() != nil}, nil
				}
				if code, _, stderr := fwRun(base...); code != 1 || !strings.Contains(stderr, "interrupted") {
					t.Errorf("%v: exit %d: %s", sig, code, stderr)
				}
			}
		})
		t.Run("a file of --out made during the run is kept, and the run exits 1 with the report printed", func(t *testing.T) {
			out := filepath.Join(shortDir(t), "out")
			fakeProbe(t, func(probe.Config) *probe.Report {
				if err := os.WriteFile(filepath.Join(out, "report.txt"), []byte("mine"), 0o600); err != nil {
					t.Error(err)
				}
				return &probe.Report{Reached: answered, End: probe.StageRedfish}
			})
			code, stdout, stderr := fwRun(append(base, "--out", out)...)
			if code != 1 || !strings.Contains(stdout, "furthest stage: redfish") || !strings.Contains(stderr, "--out") {
				t.Errorf("exit %d\n%s\n%s", code, stdout, stderr)
			}
			if b, err := os.ReadFile(filepath.Join(out, "report.txt")); err != nil || string(b) != "mine" {
				t.Errorf("report.txt: %q, %v", b, err)
			}
		})
		t.Run("an interrupted run exits 1 with its word", func(t *testing.T) {
			fakeProbe(t, func(probe.Config) *probe.Report {
				return &probe.Report{Reached: answered, End: probe.StageRedfish, Stopped: "interrupted", Interrupted: true}
			})
			if code, stdout, stderr := fwRun(base...); code != 1 || !strings.Contains(stderr, "interrupted") ||
				!strings.Contains(stdout, "stopped: interrupted") {
				t.Errorf("exit %d\n%s\n%s", code, stdout, stderr)
			}
		})
		t.Run("the emulator's last words follow the report in --out, and are not printed with it", func(t *testing.T) {
			out := filepath.Join(shortDir(t), "out")
			fakeProbe(t, func(probe.Config) *probe.Report {
				return &probe.Report{Reached: []probe.Reached{{Stage: probe.StageKernel}}, Emulator: []byte("qemu: an abort\n")}
			})
			code, stdout, _ := fwRun(append(base, "--out", out)...)
			b, err := os.ReadFile(filepath.Join(out, "report.txt"))
			if code != 1 || err != nil || !strings.Contains(string(b), "the emulator's last messages:\nqemu: an abort\n") ||
				strings.Contains(stdout, "an abort") {
				t.Errorf("exit %d, report.txt %q, %v\n%s", code, b, err, stdout)
			}
		})
		t.Run("what the caller gave is a usage error, and anything else internal", func(t *testing.T) {
			for _, err := range []error{emulated.ErrImage, emulated.ErrImageSize, emulated.ErrWriteBound, emulated.ErrSettings,
				emulated.ErrDirectory, emulated.ErrSocketPath, emulated.ErrStorage, emulated.ErrInUse, emulated.ErrDefaults,
				emulated.ErrVersion} {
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
	})
}

// overBound is an emulation file that is valid up to the size one may have, and longer than it.
func overBound(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "over.yaml")
	text := "apiVersion: tyto/v1\nkind: Emulation\nrecipes:\n  - {machine: {type: a}, storage: [{as: flash, size: 32KiB}], " +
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

// fakeProbe has the command run do in place of a probe.
func fakeProbe(t *testing.T, do func(probe.Config) *probe.Report) {
	t.Helper()
	was := probeRun
	t.Cleanup(func() { probeRun = was })
	probeRun = func(_ context.Context, cfg probe.Config) (*probe.Report, error) { return do(cfg), nil }
}
