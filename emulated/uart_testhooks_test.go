// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package emulated

import (
	"bytes"
	"io"
	"net"
	"path/filepath"
	"testing"
	"time"
)

func TestConsolePort(t *testing.T) {
	typed := make(chan []byte, 16)
	open := func(t *testing.T) (*rig, *Controller) {
		r := newRig(t)
		rec := recipe(time.Hour)
		rec.Console = "ttyS2"
		cfg := r.config(rec)
		cfg.Typed = func(b []byte) { typed <- append([]byte(nil), b...) }
		return r, r.openWith(cfg)
	}
	listen := func(t *testing.T, r *rig) *net.UnixListener {
		ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(r.dir, uartSocket), Net: "unix"})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { ln.Close() })
		return ln
	}
	t.Run("text goes both ways, in order", func(t *testing.T) {
		r, c := open(t)
		ln := listen(t, r)
		c.Console([]byte("from before the start"))
		r.start(c)
		conn := accept(t, ln)
		c.Console([]byte("one "))
		c.Console([]byte("two"))
		got := make([]byte, len("one two"))
		_ = conn.SetReadDeadline(time.Now().Add(failsafe))
		if _, err := io.ReadFull(conn, got); err != nil || string(got) != "one two" {
			t.Fatalf("the port got %q, %v", got, err)
		}
		if _, err := conn.Write([]byte("login: ")); err != nil {
			t.Fatal(err)
		}
		var text []byte
		for len(text) < len("login: ") {
			select {
			case b := <-typed:
				text = append(text, b...)
			case <-time.After(failsafe):
				t.Fatalf("the firmware's text never came: %q", text)
			}
		}
		if string(text) != "login: " {
			t.Errorf("the host got %q", text)
		}
	})
	t.Run("text that waits is bounded, and the newest is kept", func(t *testing.T) {
		_, c := open(t)
		c.Console(bytes.Repeat([]byte{'a'}, maxUART))
		c.Console(bytes.Repeat([]byte{'b'}, maxUART/2))
		got := c.uart.take()
		if len(got) != maxUART || got[0] != 'a' || got[maxUART/2-1] != 'a' || got[maxUART/2] != 'b' {
			t.Errorf("%d bytes wait, from %q", len(got), got[:1])
		}
	})
	t.Run("a recipe with no console port takes none", func(t *testing.T) {
		r := newRig(t)
		c := r.open(recipe(time.Hour))
		c.Console([]byte("text"))
		if got := c.uart.take(); len(got) != 0 {
			t.Errorf("%q waits for a port that is not there", got)
		}
	})
}
