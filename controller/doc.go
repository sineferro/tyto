// SPDX-License-Identifier: BSD-3-Clause

// Package controller is the simulated management controller: one per answering controller of a node.
//
// A controller holds what is its own: its identity, readiness, sessions, durable state and the settings it accepted
// until the machine consumes them. It holds none of the machine's state. A read answers on a view of the machine, or on
// the copy a stale surface froze, chosen as the read takes its view (Request.Stale); a write is judged on the machine
// as it stands and reaches it only through the machine's API, so readiness, lockdown and session limits always apply.
//
// The view a read is answered on may be more than the machine's: a stale surface's frozen view takes its place, a view
// may be a Remembering one, which shows what its controllers held, and a Sampled one, which holds the metric report
// entries, and an answer of this controller's times it, so that it tells one time throughout. Each is found by a type
// assertion on the view beneath the timing, so no signature says that a read may answer from a memory.
//
// What it does with a firmware image is package update's; how a request reaches that, and what it is answered, is here.
//
// Locks are taken in one order. The writer turn comes before any mutex, and none is held while it is waited for. Where a
// mutex is held as another is taken, the first of each of these pairs comes first: a table's and the controller's (wmu),
// for the configuration store it reads and the request it records; that of the query checks and the logs'. A machine act
// runs the machine's hooks before it returns, the sensors' among them, so a mutex held over an act, as an update.Runner's is
// over a flash, comes before theirs, and no hook may take it.
package controller
