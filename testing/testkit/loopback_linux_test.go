// SPDX-License-Identifier: BSD-3-Clause

package testkit

import (
	"net"
	"net/netip"
	"testing"
)

func TestLoopback(t *testing.T) {
	t.Run("each listener has a loopback address of its own, never 127.0.0.1, and listens there", func(t *testing.T) {
		seen := map[netip.Addr]bool{}
		for range 600 {
			ap := netip.MustParseAddrPort(Loopback())
			a := ap.Addr()
			if !a.Is4() || !a.IsLoopback() || a == netip.MustParseAddr("127.0.0.1") || ap.Port() != 0 || seen[a] {
				t.Fatalf("drew %s after %d others, want a fresh loopback address other than 127.0.0.1, port 0", ap, len(seen))
			}
			if b := a.As4(); b[3] == 0 || b[3] == 255 {
				t.Fatalf("drew %s, an address ending in 0 or 255", a)
			}
			seen[a] = true
		}
		ln, err := net.Listen("tcp", Loopback())
		Must(t, err)
		ln.Close()
	})
}
