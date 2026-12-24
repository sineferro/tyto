// SPDX-License-Identifier: BSD-3-Clause

package sanitize

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/atrest"
	"github.com/sineferro/tyto/internal/config"
	"github.com/sineferro/tyto/internal/dirlock"
	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/internal/identity"
	"github.com/sineferro/tyto/internal/rules"
	"github.com/sineferro/tyto/internal/scan"
)

// runner is one sanitize run: what it made, which a run that does not finish takes away again.
type runner struct {
	env  Env
	name string // the command's, which its words begin with
	ctx  context.Context
	clk  clock.Clock
	held bool     // the caller holds the input, so the run takes no lock of its own
	temp []func() // working copies, removed whatever happens
	undo []func() // the output and its report, removed when the run is refused or fails
	maps []func() // the identity map, removed unless the run exits 0 or 1
	keep bool     // the output stays, where it is, whatever fails after
	// remark puts back the marker a clean output lost, in staging, when the run fails after.
	remark func()
}

func each(fns []func()) {
	for _, f := range slices.Backward(fns) {
		f()
	}
}

// sanitize reads the settings flags name and runs them with run.
func sanitize(env Env, name string, set map[string]string, clk clock.Clock, flags []config.Flag,
	run func(*runner, *settings) error) error {
	name = env.Program.Words(name)
	r := &runner{env: env, name: name, ctx: context.Background(), clk: runClock(clk)}
	return r.execute(func() error {
		s, err := readSettings(name, env, flags, set)
		if err != nil {
			return err
		}
		return run(r, s)
	})
}

// execute is the run body, and what a run that stops anywhere takes away again.
func (r *runner) execute(body func() error) (err error) {
	defer func() {
		// A panic says no more than that the run failed.
		if recover() != nil {
			err = refusal(exit.Internal, "internal error")
		}
		if err != nil && r.remark != nil {
			r.remark()
		}
		var e *exit.Error
		if err != nil && (!errors.As(err, &e) || e.Kind != exit.Findings) {
			if !r.keep {
				each(r.undo)
			}
			each(r.maps)
		}
		each(r.temp)
	}()
	return body()
}

// capture is the run on the input s names, stage by stage, with the options o a caller read already, if it did.
// Everything refused is refused before the output is made, and what a stage makes is registered on the runner at
// once, so a run that stops anywhere takes it away again.
func (r *runner) capture(s *settings, o *options) error {
	if s.in == "" {
		return exit.Usagef("--in is required: a trace or metrics file alone is sanitized by %s",
			r.env.Program.Words(recordSanitize))
	}
	in, err := readInput(s, o)
	if err != nil {
		return err
	}
	pl, err := placeOutputs(s, in)
	if err != nil {
		return err
	}
	pr, err := readPaired(s)
	if err != nil {
		return err
	}
	if in.form == formCapture && !r.held {
		// A capture run holds its directory exclusively, so a shared lock fails while one runs.
		lock, err := dirlock.Lock(r.clk, in.resolved, false)
		if err != nil {
			return exit.Usagef("the input is not usable or a capture holds it")
		}
		defer lock.Close()
	}
	mapDir, err := r.reserveMap(s)
	if err != nil {
		return err
	}
	if s.eff != nil {
		s.dump(r.env.Stderr, r.clk)
	}

	j, err := r.collect(s, in, pr)
	if err != nil {
		return err
	}
	m, err := r.makeOutput(s, in, pl)
	if err != nil {
		return err
	}
	if err := j.write(m.out); err != nil {
		return err
	}
	if err := j.writePaired(pr, s); err != nil {
		return err
	}
	open, err := j.report(m.out, m.report)
	if err != nil {
		return err
	}
	step("reported", m.report)
	// The last point a stop can take everything away: past it the marker comes off and the output moves.
	if err := r.stopped(); err != nil {
		return err
	}
	// From here the output and its report stay, marked, whatever fails.
	r.keep = true
	if mapDir != "" {
		if err := writeMap(mapDir, in.key, j.c.list, j.plan, r.clk.Now()); err != nil {
			r.summary(m.report, j.kept)
			// The output is whole by now, so this is no refusal of the run: the output stays, marked.
			if !pl.explicit {
				fmt.Fprintf(r.env.Stdout, "%s: output left in staging at %s\n", r.name, m.out)
			}
			return refusal(exit.Internal, "the identity map could not be written")
		}
	}
	err = r.deliver(pl, m, open)
	if err == nil && open == 0 {
		// A clean output's report moved with it, unless the stamp fails and both go back.
		at := cmp.Or(pl.repDest, m.report)
		if err = pr.unmark(r, s); err == nil {
			err = pr.stamp(s.traceOut, at, j.set)
		}
		if err == nil {
			r.summary(at, j.kept)
			r.remark = nil
			return nil
		}
	}
	r.summary(m.report, j.kept)
	if err != nil {
		return err
	}
	return refusal(exit.Findings, fmt.Sprintf("%d residual findings: see the report", open))
}

