// SPDX-License-Identifier: BSD-3-Clause

//go:build !linux

package https

import "net"

// hangups watches nothing: only Linux tells a peer that hung up from one whose bytes wait unread.
func hangups(net.Conn, func()) (stop func()) { return func() {} }
