// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock/clocktest"
	"github.com/sineferro/tyto/internal/bmcext"
)

func TestIPMIArgs(t *testing.T) {
	if got := ipmiArgs(nil, "isa-ipmi-kcs", "/node"); got != nil {
		t.Errorf("a guest with none is given %q", got)
	}
	ask := func(context.Context, uint8, uint8, uint8, []byte) (uint8, []byte) { return 0, nil }
	for name, c := range map[string]struct {
		set  *IPMI
		want []string
	}{
		"KCS": {&IPMI{Ask: ask}, []string{"-chardev", "socket,id=ipmi0,path=/node/ipmi.sock,server=on,wait=off",
			"-device", "ipmi-bmc-extern,id=bmc0,chardev=ipmi0", "-device", "isa-ipmi-kcs,bmc=bmc0"}},
		"SSIF": {&IPMI{Address: 0x10, Ask: ask}, []string{"-chardev", "socket,id=ipmi0,path=/node/ipmi.sock,server=on,wait=off",
			"-device", "ipmi-bmc-extern,id=bmc0,chardev=ipmi0", "-device", "smbus-ipmi,address=0x10,bmc=bmc0"}},
	} {
		if got := ipmiArgs(c.set, "isa-ipmi-kcs", "/node"); !slices.Equal(got, c.want) {
			t.Errorf("%s: got %q", name, got)
		}
	}
	for name, set := range map[string]*IPMI{"no one to ask": {}, "an address below the bus's": {Address: 7, Ask: ask},
		"an address above": {Address: 0x78, Ask: ask}} {
		if set.valid() {
			t.Errorf("%s is valid", name)
		}
	}
	r := newRig(t)
	c := r.config()
	c.Directory, c.IPMI = "/"+string(bytes.Repeat([]byte{'d'}, maxSocket)), &IPMI{Ask: ask}
	if _, err := Open(r.settings(), c); !errors.Is(err, ErrLongDirectory) {
		t.Errorf("a directory whose socket the program cannot listen at: Open = %v", err)
	}
}

// guest is the program's side of the socket, which plays what it does with the guest's requests and the controller's answers.
type guest struct {
	t    *testing.T
	conn net.Conn
	rd   *bmcext.Reader
}

func (r *rig) listenIPMI() *net.UnixListener {
	r.t.Helper()
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(r.dir, ipmiSocket), Net: "unix"})
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { ln.Close() })
	return ln
}

func (g *guest) send(id byte, body ...byte) {
	g.t.Helper()
	if _, err := g.conn.Write(bmcext.Append(nil, bmcext.Message{ID: id, Body: body}.Frame())); err != nil {
		g.t.Fatal(err)
	}
}

func (g *guest) raw(b ...byte) {
	g.t.Helper()
	if _, err := g.conn.Write(b); err != nil {
		g.t.Fatal(err)
	}
}

// next is the answer the guest is given.
func (g *guest) next() bmcext.Message {
	g.t.Helper()
	_ = g.conn.SetReadDeadline(time.Now().Add(failsafe))
	f, err := g.rd.Next()
	if err != nil || f.Command {
		g.t.Fatalf("the answer: %+v, %v", f, err)
	}
	m, err := bmcext.Parse(f.Data)
	if err != nil {
		g.t.Fatal(err)
	}
	return m
}

