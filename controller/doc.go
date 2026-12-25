// SPDX-License-Identifier: BSD-3-Clause

// Package controller is the simulated management controller: one per answering controller of a node.
//
// A controller holds what is its own: its identity, readiness, sessions, durable state and the settings it accepted
// until the machine consumes them. It holds none of the machine's state. A read answers on a view of the machine, or on
// the copy a stale surface froze, chosen as the read takes its view (Request.Stale); a write is judged on the machine
// as it stands and reaches it only through the machine's API, so readiness, lockdown and session limits always apply.
//
// A function that takes a View may answer from what a stale surface copied: the machine, what each controller held of its own
// and the metric report entries. One that takes a machine.Instant answers from the machine alone, or judges a write.
//
// What it does with a firmware image is package update's; how a request reaches that, and what it is answered, is here.
//
// # Files
//
// Do, in controller.go, is where a request comes in and is the place to begin: it takes a write's turn (turn.go), reads the view
// (view.go), judges who asks (sessions.go, accounts.go, privilege.go, auth.go) and dispatches, to a relay (relay.go) or here.
// request.go: what it is handed and gives; requestlog.go: the log of it; recorded.go: the capture that it answers from;
// options.go: what New takes. From there, by what is asked:
//
//   - a read: query.go, over what a capture's place shows of the machine: binding.go, words.go, cadence.go, wallclock.go and
//     apart.go; tags.go: the tag it is given; memory.go: what of the controller's own a stale surface copies
//   - a write: write.go, by the rules of write_rules.go over what write_body.go reads in its body, with settings.go,
//     readonly.go and advertised.go for what may be set and to what; unmodelled.go: the list of those the model cannot carry
//     out; errors.go: every refusal
//   - an update and its Tasks: update.go, task.go; an event: eventlog.go, subscribe.go; a metric report: report.go
//   - reset.go: the controller's own resets, factory default and lockdown, as an operator or a client asks them
//   - durable.go and durable_form.go: what outlives a restart, saved and restored; certificate.go: the service certificate
//   - certificates.go: the collections that clients post certificates to
//   - ipmi.go: what it holds for IPMI, and ipmi_table.go, the table the surface reads and writes; each other ipmi_ file is one
//     kind of its records or commands
//
// # Locks
//
// They are taken in one order. The writer turn comes before any mutex, and none is held while it is waited for. Where a
// mutex is held as another is taken, the first of each of these pairs comes first: a table's and the controller's (wmu),
// for the configuration store it reads and the request it records; that of the query checks and the logs'. A machine act
// runs the machine's hooks before it returns, the sensors' among them, so a mutex held over an act, as an update.Runner's is
// over a flash, comes before theirs, and no hook may take it.
package controller
