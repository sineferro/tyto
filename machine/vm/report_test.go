// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/tyto/machine/backend"
)

// facts are a machine's state that a test changes, and tell of each time that it is read.
type facts struct {
	mu   sync.Mutex
	held map[string]string
	more chan struct{}
	read chan struct{}
}

func newFacts(held map[string]string) *facts {
	return &facts{held: held, more: make(chan struct{}), read: make(chan struct{}, 1<<16)}
}

func (f *facts) state() (State, <-chan struct{}) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.read <- struct{}{}
	return State{All: maps.Clone(f.held)}, f.more
}

// set gives a key a value, or takes it away with none.
func (f *facts) set(key, value string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.held[key] = value; value == "" {
		delete(f.held, key)
	}
	close(f.more)
	f.more = make(chan struct{})
}

func (r *rig) openPort(f *facts) *VM {
	r.t.Helper()
	c := r.config()
	c.State = f.state
	return r.openWith(c)
}

func got[T any](t *testing.T, what string, c <-chan T) T {
	t.Helper()
	select {
	case v := <-c:
		return v
	case <-time.After(failsafe):
		t.Fatalf("%s did not come", what)
		panic("unreachable")
	}
}

func lineRead(t *testing.T, f *fake) string { t.Helper(); return got(t, "a line of the port", f.Told) }

// noMore ends an opening's line of a machine all of which can be read, and of which no facts are known.
const noMore = `,"unreadable":{},"facts":{}}` + "\n"

