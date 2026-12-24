// SPDX-License-Identifier: BSD-3-Clause

// Package nodeclock is the clock a node runs on, and what the simulator does with a clock beyond reading it.
//
// Scaled is a node's clock: a base clock run at a scale, plus the steps an operator advanced it by. An advance of it steps
// through time as one of a clock.Driven does. Guarded is a clock whose timers' functions run through a guard, and Wait
// waits on a clock until a context ends.
package nodeclock
