// SPDX-License-Identifier: BSD-3-Clause

//go:build !testhooks

package record

import "net"

func flushed(int) {}

// stamped is called with "sent" or "first" once the clock has been read for that stamp, and with "answer" as the
// final head of the answer is about to reach the client.
func stamped(int, string) {}

// arrived is called once a request has arrived, before it goes upstream.
func arrived(int) {}

// writing is called as the writer takes the line of request seq, before it writes it.
func writing(int) {}

// read is called once a connection has read a request, before it takes it on.
func read() {}

// listening is called as a run is about to bind its listener.
func listening() {}

// roleRequest is called as the role read is about to ask for path, before it looks at its connection, with how to
// ask that connection whether it has spoken or ended, nil when there is none.
func roleRequest(string, func() (bool, <-chan struct{})) {}

// takingOn is called in the accepting goroutine as a client connection begins to be read.
func takingOn() {}

// roleStarted is called in the request's goroutine once its answer has started the role read.
func roleStarted() {}

func accept(ln net.Listener) (net.Conn, error) { return ln.Accept() }
