// SPDX-License-Identifier: BSD-3-Clause

// Command gaterun runs the scenarios of a roost on its machines.
//
//	gaterun -roost DIR [-roost-revision LABEL] [-json] [-vm QEMU] [-timeout DURATION] [SCENARIO...]
//	gaterun -roost DIR -emulate QEMU -image FILE -emulation DIR [OPTION...] [SCENARIO...]
//
// With no names it runs every scenario of the roost; with names, exactly those, and a name the roost lacks is absent. A
// scenario runs on each machine of the roost that has what it needs, each in a node served as tyto serves one.
//
// With -json it writes one JSON object per line, one for each scenario and machine: scenario, machine, status (pass,
// fail, n/a, pending or absent), why in fixed words where there is one, and own, which says the roost's file of the
// scenario is not tyto's own test roost's. An absent scenario has a scenario and a status alone. A run that ends ends its
// lines with {"results":N,"roost":DIGEST}, the number of lines before it and the content digest of the roost at DIR, with
// "revision":LABEL after them where -roost-revision gives one, and "captures", the roost's sanitized captures the run's
// nodes served, each a name and a digest, where they served any; a run that could not go on writes none. Without it, it
// writes "scenarios: roost DIGEST", with " revision LABEL" after it where there is one, and then a line each: "scenarios:
// SCENARIO MACHINE pass", "fail: WHY", "n/a: WHY" or "pending: WHY", and "scenarios: SCENARIO passed on no machine" for
// a scenario that applied to none, and last "scenarios: served NAME DIGEST" for each capture served. The make targets
// give the revision; gaterun runs no version control.
//
// With -vm, the program of QEMU, each node runs the host of its computer as a virtual machine, booted from tyto's own test
// guest, which gaterun builds first, with its console on the first serial port: a tool or module the build lacks ends the
// run, naming it. The nodes' clocks are real, and the pairs run one at a time. A scenario that writes the console or scales
// the clock is not applicable there, and nor is a machine with no host, one with no drive, or one whose host's console is on
// another port. An advance of the clock waits on the real clock: an operator's step for its whole length, a wait's poll
// until the machine comes to rest, for no longer. The program must be an executable file.
//
// With -emulate, the program of the ARM QEMU, each node runs its BMC from the firmware image -image, as the emulation file
// of its platform says: a machine whose platform has none is not applicable, and so is a scenario with a schedule or one
// that scales the clock. -emulation names a directory holding settings.yaml, the firmware's account and paths (user,
// password and roles), and roost, files laid over a copy of the roost, such as the emulation file of a platform. It runs
// only on tyto's own test roost, whose copy is filtered as every test's is; any other is refused. The digest the JSON
// count line reports is the roost's own; the text header adds " image sha256:HEX overlay DIGEST", the image's sha256 and
// the content digest of the copy with the files over it, which is refused
// where a roost check refuses it. The scenarios of a machine's bundle share one booted node, one
// at a time, on a real clock, each from the host's power as the node was made; an advance waits its whole length.
//
// With -timeout, a run, the guest's build with it, that lasts longer ends there, as a run that could not go on.
//
// Exit codes: 0 every scenario ran, whatever its results with -json, and with every line pass or n/a without it; 1 an
// internal error, a guest that cannot be built, or a run that outlasted -timeout; 2 usage, a roost that does not open, and
// without -json any fail, pending or absent result.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"regexp"
	"runtime"
	"syscall"

	"github.com/sineferro/tyto/operator"
	"github.com/sineferro/tyto/platform"
	"github.com/sineferro/tyto/roost"
	"github.com/sineferro/tyto/testing/guest"
	"github.com/sineferro/tyto/testing/machines"
	"github.com/sineferro/tyto/testing/roostrun"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

// errTooMany is a run that served more captures than its report may name.
var errTooMany = errors.New("the run served more captures than its report may name")

