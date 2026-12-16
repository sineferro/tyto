// SPDX-License-Identifier: BSD-3-Clause

package https

import (
	"net"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// hangups calls gone once the peer of raw has hung up, read from the socket's poll state without reading a byte, until
// the stop it returns is called; stop waits for the watch to end. It ends what raw is reading, which the caller arms
// again: the deadline it leaves is past.
func hangups(raw net.Conn, gone func()) (stop func()) {
	sc, ok := raw.(syscall.Conn)
	if !ok {
		return func() {}
	}
	rc, err := sc.SyscallConn()
	if err != nil {
		return func() {}
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		hung := false
		// A false from f waits for the next readiness, which a hang-up raises.
		_ = rc.Read(func(fd uintptr) bool {
			fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLRDHUP}} //nolint:gosec // a descriptor is an int32 on Linux
			n, err := unix.Poll(fds, 0)
			hung = err == nil && n > 0 && fds[0].Revents&(unix.POLLRDHUP|unix.POLLHUP|unix.POLLERR) != 0
			return hung
		})
		if hung {
			gone()
		}
	}()
	return func() {
		_ = raw.SetReadDeadline(time.Unix(1, 0))
		<-done
	}
}
