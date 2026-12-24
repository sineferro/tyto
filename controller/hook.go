// SPDX-License-Identifier: BSD-3-Clause

//go:build !testhooks

package controller

import "context"

// compared is called with the digest a secret check held its input to.
func compared(secret) {}

// waits is called when an operator's call waits for a write under way, so a test can land one inside a write.
func waits() {}

// moved is called when an update moves on in its phases or ends, once its run and its Task show it.
func moved() {}

// runEnded is called once the ledger shows a run ended.
func runEnded() {}

// unlanding is called as a reset or a move takes from the controller an update nothing of which has reached the machine.
func unlanding() {}

// watching is called as an update's watcher starts, and what it returns as the watcher ends.
func watching() func() { return func() {} }

// looked is called for each report entry a refresh looks at.
func looked() {}

// writeWaits is called when a write waits for the turn of one under way or of an operator's call.
func writeWaits() {}

// posted is called once a destination has answered a push, with the push's context and whether the answer was a 2xx.
func posted(context.Context, string, bool) {}
