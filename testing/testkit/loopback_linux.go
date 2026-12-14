// SPDX-License-Identifier: BSD-3-Clause

package testkit

import (
	"encoding/binary"
	"net/netip"
	"os"
	"sync/atomic"
)

var (
	listeners atomic.Uint32
	pid       = uint32(os.Getpid()) //nolint:gosec // only spreads the addresses, so a wrap does no harm
)

// Loopback is a listen address, port 0, on a loopback address that no other listener of the process draws, and that
// another process draws only once its PID wraps onto this one's. A port freed into TIME_WAIT stays bound to the address
// that served it, and connections out of 127.0.0.1 bind there, so neither can take this address's ports.
func Loopback() string {
	for {
		var b [4]byte
		binary.BigEndian.PutUint32(b[:], 127<<24|(pid*1021+listeners.Add(1))&0xffffff)
		if a := netip.AddrFrom4(b); b[3] != 0 && b[3] != 255 && a != netip.AddrFrom4([4]byte{127, 0, 0, 1}) {
			return a.String() + ":0"
		}
	}
}
