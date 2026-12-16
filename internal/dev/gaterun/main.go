// SPDX-License-Identifier: BSD-3-Clause

// Command gaterun runs the scenarios of a roost on its machines.
//
//	gaterun -roost DIR [-roost-revision LABEL] [-json] [SCENARIO...]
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
// Exit codes: 0 every scenario ran, whatever its results with -json, and with every line pass or n/a without it; 1 an
// internal error; 2 usage, a roost that does not open, and without -json any fail, pending or absent result.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"regexp"
	"syscall"

	"github.com/sineferro/tyto/operator"
	"github.com/sineferro/tyto/roost"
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
	revision := fs.String("roost-revision", "", "an opaque label of the roost's revision, shown beside its digest")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *dir == "" {
		fmt.Fprintln(stderr, "gaterun: -roost names the roost to run")
		return 2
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
	out := &report{w: stdout, json: *asJSON}
	if !out.json {
		out.write("scenarios: " + roost.Provenance(digest, *revision) + "\n")
	}
	err = roostrun.Run(ctx, roostrun.Options{Roost: served, Scenarios: only}, out.add)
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
