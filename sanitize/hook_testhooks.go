// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package sanitize

import (
	"cmp"
	"sync"
	"sync/atomic"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/format/trace"
)

// OnPinned adds sums, SHA-256 in lower-case hex, to the pinned public documents that sanitize and verify
// leave unscanned, beside the shipped list. nil undoes it.
func OnPinned(sums []string) {
	c := append([]string(nil), sums...)
	summed.Store(&c)
}

var summed atomic.Pointer[[]string]

func extraPinned() []string {
	if p := summed.Load(); p != nil {
		return append([]string(nil), *p...)
	}
	return nil
}

// OnDecodeBudget sets the bytes a run may decode from coded bodies in all; 0 undoes it.
func OnDecodeBudget(n int64) { budgeted.Store(n) }

var budgeted atomic.Int64

func decodeBudget() int64 { return cmp.Or(budgeted.Load(), maxInput) }

// OnBodyCap sets the most bytes a coded body may decode to; 0 undoes it.
func OnBodyCap(n int64) { capped.Store(n) }

var capped atomic.Int64

func decodeCap() int64 { return cmp.Or(capped.Load(), maxDecoded) }

// OnBounds sets f to change the bounds each capture directory a run opens is read under: at is "input" for
// the input or its working copy, "read back" for a converted input's swept copy read back to be written in its form,
// and "output" for the output read to be scanned; dir is the directory. nil clears it.
func OnBounds(f func(at, dir string, b *capdir.Bounds)) { bounding.Store(&f) }

var bounding atomic.Pointer[func(at, dir string, b *capdir.Bounds)]

func bounded(at, dir string, b capdir.Bounds) capdir.Bounds {
	if f := bounding.Load(); f != nil && *f != nil {
		(*f)(at, dir, &b)
	}
	return b
}

// OnTraceBounds sets f to change the bounds a run reads a recorded trace under: its lines after the header,
// the bytes of the trace and its sidecars in all, and the bytes of one sidecar. nil clears it.
func OnTraceBounds(f func(lines *int, total, body *int64)) { tracing.Store(&f) }

var tracing atomic.Pointer[func(lines *int, total, body *int64)]

func traceBounded(lines int, total, body int64) (int, int64, int64) {
	if f := tracing.Load(); f != nil && *f != nil {
		(*f)(&lines, &total, &body)
	}
	return lines, total, body
}

// OnTraceCost sets the decoded cost a recorded trace is read under; 0 undoes it.
func OnTraceCost(n int64) { costed.Store(n) }

var costed atomic.Int64

func traceCost() int64 { return cmp.Or(costed.Load(), trace.RunLimits.Cost) }

// OnClock makes the sanitize command read c in place of the real clock. nil undoes it.
func OnClock(c clock.Clock) { clocked.Store(&c) }

var clocked atomic.Pointer[clock.Clock]

func runClock(real clock.Clock) clock.Clock {
	if c := clocked.Load(); c != nil && *c != nil {
		return *c
	}
	return real
}

var (
	workMu sync.Mutex
	work   = map[string]int64{}
)

func counted(name string, n int) {
	workMu.Lock()
	defer workMu.Unlock()
	work[name] += int64(n)
}

// WorkDone is the steps counted under name since the last ResetWork: "decoded" counts the bytes inflated from coded
// bodies, "offsets" those read of the strings that hold JSON to tell where in one a value stands.
func WorkDone(name string) int64 {
	workMu.Lock()
	defer workMu.Unlock()
	return work[name]
}

// ResetWork clears every count.
func ResetWork() {
	workMu.Lock()
	defer workMu.Unlock()
	clear(work)
}

// OnStep sets f to run at each step the sanitizer names, with the path the step is about where it has one:
// "read" as it reads a body to collect and "write" as it writes one, with no path; "converted" once a converted
// input's working copy is written and before it is read, with that copy's directory; "held" once a capture
// directory input is read and held, before the output is written, with the input; "output" once the output's
// place is made and before anything is written there, with that place; "staged" once a default output is complete
// in staging and before it moves, with the staged output. nil clears it.
func OnStep(f func(step, path string)) { stepping.Store(&f) }

var stepping atomic.Pointer[func(step, path string)]

func step(name, path string) {
	if f := stepping.Load(); f != nil && *f != nil {
		(*f)(name, path)
	}
}

// OnKey sets f to see each key a run draws for want of one given, and to change it in place. nil clears it.
func OnKey(f func(key []byte)) { drawing.Store(&f) }

var drawing atomic.Pointer[func(key []byte)]

func drewKey(key []byte) {
	if f := drawing.Load(); f != nil && *f != nil {
		(*f)(key)
	}
}
