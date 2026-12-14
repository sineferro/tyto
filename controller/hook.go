// SPDX-License-Identifier: BSD-3-Clause

//go:build !testhooks

package controller

// compared is called with the digest a secret check held its input to.
func compared(secret) {}

// waits is called when an operator's call waits for a write under way, so a test can land one inside a write.
func waits() {}

// moved is called when an update moves on in its phases or ends, once its run and its Task show it.
func moved() {}

// runEnded is called once the ledger shows a run ended.
func runEnded() {}

// watching is called as an update's watcher starts, and what it returns as the watcher ends.
func watching() func() { return func() {} }

// writeWaits is called when a write waits for the turn of one under way or of an operator's call.
func writeWaits() {}
