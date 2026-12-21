// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"net"

	"golang.org/x/sys/unix"
)

const hasTaps = true

// openTap opens the tap named, as the program will, and lets it go. An interface that is not there is not made.
func openTap(name string) error {
	if _, err := net.InterfaceByName(name); err != nil {
		return &TapError{name}
	}
	fd, err := unix.Open("/dev/net/tun", unix.O_RDWR|unix.O_CLOEXEC, 0)
	if err != nil {
		return &TapError{name}
	}
	defer unix.Close(fd)
	ifr, err := unix.NewIfreq(name)
	if err != nil {
		return &TapError{name}
	}
	ifr.SetUint16(unix.IFF_TAP | unix.IFF_NO_PI)
	if unix.IoctlIfreq(fd, unix.TUNSETIFF, ifr) != nil {
		return &TapError{name}
	}
	return nil
}
