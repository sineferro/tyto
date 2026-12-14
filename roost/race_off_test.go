// SPDX-License-Identifier: BSD-3-Clause

//go:build !race

package roost

// RaceDetector says whether the race detector is on. A test that counts what one goroutine allocates skips under it:
// the detector's own bookkeeping is counted too.
const RaceDetector = false
