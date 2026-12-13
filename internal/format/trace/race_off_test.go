// SPDX-License-Identifier: BSD-3-Clause

//go:build !race

package trace

// RaceDetector says whether the race detector is on. A test of a reader or writer on one goroutine skips under it:
// the detector sees only what goroutines share, and its time goes to the tests where they do.
const RaceDetector = false
