// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package https

import (
	"net"
	"sync/atomic"
)

// OnHeld calls f each time a hang, or a surface, starts holding a connection to the listener at local. nil undoes it.
func OnHeld(f func(local net.Addr)) { heldHook.Store(&f) }

var heldHook atomic.Pointer[func(local net.Addr)]

func connHeld(local net.Addr) {
	if f := heldHook.Load(); f != nil && *f != nil {
		(*f)(local)
	}
}
