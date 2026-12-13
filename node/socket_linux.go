// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"context"
	"net"
	"syscall"
)

// listenSocket binds a socket at path, its owner's alone from its birth: Linux makes the socket's file with the mode the
// socket is given before the bind, so neither a chmod after it nor the process's umask is needed.
func listenSocket(path string) (net.Listener, error) {
	lc := net.ListenConfig{Control: func(_, _ string, c syscall.RawConn) error {
		var err error
		if cerr := c.Control(func(fd uintptr) { err = syscall.Fchmod(int(fd), 0o600) }); cerr != nil {
			return cerr
		}
		return err
	}}
	return lc.Listen(context.Background(), "unix", path)
}
