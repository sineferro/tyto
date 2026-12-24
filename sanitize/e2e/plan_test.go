// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/cli"
	"github.com/sineferro/tyto/internal/cli/roosttools"
	"github.com/sineferro/tyto/internal/dirlock"
	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/roost"
	"github.com/sineferro/tyto/sanitize"
	"github.com/sineferro/tyto/testing/fixtures"
)

// aRoost is a new roost that is a git work tree, with the ignore file roost.Init wrote.
func aRoost(t *testing.T) string {
	t.Helper()
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(parent, "roost")
	if err := roost.Init(dir); err != nil {
		t.Fatal(err)
	}
	gitInit(t, dir)
	return dir
}

// rawIn builds a capture directory of the slim mockup named name in the roost's captures/raw, as a capture run leaves
// one.
func rawIn(t *testing.T, r, name string) (string, fixtures.Manifest) {
	t.Helper()
	in := filepath.Join(r, "captures", "raw", name)
	m, err := fixtures.Build(slimMockup(t), in, fixtures.CaptureDirPasses, 1, now, planted())
	if err != nil {
		t.Fatal(err)
	}
	return in, m
}

// settingsIn are the settings of a run into the roost r, whose findings are waived: the slim fixture's own.
func settingsIn(t *testing.T, r string) sanitize.Settings {
	t.Helper()
	return sanitize.Settings{Key: keyFile(t, testKey), Waivers: slimWaivers(t), Roost: r}
}

func prepared(t *testing.T, st sanitize.Settings) (*sanitize.Plan, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	p, err := sanitize.Prepare(sanitize.Env{Stdout: &stdout, Stderr: &stderr}, st)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	return p, &stdout, &stderr
}

func TestPrepare(t *testing.T) {
	t.Run("settings that name a key and a roost give a plan and make nothing", func(t *testing.T) {
		r := aRoost(t)
		before := snapshot(t, r)
		prepared(t, settingsIn(t, r))
		sameSnapshot(t, "the roost", before, snapshot(t, r))
	})
	for name, edit := range map[string]func(t *testing.T, r string, st *sanitize.Settings){
		"no roost and no out": func(_ *testing.T, _ string, st *sanitize.Settings) { st.Roost = "" },
		"a key of the wrong size": func(t *testing.T, _ string, st *sanitize.Settings) {
			st.Key = writeTemp(t, "short.key", "short")
		},
		"a rule file not embedded": func(_ *testing.T, _ string, st *sanitize.Settings) { st.Rules = "nosuchvendor" },
		"a denylist that is no file": func(t *testing.T, _ string, st *sanitize.Settings) {
			st.Denylist = filepath.Join(t.TempDir(), "n")
		},
		"a roost not there": func(t *testing.T, _ string, st *sanitize.Settings) {
			st.Roost = filepath.Join(t.TempDir(), "n")
		},
		"a directory that is no roost": func(t *testing.T, _ string, st *sanitize.Settings) {
			st.Roost = t.TempDir()
		},
		"a roost whose sanitized directory git does not ignore": func(t *testing.T, r string, _ *sanitize.Settings) {
			writtenFile(t, filepath.Join(r, ".gitignore"), []byte("/captures/raw/\n"))
		},
		"an out that exists": func(t *testing.T, _ string, st *sanitize.Settings) { st.Out = t.TempDir() },
	} {
		t.Run("is refused with "+name+", exit 2, and makes nothing", func(t *testing.T) {
			r := aRoost(t)
			st := settingsIn(t, r)
			edit(t, r, &st)
			before := snapshot(t, r)
			_, err := sanitize.Prepare(sanitize.Env{Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}}, st)
			if exit.Code(err) != 2 {
				t.Errorf("Prepare = %v, want a usage error", err)
			}
			sameSnapshot(t, "the roost", before, snapshot(t, r))
		})
	}
}

