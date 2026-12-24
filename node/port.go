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

// holdListener is how the port of a node's Redfish socket is kept once a crash of its surface closes it, and listenShared how
// the port is listened on again beside what keeps it. The socket of a node's start shares its port with none, so that of two
// nodes started at once on one port the kernel refuses one.
var (
	holdListener = holdPort
	listenShared = shared
)

// holdPackets is how the port of a node's IPMI socket is kept once a crash of its surface closes it, and listenPackets how the
// socket is bound again beside what keeps the port.
var (
	holdPackets   = deafened
	listenPackets = reboundPackets
)
