// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package emulated

import (
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/internal/qemu/qmp"
)

// linked is a small board with one link to another controller.
func linked() *platform.Recipe {
	rec := recipe(3 * time.Minute)
	rec.Links = []platform.RecipeLink{{To: "hmc", As: "usb-net", Bus: "usb-bus.0", Net: "172.31.13.0/24",
		Peer: "172.31.13.251", Port: 80}}
	return rec
}

// linkEcho answers each read of the stream with what it read, and says when a stream began and ended.
func linkEcho(began, ended chan<- struct{}) func(context.Context, net.Conn) {
	return func(_ context.Context, c net.Conn) {
		began <- struct{}{}
		_, _ = io.Copy(c, c)
		ended <- struct{}{}
	}
}

func await(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(failsafe):
		t.Fatalf("%s never came", what)
	}
}

// linkDialed is a connection to the link's socket, as the emulator makes it.
func linkDialed(t *testing.T, dir string) net.Conn {
	t.Helper()
	c, err := net.Dial("unix", filepath.Join(dir, "link0.sock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func echo(t *testing.T, c net.Conn, text string) {
	t.Helper()
	testDeadline(t, c)
	if _, err := io.WriteString(c, text); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, len(text))
	if _, err := io.ReadFull(c, got); err != nil || string(got) != text {
		t.Fatalf("the stream echoed %q, %v", got, err)
	}
}

func testDeadline(t *testing.T, c net.Conn) {
	t.Helper()
	if err := c.SetDeadline(time.Now().Add(failsafe)); err != nil {
		t.Fatal(err)
	}
}

// hungUp requires that the other end closes c.
func hungUp(t *testing.T, c net.Conn) {
	t.Helper()
	testDeadline(t, c)
	if n, err := c.Read(make([]byte, 1)); n != 0 || err != io.EOF {
		t.Fatalf("the stream read %d, %v, want its end", n, err)
	}
}

// shortListener fails its first accepts as a process short of descriptors does, and then hands on conns until it is closed.
type shortListener struct {
	net.Listener
	fails  int
	conns  chan net.Conn
	closed chan struct{}
}

func (l *shortListener) Accept() (net.Conn, error) {
	if l.fails > 0 {
		l.fails--
		return nil, &net.OpError{Op: "accept", Err: syscall.EMFILE}
	}
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *shortListener) Close() error { close(l.closed); return nil }

func TestLinkStream(t *testing.T) {
	t.Run("a link's stream", func(t *testing.T) {
		t.Run("the emulator is given the socket, the way to the peer and nothing else", func(t *testing.T) {
			r := newRig(t)
			cfg := r.config(linked())
			cfg.Links = []func(context.Context, net.Conn){linkEcho(make(chan struct{}, 8), make(chan struct{}, 8))}
			c := r.openWith(cfg)
			f := r.start(c)
			args := strings.Join(f.Args, " ")
			for _, want := range []string{
				"-chardev socket,id=link0,path=" + filepath.Join(r.dir, "link0.sock") + ",reconnect-ms=100",
				"user,id=l0,restrict=on,net=172.31.13.0/24,host=172.31.13.251,guestfwd=tcp:172.31.13.251:80-chardev:link0",
			} {
				if !strings.Contains(args, want) {
					t.Errorf("the command line lacks %q: %s", want, args)
				}
			}
			if !strings.Contains(r.log.String(), "one connection at a time") {
				t.Errorf("the limit of a link is not stated: %q", r.log.String())
			}
		})
		t.Run("a link with nothing to serve it has no socket and no way forward", func(t *testing.T) {
			r := newRig(t)
			f := r.start(r.open(linked()))
			args := strings.Join(f.Args, " ")
			if strings.Contains(args, "guestfwd") || strings.Contains(args, "link0") {
				t.Errorf("the command line forwards: %s", args)
			}
			if !slices.Contains(f.Args, "user,id=l0,restrict=on,net=172.31.13.0/24,host=172.31.13.251") {
				t.Errorf("the link's network is gone: %s", args)
			}
		})
		t.Run("one stream at a time, and a run's end or a reset of the firmware ends it", func(t *testing.T) {
			r := newRig(t)
			cfg := r.config(linked())
			began, ended := make(chan struct{}, 8), make(chan struct{}, 8)
			cfg.Links = []func(context.Context, net.Conn){linkEcho(began, ended)}
			c := r.openWith(cfg)
			hungUp(t, linkDialed(t, r.dir)) // no run: the proof's own connection is dropped like this one
			f := r.start(c)
			first := linkDialed(t, r.dir)
			await(t, began, "the first stream")
			echo(t, first, "one")
			second := linkDialed(t, r.dir)
			echo(t, first, "still the first")
			select {
			case <-began:
				t.Fatal("a second stream was served beside the first")
			default:
			}
			f.FirmwareReset()
			hungUp(t, first)
			await(t, ended, "the end of the first stream")
			await(t, began, "the second stream")
			echo(t, second, "two")
			c.Stop()
			hungUp(t, second)
			await(t, ended, "the end of the second stream")
			c.Start()
			g := r.prog.Next()
			g.Await("cont")
			g.Sync()
			third := linkDialed(t, r.dir)
			await(t, began, "a stream of the next run")
			echo(t, third, "three")
			c.Close()
			await(t, ended, "the end of the third stream")
			if _, err := os.Lstat(filepath.Join(r.dir, "link0.sock")); !os.IsNotExist(err) {
				t.Errorf("the socket is still there: %v", err)
			}
		})
		t.Run("a reset that a run before the current one tells leaves the stream", func(t *testing.T) {
			r := newRig(t)
			cfg := r.config(linked())
			began, ended := make(chan struct{}, 8), make(chan struct{}, 8)
			cfg.Links = []func(context.Context, net.Conn){linkEcho(began, ended)}
			c := r.openWith(cfg)
			r.start(c)
			c.mu.Lock()
			old := c.cur
			c.mu.Unlock()
			c.Stop()
			c.Start()
			g := r.prog.Next()
			g.Await("cont")
			g.Sync()
			s := linkDialed(t, r.dir)
			await(t, began, "a stream of the next run")
			c.event(old, qmp.Event{Name: resetName})
			echo(t, s, "after a stale reset")
			c.mu.Lock()
			cur := c.cur
			c.mu.Unlock()
			c.event(cur, qmp.Event{Name: resetName})
			hungUp(t, s)
			await(t, ended, "the end of the stream")
		})
		t.Run("an accept that fails is tried again after a rest, until the socket is closed", func(t *testing.T) {
			r := newRig(t)
			cfg := r.config(linked())
			began, ended := make(chan struct{}, 8), make(chan struct{}, 8)
			cfg.Links = []func(context.Context, net.Conn){linkEcho(began, ended)}
			c := r.openWith(cfg)
			r.running(c)
			near, far := net.Pipe()
			defer near.Close()
			ln := &shortListener{fails: 2, conns: make(chan net.Conn, 1), closed: make(chan struct{})}
			ln.conns <- far
			done := make(chan struct{})
			c.wg.Add(1)
			go func() { c.acceptLink(ln, 0); close(done) }()
			for i := range 2 {
				r.clk.AwaitArms(t, acceptPause, i+1)
				select {
				case <-began:
					t.Fatal("the stream was served with no rest")
				default:
				}
				r.clk.Advance(acceptPause)
			}
			await(t, began, "the stream after the accepts that failed")
			echo(t, near, "on")
			near.Close()
			await(t, ended, "the end of the stream")
			ln.Close()
			await(t, done, "the end of a closed socket's goroutine")
		})
		t.Run("Close does not wait for the rest of an accept that failed", func(t *testing.T) {
			r := newRig(t)
			cfg := r.config(linked())
			cfg.Links = []func(context.Context, net.Conn){linkEcho(make(chan struct{}, 8), make(chan struct{}, 8))}
			c := r.openWith(cfg)
			done := make(chan struct{})
			c.wg.Add(1)
			go func() { c.acceptLink(&shortListener{fails: 1 << 30}, 0); close(done) }()
			r.clk.AwaitArms(t, acceptPause, 1)
			c.Close()
			await(t, done, "the end of the goroutine at rest")
		})
		t.Run("a socket left behind does not keep the next controller out", func(t *testing.T) {
			r := newRig(t)
			cfg := r.config(linked())
			cfg.Links = []func(context.Context, net.Conn){linkEcho(make(chan struct{}, 8), make(chan struct{}, 8))}
			if err := os.MkdirAll(r.dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(r.dir, "link0.sock"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			r.openWith(cfg)
		})
	})
}