func TestPlanRun(t *testing.T) {
	ctx := context.Background()
	t.Run("a name taken is refused before anything is written, and is free again once gone", func(t *testing.T) {
		for _, taken := range []string{"captures/raw/unit-1.sanitized", "captures/raw/unit-1.sanitized.sanitize-report.json",
			"captures/sanitized/unit-1", "captures/sanitized/unit-1.sanitize-report.json"} {
			r := aRoost(t)
			in, _ := rawIn(t, r, "unit-1")
			writtenFile(t, filepath.Join(mkdirs(t, filepath.Join(r, filepath.Dir(taken))), filepath.Base(taken)), nil)
			before := snapshot(t, r)
			p, _, _ := prepared(t, settingsIn(t, r))
			if err := p.Run(ctx, in, false); exit.Code(err) != 2 {
				t.Errorf("with %s taken: Run = %v, want a usage error", taken, err)
			}
			sameSnapshot(t, "the roost with "+taken+" taken", before, snapshot(t, r))
			if err := os.Remove(filepath.Join(r, taken)); err != nil {
				t.Fatal(err)
			}
			if err := p.Run(ctx, in, false); err != nil {
				t.Errorf("with %s gone: Run = %v, want a clean run", taken, err)
			}
		}
	})
	t.Run("a destination or report destination git does not ignore is refused before anything is written", func(t *testing.T) {
		for _, kept := range []string{"unit-1", "unit-1.sanitize-report.json"} {
			r := aRoost(t)
			in, _ := rawIn(t, r, "unit-1")
			p, _, _ := prepared(t, settingsIn(t, r))
			unignored := "/captures/raw/\n/captures/sanitized/*\n!/captures/sanitized/" + kept + "\n"
			writtenFile(t, filepath.Join(r, ".gitignore"), []byte(unignored))
			before := snapshot(t, r)
			if err := p.Run(ctx, in, false); exit.Code(err) != 2 {
				t.Errorf("with %s not ignored: Run = %v, want a usage error", kept, err)
			}
			sameSnapshot(t, "the roost with "+kept+" not ignored", before, snapshot(t, r))
		}
	})
	t.Run("a trace output or identity map at the report's destination is refused before anything is written", func(t *testing.T) {
		trace, _ := tracePlanted(t, hostAuthority)
		for _, flags := range [][]string{{"--trace", filepath.Join(trace, partTrace), "--trace-out"}, {"--emit-map"}} {
			r := aRoost(t)
			in, _ := rawIn(t, r, "unit-1")
			sanitized := mkdirs(t, filepath.Join(r, "captures", "sanitized"))
			before := snapshot(t, r)
			args := append([]string{"--in", in, "--key", keyFile(t, testKey), "--waivers", slimWaivers(t), "--roost", r},
				append(flags, filepath.Join(sanitized, "unit-1.sanitize-report.json"))...)
			if got := runCommand(t, args...); got.code != 2 {
				t.Errorf("%s at the report's destination: exited %d, want 2 (stderr %q)", flags[len(flags)-1], got.code,
					got.stderr)
			}
			sameSnapshot(t, "the roost", before, snapshot(t, r))
		}
	})
	t.Run("a roost whose captures is no directory is refused in fixed words, with nothing written", func(t *testing.T) {
		r := aRoost(t)
		in, _ := slimBuild(t)
		writtenFile(t, filepath.Join(r, "captures"), []byte("in the way"))
		before := snapshot(t, r)
		got := runCommand(t, "--in", in, "--key", keyFile(t, testKey), "--roost", r)
		if want := "tyto capture sanitize: captures/sanitized is not a real directory\n"; got.code != 2 || got.stderr != want {
			t.Errorf("exited %d (stderr %q), want 2 and %q", got.code, got.stderr, want)
		}
		sameSnapshot(t, "the roost", before, snapshot(t, r))
	})
	t.Run("an out is written where it names, unmarked, and the roost is left alone", func(t *testing.T) {
		r := aRoost(t)
		in, _ := rawIn(t, r, "unit-1")
		st := settingsIn(t, r)
		st.Out = filepath.Join(t.TempDir(), "out")
		before := snapshot(t, r)
		p, _, _ := prepared(t, st)
		if err := p.Run(ctx, in, false); err != nil {
			t.Fatalf("Run: %v", err)
		}
		if len(openCapture(t, st.Out).Requests) == 0 || !absent(t, filepath.Join(st.Out, "UNSANITIZED")) {
			t.Error("the output is not a capture without its marker")
		}
		if _, err := os.Lstat(defaultReport(st.Out)); err != nil {
			t.Errorf("no report beside the out: %v", err)
		}
		sameSnapshot(t, "the roost", before, snapshot(t, r))
	})
}

func TestPlanHeld(t *testing.T) {
	ctx := context.Background()
	t.Run("a run told the input is held takes no lock of its own, though a capture holds it", func(t *testing.T) {
		r := aRoost(t)
		in, _ := rawIn(t, r, "unit-1")
		lock, err := dirlock.Lock(clock.Real(), in, true)
		if err != nil {
			t.Fatal(err)
		}
		defer lock.Close()
		p, _, _ := prepared(t, settingsIn(t, r))
		if err := p.Run(ctx, in, true); err != nil {
			t.Errorf("Run with the input held = %v, want a clean run", err)
		}
	})
	t.Run("a run not told so is refused while a capture holds the input, and makes nothing", func(t *testing.T) {
		r := aRoost(t)
		in, _ := rawIn(t, r, "unit-1")
		lock, err := dirlock.Lock(clock.Real(), in, true)
		if err != nil {
			t.Fatal(err)
		}
		defer lock.Close()
		before := snapshot(t, r)
		p, _, _ := prepared(t, settingsIn(t, r))
		if err := p.Run(ctx, in, false); exit.Code(err) != 2 {
			t.Errorf("Run with the input held and not told = %v, want a usage error", err)
		}
		sameSnapshot(t, "the roost", before, snapshot(t, r))
	})
}