// name is the form of a scenario's name, as a roost's files have it.
var name = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("gaterun", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dir := fs.String("roost", "", "the roost's directory")
	asJSON := fs.Bool("json", false, "write one JSON line for each scenario and machine")
	qemu := fs.String("vm", "", "the program of QEMU, to run the scenarios on a node whose host is a virtual machine")
	emulate := fs.String("emulate", "", "the program of the ARM QEMU, to run the scenarios on a node whose BMC is emulated")
	image := fs.String("image", "", "the firmware image of the BMC that -emulate runs")
	setup := fs.String("emulation", "", "the directory of the settings of a run with -emulate")
	revision := fs.String("roost-revision", "", "an opaque label of the roost's revision, shown beside its digest")
	limit := fs.Duration("timeout", 0, "how long the run may last; no bound where zero")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *limit < 0 {
		fmt.Fprintln(stderr, "gaterun: -timeout is a duration of no less than zero")
		return 2
	}
	if *limit > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, *limit)
		defer cancel()
	}
	if *dir == "" {
		fmt.Fprintln(stderr, "gaterun: -roost names the roost to run")
		return 2
	}
	emulated := flagGiven(fs, "emulate") || flagGiven(fs, "image") || flagGiven(fs, "emulation")
	switch {
	case !emulated:
	case *emulate == "" || *image == "" || *setup == "" || flagGiven(fs, "vm"):
		fmt.Fprintln(stderr, "gaterun: -emulate, -image and -emulation are given together, and not with -vm")
		return 2
	case !executable(*emulate):
		fmt.Fprintln(stderr, "gaterun: -emulate names the program of QEMU, an executable file")
		return 2
	default:
		if info, err := os.Stat(*image); err != nil || !info.Mode().IsRegular() {
			fmt.Fprintln(stderr, "gaterun: -image names the firmware image, a file")
			return 2
		}
	}
	var vmHost *roostrun.VMHost
	if flagGiven(fs, "vm") {
		if !executable(*qemu) {
			fmt.Fprintln(stderr, "gaterun: -vm names the program of QEMU, an executable file")
			return 2
		}
		vmHost = &roostrun.VMHost{QEMU: *qemu}
	}
	if !roost.ValidRevision(*revision) {
		fmt.Fprintln(stderr, "gaterun: -roost-revision is at most 128 bytes of printable ASCII, with no space")
		return 2
	}
	for _, n := range fs.Args() {
		if !name.MatchString(n) {
			fmt.Fprintln(stderr, "gaterun: a scenario name is letters, digits, dots, dashes and underscores")
			return 2
		}
	}
	var only []string
	if fs.NArg() > 0 {
		only = fs.Args()
	}
	digest, err := roost.DigestOf(*dir)
	if err != nil {
		fmt.Fprintln(stderr, "gaterun: the roost does not open, or its content cannot be digested:", err)
		return 2
	}
	served, err := machines.Prepare(*dir)
	if err != nil {
		fmt.Fprintf(stderr, "gaterun: the test roost's generated machine could not be made: %v\n", err)
		return 1
	}
	if vmHost != nil {
		img, err := guest.Build(ctx, platform.FirstPort, stderr)
		if err != nil {
			fmt.Fprintf(stderr, "gaterun: the guest could not be built: %v\n", err)
			return 1
		}
		vmHost.Image = img
	}
	var emu *roostrun.Emulated
	var ran string // what an emulated run ran besides the roost, which its header names
	if emulated {
		if served == *dir {
			fmt.Fprintln(stderr, "gaterun: -emulate runs only on tyto's test roost, testing/roost")
			return 2
		}
		var composed string
		if composed, emu, err = emulationOf(os.TempDir(), served, *setup); err != nil {
			fmt.Fprintln(stderr, "gaterun:", err)
			return 2
		}
		defer func() { _ = os.RemoveAll(composed) }()
		overlay, err := roost.DigestOf(composed)
		if err != nil {
			fmt.Fprintln(stderr, "gaterun: the roost with the files over it cannot be digested:", err)
			return 2
		}
		sum, err := fileSum(*image)
		if err != nil {
			fmt.Fprintln(stderr, "gaterun: the firmware image cannot be read")
			return 2
		}
		ran = " image sha256:" + sum + " overlay " + overlay
		served = composed
		emu.QEMU, emu.Image, emu.Log = *emulate, *image, stderr
		emu.NoSandbox = runtime.GOOS != "linux"
	}
	out := &report{w: stdout, json: *asJSON}
	if !out.json {
		out.write("scenarios: " + roost.Provenance(digest, *revision) + ran + "\n")
	}
	err = roostrun.Run(ctx, roostrun.Options{Roost: served, Scenarios: only, VM: vmHost, Emulated: emu}, out.add)
	out.finish()
	if err == nil && len(roostrun.Served(out.captures)) > roostrun.MaxCaptures {
		err = errTooMany
	}
	if err == nil && out.json {
		out.write(string(roostrun.Count(out.n, digest, *revision, out.captures)))
	}
	if err == nil && !out.json {
		out.served()
	}
	switch {
	case errors.Is(err, errTooMany):
		fmt.Fprintln(stderr, "gaterun:", err)
		return 1
	case errors.Is(err, roostrun.ErrRoost):
		fmt.Fprintln(stderr, "gaterun:", err)
		return 2
	case errors.Is(err, context.DeadlineExceeded):
		fmt.Fprintln(stderr, "gaterun: the run outlasted -timeout")
		return 1
	case err != nil:
		fmt.Fprintln(stderr, "gaterun: the run could not go on")
		return 1
	case out.err != nil:
		fmt.Fprintln(stderr, "gaterun: the results could not be written")
		return 1
	case !*asJSON && out.unsound:
		return 2
	}
	return 0
}

