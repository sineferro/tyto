// SPDX-License-Identifier: BSD-3-Clause

package command

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime"
	"strconv"
	"syscall"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/program/cli"
	"github.com/sineferro/roost/program/config"
	"github.com/sineferro/roost/program/exit"
	"github.com/sineferro/tyto/emulated"
	"github.com/sineferro/tyto/emulated/probe"
)

// fwExits are bare tyto fw's, which only shows its help.
var fwExits = []exit.Row{
	{Kind: exit.OK, Words: "done"},
	{Kind: exit.Usage, Words: "usage error: a bad flag or argument"},
}

var probeExits = []exit.Row{
	{Kind: exit.OK, Words: "done: the image's service root answered"},
	{Kind: exit.Findings, Words: "the service root did not answer, the emulator did not start, the run was interrupted, or " +
		"a file of --out could not be written at the end; the report is printed"},
	{Kind: exit.Usage, Words: "usage error: a bad flag or file, or a directory that cannot be used"},
	{Kind: exit.Internal, Words: "internal error, or the report could not be written to standard output"},
}

var probeFlags = []config.Flag{
	{Name: "machine", Type: "TYPE", Help: "the emulator's machine type for the image's board; required"},
	{Name: "image", Type: "FILE", Help: "the firmware image; required"},
	{Name: "emulation", Type: "FILE", Help: "an emulation file whose recipe lays the image out and wires the board; without it " +
		"the image is whole at 0 of one flash of its size, with one network port"},
	{Name: "memory", Type: "SIZE", Help: "the machine's memory, as 512MiB; the machine's own by default"},
	{Name: "within", Default: "5m", Kind: config.Duration, Help: "stop the firmware this long after its start, at most 30m"},
	{Name: "emulator", Type: "QEMU", Default: "qemu-system-arm", Help: "the emulator program"},
	{Name: "no-sandbox", Default: "false", Type: "bool", Bare: "true", Help: "run the emulator outside its sandbox, which " +
		"leaves the firmware's system calls unfiltered: for macOS, the BSDs and a program built without seccomp"},
	{Name: "out", Type: "DIR", Help: "where the report, the emulation file and the console are left"},
}

const fwLong = `Work with a controller's firmware image.`

const fwProbeLong = `Boot a controller's firmware image in an emulator, with no machine behind it, and report what it wanted.

The image is run as a node runs an emulated controller: in the emulator's sandbox unless --no-sandbox, with no route
out, its console drained and, where the emulation file names lines, every one at rest but standby-good, which is held
asserted. It is watched until 60s after its service root first answers, or until --within; where the service answered,
it runs on while its in-band interfaces are asked, and is then stopped. The report says how far the boot got (loader,
kernel, init, login, redfish) and when, the furthest stage and the stage at the end, how long the console had then been
silent (where it was silent for 60s or more at the loader's stage, that the boot stopped there or its kernel writes to
another console), the restarts, the units that failed to start or were started again once started, the GPIO lines the
console says were not found, the lines the image's own device trees name, by controller (a serial GPIO controller or an
I2C expander is one tyto cannot wire), the inputs of the main GPIO controller the firmware watches for edges (a
power-good line, where it is there), the host's I/O ports it watches for POST codes, the pins of the main GPIO
controller the firmware drove and how often each was seen to change (a pin that toggles is no power line), and the I2C
addresses nothing answered, where the emulator traces them with its log backend, each with the kernel driver the console
says took it: one of a fixed list of names, "another driver", or "no driver on the console" for one a program asked for,
as a scan of the bus does. Of the console it quotes those names alone. Where the emulation file names espi, the channels
of that bus the firmware readied are listed. Once the service answered, each KCS channel and the SSIF the emulation file
names is then asked for the device id, each for at most 90s and within --within: a KCS channel waits up to a minute for
the start of the answer, and the SSIF is sent the request again where the firmware gave none, as a host does. The report
says per channel how it did. The stages, restarts, units and drivers it reports take in the time of the asks too.

The report is printed, followed by an emulation file as far as the run tells; --out keeps both, as report.txt and
emulation.yaml, with the console in console.log (its first 4 MiB). Where the emulator ended or did not start, its own
last messages go to standard error and follow the report in report.txt. Nothing in --out is overwritten, and a run
directory that an ended probe left in --out is removed. An interrupt stops the run, and the report is still printed. The
run directory, under --out or else the temporary directory, holds a unix socket, so that path must be short. It holds the
drives too, each flash written in full and the pieces of each eMMC drive copied with their zeros left as holes, so it takes
the flashes' size in disk and what the pieces hold that is not zero. An image that boots from eMMC needs an emulation
file that puts it on an eMMC drive, after a blank boot flash of the board's flash size. The run leaves out the parts of
a given emulation file that need the platform tree around them, its pmbus, pldm and cpld-config parts, its held flashes and
the chipset's, and the report lists each by kind and place; the printed file still holds them.`

func fwTool() cli.Tool {
	return cli.Tool{Use: "fw", Short: "Work with a controller's firmware image", Long: fwLong, Exits: fwExits,
		Sub: []cli.Tool{{Use: "probe", Short: "Boot a firmware image and report what it wanted", Long: fwProbeLong,
			Exits: probeExits, Flags: probeFlags,
			Run: func(ctx context.Context, env config.Env, set map[string]string, _ []string) error {
				return runProbe(ctx, env, set)
			}}}}
}

