// SPDX-License-Identifier: BSD-3-Clause

// Package clock is the one source of time for tyto's logic. Code that reads the time or waits takes a Clock and never
// the time package's wall clock, so that a test can supply the time and the code runs the same under it.
//
// Real is the wall clock. Driven is a clock that moves only when a test calls Advance, firing the timers that come due.
// Scaled is a node's clock: a base clock run at a scale, plus the steps an operator advanced it by. Shifted is a clock
// read a fixed duration ahead of or behind.
//
// An advance, of a Driven or a Scaled clock alike, steps through time. It stops at each instant a timer falls due on
// its way, where Now reads that instant and every timer due then fires, the functions of those due together in the
// order they were armed; a timer a fired function arms that falls due within the advance fires in turn, inside it; Now
// then reads the target. So what timers and their functions do never depends on how finely a test or an operator steps
// the clock: one advance of an hour and sixty of a minute fire them at the same instants. Only what another goroutine
// does in reaction to a fire can fall between the steps of the one and after the other.
//
// The fake-time rule: a test drives a Driven clock and waits on events, never on time. The classic flake is to advance
// the clock before the code under test has reached its wait point, so the timer it would have armed is armed afterwards
// and never fires. A test therefore waits with Driven.BlockUntil for the timer to be armed, and only then advances.
// BlockUntil counts every pending timer, whoever armed it, so a count already met by some other timer proves nothing
// about the one the test waits for. A timer the code arms on another goroutine in reaction to a fire may be armed after
// the advance ends, so one BlockUntil and one Advance over several such deadlines races: a test advances one deadline
// at a time, waiting before each. The timeouts of BlockUntil, and of the other waits tests make, run on the wall clock
// and only bound a test that has already failed.
//
// A guard that bounds tyto's own resources rather than modelling the machine, such as a socket deadline or the pause
// between quick restarts, runs on the wall clock, since a node clock may stand still for as long as the operator leaves
// it.
//
// Package testing/synctest is for bounding a timer that cannot be injected, such as one inside the standard library,
// and for nothing else. Capture's tests still use synctest where the run takes a Clock, and are to move to Driven.
package clock
