// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"context"
	"io"

	"github.com/sineferro/libhootl/net/wire"
)

// Request is one protocol request as a view hands it over: the path and query undecoded, the body read in full.
// Three hands fill it, in the order of its fields: the view sets those down to Lost, the node that serves the view sets
// Stale and Clocked, and the controller keeps what is unexported.
//
// Write is the body of a PATCH, PUT, POST or DELETE as the view parsed it; nil for any other method, and for a
// body that is not one JSON object within the view's bounds. Unread marks a request whose declared body was over
// the view's cap: its body was never read, and the view closes the connection once it is answered.
type Request struct {
	Method, Path, RawQuery string
	Header                 []wire.Header
	Body                   []byte
	Write                  *Write
	Unread                 bool
	Fault                  string // the protocol fault the view applies to it, which the log marks; "" for none
	// Stream is the body of a request the controller reads itself, exactly Length bytes: Body, Write and Unread are
	// then not set, but by a view that had read the body before it knew how it would be taken. A body left unread closes
	// the connection once the request is answered.
	Stream io.Reader
	Length int64
	// Abort ends the reads of Stream at once, as a client that went away would, so that nothing waits on a slow one.
	Abort func()
	// Lost is how many times the surface had lost the sessions it held as it handed the request over, as EndSessions
	// counts them; 0 for a surface that never does.
	Lost int

	// Stale gives what a stale surface froze, or nil while it is not stale: a read answers on it in place of the machine.
	// It is asked as the read takes its view, after any wait, and set for reads alone: a write is judged on the machine
	// as it stands.
	Stale func() *Frozen
	// Clocked, where given, ends as the request is to wait for the controller's clock no longer: one that does is then not
	// answered.
	Clocked context.Context

	frozen *Frozen // what Stale gave as the read last took its view
	by     string  // the id of the account it was authenticated as
}

// Answer is what the controller says, before any protocol framing.
type Answer struct {
	Status int
	Header []wire.Header
	Body   []byte
	Parts  [][]byte // a body built in parts, written after Body
	// Feed is a body that goes on: each part sent on it is written as it comes, after Body and Parts and with no length,
	// until it is closed, the client goes or the life of the answer's controller ends.
	Feed <-chan []byte
	Done func() // when set, called once the answer is written or dropped
	// Waited, when set, is called by a listener as it begins to write the answer. It has hurry called when a move or a
	// restore begins to wait for the answer to be written, at once where one does already.
	Waited func(hurry func())
	Pinned bool   // an operator's pin changed it, or it set one
	Coding string // the content coding the view sends the body in, gzip or deflate; empty for none
	// Unanswered is no answer at all: the controller is down, and the view drops the connection.
	Unanswered bool
	// Standin is this controller's not-ready answer in place of a relayed one that is down, booting or shut: nothing
	// placed on the relayed controller, such as a fault, answers through it.
	Standin bool
}
