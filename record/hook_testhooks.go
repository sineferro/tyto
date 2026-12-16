// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package record

import (
	"net"

	"github.com/sineferro/tyto/testing/hooks"
)

func flushed(seq int) { hooks.RecordFlush(seq) }

func stamped(seq int, stamp string) { hooks.RecordStamp(seq, stamp) }

func arrived(seq int) { hooks.RecordOverhead(seq) }

func writing(seq int) { hooks.RecordWrite(seq) }

func read() { hooks.RecordRead() }

func takingOn() { hooks.RecordTakeOn() }

func listening() { hooks.RecordListen() }

func roleRequest(path string, poll func() (bool, <-chan struct{})) {
	hooks.RecordRoleRequest(path, poll)
}

func roleStarted() { hooks.RecordRoleStart() }

func accept(ln net.Listener) (net.Conn, error) {
	if err := hooks.RecordAccept(); err != nil {
		return nil, err
	}
	return ln.Accept()
}
