// SPDX-License-Identifier: BSD-3-Clause

//go:build linux

package node

import (
	"context"
	"encoding/binary"
	"errors"
	"math"
	"net"
	"net/netip"
	"syscall"

	"golang.org/x/sys/unix"
)

// shared binds as net.Listen does, with the port open to a second socket of this user that does not listen: that
// socket can then keep the port while the listener is closed, and the next listener share it.
func shared(network, addr string) (net.Listener, error) {
	return sharing.Listen(context.Background(), network, addr)
}

// sharing opens the port of each socket it binds to a second one of this user.
var sharing = net.ListenConfig{Control: func(_, _ string, c syscall.RawConn) error { return onSocket(c, opened(1)) }}

// opened opens the port of a socket to another of this user that does so too, with 1, or closes it, with 0.
func opened(on int) func(fd int) error {
	return func(fd int) error { return unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_REUSEPORT, on) }
}

func onSocket(c syscall.RawConn, act func(fd int) error) error {
	var err error
	if cerr := c.Control(func(fd uintptr) { err = act(int(fd)) }); cerr != nil {
		return cerr
	}
	return err
}

// nowhere is the index of no interface.
const nowhere = math.MaxInt32

// deafened is pc's own socket, which keeps its port once pc is closed. It is bound to an interface that does not exist, so it
// takes no datagram, and the kernel answers each that the port is unreachable; and it is still bound at pc's address, all of
// them for a wildcard, so no other socket takes the port at any of them. Only one that shares it may, as reboundPackets does.
// Where it fails, as on a kernel that does not let this user bind a socket so, pc is as it was.
func deafened(pc *net.UDPConn) (*held, error) {
	c, err := pc.SyscallConn()
	if err != nil {
		return nil, errHold
	}
	h := &held{-1}
	if onSocket(c, func(fd int) error {
		own, err := unix.FcntlInt(uintptr(fd), unix.F_DUPFD_CLOEXEC, 0)
		if err != nil {
			return err
		}
		if err = opened(1)(fd); err == nil {
			err = unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_BINDTOIFINDEX, nowhere)
		}
		if err != nil {
			_ = opened(0)(fd)
			unix.Close(own)
			return err
		}
		h.fd = own
		return nil
	}) != nil {
		return nil, errHold
	}
	return h, nil
}

// boundPackets is a UDP socket at addr. The kernel tells it the address that each datagram was sent to.
func boundPackets(addr string) (*net.UDPConn, error) { return packetsAt(addr, 0) }

// packetsAt is boundPackets with the port open, or not, as opened has it. A socket of IPv6 may take datagrams of IPv4 too, so
// it is told of both.
func packetsAt(addr string, open int) (*net.UDPConn, error) {
	lc := net.ListenConfig{Control: func(network, _ string, c syscall.RawConn) error {
		return onSocket(c, func(fd int) error {
			err := errors.Join(opened(open)(fd), unix.SetsockoptInt(fd, unix.SOL_IP, unix.IP_PKTINFO, 1))
			if network == "udp6" {
				err = errors.Join(err, unix.SetsockoptInt(fd, unix.SOL_IPV6, unix.IPV6_RECVPKTINFO, 1))
			}
			return err
		})
	}}
	pc, err := lc.ListenPacket(context.Background(), "udp", addr)
	if err != nil {
		return nil, err
	}
	return pc.(*net.UDPConn), nil
}

// fromAsked is the control message that has an answer leave from the address its datagram was sent to, given the datagram's
// own, or none where the kernel is to choose. A console takes an answer from no other address, and the kernel would choose
// by the route back. It names the interface only for a link-local address, which is one interface's; any other answer may
// leave by whichever the route takes.
func fromAsked(control []byte) []byte {
	ms, err := unix.ParseSocketControlMessage(control)
	if err != nil {
		return nil
	}
	for _, m := range ms {
		switch {
		case m.Header.Level == unix.SOL_IP && m.Header.Type == unix.IP_PKTINFO:
			var in unix.Inet4Pktinfo
			copy(in.Spec_dst[:], m.Data[4:]) // which is the node's own, where the datagram was a broadcast
			return unix.PktInfo4(&in)
		case m.Header.Level == unix.SOL_IPV6 && m.Header.Type == unix.IPV6_PKTINFO:
			to := netip.AddrFrom16([16]byte(m.Data[:16]))
			if to.Is4In6() || to.IsMulticast() { // the first of which has a message of its own
				continue
			}
			in := unix.Inet6Pktinfo{Addr: to.As16()}
			if to.IsLinkLocalUnicast() {
				in.Ifindex = binary.NativeEndian.Uint32(m.Data[16:])
			}
			return unix.PktInfo6(&in)
		}
	}
	return nil
}

// reboundPackets is boundPackets at addr, whose port a deafened one keeps. It shares the port only while it binds, which is
// when the kernel asks.
func reboundPackets(addr string) (*net.UDPConn, error) {
	pc, err := packetsAt(addr, 1)
	if err != nil {
		return nil, err
	}
	c, err := pc.SyscallConn()
	if err == nil {
		err = onSocket(c, opened(0))
	}
	if err != nil {
		pc.Close()
		return nil, err
	}
	return pc, nil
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