func TestStatePort(t *testing.T) {
	t.Run("T-HOST-087", func(t *testing.T) {
		r, m := newRig(t), newFacts(map[string]string{"host.power": "on", "q:card1.temp0": "41.5"})
		f := r.start(r.openPort(m), 1)
		f.PortOpen(true)
		f.ReadPort()
		wantAll := `{"format":1,"all":{"host.power":"on","q:card1.temp0":"41.5"}` + noMore
		if a, b := lineRead(t, f), lineRead(t, f); a != "\n" || b != wantAll {
			t.Fatalf("an opening is told %q, %q", a, b)
		}
		m.set("q:card1.temp0", "42")
		if l := lineRead(t, f); l != `{"format":1,"set":{"q:card1.temp0":"42"}}`+"\n" {
			t.Errorf("a change is told as %q", l)
		}
		m.set("host.power", "on") // no change, of which nothing is told
		m.set("q:card1.temp0", "")
		if l := lineRead(t, f); l != `{"format":1,"set":{"q:card1.temp0":null}}`+"\n" {
			t.Errorf("a value that is no more is told as %q", l)
		}
		m.set("f:card1.absent", "")
		// The program may leave out that the port was closed in between.
		f.PortOpen(true)
		if a, b := lineRead(t, f), lineRead(t, f); a != "\n" || b != `{"format":1,"all":{"host.power":"on"}`+noMore {
			t.Errorf("another opening is told %q, %q", a, b)
		}
	})
	t.Run("a machine of which nothing is known is told as that", func(t *testing.T) {
		r := newRig(t)
		f := r.start(r.openPort(newFacts(map[string]string{})), 1)
		f.PortOpen(true)
		f.ReadPort()
		if a, b := lineRead(t, f), lineRead(t, f); a != "\n" || b != `{"format":1,"all":{}`+noMore {
			t.Errorf("told %q, %q", a, b)
		}
	})
	t.Run("nothing is read of the machine while no guest has the port open", func(t *testing.T) {
		r, m := newRig(t), newFacts(map[string]string{})
		v := r.openPort(m)
		f := r.start(v, 1)
		f.PortOpen(false)
		m.set("host.power", "on")
		f.GuestReset() // told after the events before it
		got(t, "the reset", r.told)
		if n := len(m.read); n != 0 {
			t.Errorf("the state was read %d times", n)
		}
	})
	t.Run("an opening of another port, or a word of none, is no opening", func(t *testing.T) {
		p, theirs, err := newReport()
		must(t, err)
		defer p.close()
		defer theirs[0].Close()
		for _, data := range []string{`{"id":"another","open":true}`, `"none"`, `{"open":true}`} {
			p.event(json.RawMessage(data))
			if open, n := p.now(); open || n != 0 {
				t.Errorf("%s: open %v after %d openings", data, open, n)
			}
		}
	})
	t.Run("T-HOST-088", func(t *testing.T) {
		big := map[string]string{}
		for i := range 1 << 15 {
			big[fmt.Sprintf("q:part%d.serial", i)] = strings.Repeat("a", 32)
		}
		r, m := newRig(t), newFacts(big)
		v := r.openPort(m)
		f := r.start(v, 1)
		f.PortOpen(true)
		f.AwaitPort()
		got(t, "the reading of the state", m.read)
		within(t, "a machine that goes on, and orders", func() {
			for i := range 1000 {
				m.set("q:card1.temp0", fmt.Sprint(i))
			}
			v.Do(order(backend.Pause, 1))
			v.Do(order(backend.Resume, 1))
		})
		if n := len(m.read); n > 1 {
			t.Errorf("the state was read %d times for a guest that reads none", n)
		}
		// The next guest to open the port has the state as it is now, and nothing of what the one before it left.
		f.PortOpen(false)
		f.PortOpen(true)
		got(t, "the reading of the state for the next", m.read)
		f.ReadPort()
		if l := lineRead(t, f); l != "\n" {
			t.Fatalf("the next reader is told first %.80q", l)
		}
		l := lineRead(t, f)
		var all struct{ All map[string]string }
		if err := json.Unmarshal([]byte(l), &all); err != nil || all.All["q:card1.temp0"] != "999" || len(all.All) != 1<<15+1 {
			t.Errorf("the next reader has %d keys, %v, and the last temperature %q", len(all.All), err, all.All["q:card1.temp0"])
		}
	})
	t.Run("a guest that reads none holds up neither a kill nor the end of the VM", func(t *testing.T) {
		r := newRig(t)
		m := newFacts(map[string]string{"q:card1.serial": strings.Repeat("a", 4<<20)})
		v := r.openPort(m)
		for n := range uint64(2) {
			f := r.start(v, n+1)
			f.PortOpen(true)
			f.AwaitPort()
			if n == 0 {
				within(t, "a kill", func() { v.Do(order(backend.Kill, 1)) })
			}
		}
		within(t, "the end of the VM", v.Close)
	})
	t.Run("what the guest writes is taken and changes nothing", func(t *testing.T) {
		r, m := newRig(t), newFacts(map[string]string{"host.power": "on"})
		v := r.openPort(m)
		f := r.start(v, 1)
		for range 64 {
			f.WritePort(strings.Repeat(`{"format":1,"set":{"host.power":"off"}}`+"\n", 1<<10))
		}
		f.PortOpen(true)
		f.ReadPort()
		if a, b := lineRead(t, f), lineRead(t, f); a != "\n" || b != `{"format":1,"all":{"host.power":"on"}`+noMore {
			t.Errorf("told %q, %q", a, b)
		}
		r.none(v)
	})
}