// pairedOnly is the run of the paired inputs alone: the stages of a run with an input, less the input's and its
// output's. Where a stage differs from that run's, it keeps its own words and order.
func (r *runner) pairedOnly(s *settings) error {
	if s.trace == "" && s.metrics == "" {
		return exit.Usagef("--trace or --metrics is required")
	}
	o, err := readOptions(s)
	if err != nil {
		return err
	}
	carried, err := readCarried(s, o.key)
	if err != nil {
		return err
	}
	repR, err := placePaired(s)
	if err != nil {
		return err
	}
	pr, err := readPaired(s)
	if err != nil {
		return err
	}
	mapDir, err := r.reserveMap(s)
	if err != nil {
		return err
	}
	s.noteOwnKey(r.env.Stderr, r.clk)
	j, err := r.collectPaired(s, o, carried, pr)
	if err != nil {
		return err
	}
	if err := reserve(repR); err != nil {
		return err
	}
	r.undo = append(r.undo, func() { os.Remove(repR) })
	res, w, err := pr.write(j, s)
	if err != nil {
		return err
	}
	j.scanned, j.written = res, w
	out := ""
	if s.traceOut == "" {
		out, j.fileOut = s.metricsOut, true
	} else {
		j.also = slices.DeleteFunc([]string{s.traceOut, s.metricsOut}, func(o string) bool { return o == "" })
	}
	open, err := j.report(out, repR)
	if err != nil {
		return err
	}
	step("reported", repR)
	r.keep = true
	r.summary(repR, j.kept)
	if mapDir != "" {
		if err := writeMap(mapDir, o.key, j.c.list, j.plan, r.clk.Now()); err != nil {
			return refusal(exit.Internal, "the identity map could not be written")
		}
	}
	if open > 0 {
		return refusal(exit.Findings, strconv.Itoa(open)+" residual findings: see the report")
	}
	if err := pr.unmark(r, s); err != nil {
		return err
	}
	if err := pr.stamp(s.traceOut, repR, j.set); err != nil {
		return err
	}
	r.remark = nil
	return nil
}

// stopped is the refusal of a run whose context is done, an error that wraps the context's own.
func (r *runner) stopped() error {
	if err := r.ctx.Err(); err != nil {
		return exit.Usagef("the run was stopped: %w", err)
	}
	return nil
}

// collect reads the input, collects its originals and the paired inputs', and draws the pseudonyms.
func (r *runner) collect(s *settings, in *input, pr *paired) (*job, error) {
	vocab, err := rules.Shipped()
	if err != nil {
		return nil, refusal(exit.Internal, "the vocabulary could not be read")
	}
	c := newCollector(in.set, vocab)
	if err := c.carry(in.carried); errors.Is(err, errTooMany) {
		return nil, exit.Usagef("the identity map holds too many identifiers")
	} else if err != nil {
		return nil, exit.Usagef("the identity map holds a line no collection makes")
	}
	j := &job{runner: r, set: in.set, deny: in.deny, waivers: in.waivers, key: in.key, opts: s.draw(), c: c, form: in.form,
		in: s.in, inR: in.resolved, keepLogs: s.keepLogs, dropETags: s.dropETags, lim: s.lim}
	if in.form == formIPMI {
		files, ignored, err := readIPMI(in.resolved)
		if err != nil {
			return nil, exit.Usagef("the input holds a dump that cannot be read")
		}
		if err := c.ipmi(files); err != nil {
			return nil, exit.Usagef("the input holds too many identifiers")
		}
		j.ipmi, j.ignored = files, ignored
	} else if err := j.read(); err != nil {
		return nil, err
	}
	if err := pr.collect(c, in.set, !s.keepLogs); err != nil {
		return nil, err
	}
	if err := j.draw(); err != nil {
		return nil, err
	}
	if !sameDraw(in.carried, c.carriedAt, c.list, j.plan) {
		return nil, exit.Usagef("the identity map's pseudonyms are not this run's: another option, rule set or map")
	}
	// A state or a unit rewritten would no longer be the one a roost tags the capture with.
	if j.d != nil {
		kept := func(s string) bool { return j.plan.field(nil, "", nil, s, false) == s }
		c := j.d.Capture
		if slices.ContainsFunc(c.States, func(st string) bool { return !kept(st) }) {
			return nil, exit.Usagef("the capture records a state that holds a value of the capture: tag it with another state")
		}
		if !kept(c.Unit) {
			return nil, exit.Usagef("the capture records a unit that holds a value of the capture: tag it with another unit")
		}
	}
	return j, nil
}

