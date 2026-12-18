// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"errors"

	"golang.org/x/sys/unix"
)

var errHold = errors.New("node: cannot hold a port")

// held is a socket that holds a port without listening.
type held struct{ fd int }

func (h *held) Close() error { return unix.Close(h.fd) }

// listenShared is how a node's Redfish socket is bound, so that a surface's crash can keep its port. Where the port cannot
// be kept, off Linux, it binds as net.Listen does.
var listenShared = shared

// holdPackets is how the port of a node's IPMI socket is kept once a crash of its surface closes it, and listenPackets how the
// socket is bound again beside what keeps the port.
var (
	holdPackets   = deafened
	listenPackets = reboundPackets
)