func TestLineOf(t *testing.T) {
	const temp, serial, address = "q:card1.temp0", "q:card1.serial", "card1.pci-address"
	type texts = map[string]string
	read := State{All: texts{temp: "41", serial: "S-1"}, Facts: texts{address: "0000:41:00.0"}}
	dark := func(why string) State {
		return State{All: texts{serial: "S-1"}, Unreadable: texts{temp: why}, Facts: read.Facts}
	}
	off := dark("unpowered")
	t.Run("T-HOST-110", func(t *testing.T) {
		for name, c := range map[string]struct {
			was  *State
			is   State
			want string
		}{
			"an opening": {nil, off, "\n" + `{"format":1,"all":{"q:card1.serial":"S-1"},` +
				`"unreadable":{"q:card1.temp0":"unpowered"},"facts":{"card1.pci-address":"0000:41:00.0"}}` + "\n"},
			"what can be read no more": {&read, off,
				`{"format":1,"set":{"q:card1.temp0":null},"unreadable":{"q:card1.temp0":"unpowered"}}` + "\n"},
			"what can be read again": {&off, read,
				`{"format":1,"set":{"q:card1.temp0":"41"},"unreadable":{"q:card1.temp0":null}}` + "\n"},
			"another reason": {&off, dark("absent"), `{"format":1,"unreadable":{"q:card1.temp0":"absent"}}` + "\n"},
			"what could not be read and is no more": {&off, State{All: off.All, Facts: off.Facts},
				`{"format":1,"unreadable":{"q:card1.temp0":null}}` + "\n"},
			"another fact": {&read, State{All: read.All, Facts: texts{address: "0000:42:00.0"}},
				`{"format":1,"facts":{"card1.pci-address":"0000:42:00.0"}}` + "\n"},
			"nothing": {&off, dark("unpowered"), ""},
		} {
			if got := string(lineOf(c.was, c.is)); got != c.want {
				t.Errorf("%s is told as\n%swant\n%s", name, got, c.want)
			}
		}
	})
}

// The port is a device of its own, at the end of the command line and at an address that was free: whoever has none is run as
// before, and each process of a guest that has it is given it.
func TestStatePortArguments(t *testing.T) {
	launched := func(with bool) [][]string {
		r := newRig(t)
		c := r.disked("S-1")
		if with {
			c.State = newFacts(nil).state
		}
		v, err := Open(r.settings(), c)
		must(t, err)
		t.Cleanup(v.Close)
		out := [][]string{r.next().Args}
		for _, o := range []backend.Order{{Op: backend.Start, Start: 1},
			{Op: backend.Reset, Start: 1, Resets: 1, Boot: backend.Boot{Nothing: true}}} {
			v.Do(o)
			out = append(out, r.next().Args)
		}
		for _, args := range out {
			for i := range args {
				args[i] = strings.ReplaceAll(args[i], r.root, "/root")
			}
		}
		return out
	}
	without, with := launched(false), launched(true)
	for i, args := range with {
		want := append(slices.Clone(without[i]), "-device", "virtio-serial-pci,id=ports,addr=0x1b",
			"-chardev", "socket,id=state0,fd=5",
			"-device", "virtserialport,bus=ports.0,nr=1,chardev=state0,id=state,name=tyto.state")
		if !slices.Equal(args, want) {
			t.Errorf("process %d:\ngot  %q\nwant %q", i, args, want)
		}
	}
}

// A console more is behind the controller that the port is behind, and is looked for only by a process that runs the host.
func TestConsoleMore(t *testing.T) {
	const controller = "virtio-serial-pci,id=ports,addr=0x1b"
	for name, state := range map[string]func() (State, <-chan struct{}){"alone": nil,
		"beside the state port": newFacts(nil).state} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			c := r.config()
			c.State, c.Console = state, "/site/a,b"
			v, err := Open(r.settings(), c)
			must(t, err)
			t.Cleanup(v.Close)
			for i, path := range []string{"/dev/null", "/site/a,,b"} {
				f := r.next()
				if countOf(f.Args, "-device", controller) != 1 ||
					countOf(f.Args, "-chardev", "socket,id=con1,path="+path+",reconnect-ms=1000") != 1 ||
					countOf(f.Args, "-device", "virtconsole,bus=ports.0,nr=0,chardev=con1") != 1 ||
					countOf(f.Args, "-serial", "chardev:con") != 1 {
					t.Errorf("process %d: %q", i, f.Args)
				}
				if i == 0 {
					v.Do(order(backend.Start, 1))
				}
			}
		})
	}
	r := newRig(t)
	for path, want := range map[string]error{"run/a": ErrSettings, "/" + strings.Repeat("a", 200): ErrSettings,
		"/r/\xff": ErrSettings, filepath.Join(r.root, "x", "..", "a"): ErrShared} {
		c := r.config()
		c.Cards = []Card{{MAC: cardMAC(0), Network: &Network{Socket: filepath.Join(r.root, "a"), Peer: "/r/b"}}}
		c.Console = path
		if v, err := Open(r.settings(), c); !errors.Is(err, want) {
			v.Close()
			t.Errorf("a console at %q: %v, want %v", path, err, want)
		}
	}
}

