// SPDX-License-Identifier: BSD-3-Clause

package unixsocket

import (
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"

	"github.com/sineferro/roost/testing/testkit"
)

// left leaves at path the socket of a program that was killed.
func left(t *testing.T, path string) {
	t.Helper()
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	testkit.Must(t, err)
	ln.SetUnlinkOnClose(false)
	testkit.Must(t, ln.Close())
}

func listen(path string) (net.Listener, error) { return net.Listen("unix", path) }

func TestListen(t *testing.T) {
	t.Parallel()
	bound := func(network string) func(t *testing.T, path string) {
		return func(t *testing.T, path string) {
			fd, err := syscall.Socket(syscall.AF_UNIX, map[string]int{"unix": syscall.SOCK_STREAM,
				"unixgram": syscall.SOCK_DGRAM}[network], 0)
			testkit.Must(t, err)
			t.Cleanup(func() { syscall.Close(fd) })
			testkit.Must(t, syscall.Bind(fd, &syscall.SockaddrUnix{Name: path}))
		}
	}
	for _, c := range []struct {
		name  string
		place func(t *testing.T, path string)
		free  bool
	}{
		{"nothing", func(*testing.T, string) {}, true},
		{"a socket that a killed program left", left, true},
		{"a socket bound and not yet listened on", bound("unix"), false},
		{"a datagram socket that is open", bound("unixgram"), false},
		{"a file", func(t *testing.T, path string) { testkit.Must(t, os.WriteFile(path, nil, 0o600)) }, false},
		{"a link to a socket that a killed program left", func(t *testing.T, path string) {
			left(t, path+"o")
			testkit.Must(t, os.Symlink(path+"o", path))
		}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			dir, err := os.MkdirTemp("/tmp", "us") // short enough for a socket's path
			testkit.Must(t, err)
			t.Cleanup(func() { os.RemoveAll(dir) })
			path := filepath.Join(dir, "s")
			c.place(t, path)
			if got := Free(path); got != c.free {
				t.Errorf("Free = %v, want %v", got, c.free)
			}
			was, _ := os.Lstat(path)
			ln, err := Listen(path, listen)
			if c.free {
				testkit.Must(t, err)
				testkit.Must(t, ln.Close())
				return
			}
			if now, _ := os.Lstat(path); !errors.Is(err, ErrHeld) || !os.SameFile(was, now) {
				t.Errorf("Listen = %v, and what was at the path is there still: %v; want it refused and left", err,
					os.SameFile(was, now))
			}
		})
	}
}

// Of programs that start at once on one path, with a socket left at it or none, one has the socket, and it stays at its path.
func TestListenAtOnce(t *testing.T) {
	t.Parallel()
	dir, err := os.MkdirTemp("/tmp", "us")
	testkit.Must(t, err)
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "s")
	for i := range 50 {
		if i%2 == 0 {
			left(t, path)
		}
		lns := make([]net.Listener, 4)
		var wg sync.WaitGroup
		for i := range lns {
			wg.Go(func() {
				lns[i], _ = Listen(path, listen)
			})
		}
		wg.Wait()
		held := 0
		for _, ln := range lns {
			if ln != nil {
				held++
			}
		}
		if c, err := net.Dial("unix", path); held != 1 || err != nil {
			t.Fatalf("%d of them have the socket, and a dial of it = %v", held, err)
		} else {
			c.Close()
		}
		for _, ln := range lns {
			if ln != nil {
				testkit.Must(t, ln.Close())
			}
		}
	}
}

// A program that listens is seen without a connection that it would take for a client's.
func TestServed(t *testing.T) {
	t.Parallel()
	dir := testkit.SocketDir(t)
	at := func(name string) string { return filepath.Join(dir, name) }
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: at("listens"), Net: "unix"})
	testkit.Must(t, err)
	defer ln.Close()
	left(t, at("left"))
	testkit.Must(t, os.WriteFile(at("file"), nil, 0o600))
	testkit.Must(t, os.Symlink(at("listens"), at("link")))
	gram, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: at("datagram"), Net: "unixgram"})
	testkit.Must(t, err)
	defer gram.Close()
	fd, err := syscall.Socket(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	testkit.Must(t, err)
	defer syscall.Close(fd)
	testkit.Must(t, syscall.Bind(fd, &syscall.SockaddrUnix{Name: at("bound")}))
	for name, want := range map[string]bool{"listens": true, "bound": true, "link": true, "left": false, "file": false,
		"absent": false, "datagram": false} {
		if got := Served(at(name)); got != want {
			t.Errorf("%s: Served = %v, want %v", name, got, want)
		}
	}
	mine, err := net.Dial("unix", at("listens"))
	testkit.Must(t, err)
	defer mine.Close()
	_, err = mine.Write([]byte("mine"))
	testkit.Must(t, err)
	first, err := ln.Accept()
	testkit.Must(t, err)
	defer first.Close()
	if b, err := io.ReadAll(io.LimitReader(first, 4)); string(b) != "mine" {
		t.Errorf("the program that listens was given a connection before the test's own: it reads %q, %v", b, err)
	}
}
