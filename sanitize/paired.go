// SPDX-License-Identifier: BSD-3-Clause

package sanitize

import (
	"cmp"
	"errors"
	"os"
	"slices"

	"github.com/sineferro/tyto/internal/atrest"
	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/internal/rules"
)

type paired struct {
	t       *traceIn
	metrics []byte
}

func readPaired(s *settings) (*paired, error) {
	pr := &paired{}
	var err error
	if s.trace != "" {
		if pr.t, err = readTraceIn(s.trace, s.lim); err != nil {
			return nil, err
		}
	}
	if s.metrics != "" {
		if pr.metrics, err = readMetricsIn(s.metrics); err != nil {
			return nil, err
		}
	}
	return pr, nil
}

func (pr *paired) collect(c *collector, set *rules.Set, dropLogs bool) error {
	if pr.t != nil {
		if err := collectTrace(c, set, pr.t, dropLogs); errors.Is(err, errTraceChanged) {
			return err
		} else if err != nil {
			return exit.Usagef("the trace holds too many identifiers")
		}
		if err := secretsWin(c, pr.t); err != nil {
			return exit.Usagef("the trace holds too many identifiers")
		}
	}
	if pr.metrics != nil {
		var err error
		metricsText(pr.metrics, func(s string) string { err = cmp.Or(err, c.shapes(s, false, false)); return s })
		if err != nil {
			return exit.Usagef("the metrics file holds too many identifiers")
		}
	}
	return nil
}

// write writes the paired outputs and scans them, returning the scan's result.
func (pr *paired) write(j *job, s *settings) (*scanResult, *written, error) {
	w := &written{types: map[string]int{}, tagged: map[string]bool{}, opaque: map[string]bool{}, pages: map[string]bool{}}
	if pr.t != nil {
		dir, err := atrest.Open("", s.traceOut, "sanitized", pr.t.header.Start)
		if err != nil {
			return nil, nil, err
		}
		j.undo = append(j.undo, removing(dir.Path))
		if err := writeTraceOut(j.plan, w, j.c, pr.t, dir.Path); err != nil {
			if errors.Is(err, errTraceChanged) || errors.Is(err, errTraceLimit) {
				return nil, nil, err
			}
			return nil, nil, refusal(exit.Internal, "the trace could not be written")
		}
	}
	if pr.metrics != nil {
		f, err := os.OpenFile(s.metricsOut, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return nil, nil, refusal(atrest.Kind(err), "the metrics output could not be made")
		}
		j.undo = append(j.undo, func() { os.Remove(s.metricsOut) })
		_, err = f.Write(sweepMetrics(j.plan, w, pr.metrics))
		if err := errors.Join(err, f.Close()); err != nil {
			return nil, nil, refusal(exit.Internal, "the metrics output could not be written")
		}
	}
	sc, err := newScanner(scanOptions{originals: j.plan.sw.spans, regenerated: j.plan.regenerated, kept: w.kept,
		words: w.words, live: j.c.liveSet(), opaque: w.opaque, pages: w.pages, creds: j.plan.set}, j.deny)
	if err != nil {
		return nil, nil, err
	}
	var tr *traceIn
	if s.traceOut != "" {
		if tr, err = readTraceOut(s.traceOut); err != nil {
			return nil, nil, j.scanFailed(err)
		}
	}
	if err := scanPaired(sc, tr, s.metricsOut); err != nil {
		return nil, nil, j.scanFailed(err)
	}
	res, err := sc.done(j.waivers)
	return res, w, j.scanFailed(err)
}

// writePaired writes the paired outputs, with the output's own, and joins what they hold to its scan and counts.
func (j *job) writePaired(pr *paired, s *settings) error {
	if pr.t == nil && pr.metrics == nil {
		return nil
	}
	res, w, err := pr.write(j, s)
	if err != nil {
		return err
	}
	j.scanned.findings = append(j.scanned.findings, res.findings...)
	j.scanned.review = append(j.scanned.review, res.review...)
	for i, u := range res.used {
		j.scanned.used[i] = j.scanned.used[i] || u
	}
	j.written.redacted += w.redacted
	j.written.errorPages += w.errorPages
	for _, u := range w.drops {
		if !slices.Contains(j.written.drops, u) {
			j.written.drops = append(j.written.drops, u)
		}
	}
	for _, o := range []string{s.traceOut, s.metricsOut} {
		if o != "" {
			j.also = append(j.also, o)
		}
	}
	return nil
}

// stamp stamps the trace output of a clean run, if it wrote one: last, so nothing a run may still fail at follows it.
func (pr *paired) stamp(out, report string, set *rules.Set) error {
	if pr.t == nil {
		return nil
	}
	if err := stampTrace(out, report, set); err != nil {
		return refusal(exit.Internal, "the trace output could not be stamped")
	}
	return nil
}
