// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package command

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sineferro/roost/program/exit"
	"github.com/sineferro/tyto/emulated/probe"
	"github.com/sineferro/tyto/internal/qemu/qemutest"
)

func init() { playedProbes = probesPlayed }

// heeded has the process no longer ignore a hangup, as it does where the tests run under nohup: a Notify undoes an Ignore for
// good.
func heeded() {
	c := make(chan os.Signal, 1)
	signal.Notify(c, syscall.SIGHUP)
	signal.Stop(c)
}

func probesPlayed(t *testing.T, base []string) {
	t.Run("a service root that answered exits 0, and one that did not, or an interrupted run, 1", func(t *testing.T) {
		answered, silent := probe.ReportAt(probe.StageRedfish, "", nil), probe.ReportAt(probe.StageLogin, "", nil)
		stopped := probe.ReportAt(probe.StageRedfish, "", nil)
		stopped.Interrupted = true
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
	answered := probe.ReportAt(probe.StageRedfish, "", nil)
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
			return answered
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
		fakeProbe(t, func(probe.Config) *probe.Report { return answered })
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
	t.Run("the run has the recipe of the emulation file, the first of those by level", func(t *testing.T) {
		const recipe = "  - {levels: [%q], machine: {type: %s}, storage: [{as: flash, size: 32KiB}], " +
			"network: [{port: eth0, serves: true}]}\n"
		path := filepath.Join(t.TempDir(), "e.yaml")
		text := "apiVersion: roost/v1\nkind: Emulation\nrecipes:\n" + fmt.Sprintf(recipe, "1", "first") +
			fmt.Sprintf(recipe, "2", "second")
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		var got string
		fakeProbe(t, func(cfg probe.Config) *probe.Report {
			if cfg.Recipe != nil {
				got = cfg.Recipe.Machine.Type
			}
			return answered
		})
		if code, _, stderr := fwRun(append(base, "--emulation", path)...); code != 0 || got != "first" {
			t.Errorf("exit %d, the recipe of %q: %s", code, got, stderr)
		}
	})
	t.Run("a signal to end or hang up stops the run as an interrupt does", func(t *testing.T) {
		was := probeRun
		t.Cleanup(func() { probeRun = was })
		heeded()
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
				r := probe.ReportAt(probe.StageRedfish, "", nil)
				r.Interrupted = ctx.Err() != nil
				return r, nil
			}
			if code, _, stderr := fwRun(base...); code != 1 || !strings.Contains(stderr, "interrupted") {
				t.Errorf("%v: exit %d: %s", sig, code, stderr)
			}
		}
	})
	t.Run("a hangup is left ignored where the run was started so, as nohup does", func(t *testing.T) {
		signal.Ignore(syscall.SIGHUP)
		t.Cleanup(heeded)
		ran := false
		fakeProbe(t, func(probe.Config) *probe.Report {
			if ran = true; !signal.Ignored(syscall.SIGHUP) {
				t.Error("the run asks for the hangup")
			}
			return answered
		})
		if code, _, stderr := fwRun(base...); code != 0 || !ran {
			t.Errorf("exit %d, the probe ran: %v: %s", code, ran, stderr)
		}
	})
	t.Run("a file of --out made during the run is kept, and the run exits 1 with the report printed", func(t *testing.T) {
		out := filepath.Join(shortDir(t), "out")
		fakeProbe(t, func(probe.Config) *probe.Report {
			if err := os.WriteFile(filepath.Join(out, "report.txt"), []byte("mine"), 0o600); err != nil {
				t.Error(err)
			}
			return answered
		})
		code, stdout, stderr := fwRun(append(base, "--out", out)...)
		if code != 1 || !strings.Contains(stdout, "furthest stage: redfish") || !strings.Contains(stderr, "--out") {
			t.Errorf("exit %d\n%s\n%s", code, stdout, stderr)
		}
		if b, err := os.ReadFile(filepath.Join(out, "report.txt")); err != nil || string(b) != "mine" {
			t.Errorf("report.txt: %q, %v", b, err)
		}
	})
	t.Run("a report that standard output does not take exits 5, whatever the run found", func(t *testing.T) {
		fakeProbe(t, func(probe.Config) *probe.Report { return answered })
		var errs bytes.Buffer
		code := Run(context.Background(), append([]string(nil), base...), nil, strings.NewReader(""), fullDisk{}, &errs)
		if code != 5 || !strings.HasSuffix(errs.String(), "tyto fw probe: internal error: no space left on device\n") {
			t.Errorf("exit %d, stderr %q; want 5 and the system's reason", code, errs.String())
		}
	})
	t.Run("an interrupted run exits 1 with its word", func(t *testing.T) {
		fakeProbe(t, func(probe.Config) *probe.Report {
			r := probe.ReportAt(probe.StageRedfish, "interrupted", nil)
			r.Interrupted = true
			return r
		})
		if code, stdout, stderr := fwRun(base...); code != 1 || !strings.Contains(stderr, "interrupted") ||
			!strings.Contains(stdout, "stopped: interrupted") {
			t.Errorf("exit %d\n%s\n%s", code, stdout, stderr)
		}
	})
	t.Run("the emulator's last words follow the report in --out, and are not printed with it", func(t *testing.T) {
		out := filepath.Join(shortDir(t), "out")
		fakeProbe(t, func(probe.Config) *probe.Report {
			return probe.ReportAt(probe.StageKernel, "", []byte("qemu: an abort\n"))
		})
		code, stdout, _ := fwRun(append(base, "--out", out)...)
		b, err := os.ReadFile(filepath.Join(out, "report.txt"))
		if code != 1 || err != nil || !strings.Contains(string(b), "the emulator's last messages:\nqemu: an abort\n") ||
			strings.Contains(stdout, "an abort") {
			t.Errorf("exit %d, report.txt %q, %v\n%s", code, b, err, stdout)
		}
	})
}

// fakeProbe has the command run do in place of a probe.
func fakeProbe(t *testing.T, do func(probe.Config) *probe.Report) {
	t.Helper()
	was := probeRun
	t.Cleanup(func() { probeRun = was })
	probeRun = func(_ context.Context, cfg probe.Config) (*probe.Report, error) { return do(cfg), nil }
}
