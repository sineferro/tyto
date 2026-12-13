// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package sanitize

import (
	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/format/trace"
	"github.com/sineferro/tyto/testing/hooks"
)

func counted(name string, n int) { hooks.SanitizeWork(name, n) }

func step(name, path string) { hooks.SanitizeStep(name, path) }

func runClock(real clock.Clock) clock.Clock { return hooks.SanitizeClock(real) }

func extraPinned() []string { return hooks.SanitizePinned() }

func decodeBudget() int64 { return hooks.SanitizeDecodeBudget(maxInput) }

func decodeCap() int64 { return hooks.SanitizeBodyCap(maxDecoded) }

func bounded(at, dir string, b capdir.Bounds) capdir.Bounds { return hooks.SanitizeBounds(at, dir, b) }

func traceBounded(lines int, total, body int64) (int, int64, int64) {
	return hooks.SanitizeTraceBounds(lines, total, body)
}

func traceCost() int64 { return hooks.SanitizeTraceCost(trace.RunLimits.Cost) }

func drewKey(key []byte) { hooks.SanitizeKey(key) }
