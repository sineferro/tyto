// SPDX-License-Identifier: BSD-3-Clause

// Package node runs one node: its machine, controllers, views and operator listener, and binds and serves nodes. What the
// machine and the controllers are made of, from the start's platform and capture, is package blueprint's.
//
// A node lives one life after another. A panic in any of its units ends the life, and the next starts as after a reset
// of its controllers, which keep their durable state (on a replay, as after an AC restore); a level move ends it too.
// What carries across a restart is listed on Node, and across a move in the operator guide. The schedule of acts
// belongs to the node, not to a life: a restart or a move leaves it as it is.
//
// A move to another level is one step to the node's clients. A request already past the life's door leaves it only
// once its answer has been written, so a move cuts an answer on its way out only where its client has not read it
// within one socket guard of the move's start to wait, or of the answer's own start where that is later. A request
// that comes while the move waits for those waits too: once the move is made it is refused at its connection, never
// answered at the old level, and where the move fails it goes on at the old level, its session intact. The operator
// API stays open while a move waits for its requests, since one of them may wait on node time only the operator
// moves; it is held off only while the state is taken and handed over, and what falls due on the machine meanwhile
// happens once, on the machine the node goes on with. A restore of a snapshot is one step in the same way, through
// the same door, but the life goes on: a request that waited for it is answered on the state restored, or on the old
// one where it fails.
//
// What wires an emulated controller to the node is package board's: the node hands it a few values and functions, and drives
// it as it does the simulated one. A node with an emulated BMC still composes its simulated life behind the firmware: that life
// answers the firmware's links, keeps the clock the firmware reads and sets, and is what status reads of the BMC's controller.
//
// The Redfish socket outlives every life and suits the state of the surface it serves before whoever changed that state
// goes on. While the surface is stuck the socket accepts nothing, so a client's connect completes and nothing reads
// what it sends. While it is crashed or restarting the listener is closed and the port kept by a bound socket that does
// not listen, so connections are refused and no other process takes the port; a connection taken before a crash or
// restart is reset. Keeping a port without listening is proved on Linux only, so elsewhere the node accepts each
// connection and resets it, and logs that it does.
//
// # Files
//
// New and the Node it builds are in node.go, the place to begin; nodes.go has several nodes at once. From there:
//
//   - compose.go, model.go: the controllers of a life, and the machine they run on; relay.go: the way from one controller to
//     another
//   - lives.go: a life from its start to its end, and what follows a panic; surface.go: the lives of its surfaces
//   - gate.go: the sockets, with port.go and the port_ files for what each system can do; hooked.go: a request from the door of
//     a life to its answer; query.go: the bounds of an expand; lan.go and the ipmi files: IPMI over LAN
//   - level.go, selflevel.go: a move to another level, asked for or found; snapshot.go, snapshot_form.go: a snapshot and its
//     restore, where package operator holds one taken to be kept; turn.go: what takes these one at a time
//   - admin.go: the operator listener; operate.go: the operator's acts, with those of a kind of their own in pins.go, updates.go,
//     attest.go, schedule.go and preload.go; status.go, machine_reads.go: what the operator reads, where the status files
//     of package blueprint say what the node was bound to; refused.go: what a node with an emulated BMC refuses
//   - numbers.go, stated.go: the numbers of the hardware, and those that a start states; swap.go: a part replaced, taken out or
//     put back; machine_structure.go: what the machine is made of
//   - host.go, host_identity.go: the virtual machine that runs the host, and what it is told it is; host_setup.go: the seeds of
//     its guests' setup; host_state.go, host_told.go: what a guest is told of the machine
//   - bmc.go: what a node asks of whatever answers as its BMC; emulated.go, emulated_link.go, emulated_numbers.go: one
//     run from its firmware, which package board wires to the machine
//   - check.go: what a node would refuse, found with none bound
//
// # Locks
//
// Who waits for more than one of a node's locks takes them in the order turn, opmu, mu. The turn is held by a level move, a
// restore or a self-levelling, one at a time, and through its wait for the requests under way. opmu is held by the operator's
// acts, calls and snapshots, by each restart, and by the holder of the turn only while it takes the state. mu guards fields
// alone. A snapshot that the operator API is to keep is taken with a lock of that API's own held, before any of these. What
// settles an operator's act gives up its wait for a turn whose holder waits for requests, since one of those may wait on node
// time that only the operator moves.
package node
