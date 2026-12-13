// SPDX-License-Identifier: BSD-3-Clause

//go:build !testhooks

package node

import (
	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/controller"
)

// crashPoint is the test's hook on node index entering unit, or reaching "listed" once a panic is listed, which may
// block or panic there.
func crashPoint(int, string) {}

// started is the test's hook on a node's start, which may refuse it.
func started() error { return nil }

// writeClasses are where the BMC lands a write to each property the family's data classifies, which only a test sets:
// none, so that every write to a property is refused as one with a machine effect.
func writeClasses() map[controller.Place]controller.WriteRule { return nil }

// snapshotFault is the test's hook on a snapshot being taken, which may fail it.
func snapshotFault() error { return nil }

// livesClock is what a node's lives are timed and paused on: the wall clock.
func livesClock() clock.Clock { return clock.Real() }
