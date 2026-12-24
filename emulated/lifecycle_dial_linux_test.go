// SPDX-License-Identifier: BSD-3-Clause

package emulated

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/roost/testing/testkit"
)

// fullBacklog is a socket listening with a backlog of one, as the emulator's HTTPS forward does, filled with connections
// that it has not accepted, so that a dial to it is refused at once.
func fullBacklog(t *testing.T) (string, net.Listener) {
	t.Helper()
	path := filepath.Join(testkit.SocketDir(t), "s")
	fd, err := syscall.Socket(syscall.AF_UNIX, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	if err := syscall.Bind(fd, &syscall.SockaddrUnix{Name: path}); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Listen(fd, 1); err != nil {
		t.Fatal(err)
	}
	ln, err := net.FileListener(f)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	for range 8 {
		conn, err := net.Dial("unix", path)
		if errors.Is(err, syscall.EAGAIN) {
			return path, ln
		}
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
	}
	t.Fatal("the backlog did not fill")
	return "", nil
}

type dialed struct {
	conn net.Conn
	err  error
}

func TestDialBacklog(t *testing.T) {
	start := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	dial := func(clk clock.Clock, path string) <-chan dialed {
		done := make(chan dialed, 1)
		go func() {
			conn, err := dialBacklog(context.Background(), clk, path)
			done <- dialed{conn, err}
		}()
		return done
	}
	await := func(t *testing.T, done <-chan dialed) dialed {
		t.Helper()
		select {
		case d := <-done:
			return d
		case <-time.After(10 * time.Second):
			t.Fatal("the dial never returned")
			return dialed{}
		}
	}
	t.Run("a dial that finds the backlog full is made again on the clock, and connects once it has room", func(t *testing.T) {
		path, ln := fullBacklog(t)
		clk := clock.NewDriven(start)
		done := dial(clk, path)
		if err := clk.BlockUntil(1, 10*time.Second); err != nil {
			t.Fatal(err)
		}
		conn, err := ln.Accept()
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		clk.Advance(backlogStep)
		d := await(t, done)
		if d.err != nil {
			t.Fatalf("the dial: %v", d.err)
		}
		d.conn.Close()
	})
	t.Run("a backlog that stays full is given up on once the dial has been made again so many times", func(t *testing.T) {
		path, _ := fullBacklog(t)
		clk := clock.NewDriven(start)
		done := dial(clk, path)
		for range backlogTries {
			if err := clk.BlockUntil(1, 10*time.Second); err != nil {
				t.Fatal(err)
			}
			clk.Advance(backlogStep)
		}
		d := await(t, done)
		if !errors.Is(d.err, syscall.EAGAIN) || d.conn != nil {
			t.Errorf("the dial gave %v, %v", d.conn, d.err)
		}
		if waited := clk.Now().Sub(start); waited != backlogTries*backlogStep || waited > 3*time.Second {
			t.Errorf("it gave up after %v", waited)
		}
	})
}
