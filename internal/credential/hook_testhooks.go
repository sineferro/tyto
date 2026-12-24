// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package credential

import "sync/atomic"

var steps atomic.Int64

func step(n int) { steps.Add(int64(n)) }

// Steps is how many bytes the challenge reader has read since the process began, for tests that hold its work to
// the length of what it reads.
func Steps() int64 { return steps.Load() }

var keys atomic.Int64

func stretched() { keys.Add(1) }

// Keys is how many keys have been stretched since the process began.
func Keys() int64 { return keys.Load() }