// draw is how a run draws its pseudonyms: a serial or session pseudonym the residual scan would report is drawn
// again.
func (s *settings) draw() identity.Options {
	return identity.Options{ReplaceOUI: s.replaceOUI, TimeShift: s.shift,
		Reported: func(t string) bool { return len(scan.Text(t, false)) > 0 }}
}

// collectPaired is collect for a run with no --in: the paired inputs' originals alone.
func (r *runner) collectPaired(s *settings, o *options, carried []mapLine, pr *paired) (*job, error) {
	vocab, err := rules.Shipped()
	if err != nil {
		return nil, refusal(exit.Internal, "the vocabulary could not be read")
	}
	c := newCollector(o.set, vocab)
	if err := c.carry(carried); err != nil {
		return nil, exit.Usagef("the identity map holds a line no collection makes")
	}
	if err := pr.collect(c, o.set, !s.keepLogs); err != nil {
		return nil, err
	}
	j := &job{runner: r, set: o.set, deny: o.deny, waivers: o.waivers, key: o.key, opts: s.draw(), c: c, lim: s.lim}
	if err := j.draw(); err != nil {
		return nil, err
	}
	if !sameDraw(carried, c.carriedAt, c.list, j.plan) {
		return nil, exit.Usagef("the identity map's pseudonyms are not this run's")
	}
	return j, nil
}

// reserveMap makes the directory --emit-map names, and registers it for removal
// unless the run exits 0 or 1.
func (r *runner) reserveMap(s *settings) (string, error) {
	if s.emitMap == "" {
		return "", nil
	}
	dir, err := makeMapDir(s.emitMap, r.clk.Now())
	if err != nil {
		return "", err
	}
	r.maps = append(r.maps, removing(dir))
	return dir, nil
}

// deliver takes the marker off an output with no open finding and, for a default output, moves it from staging to its
// destination. An output with open findings stays in staging, marked.
func (r *runner) deliver(pl *placement, m *made, open int) error {
	promoted := false
	if open == 0 {
		line, err := os.ReadFile(m.marked)
		if err == nil {
			err = unmark(filepath.Dir(m.marked))
		}
		if err != nil {
			return refusal(exit.Internal, "the marker could not be removed")
		}
		// A capture's marker comes off only on exit 0: the output goes back where a failed move leaves it, marked.
		r.remark = func() {
			if promoted {
				if uerr := unpromote(pl.root, m.staged, pl.dest, m.report, pl.repDest); uerr != nil {
					fmt.Fprintf(r.env.Stdout, "%s: the output could not be moved back to staging\n", r.name)
				}
			}
			if !pl.explicit {
				fmt.Fprintf(r.env.Stdout, "%s: output left in staging at %s\n", r.name, m.out)
			}
			if merr := atrest.WriteFile(m.marked, line); merr != nil {
				fmt.Fprintf(r.env.Stdout, "%s: the output could not be marked again\n", r.name)
			}
		}
	}
	if pl.explicit {
		return nil
	}
	step("staged", m.staged)
	if open > 0 {
		fmt.Fprintf(r.env.Stdout, "%s: output left in staging at %s\n", r.name, m.out)
		return nil
	}
	if err := promote(pl.root, m.staged, pl.dest, m.report, pl.repDest); err != nil {
		return refusal(exit.Internal, "the output could not be moved to its destination")
	}
	promoted = true
	step("promoted", pl.dest)
	return nil
}

// removing makes f remove path, whatever it is. It never takes away a directory above path: another run may be using it.
func removing(path string) func() {
	return func() { os.RemoveAll(path) }
}

// summary says where the report is, and which originals the output kept.
func (r *runner) summary(report string, kept []finding) {
	out := r.env.Stdout
	fmt.Fprintf(out, "%[1]s: report %[2]s\n%[1]s: review the report before sharing the output\n", r.name, report)
	for _, k := range kept {
		fmt.Fprintf(out, "%s: kept %s in %q at %q\n", r.name, strings.TrimPrefix(k.Matcher, keptPrefix), k.File, k.Pointer)
	}
}
