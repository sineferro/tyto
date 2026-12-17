// SPDX-License-Identifier: BSD-3-Clause

// Package machine is the machine API: what every machine offers its observers.
//
// A machine holds the truth of one node: power, resets, boot settings, firmware slots and signals. Every surface and
// controller reads and changes it through this API, and none keeps a copy of its own but the one a stale surface
// answers reads from, which writes never touch.
//
// Core has one writer. It applies each command, and each transition that falls due, whole, and publishes a view that
// never changes once published, so a reader sees the machine before a step or after it, never inside one. A Hook runs
// on the same writer for one controller: it may answer a command as applied without the machine taking it, and land
// what it held back inside a later step, so that no reader, a snapshot included, sees the machine between a step and
// what the step lands. An operator's physical act is never refused, but a write to a computer's console is its
// host's act, refused while the host does not run. A request from a controller passes the machine's guards and may be
// refused.
//
// A computer has a serial console, which is no state of the machine: no view, event or snapshot holds it. What its host
// writes is a stream that a reader follows from a position, and what is typed to the host waits for the host to read it.
// Each is bounded, and neither a reader that falls behind nor one that types too fast ever holds the machine up. Whether the
// host runs, which it must to write and to be typed to, is told there too: a reset may hold it while its power stays on.
//
// A snapshot is taken between steps, once every transition due by then is applied. Restoring one is two calls: Prepare
// reads and checks it within fixed bounds, changing nothing, and Install then makes it the state as one step, failing
// only on a machine that has stopped. A caller checks everything else it restores alongside between the two, so that a
// refusal anywhere leaves the machine as it was.
package machine
