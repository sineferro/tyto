// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package hooks

import (
	"sync"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/format/capdir"
)

var (
	workMu        sync.Mutex
	work          = map[string]int64{}
	onStep        slot[func(step, path string)]
	sanitizeClock slot[clock.Clock]
	pinned        slot[[]string]
	decodeBudget  slot[int64]
	bodyCap       slot[int64]
	onBounds      slot[func(at, dir string, b *capdir.Bounds)]
	onTrace       slot[func(lines *int, total, body *int64)]
	traceCost     slot[int64]
	onKey         slot[func(key []byte)]
)

// OnSanitizePinned adds sums, SHA-256 in lower-case hex, to the pinned public documents that sanitize and verify
// leave unscanned, beside the shipped list. nil undoes it.
func OnSanitizePinned(sums []string) { pinned.set(append([]string(nil), sums...)) }

// SanitizePinned is the sums OnSanitizePinned added.
func SanitizePinned() []string { return append([]string(nil), pinned.get()...) }

// OnSanitizeDecodeBudget sets the bytes a run may decode from coded bodies in all; 0 undoes it.
func OnSanitizeDecodeBudget(n int64) { decodeBudget.set(n) }

// SanitizeDecodeBudget is the budget OnSanitizeDecodeBudget set, else real.
func SanitizeDecodeBudget(real int64) int64 {
	if n := decodeBudget.get(); n != 0 {
		return n
	}
	return real
}

// OnSanitizeBodyCap sets the most bytes a coded body may decode to; 0 undoes it.
func OnSanitizeBodyCap(n int64) { bodyCap.set(n) }

// SanitizeBodyCap is the cap OnSanitizeBodyCap set, else real.
func SanitizeBodyCap(real int64) int64 {
	if n := bodyCap.get(); n != 0 {
		return n
	}
	return real
}

// OnSanitizeBounds sets f to change the bounds each capture directory a run opens is read under: at is "input" for
// the input or its working copy, "read back" for a converted input's swept copy read back to be written in its form,
// and "output" for the output read to be scanned; dir is the directory. nil clears it.
func OnSanitizeBounds(f func(at, dir string, b *capdir.Bounds)) { onBounds.set(f) }

// SanitizeBounds is b as the function OnSanitizeBounds set leaves it.
func SanitizeBounds(at, dir string, b capdir.Bounds) capdir.Bounds {
	if f := onBounds.get(); f != nil {
		f(at, dir, &b)
	}
	return b
}

// OnSanitizeTraceBounds sets f to change the bounds a run reads a recorded trace under: its lines after the header,
// the bytes of the trace and its sidecars in all, and the bytes of one sidecar. nil clears it.
func OnSanitizeTraceBounds(f func(lines *int, total, body *int64)) { onTrace.set(f) }

// SanitizeTraceBounds is the bounds as the function OnSanitizeTraceBounds set leaves them.
func SanitizeTraceBounds(lines int, total, body int64) (int, int64, int64) {
	if f := onTrace.get(); f != nil {
		f(&lines, &total, &body)
	}
	return lines, total, body
}

// OnSanitizeTraceCost sets the decoded cost a recorded trace is read under; 0 undoes it.
func OnSanitizeTraceCost(n int64) { traceCost.set(n) }

// SanitizeTraceCost is the cost OnSanitizeTraceCost set, else real.
func SanitizeTraceCost(real int64) int64 {
	if n := traceCost.get(); n != 0 {
		return n
	}
	return real
}

// OnSanitizeClock makes the sanitize command read c in place of the real clock. nil undoes it.
func OnSanitizeClock(c clock.Clock) { sanitizeClock.set(c) }

// SanitizeClock is the clock the sanitize command reads: the one given to OnSanitizeClock, else real.
func SanitizeClock(real clock.Clock) clock.Clock {
	if c := sanitizeClock.get(); c != nil {
		return c
	}
	return real
}

// SanitizeWork adds n steps to the bounded work the sanitizer names: "decoded" for the bytes inflated from coded
// bodies.
func SanitizeWork(name string, n int) {
	workMu.Lock()
	defer workMu.Unlock()
	work[name] += int64(n)
}

// SanitizeWorkDone is the steps counted under name since the last ResetSanitizeWork.
func SanitizeWorkDone(name string) int64 {
	workMu.Lock()
	defer workMu.Unlock()
	return work[name]
}

// ResetSanitizeWork clears every count.
func ResetSanitizeWork() {
	workMu.Lock()
	defer workMu.Unlock()
	clear(work)
}

// OnSanitizeStep sets f to run at each step the sanitizer names, with the path the step is about where it has one:
// "read" as it reads a body to collect and "write" as it writes one, with no path; "converted" once a converted
// input's working copy is written and before it is read, with that copy's directory; "held" once a capture
// directory input is read and held, before the output is written, with the input; "output" once the output's
// place is made and before anything is written there, with that place; "staged" once a default output is complete
// in staging and before it moves, with the staged output. nil clears it.
func OnSanitizeStep(f func(step, path string)) { onStep.set(f) }

// SanitizeStep runs the function OnSanitizeStep set, if any.
func SanitizeStep(step, path string) {
	if f := onStep.get(); f != nil {
		f(step, path)
	}
}

// OnSanitizeKey sets f to see each key a run draws for want of one given, and to change it in place. nil clears it.
func OnSanitizeKey(f func(key []byte)) { onKey.set(f) }

// SanitizeKey passes a key a run has drawn to the function OnSanitizeKey set.
func SanitizeKey(key []byte) {
	if f := onKey.get(); f != nil {
		f(key)
	}
}
