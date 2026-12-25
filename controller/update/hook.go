// SPDX-License-Identifier: BSD-3-Clause

//go:build !testhooks

package update

// moved is called when an update moves on in its phases or ends, once its run and its Task show it, and when a Task that waits
// for a choice ends.
func moved() {}

// runEnded is called once the ledger shows a run ended.
func runEnded() {}

// unlanding is called as a reset or a move takes from the controller an update nothing of which has reached the machine.
func unlanding() {}

// watching is called as an update's watcher starts, and what it returns as the watcher ends.
func watching() func() { return func() {} }