// probeSandbox refuses a sandboxed run where the emulator has no sandbox.
func probeSandbox(goos string, unsandboxed bool) error {
	if goos != "linux" && !unsandboxed {
		return exit.Usagef("the emulator runs in a sandbox that only Linux has: give --no-sandbox")
	}
	return nil
}

func probeConfig(env config.Env, set map[string]string) (probe.Config, string, error) {
	eff, err := config.Settings(probeFlags, set, env.Getenv)
	if err != nil {
		return probe.Config{}, "", err
	}
	cfg := probe.Config{QEMU: eff["emulator"].Val, Image: eff["image"].Val, Machine: eff["machine"].Val, Clock: clock.Real(),
		Log: env.Stderr}
	if cfg.Machine == "" || cfg.Image == "" {
		return cfg, "", exit.Usagef("--machine and --image are required")
	}
	if cfg.Within, err = time.ParseDuration(eff["within"].Val); err != nil {
		return cfg, "", exit.Usagef("--within is no duration")
	}
	if cfg.Within <= 0 || cfg.Within > probe.MaxWithin {
		return cfg, "", exit.Usagef("--within is above 0 and at most 30m")
	}
	switch eff["no-sandbox"].Val {
	case "true":
		cfg.NoSandbox = true
	case "false":
	default:
		return cfg, "", exit.Usagef("--no-sandbox is true or false")
	}
	if err := probeSandbox(runtime.GOOS, cfg.NoSandbox); err != nil {
		return cfg, "", err
	}
	if m := eff["memory"].Val; m != "" {
		if cfg.Memory, err = platform.ParseSize(m); err != nil || cfg.Memory <= 0 {
			return cfg, "", exit.Usagef("--memory is a size, as 512MiB")
		}
	}
	if path := eff["emulation"].Val; path != "" {
		if cfg.Recipe, err = givenRecipe(path); err != nil {
			return cfg, "", exit.Usagef("--emulation: %v", err)
		}
	}
	return cfg, eff["out"].Val, nil
}

// givenRecipe is the recipe of the file at path that holds for every level, else its first.
func givenRecipe(path string) (*platform.Recipe, error) {
	st, err := os.Stat(path)
	if err != nil || !st.Mode().IsRegular() {
		return nil, errors.New("the file cannot be read")
	}
	f, err := os.Open(path) //nolint:gosec // the file the user named
	if err != nil {
		return nil, errors.New("the file cannot be read")
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 2<<20))
	if err != nil {
		return nil, errors.New("the file cannot be read")
	}
	e, err := platform.ParseEmulation(b)
	if err != nil {
		return nil, err
	}
	for i := range e.Recipes {
		if err := emulated.Playable("/recipes/"+strconv.Itoa(i), &e.Recipes[i]); err != nil {
			return nil, err
		}
	}
	if r, ok := e.For(""); ok {
		return r, nil
	}
	return &e.Recipes[0], nil
}

// probeExit is a finished probe as the command's exit.
func probeExit(r *probe.Report) error {
	switch {
	case r.Interrupted:
		return &exit.Error{Kind: exit.Findings, Err: errors.New("interrupted")}
	case r.Answered():
		return nil
	}
	return &exit.Error{Kind: exit.Findings, Err: errors.New("the service root did not answer")}
}

// probeFailed is a probe that could not be run as the command's exit.
func probeFailed(err error) error {
	for _, known := range []error{emulated.ErrImage, emulated.ErrImageSize, emulated.ErrWriteBound, emulated.ErrSettings,
		emulated.ErrDirectory, emulated.ErrStorage, emulated.ErrInUse, emulated.ErrDefaults, emulated.ErrVersion} {
		if errors.Is(err, known) {
			switch {
			case errors.Is(err, emulated.ErrSocketPath):
				err = fmt.Errorf("%w: the run's directory, under --out or else the temporary directory, holds a unix socket, "+
					"so give a short path", err)
			case errors.Is(err, emulated.ErrStorage):
				err = fmt.Errorf("%w: is the disk under --out or else the temporary directory full?", err)
			}
			return &exit.Error{Kind: exit.Usage, Err: err}
		}
	}
	return &exit.Error{Kind: exit.Internal, Err: err}
}

func runProbe(ctx context.Context, env config.Env, set map[string]string) (err error) {
	cfg, out, err := probeConfig(env, set)
	if err != nil {
		return err
	}
	var o *probe.Out
	if out != "" {
		switch o, err = probe.OpenOut(out); {
		case errors.Is(err, probe.ErrOutHeld):
			return exit.Usagef("--out already holds a probe's files, or cannot be read")
		case err != nil:
			return exit.Usagef("--out: the directory or a file in it cannot be written")
		}
		defer o.Close()
		o.Attach(&cfg)
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	r, err := probeRun(ctx, cfg)
	if err != nil {
		if o != nil {
			o.Discard()
		}
		return probeFailed(err)
	}
	stdout := cli.NewOutput(env.Stdout)
	if r.Leave(stdout, o) != nil {
		return stdout.Or(&exit.Error{Kind: exit.Findings, Err: errors.New("--out: a file could not be written; " +
			"the report is printed")})
	}
	return stdout.Or(probeExit(r))
}
