// SPDX-License-Identifier: BSD-3-Clause

//go:build !testhooks

package https

import "net"

// connHeld is called once a hang, or the surface, starts holding a connection to the listener at local, before it waits.
func connHeld(net.Addr) {}
