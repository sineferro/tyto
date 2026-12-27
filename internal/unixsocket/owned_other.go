// SPDX-License-Identifier: BSD-3-Clause

//go:build !linux

package unixsocket

import (
	"errors"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"sync"

	"github.com/sineferro/tyto/internal/qemu"
)

// sunPath is the most bytes a socket's path may hold here.
const sunPath = qemu.MaxSocket

// tempSocket is what the place a socket is bound in adds to its directory: a separator, a directory MkdirTemp names
// with at most ten digits, and the socket's own name.
const tempSocket = len("/.a4294967295/s")

var errLong = errors.New("unixsocket: a socket path too long to bind or to dial")

// link is os.Link, which a test may watch.
var link = os.Link

// ListenOwned binds a socket where no one else may reach it, makes it its owner's alone, and only then links it at
// path: a chmod at the path would leave a window in which anyone may connect, and the umask is the whole process's. A
// path too long to dial, or whose binding place would be, is refused before anything is made.
func ListenOwned(path string) (net.Listener, error) {
	dir := filepath.Dir(path)
	if len(path) > sunPath || len(dir)+tempSocket > sunPath {
		return nil, errLong
	}
	tmp, err := os.MkdirTemp(dir, ".a")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	at := filepath.Join(tmp, "s")
	ln, err := net.Listen("unix", at)
	if err != nil {
		return nil, err
	}
	if u, ok := ln.(*net.UnixListener); ok {
		u.SetUnlinkOnClose(false) // its path goes with the directory, whose name another bind may draw later
	}
	if err := os.Chmod(at, 0o600); err != nil {
		ln.Close()
		return nil, err
	}
	if err := link(at, path); err != nil {
		ln.Close()
		return nil, err
	}
	fi, err := os.Lstat(path)
	if err != nil {
		ln.Close()
		return nil, err
	}
	return &linked{Listener: ln, at: &net.UnixAddr{Name: path, Net: "unix"}, fi: fi}, nil
}

// linked is a socket bound at one path and served at another, which it removes when it first closes, if the socket is
// still there: it is closed again later, and the path may be another's by then.
type linked struct {
	net.Listener
	at   *net.UnixAddr
	fi   fs.FileInfo
	once sync.Once
}

func (l *linked) Addr() net.Addr { return l.at }

func (l *linked) Close() error {
	err := l.Listener.Close()
	l.once.Do(func() {
		if now, serr := os.Lstat(l.at.Name); serr == nil && os.SameFile(now, l.fi) {
			if rerr := os.Remove(l.at.Name); err == nil && !errors.Is(rerr, fs.ErrNotExist) {
				err = rerr
			}
		}
	})
	return err
}
