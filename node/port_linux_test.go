// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"bytes"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/sineferro/roost/testing/testkit"
)

// An answer leaves from the address asked, by any interface but where the address is of one alone, and from the one that the
// kernel chooses where what was asked is no address of the node's.
func TestFromAsked(t *testing.T) {
	v4 := func(index int32, own, to string) []byte {
		return unix.PktInfo4(&unix.Inet4Pktinfo{Ifindex: index, Spec_dst: netip.MustParseAddr(own).As4(),
			Addr: netip.MustParseAddr(to).As4()})
	}
	v6 := func(index uint32, to string) []byte {
		return unix.PktInfo6(&unix.Inet6Pktinfo{Ifindex: index, Addr: netip.MustParseAddr(to).As16()})
	}
	for _, c := range []struct {
		name       string
		told, want []byte
	}{
		{"IPv4", v4(7, "192.0.2.2", "192.0.2.2"), v4(0, "192.0.2.2", "0.0.0.0")},
		{"a broadcast", v4(7, "192.0.2.1", "192.0.2.255"), v4(0, "192.0.2.1", "0.0.0.0")},
		{"a broadcast to a socket of both families",
			slices.Concat(v6(7, "::ffff:192.0.2.255"), v4(7, "192.0.2.1", "192.0.2.255")), v4(0, "192.0.2.1", "0.0.0.0")},
		{"IPv6", v6(7, "2001:db8::2"), v6(0, "2001:db8::2")},
		{"a link-local address", v6(7, "fe80::2"), v6(7, "fe80::2")},
		{"a multicast", v6(7, "ff02::1"), nil},
		{"nothing told", nil, nil},
	} {
		if got := fromAsked(c.told); !bytes.Equal(got, c.want) {
			t.Errorf("%s: the answer goes with % x, want % x", c.name, got, c.want)
		}
	}
}

// A socket is told the address each datagram was sent to, over each family that it takes.
func TestBoundPacketsTold(t *testing.T) {
	for addr, hosts := range map[string][]string{":0": loopbacks(), "0.0.0.0:0": loopbacks4()} {
		pc, err := boundPackets(addr)
		testkit.Must(t, err)
		defer pc.Close()
		for _, host := range hosts {
			c, err := net.Dial("udp", net.JoinHostPort(host, strconv.Itoa(pc.LocalAddr().(*net.UDPAddr).Port)))
			testkit.Must(t, err)
			defer c.Close()
			_, err = c.Write([]byte{0})
			testkit.Must(t, err)
			d, err := packets{pc}.Accept()
			testkit.Must(t, err)
			want := unix.PktInfo6(&unix.Inet6Pktinfo{Addr: netip.MustParseAddr(host).As16()})
			if at := netip.MustParseAddr(host); at.Is4() {
				want = unix.PktInfo4(&unix.Inet4Pktinfo{Spec_dst: at.As4()})
			}
			if got := d.(*datagram).control; !bytes.Equal(got, want) {
				t.Errorf("a datagram to %s at %s is answered with % x, want % x", host, addr, got, want)
			}
		}
	}
}
