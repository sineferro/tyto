// SPDX-License-Identifier: BSD-3-Clause

//go:build !testhooks

package sanitize

import (
	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/format/trace"
)

// counted adds n to the work named, which tests hold to a bound.
func counted(string, int) {}

// step marks a step of the run, about path where it has one, where tests inject a fault or look.
func step(string, string) {}

// runClock is the clock a run reads, which tests may drive.
func runClock(real clock.Clock) clock.Clock { return real }

// extraPinned are the public document sums tests add.
func extraPinned() []string { return nil }

// decodeBudget is the bytes a run may decode from coded bodies in all.
func decodeBudget() int64 { return maxInput }

// decodeCap is the most bytes a body decodes to.
func decodeCap() int64 { return maxDecoded }

// bounded is b as tests leave it, for the capture directory at dir opened as at names.
func bounded(_, _ string, b capdir.Bounds) capdir.Bounds { return b }

func traceBounded(lines int, total, body int64) (int, int64, int64) { return lines, total, body }

// traceCost bounds what a trace's records cost decoded, all of which a run holds: what a recording run writes.
func traceCost() int64 { return trace.RunLimits.Cost }

// drewKey passes a key a run drew to the tests, which may read or fix it.
func drewKey([]byte) {}
