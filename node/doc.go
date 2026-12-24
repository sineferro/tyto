// SPDX-License-Identifier: BSD-3-Clause

// Package node composes one node: its machine, controllers, views and operator listener, and binds and serves nodes.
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
// A node with an emulated BMC still composes its simulated life behind the firmware: that life answers the firmware's
// links, keeps the clock the firmware reads and sets, and is what status reads of the BMC's controller.
//
// The Redfish socket outlives every life and suits the state of the surface it serves before whoever changed that state
// goes on. While the surface is stuck the socket accepts nothing, so a client's connect completes and nothing reads
// what it sends. While it is crashed or restarting the listener is closed and the port kept by a bound socket that does
// not listen, so connections are refused and no other process takes the port; a connection taken before a crash or
// restart is reset. Keeping a port without listening is proved on Linux only, so elsewhere the node accepts each
// connection and resets it, and logs that it does.
package node
