// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package hooks

import "net"

var httpsHeld slot[func(local net.Addr)]

// OnHTTPSHeld calls f each time a hang, or a surface, starts holding a connection to the listener at local. nil undoes it.
func OnHTTPSHeld(f func(local net.Addr)) { httpsHeld.set(f) }

// HTTPSHeld is what the listener calls as a hang or a surface starts holding a connection.
func HTTPSHeld(local net.Addr) {
	if f := httpsHeld.get(); f != nil {
		f(local)
	}
}
