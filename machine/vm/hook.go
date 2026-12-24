// SPDX-License-Identifier: BSD-3-Clause

//go:build !testhooks

package vm

import "net"

// seams are what a test of the package may set in a Config: none in a release.
type seams struct{}

func (*VM) tapConn(p *proc) net.Conn { return p.Monitor }
func (*VM) tapConsole(*proc, []byte) {}
func (*VM) tapTyped(string)          {}
