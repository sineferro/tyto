// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
)

// event is the part of a go test -json event that shard reads.
type event struct {
	Action  string
	Package string
	Test    string
	Output  string
	Elapsed float64
}

// sink takes the events of the merged run, each with the line it came in on.
type sink interface {
	emit(ev event, line []byte)
}

// sinks hands every event to each of its sinks.
type sinks []sink

func (s sinks) emit(ev event, line []byte) {
	for _, k := range s {
		k.emit(ev, line)
	}
}

// jsonSink writes the merged run as go test -json, which gatecheck reads as it reads one run.
type jsonSink struct{ w io.Writer }

func (s *jsonSink) emit(_ event, line []byte) {
	_, _ = s.w.Write(append(bytes.TrimRight(line, "\n"), '\n'))
}

// textSink prints what go test prints without -v: a failed test's output, and what a package says outside its tests.
type textSink struct {
	w    io.Writer
	bufs map[string][]string // by package and test: two packages may name a test alike
}

func (s *textSink) emit(ev event, _ []byte) {
	if ev.Test == "" {
		if ev.Action == "output" && (strings.HasPrefix(ev.Output, "FAIL\t") || strings.HasPrefix(ev.Output, "ok  \t")) {
			s.unfinished(ev.Package, strings.HasPrefix(ev.Output, "FAIL\t"))
		}
		if (ev.Action == "output" || ev.Action == "build-output") && ev.Output != "PASS\n" {
			_, _ = io.WriteString(s.w, ev.Output)
		}
		return
	}
	key := ev.Package + "\x00" + ev.Test
	switch ev.Action {
	case "output":
		s.bufs[key] = append(s.bufs[key], ev.Output)
	case "fail":
		_, _ = io.WriteString(s.w, strings.Join(s.bufs[key], ""))
		fallthrough
	case "pass", "skip":
		delete(s.bufs, key)
	}
}

// unfinished drops the output of pkg's tests that never ended, printing it first when pkg failed: a test the binary's
// timeout cut short ends with no event of its own, and its output holds the dump that names where it hung.
func (s *textSink) unfinished(pkg string, show bool) {
	var keys []string
	for k := range s.bufs {
		if strings.HasPrefix(k, pkg+"\x00") {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	for _, k := range keys {
		if show {
			_, _ = io.WriteString(s.w, strings.Join(s.bufs[k], ""))
		}
		delete(s.bufs, k)
	}
}

// state is one sharded package's side of the merge: it passes its shards' events on, folds their package results
// into one, and holds what each top-level test did, so finish can fail a run that dropped or doubled a test.
type state struct {
	pkg     string
	listed  []string
	seen    map[string]int
	elapsed map[string]float64
	failed  bool
	total   float64
	oks     int // the shards' ok lines, and how many of them came from the test cache
	cached  int
}

func newState(pkg string, listed []string) *state {
	return &state{pkg: pkg, listed: listed, seen: map[string]int{}, elapsed: map[string]float64{}}
}

// handle passes one shard line on, but for the shards' own package results and their closing PASS and ok lines, which
// finish writes once for all of them.
func (s *state) handle(line []byte, out sink) error {
	var ev event
	if err := json.Unmarshal(line, &ev); err != nil {
		return fmt.Errorf("not go test -json output: %w", err)
	}
	if ev.Test == "" {
		switch ev.Action {
		case "start":
		case "pass", "skip", "fail":
			s.failed = s.failed || ev.Action == "fail"
			s.total = max(s.total, ev.Elapsed)
		case "output":
			switch {
			case strings.HasPrefix(ev.Output, "ok  \t"):
				s.oks++
				if strings.Contains(ev.Output, "(cached)") {
					s.cached++
				}
			case ev.Output != "PASS\n" && ev.Output != "FAIL\n" && !strings.HasPrefix(ev.Output, "FAIL\t"):
				out.emit(ev, line)
			}
		default:
			out.emit(ev, line)
		}
		return nil
	}
	if !strings.Contains(ev.Test, "/") && (ev.Action == "pass" || ev.Action == "fail" || ev.Action == "skip") {
		s.seen[ev.Test]++
		s.elapsed[ev.Test] = max(s.elapsed[ev.Test], ev.Elapsed)
	}
	out.emit(ev, line)
	return nil
}

// finish writes the package's one result, a fail when any shard failed or any listed test did not run exactly once,
// and returns what was wrong with the cover.
func (s *state) finish(out sink) (problems []string) {
	for _, n := range s.listed {
		if c := s.seen[n]; c != 1 {
			problems = append(problems, fmt.Sprintf("%s: %s ran %d times, want once", s.pkg, n, c))
		}
	}
	s.failed = s.failed || len(problems) > 0
	action, word := "pass", "ok  "
	if s.failed {
		action, word = "fail", "FAIL"
	}
	took := fmt.Sprintf("%.3fs", s.total)
	if s.oks > 0 && s.cached == s.oks {
		took = "(cached)"
	}
	for _, ev := range []event{
		{Action: "output", Package: s.pkg, Output: fmt.Sprintf("%s\t%s\t%s\n", word, s.pkg, took)},
		{Action: action, Package: s.pkg, Elapsed: s.total},
	} {
		line, _ := json.Marshal(ev)
		out.emit(ev, line)
	}
	return problems
}
