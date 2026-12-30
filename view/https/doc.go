// SPDX-License-Identifier: BSD-3-Clause

// Package https is the Redfish view: the HTTPS listener that hands each request to its controller.
//
// Three deadlines bound what a client can hold. The socket guard, on wall time, covers the handshake with the first
// request, each later head and body, each read of a streamed body and each part of an answer written; no other read
// is timed while the controller answers, a connection is held or an answer's body goes on. An answer that a level
// move or a restore waits for has one guard for all that is left of it, from when the wait began, or from its first
// byte where that came later. A streamed body has besides a time for the whole of it, its length at 1 MiB a second
// plus one guard. A connection that ends with a body unread goes on for a second at most, or one guard where that is
// shorter, so that its client can still read the answer. A plain stream, of the node's own making, has no read deadline:
// a write on it that stalls, on the node's clock, closes it.
package https