// fileSum is the sha256 of the file at path, in hex.
func fileSum(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// executable says whether path is a program that can be run.
func executable(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0
}

// flagGiven says whether the flag of name was set on the command line, to an empty value or not.
func flagGiven(fs *flag.FlagSet, name string) bool {
	given := false
	fs.Visit(func(f *flag.Flag) { given = given || f.Name == name })
	return given
}

// report writes the results as they come, and keeps what a text run needs to say of each scenario.
type report struct {
	w       io.Writer
	json    bool
	err     error
	unsound bool // a text run saw a result that is not a pass or n/a, or a scenario that passed on no machine
	scen    string
	passed  bool
	any     bool
	n       int // the lines a JSON run wrote

	captures []operator.Captured // the roost's sanitized captures the run's nodes served
}

func (o *report) write(s string) {
	if _, err := io.WriteString(o.w, s); err != nil && o.err == nil {
		o.err = err
	}
}

func (o *report) add(r roostrun.Result) {
	o.captures = append(o.captures, r.Captures...)
	if o.json {
		o.write(string(roostrun.Line(r)))
		o.n++
		return
	}
	if r.Scenario != o.scen {
		o.finish()
		o.scen = r.Scenario
	}
	o.any = true
	o.passed = o.passed || r.Status == roostrun.Pass
	line := "scenarios: " + r.Scenario
	if r.Machine != "" {
		line += " " + r.Machine
	}
	line += " " + r.Status.String()
	if r.Why != "" {
		line += ": " + r.Why
	}
	switch r.Status {
	case roostrun.Pass, roostrun.NotApplicable:
	default:
		o.unsound = true
		o.passed = true // the line says why it is not a pass
	}
	o.write(line + "\n")
}

// finish says of the scenario last written that it passed on no machine, if it did on none and nothing else was said.
func (o *report) finish() {
	if o.any && !o.passed {
		o.write("scenarios: " + o.scen + " passed on no machine\n")
		o.unsound = true
	}
	o.passed, o.any = false, false
}

// served names each of the roost's sanitized captures the run served, once, by name and then digest.
func (o *report) served() {
	for _, c := range roostrun.Served(o.captures) {
		o.write("scenarios: served " + c.Name + " " + c.Digest + "\n")
	}
}
