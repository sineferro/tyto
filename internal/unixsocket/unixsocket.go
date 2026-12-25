// SPDX-License-Identifier: BSD-3-Clause

// Package unixsocket tells a unix socket's path that a program holds from one that a program which was killed left behind,
// whose file stays and is in the way of the next bind.
package unixsocket

import (
	"errors"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"syscall"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/tyto/internal/dirlock"
)

// ErrHeld is a path that something other than an abandoned socket is at.
var ErrHeld = errors.New("unixsocket: the path is taken")

// Free says whether a socket may be made at path: nothing is there, or a socket that no program has open.
func Free(path string) bool {
	fi, err := os.Lstat(path)
	if err != nil {
		return errors.Is(err, fs.ErrNotExist)
	}
	return fi.Mode().Type() == fs.ModeSocket && abandoned(path)
}

// Listen is what bind makes at path, once an abandoned socket there is removed. Anything else there is ErrHeld.
//
// The directory is locked until bind returns. Of two programs that found one socket abandoned, the later would else remove
// the one the earlier has made since; and a socket's file is there an instant before its socket is, as if abandoned. Where
// the lock cannot be had, bind has the path as it is.
func Listen(path string, bind func(path string) (net.Listener, error)) (net.Listener, error) {
	lock, err := dirlock.Lock(clock.Real(), filepath.Dir(path), true) // wall time, as the wait is on another process
	if err != nil {
		return bind(path)
	}
	defer lock.Close()
	if !Free(path) {
		return nil, ErrHeld
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	return bind(path)
}

// abandoned says whether no program has the socket at path open. Connecting a datagram socket sends its owner nothing, and is
// refused so only where there is none: a socket that takes one peer alone, or is of another type, refuses otherwise.
func abandoned(path string) bool {
	c, err := net.DialUnix("unixgram", nil, &net.UnixAddr{Name: path, Net: "unixgram"})
	if err == nil {
		c.Close()
	}
	return errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, fs.ErrNotExist)
}

// Served says whether a program that lives has a socket for connections at path, and makes it none: the dial is of another type,
// which such a socket refuses for that, and only where it is open. One that is bound and does not listen yet is there too.
func Served(path string) bool {
	c, err := net.DialUnix("unixgram", nil, &net.UnixAddr{Name: path, Net: "unixgram"})
	if err == nil {
		c.Close()
	}
	return errors.Is(err, syscall.EPROTOTYPE)
}