func TestPlanStopped(t *testing.T) {
	t.Run("a run whose context is done stops with a typed error that wraps it, and takes away what it made", func(t *testing.T) {
		r := aRoost(t)
		in, _ := rawIn(t, r, "unit-1")
		before := snapshot(t, r)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		p, _, _ := prepared(t, settingsIn(t, r))
		err := p.Run(ctx, in, false)
		if exit.Code(err) != 2 || !errors.Is(err, context.Canceled) {
			t.Errorf("Run = %v (exit %d), want a usage error that wraps the cancellation", err, exit.Code(err))
		}
		sameSnapshot(t, "the roost", before, snapshot(t, r))
	})
}

func TestNoInput(t *testing.T) {
	t.Run("T-SAN-258", func(t *testing.T) {
		t.Run("Main refuses a trace with no input, and Paired sanitizes it alone", func(t *testing.T) {
			in, _ := tracePlanted(t, hostAuthority)
			out := filepath.Join(t.TempDir(), "out")
			set := map[string]string{"trace": filepath.Join(in, partTrace), "trace-out": out, "key": keyFile(t, testKey)}
			var stderr bytes.Buffer
			err := sanitize.Main(sanitize.Env{Stdout: &bytes.Buffer{}, Stderr: &stderr}, set)
			if exit.Code(err) != 2 || !strings.Contains(err.Error(), "record sanitize") {
				t.Errorf("Main with a trace and no --in = %v, want a usage error pointing to record sanitize", err)
			}
			if !absent(t, out) {
				t.Error("the run wrote an output")
			}
			err = sanitize.Paired(sanitize.Env{Stdout: &bytes.Buffer{}, Stderr: &stderr}, set)
			if exit.Code(err) > 1 {
				t.Errorf("Paired = %v, want the trace sanitized alone", err)
			}
			if absent(t, out) {
				t.Error("Paired wrote no output")
			}
		})
		t.Run("capture sanitize refuses a trace with no --in, naming record sanitize, which runs it", func(t *testing.T) {
			in, _ := tracePlanted(t, hostAuthority)
			args := []string{"--trace", filepath.Join(in, partTrace), "--trace-out", filepath.Join(t.TempDir(), "out"),
				"--key", keyFile(t, testKey)}
			var stdout, stderr bytes.Buffer
			root := cli.New(tyto, "", roosttools.Tools(), nil)
			code := cli.Run(context.Background(), root, append([]string{"capture", "sanitize"}, args...), nil, &stdout, &stderr)
			const want = "tyto capture sanitize: --in is required: " +
				"a trace or metrics file alone is sanitized by tyto record sanitize\n"
			if code != 2 || stderr.String() != want || !absent(t, args[3]) {
				t.Errorf("capture sanitize: exit %d, stderr %q; want 2, %q and no output", code, stderr.String(), want)
			}
			got := runCommand(t, args...)
			if got.code > 1 || absent(t, args[3]) {
				t.Errorf("record sanitize: exited %d (stderr %q), want the trace sanitized alone", got.code, got.stderr)
			}
			if !strings.Contains(got.stdout, "tyto record sanitize: report ") || strings.Contains(got.stdout, "tyto capture") {
				t.Errorf("record sanitize said %q, want its own name in front of its words", got.stdout)
			}
		})
	})
}

func TestInputFromTheFile(t *testing.T) {
	t.Run("an --in the settings file gives is a run on that capture directory", func(t *testing.T) {
		r := aRoost(t)
		in, _ := rawIn(t, r, "unit-1")
		got := runCommand(t, "--config", writeTemp(t, "in.yaml", "in: "+in+"\n"), "--key", keyFile(t, testKey),
			"--waivers", slimWaivers(t), "--roost", r)
		if got.code != 0 || absent(t, filepath.Join(r, "captures", "sanitized", "unit-1")) {
			t.Errorf("exited %d (stderr %q), want 0 and the output in the roost", got.code, got.stderr)
		}
	})
}

func TestPairedFlags(t *testing.T) {
	for _, name := range []string{"in", "out"} {
		t.Run("--"+name+" is no flag of a run with no input", func(t *testing.T) {
			if _, _, err := cli.Parse(sanitize.PairedFlags, []string{"--" + name, "x"}); err == nil {
				t.Errorf("--%s was taken", name)
			}
		})
	}
}

func TestPairedConfigKeys(t *testing.T) {
	in, _ := tracePlanted(t, hostAuthority)
	run := func(t *testing.T, yaml string) error {
		set := map[string]string{"trace": filepath.Join(in, partTrace), "trace-out": filepath.Join(t.TempDir(), "out"),
			"key": keyFile(t, testKey), "config": writeTemp(t, "paired.yaml", yaml)}
		return sanitize.Paired(sanitize.Env{Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}}, set)
	}
	t.Run("a key the run reads is taken from the file", func(t *testing.T) {
		if err := run(t, "keep-logs: true\n"); exit.Code(err) > 1 {
			t.Errorf("Paired = %v, want a run", err)
		}
	})
	t.Run("a key of a run on a capture directory is refused", func(t *testing.T) {
		if err := run(t, "drop-etags: true\n"); exit.Code(err) != 2 {
			t.Errorf("Paired = %v, want a usage error", err)
		}
	})
}