func TestIPMIBridge(t *testing.T) {
	type asked struct {
		netFn, lun, cmd uint8
		data            []byte
	}
	var mu sync.Mutex
	var seen []asked
	block := make(chan struct{})
	ask := func(ctx context.Context, netFn, lun, cmd uint8, data []byte) (uint8, []byte) {
		mu.Lock()
		seen = append(seen, asked{netFn, lun, cmd, append([]byte(nil), data...)})
		mu.Unlock()
		switch cmd {
		case 0x7e: // a controller that never answers
			select {
			case <-ctx.Done():
				return 0xc3, nil
			case <-block:
			}
		case 0x7d:
			return 0, bytes.Repeat([]byte{0xa0}, 4) // data that is marker bytes, to be escaped
		}
		return 0, []byte{0x20, 0x01}
	}
	setup := func(t *testing.T) (*rig, *clocktest.Spy, *guest, *fake) {
		r, spy := newRig(t), clocktest.NewSpy(epoch)
		r.clk = spy.Driven
		cfg := r.config()
		cfg.Clock, cfg.IPMI = spy, &IPMI{Address: 0x10, Ask: ask}
		v := r.openWith(cfg)
		ln := r.listenIPMI()
		f := r.start(v, 1)
		conn, err := ln.AcceptUnix()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		return r, spy, &guest{t: t, conn: conn, rd: bmcext.NewReader(conn)}, f
	}
	t.Run("a request is asked and answered, with the guest's id and the netfn of the answer", func(t *testing.T) {
		_, _, g, _ := setup(t)
		g.raw(0x01, 0xa1) // a command of the program's own, which no one answers
		g.raw(0xa0)       // a frame of nothing
		g.send(0x2b, 6<<2|2, 0x01)
		got := g.next()
		if got.ID != 0x2b || !bytes.Equal(got.Body, []byte{7<<2 | 2, 0x01, 0, 0x20, 0x01}) {
			t.Errorf("the answer: %+v", got)
		}
		g.send(0x2c, 0x0a<<2, 0x7d, 1, 2, 3)
		if got = g.next(); got.ID != 0x2c || !bytes.Equal(got.Body, []byte{0x0b << 2, 0x7d, 0, 0xa0, 0xa0, 0xa0, 0xa0}) {
			t.Errorf("an answer of marker bytes: %+v", got)
		}
		mu.Lock()
		defer mu.Unlock()
		want := []asked{{6, 2, 1, []byte{}}, {0x0a, 0, 0x7d, []byte{1, 2, 3}}}
		if len(seen) != 2 || seen[0].netFn != 6 || seen[0].lun != 2 || len(seen[0].data) != 0 || seen[1].cmd != want[1].cmd ||
			!bytes.Equal(seen[1].data, want[1].data) {
			t.Errorf("the controller was asked %+v", seen)
		}
	})
	t.Run("the connection is closed as the program's monitor ends, and an interface reached is not logged", func(t *testing.T) {
		r, _, g, f := setup(t)
		f.Die()
		_ = g.conn.SetReadDeadline(time.Now().Add(failsafe))
		if _, err := g.conn.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
			t.Errorf("the bridge's connection after the program ended: %v", err)
		}
		if strings.Contains(r.log.String(), "IPMI interface") {
			t.Errorf("a bridge that was made is logged: %q", r.log.String())
		}
	})
	t.Run("an interface that cannot be reached is logged once", func(t *testing.T) {
		r := newRig(t)
		cfg := r.config()
		cfg.IPMI = &IPMI{Ask: ask}
		r.start(r.openWith(cfg), 1)
		if n := strings.Count(r.log.String(), "IPMI interface could not be reached"); n != 1 {
			t.Errorf("the log says %d times that the interface was not reached: %q", n, r.log.String())
		}
	})
	t.Run("a request that the controller does not answer is ended with the guest's wait", func(t *testing.T) {
		_, spy, g, _ := setup(t)
		defer close(block)
		const wait = 3500 * time.Millisecond // under the 4 s after which the program answers the guest a timeout itself
		g.send(0x30, 6<<2, 0x7e)
		spy.AwaitArms(t, wait, 1)
		spy.Advance(wait)
		if got := g.next(); got.ID != 0x30 || !bytes.Equal(got.Body, []byte{7 << 2, 0x7e, 0xc3}) {
			t.Errorf("the answer: %+v", got)
		}
		g.send(0x31, 6<<2, 1)
		if got := g.next(); got.ID != 0x31 || got.Body[2] != 0 {
			t.Errorf("the request after it: %+v", got)
		}
	})
}
