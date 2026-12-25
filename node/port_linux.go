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

// shared listens as net.Listen does on a port that a socket of holdPort keeps, and closes the port once it listens. A plain
// listen is refused from then on, as a second node's is; but the kernel may still let in another socket of this user that asks
// to share, since the port has been shared before.
func shared(network, addr string) (net.Listener, error) {
	ln, err := sharing.Listen(context.Background(), network, addr)
	if err != nil {
		return nil, err
	}
	if err := onListener(ln, opened(0)); err != nil {
		ln.Close()
		return nil, err
	}
	return ln, nil
}

// sharing opens the port of each socket it binds to a second one of this user.
var sharing = net.ListenConfig{Control: func(_, _ string, c syscall.RawConn) error { return onSocket(c, opened(1)) }}

func onListener(ln net.Listener, act func(fd int) error) error {
	tl, ok := ln.(*net.TCPListener)
	if !ok {
		return errHold
	}
	c, err := tl.SyscallConn()
	if err != nil {
		return err
	}
	return onSocket(c, act)
}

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

// holdPort binds a second socket to the port of ln, which opens it for as long as that takes, and never listens on it. Once
// ln is closed a connect to the port is refused, and no other socket can be bound to it but one that shares it, as shared's
// does. Where it fails, ln is as it was.
func holdPort(ln net.Listener) (*held, error) {
	if err := onListener(ln, opened(1)); err != nil {
		return nil, errHold
	}
	h, err := heldBeside(ln.Addr().(*net.TCPAddr))
	if err != nil {
		_ = onListener(ln, opened(0))
	}
	return h, err
}

// heldBeside is a socket bound to ta beside a listener that has opened its port.
func heldBeside(ta *net.TCPAddr) (*held, error) {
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
	// The connections that the listener took hold the port too. They do not share it, as they came before it was opened, but
	// have SO_REUSEADDR of the listener, and so must the held socket as it is bound. Then it lets go of the option: with it, a
	// plain listener, which sets it, could be bound beside it.
	reuse := func(on int) error { return unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_REUSEADDR, on) }
	if dual && unix.SetsockoptInt(fd, unix.IPPROTO_IPV6, unix.IPV6_V6ONLY, 0) != nil ||
		opened(1)(fd) != nil || reuse(1) != nil || unix.Bind(fd, sa) != nil || reuse(0) != nil {
		unix.Close(fd)
		return nil, errHold
	}
	return &held{fd}, nil
}
