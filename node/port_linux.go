// SPDX-License-Identifier: BSD-3-Clause

//go:build linux

package node

import (
	"context"
	"net"
	"syscall"

	"golang.org/x/sys/unix"
)

// shared binds as net.Listen does, with the port open to a second socket of this user that does not listen: that
// socket can then keep the port while the listener is closed, and the next listener share it.
func shared(network, addr string) (net.Listener, error) {
	lc := net.ListenConfig{Control: func(_, _ string, c syscall.RawConn) error {
		var err error
		reuse := func(fd uintptr) { err = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_REUSEPORT, 1) }
		if cerr := c.Control(reuse); cerr != nil {
			return cerr
		}
		return err
	}}
	return lc.Listen(context.Background(), network, addr)
}

// holdPort binds a socket to addr, which a listener of listenShared holds, and never listens on it. A connect to the port
// is refused while nothing listens on it, and no other process can bind it meanwhile: the socket opens the port to
// listenShared's sockets alone, since it sets no SO_REUSEADDR, which a plain listener sets.
func holdPort(addr net.Addr) (*held, error) {
	ta, ok := addr.(*net.TCPAddr)
	if !ok {
		return nil, errHold
	}
	ap := ta.AddrPort()
	family, sa := unix.AF_INET6, unix.Sockaddr(nil)
	if ap.Addr().Is4() {
		family, sa = unix.AF_INET, &unix.SockaddrInet4{Port: ta.Port, Addr: ap.Addr().As4()}
	} else {
		in6 := &unix.SockaddrInet6{Port: ta.Port, Addr: ap.Addr().As16()}
		if ifi, err := net.InterfaceByName(ta.Zone); ta.Zone != "" && err == nil {
			in6.ZoneId = uint32(ifi.Index) //nolint:gosec // an interface index is small and positive
		}
		sa = in6
	}
	syscall.ForkLock.RLock()
	fd, err := unix.Socket(family, unix.SOCK_STREAM, 0)
	if err == nil {
		unix.CloseOnExec(fd)
	}
	syscall.ForkLock.RUnlock()
	if err != nil {
		return nil, errHold
	}
	// A listener on a wildcard address serves both families, and the held socket takes the same ports.
	dual := family == unix.AF_INET6 && ap.Addr().IsUnspecified()
	if dual && unix.SetsockoptInt(fd, unix.IPPROTO_IPV6, unix.IPV6_V6ONLY, 0) != nil ||
		unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_REUSEPORT, 1) != nil || unix.Bind(fd, sa) != nil {
		unix.Close(fd)
		return nil, errHold
	}
	return &held{fd}, nil
}

// bindRedfish binds the node's Redfish socket at addr. The kernel gives a port it picks to no socket that holds one
// already, shared or not. A port named is bound plainly first: that fails where any socket holds the port, the shared
// one of another node too, which a shared bind alone would join; the shared socket then takes its place, and a plain
// bind of anyone else fails against it in turn.
func bindRedfish(addr string) (net.Listener, error) {
	if _, port, err := net.SplitHostPort(addr); err == nil && port == "0" {
		return listenShared("tcp", addr)
	}
	probe, err := listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	at := probe.Addr().String()
	if err := probe.Close(); err != nil {
		return nil, err
	}
	return listenShared("tcp", at)
}
