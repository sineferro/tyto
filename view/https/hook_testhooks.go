// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package https

import (
	"net"

	"github.com/sineferro/tyto/testing/hooks"
)

func connHeld(local net.Addr) { hooks.HTTPSHeld(local) }
