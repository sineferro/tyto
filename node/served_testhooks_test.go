// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"net"
	"sync"
	"testing"

	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/testing/testkit"
)

// forwardListener listens where the emulator of the controller id of node n forwards the firmware's TCP service at port
// from, as the firmware's service would: until it does, a dial of the forward is refused.
func forwardListener(t *testing.T, n *Node, id string, port int) net.Listener {
	t.Helper()
	e := n.emulatedOf(answerer.ID(id))
	if e == nil || e.c.Forwarded(port) == nil {
		t.Fatalf("the %s's emulator forwards no port %d", id, port)
	}
	ln, err := net.Listen("unix", e.c.Forwarded(port).String())
	testkit.Must(t, err)
	t.Cleanup(func() { ln.Close() })
	return ln
}

// serveForward has take take each connection to the forward of the firmware's TCP service at port, of the controller id.
func serveForward(t *testing.T, n *Node, id string, port int, take func(net.Conn)) {
	t.Helper()
	ln := forwardListener(t, n, id, port)
	var wg sync.WaitGroup
	t.Cleanup(func() { ln.Close(); wg.Wait() })
	wg.Go(func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			take(c)
		}
	})
}