// Ports are behind the same controller, after what else is there, and are looked for only by a process that runs the host.
func TestPorts(t *testing.T) {
	const controller = "virtio-serial-pci,id=ports,addr=0x1b"
	for name, more := range map[string]func(*Config){"alone": func(*Config) {},
		"beside a console and the state port": func(c *Config) { c.Console, c.State = "/site/c", newFacts(nil).state }} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			c := r.config()
			c.Ports = []Port{{"org.a.0", "/site/a,b"}, {"b", "/site/b"}}
			more(&c)
			v, err := Open(r.settings(), c)
			must(t, err)
			t.Cleanup(v.Close)
			for i, paths := range [][]string{{"/dev/null", "/dev/null"}, {"/site/a,,b", "/site/b"}} {
				f := r.next()
				if countOf(f.Args, "-device", controller) != 1 ||
					countOf(f.Args, "-chardev", "socket,id=port0,path="+paths[0]+",reconnect-ms=1000") != 1 ||
					countOf(f.Args, "-device", "virtserialport,bus=ports.0,nr=2,chardev=port0,name=org.a.0") != 1 ||
					countOf(f.Args, "-chardev", "socket,id=port1,path="+paths[1]+",reconnect-ms=1000") != 1 ||
					countOf(f.Args, "-device", "virtserialport,bus=ports.0,nr=3,chardev=port1,name=b") != 1 {
					t.Errorf("process %d: %q", i, f.Args)
				}
				if i == 0 {
					v.Do(order(backend.Start, 1))
				}
			}
		})
	}
	r := newRig(t)
	c := r.config()
	c.Ports, c.PCI = []Port{{"a", "/site/a"}}, invented(t, "00:1a.0 root 088000", "00:1b.0 root 088000")
	v, err := Open(r.settings(), c)
	must(t, err)
	t.Cleanup(v.Close)
	if v.layout.left[placeTaken] != 1 {
		t.Errorf("the layout has %+v, one of them at the controller's place", v.layout.devices)
	}
	for path, want := range map[string]error{"run/a": ErrSettings, "": ErrSettings, "/r/console": ErrShared,
		"/r/x/../b": ErrShared} {
		c := r.config()
		c.Console, c.Ports = "/r/console", []Port{{"a", path}, {"b", "/r/b"}}
		if v, err := Open(r.settings(), c); !errors.Is(err, want) {
			v.Close()
			t.Errorf("a port at %q: %v, want %v", path, err, want)
		}
	}
}

func TestCheckPorts(t *testing.T) {
	longest := strings.Repeat("a", 64)
	for name, ok := range map[string]bool{"a": true, "org.qemu.guest_agent.0": true, "0-:+=@_": true, longest: true,
		longest + "a": false, "": false, ".": false, "..": false, "-a": false, "a/b": false, "a b": false, "a,b": false,
		"a\n": false, "\xff": false, "b": false, StatePort: false} {
		err := CheckPorts([]Port{{Name: "b"}, {Name: name}})
		bad, named := errors.AsType[*PortError](err)
		if ok != (err == nil) || !ok && (!named || bad.Name != name || !errors.Is(err, ErrSettings)) {
			t.Errorf("a port named %q: %v", name, err)
		}
	}
	var many []Port
	for i := range MaxPorts {
		many = append(many, Port{Name: "p" + strconv.Itoa(i)})
	}
	if err := CheckPorts(many); err != nil {
		t.Errorf("as many ports as there may be: %v", err)
	}
	if err := CheckPorts(append(many, Port{Name: "p"})); !errors.Is(err, ErrSettings) {
		t.Errorf("one port more: %v", err)
	}
}
