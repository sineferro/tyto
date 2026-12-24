// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package emulated

import "net"

// Forwarded is the socket the firmware's TCP service at port is forwarded from, nil where it is not: where a test of
// another package plays the firmware's service.
func (c *Controller) Forwarded(port int) net.Addr { return c.forwardOf(port) }
