// SPDX-License-Identifier: BSD-3-Clause

//go:build !linux

package node

import "net"

// Holding a port while the listener is closed is proved on Linux only, so elsewhere a crashed surface keeps its listener
// and resets each connection it takes, or drops each datagram.
func shared(network, addr string) (net.Listener, error) { return listen(network, addr) }

func holdPort(net.Addr) (*held, error) { return nil, errHold }

func deafened(*net.UDPConn) (*held, error) { return nil, errHold }

func reboundPackets(addr string) (*net.UDPConn, error) { return boundPackets(addr) }

func boundPackets(addr string) (*net.UDPConn, error) {
	pc, err := net.ListenPacket("udp", addr)
	if err != nil {
		return nil, err
	}
	return pc.(*net.UDPConn), nil
}

// Telling an answer the address to leave from is proved on Linux only too, so elsewhere the route chooses it.
func fromAsked([]byte) []byte { return nil }

func bindRedfish(addr string) (net.Listener, error) { return listen("tcp", addr) }
