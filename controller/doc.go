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
// A firmware update hashes its image as it streams and keeps none of it. Where its set states phases, an update that
// sets versions runs them on the node clock: the transfer is the request itself, the verify takes its stated time, the
// machine then flashes every image in one act, all or none, and the new images wait for the reset that realises them. A
// second update is refused in the busy form from the first's transfer to the end of its apply. What else is refused
// from the verify to the end of the apply is the set's lock, roost data: its own Manager reset, every other write, both
// or neither, since the Redfish standard requires no lock. The lock judges only requests; an operator's reset of the
// controller stands for one nothing can refuse. Whether an apply survives is the machine's to say: it ends early only
// where a power change or a reset reaches the part it writes, as the machine's chart states. A reset of the controller
// loses its Tasks and abandons the updates still verifying, and reaches the parts it flashes as any reset does.
//
// An operator's stall holds an update in the phase it names, the phase's effect on the machine held back with it, so
// that a test can meet a BMC whose update hangs. A clear runs the held phase whole from then; a reset of the controller
// or a crash abandons an update held before its activate, and ends a stall in activate, whose update goes on.
//
// Where the platform states firmware steps, an update that sets versions is judged against them at acceptance, after
// the image's own rules, on what the machine would hold once everything staged is active, the slots it writes and the
// images pending or applying included. It is judged from the one bundle the active slots match, else from the node's. A
// result that is one bundle's is taken where that bundle may follow; any other is judged only by what it changes, so a
// part off every bundle that the update leaves alone never blocks it (machine/fw's Allowed).
//
// Locks are taken in one order. The writer turn comes before any mutex, and none is held while it is waited for. Where a
// mutex is held as another is taken, the first of each of these pairs comes first: a table's and the controller's (wmu),
// for the configuration store it reads and the request it records; the update state's (updating.mu) and the ledger's; that
// of the query checks and the logs'. A machine act runs the machine's hooks before it returns, the sensors' among them, so
// a mutex held over an act, as updating.mu is over a flash, comes before theirs, and no hook may take it.
package controller
