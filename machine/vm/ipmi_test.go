// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock/clocktest"
	"github.com/sineferro/libhootl/ipmi"
	"github.com/sineferro/libhootl/qemu/devices/inband/inbandtest"
	"github.com/sineferro/tyto/machine/backend"
)

func TestIPMIArgs(t *testing.T) {
	if got := ipmiArgs(nil, "isa-ipmi-kcs", "/node"); got != nil {
		t.Errorf("a guest with none is given %q", got)
	}
	ask := func(context.Context, ipmi.Request) ipmi.Answer { return ipmi.Answer{} }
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
	*inbandtest.Guest
	conn net.Conn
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

// next is the answer the guest is given.
func (g *guest) next(t *testing.T) (id byte, answer ipmi.Answer) {
	t.Helper()
	_ = g.conn.SetReadDeadline(time.Now().Add(failsafe))
	return g.Next(t)
}

func TestIPMIBridge(t *testing.T) {
	var mu sync.Mutex
	var seen []ipmi.Request
	block := make(chan struct{})
	ask := func(ctx context.Context, r ipmi.Request) ipmi.Answer {
		mu.Lock()
		seen = append(seen, ipmi.Request{NetFn: r.NetFn, LUN: r.LUN, Command: r.Command, Data: bytes.Clone(r.Data)})
		mu.Unlock()
		switch r.Command {
		case 0x7e: // a controller that never answers
			select {
			case <-ctx.Done():
				return ipmi.Answer{Completion: 0xc3}
			case <-block:
			}
		case 0x7d:
			return ipmi.Answer{Data: bytes.Repeat([]byte{0xa0}, 4)} // data that is marker bytes, to be escaped
		}
		return ipmi.Answer{Data: []byte{0x20, 0x01}}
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
		return r, spy, &guest{inbandtest.NewGuest(conn), conn}, f
	}
	t.Run("a request is asked and answered, with the guest's id and the netfn of the answer", func(t *testing.T) {
		_, _, g, _ := setup(t)
		// A command of the program's own, which no one answers, and a frame of nothing.
		if _, err := g.conn.Write([]byte{0x01, 0xa1, 0xa0}); err != nil {
			t.Fatal(err)
		}
		want := []ipmi.Request{{NetFn: 6, LUN: 2, Command: 1, Data: []byte{}},
			{NetFn: 0x0a, Command: 0x7d, Data: []byte{1, 2, 3}}}
		g.Send(t, 0x2b, want[0])
		if id, got := g.next(t); id != 0x2b || got.Completion != 0 || !bytes.Equal(got.Data, []byte{0x20, 0x01}) {
			t.Errorf("the answer to 0x%02x: %+v", id, got)
		}
		g.Send(t, 0x2c, want[1])
		if id, got := g.next(t); id != 0x2c || got.Completion != 0 ||
			!bytes.Equal(got.Data, []byte{0xa0, 0xa0, 0xa0, 0xa0}) {
			t.Errorf("an answer of marker bytes to 0x%02x: %+v", id, got)
		}
		mu.Lock()
		defer mu.Unlock()
		if !reflect.DeepEqual(seen, want) {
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
		g.Send(t, 0x30, ipmi.Request{NetFn: 6, Command: 0x7e})
		spy.AwaitArms(t, wait, 1)
		spy.Advance(wait)
		if id, got := g.next(t); id != 0x30 || got.Completion != 0xc3 || len(got.Data) != 0 {
			t.Errorf("the answer to 0x%02x: %+v", id, got)
		}
		g.Send(t, 0x31, ipmi.Request{NetFn: 6, Command: 1})
		if id, got := g.next(t); id != 0x31 || got.Completion != 0 {
			t.Errorf("the answer to 0x%02x after it: %+v", id, got)
		}
	})
}

// A connection that the program lets go of while it runs is said in the log, once. One that goes with the process is not.
func TestIPMIDropped(t *testing.T) {
	const said = "let go of the guest's IPMI interface"
	dropped := func(t *testing.T, c fakeConf) (*rig, *VM, *fake) {
		r := newRig(t)
		cfg := r.config()
		cfg.IPMI = &IPMI{Ask: func(context.Context, ipmi.Request) ipmi.Answer { return ipmi.Answer{} }}
		v := r.openWith(cfg)
		ln := r.listenIPMI()
		r.configure(c)
		f := r.start(v, 1)
		conn, err := ln.AcceptUnix()
		if err != nil {
			t.Fatal(err)
		}
		conn.Close()
		return r, v, f
	}
	for name, c := range map[string]fakeConf{"by a program that runs": {},
		"by one that refuses to say how": {Refuse: "query-status"}} {
		t.Run(name, func(t *testing.T) {
			r, v, f := dropped(t, c)
			r.log.Await(t, said)
			if !f.Alive() {
				t.Error("the process was ended")
			}
			v.Do(order(backend.Kill, 1))
			v.settled(liveNone)
			if n := strings.Count(r.log.String(), said); n != 1 {
				t.Errorf("the log says it %d times: %q", n, r.log.String())
			}
		})
	}
	t.Run("by a program that is ending", func(t *testing.T) {
		r, v, f := dropped(t, fakeConf{Hang: "query-status"})
		f.Await("query-status")
		f.Die()
		v.settled(liveNone)
		if log := r.log.String(); strings.Contains(log, said) {
			t.Errorf("the log says %q", log)
		}
	})
}
