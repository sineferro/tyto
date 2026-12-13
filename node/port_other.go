// SPDX-License-Identifier: BSD-3-Clause

//go:build !linux

package node

import "net"

// Holding a port while the listener is closed is proved on Linux only, so elsewhere a crashed surface keeps its listener
// and resets each connection it takes.
func shared(network, addr string) (net.Listener, error) { return listen(network, addr) }

func holdPort(net.Addr) (*held, error) { return nil, errHold }

func bindRedfish(addr string) (net.Listener, error) { return listen("tcp", addr) }
