// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/libhootl/pcie/pci"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/backend"
)

// served has a program listen at a socket named name in the rig's directory, and gives its path and what counts the connections.
func (r *rig) served(name string) (string, func() int) {
	r.t.Helper()
	l := r.listens(name)
	path := l.Addr().String()
	return path, func() int {
		mine, err := net.Dial("unix", path) // the last of those that wait, and the one that says something
		must(r.t, err)
		defer mine.Close()
		_, err = mine.Write([]byte("mine"))
		must(r.t, err)
		for n := 0; ; n++ {
			c, err := l.Accept()
			must(r.t, err)
			b, _ := io.ReadAll(io.LimitReader(c, 4))
			c.Close()
			if len(b) != 0 {
				return n
			}
		}
	}
}

// listens has a program listen at a socket named name in the rig's directory, until it is closed.
func (r *rig) listens(name string) net.Listener {
	r.t.Helper()
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(r.root, name), Net: "unix"})
	must(r.t, err)
	r.t.Cleanup(func() { l.Close() })
	return l
}

// slotted are the arguments that a process has for its slots, and the ones that are no part of them.
func slotted(args []string) (ours, rest []string) {
	for i := 0; i < len(args); i++ {
		if i+1 < len(args) && (strings.Contains(args[i+1], "id=slot") || strings.Contains(args[i+1], "backend=slot") ||
			strings.Contains(args[i+1], "vfio-user")) {
			ours = append(ours, args[i], args[i+1])
			i++
			continue
		}
		rest = append(rest, args[i])
	}
	return ours, rest
}

// ids are those of the devices among the arguments.
func ids(args []string) []string {
	var out []string
	for _, a := range args {
		if _, after, ok := strings.Cut(a, ",id="); ok && strings.HasPrefix(a, "pcie") {
			id, _, _ := strings.Cut(after, ",")
			out = append(out, id)
		} else if strings.Contains(a, "vfio-user") {
			out = append(out, a)
		}
	}
	return out
}

func TestSlots(t *testing.T) {
	t.Run("T-HOST-094", func(t *testing.T) {
		r := newRig(t)
		plain := r.open()
		plainHost := r.start(plain, 1).Args
		plain.Close()

		one, _ := r.served("one")
		odd, _ := r.served(`a,b "c"\<d>`)
		c := r.config()
		c.Slots = Slots{8: {Socket: odd}, 1: {Socket: one}}
		s := r.settings()
		s.Memory = 512
		v, err := Open(s, c)
		must(t, err)
		t.Cleanup(v.Close)
		proof, host := r.next(), r.start(v, 1)
		ports := []string{"-object", "memory-backend-memfd,id=slotmem,size=512M,share=on", "-machine", "memory-backend=slotmem",
			"-device", "pcie-root-port,id=slot1,chassis=1,slot=1,x-speed=32,x-width=16,addr=0x8",
			"-device", "pcie-root-port,id=slot8,chassis=8,slot=8,x-speed=32,x-width=16,addr=0xf"}
		device := func(n, path string) []string {
			return []string{"-device", `{"driver":"vfio-user-pci","id":"slotdev` + n + `","bus":"slot` + n +
				`","socket":{"type":"unix","path":"` + path + `"}}`}
		}
		want := slices.Concat(ports[:6], device("1", one), ports[6:], device("8", r.root+`/a,b \"c\"\\\u003cd\u003e`))
		if got, _ := slotted(proof.Args); !slices.Equal(got, ports) {
			t.Errorf("the proof of the settings has\n%q, want the ports alone\n%q", got, ports)
		}
		got, rest := slotted(host.Args)
		if !slices.Equal(got, want) {
			t.Errorf("the host has\n%q, want\n%q", got, want)
		}
		if i := slices.Index(rest, "512"); i < 0 {
			t.Errorf("the memory is not that of the settings: %q", rest)
		} else if rest[i] = "2048"; !slices.Equal(rest, plainHost) {
			t.Errorf("the rest is\n%q, want that of a host with no slot\n%q", rest, plainHost)
		}
		v.Do(backend.Order{Op: backend.Reset, Start: 1, Resets: 1, Boot: backend.Boot{Nothing: true}})
		if got, _ := slotted(r.next().Args); len(got) != 0 {
			t.Errorf("a boot that finds nothing has %q", got)
		}
	})
	t.Run("T-HOST-103", func(t *testing.T) {
		r := newRig(t)
		one, _ := r.served("one")
		const count = 9
		for i := range count {
			r.served(fmt.Sprintf("f%d", i+1))
		}
		c := r.config()
		c.Slots = Slots{4: {Socket: one, Functions: Functions{count, r.root + "/f%f"}}, 5: {Socket: one + "2"}}
		r.served("one2")
		v, err := Open(r.settings(), c)
		must(t, err)
		t.Cleanup(v.Close)
		proof, host := r.next(), r.start(v, 1)
		got, _ := slotted(proof.Args)
		tried := proof.SyncFull()
		if want := `device_add {"driver":"vfio-user-pci","bus":"slot4","addr":"0x0.1","sriov-pf":"slotdev","socket":` +
			`{"type":"unix","path":"` + c.Directory + `/vf.sock"}}`; !slices.Contains(tried, want) {
			t.Errorf("the proof of the settings was told %q, want %q among it", tried, want)
		}
		if want := []string{"slot4", "slot5"}; !slices.Equal(ids(got), want) {
			t.Errorf("the proof of the settings has the devices %q, want the ports %q", ids(got), want)
		}
		const device = `{"driver":"vfio-user-pci",%s"bus":"slot4","addr":"%s",%s"socket":{"type":"unix","path":"%s"}}`
		var want []string
		for i, at := range []string{"0x0.1", "0x0.2", "0x0.3", "0x0.4", "0x0.5", "0x0.6", "0x0.7", "0x1.0", "0x1.1"} {
			want = append(want, fmt.Sprintf(device, "", at, `"sriov-pf":"slotdev4",`, fmt.Sprintf("%s/f%d", r.root, i+1)))
		}
		want = append(want, fmt.Sprintf(device, `"id":"slotdev4",`, "0x0.0", `"multifunction":true,`, one),
			`{"driver":"vfio-user-pci","id":"slotdev5","bus":"slot5","socket":{"type":"unix","path":"`+one+`2"}}`)
		got, _ = slotted(host.Args)
		got = slices.DeleteFunc(got, func(a string) bool { return !strings.Contains(a, "vfio-user") })
		if !slices.Equal(got, want) {
			t.Errorf("the host has\n%q, want\n%q", got, want)
		}
		host.Tell(map[string]any{"stderr": strings.Repeat("warning: is not valid for it\n\n", maxWarnings+1) + "the reason"})
		host.Sync()
		host.Die()
		r.wantTold(v, lost(1))
		if log := r.log.String(); strings.Count(log, "warning: ") != maxWarnings || !strings.HasSuffix(log, "the reason") {
			t.Errorf("the log says %q", log)
		}
	})
	t.Run("a directory that has no room for the socket of the trial is refused", func(t *testing.T) {
		r := newRig(t)
		c := r.config()
		c.Slots = Slots{1: {Socket: "/r/a", Functions: Functions{1, "/r/b"}}}
		room := maxSocket - len("/"+probeSocket)
		for n, long := range map[int]bool{room: false, room + 1: true} {
			c.Directory = "/" + strings.Repeat("d", n-1)
			if _, err := Open(r.settings(), c); errors.Is(err, ErrLongDirectory) != long || err == nil {
				t.Errorf("%d bytes: Open = %v", n, err)
			}
		}
	})
	t.Run("the socket of a trial that was killed is no bar to the next, and what cannot be removed is named", func(t *testing.T) {
		r := newRig(t)
		c := r.config()
		c.Slots = Slots{1: {Socket: "/r/a", Functions: Functions{1, "/r/b"}}}
		path := filepath.Join(r.dir, probeSocket)
		must(t, os.MkdirAll(r.dir, 0o700))
		l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
		must(t, err)
		l.SetUnlinkOnClose(false)
		l.Close()
		v, err := Open(r.settings(), c)
		must(t, err)
		v.Close()
		must(t, os.MkdirAll(filepath.Join(path, "full"), 0o700))
		_, err = Open(r.settings(), c)
		if taken, ok := errors.AsType[*SocketError](err); !ok || taken.Path != path {
			t.Errorf("Open = %v, want %s named", err, path)
		}
	})
	t.Run("a program that ends or does not answer as it is asked is told as that", func(t *testing.T) {
		functions, plain := Slots{1: {Socket: "/r/a", Functions: Functions{1, "/r/b"}}}, Slots{1: {Socket: "/r/a"}}
		for _, c := range []struct {
			slots Slots
			hang  string
			late  bool
		}{{functions, "device_add", true}, {functions, "device_add", false}, {plain, "qom-list-types", true}} {
			r := newRig(t)
			r.configure(fakeConf{Hang: c.hang})
			cfg := r.config()
			cfg.Slots = c.slots
			out := make(chan error, 1)
			go func() { _, err := Open(r.settings(), cfg); out <- err }()
			f := r.next()
			f.Await(c.hang)
			if c.late {
				must(t, r.clk.BlockUntil(1, failsafe))
				r.clk.Advance(time.Hour)
			} else {
				f.Die()
			}
			if err := <-out; !errors.Is(err, ErrStart) || errors.Is(err, ErrLate) != c.late {
				t.Errorf("%s, late = %v: Open = %v", c.hang, c.late, err)
			}
		}
	})
	t.Run("a program is asked whether its device can be a virtual function only where a slot has any", func(t *testing.T) {
		r := newRig(t)
		r.configure(fakeConf{Refuse: "device_add"})
		c := r.config()
		c.Slots = Slots{1: {Socket: "/r/a"}}
		v, err := Open(r.settings(), c)
		must(t, err)
		v.Close()
		r.next()
		c.Slots[1] = Slot{Socket: "/r/a", Functions: Functions{1, "/r/b"}}
		if _, err := Open(r.settings(), c); !errors.Is(err, ErrNoFunctions) {
			t.Errorf("Open = %v", err)
		}
		if r.next().Alive() {
			t.Error("the proof of the settings left its process")
		}
		if left, _ := filepath.Glob(filepath.Join(r.dir, "*.sock")); len(left) != 0 {
			t.Errorf("the proof of the settings left %q", left)
		}
		c.PCI = invented(t, "40:02.0 root 060400")
		r.configure(fakeConf{Refuse: "device_add", NoType: standInDevice})
		if _, err := Open(r.settings(), c); !errors.Is(err, ErrNoFunctions) {
			t.Errorf("Open of a program that lacks a device of the layout too = %v, want the first told", err)
		}
	})
	t.Run("a program without the device refuses the settings, and is not asked where there is no slot", func(t *testing.T) {
		r := newRig(t)
		r.configure(fakeConf{NoType: "vfio-user-pci"})
		c := r.config()
		v, err := Open(r.settings(), c)
		must(t, err)
		v.Close()
		c.Slots = Slots{1: {Socket: "/r/a"}}
		if _, err := Open(r.settings(), c); !errors.Is(err, ErrNoSlots) {
			t.Errorf("Open = %v", err)
		}
		r.next()
		if r.next().Alive() {
			t.Error("the proof of the settings left its process")
		}
	})
}

// A socket at which nobody listens has the power-on fail, as any program that does not start does, with its slot named; the VM
// opens without it, and the next power-on has it once it is there. Looking takes no connection.
func TestSlotAbsent(t *testing.T) {
	t.Run("T-HOST-095", func(t *testing.T) {
		r := newRig(t)
		there, connected := r.served("there")
		late := filepath.Join(r.root, "late")
		c := r.config()
		c.Slots = Slots{2: {Socket: there}, 5: {Socket: late}, 7: {Socket: late + "r"}}
		c.State = func() (State, <-chan struct{}) { return State{}, nil } // which a process is given more for
		v := r.openWith(c)
		v.Do(order(backend.Start, 1))
		r.wantTold(v, lostFor(1, fmt.Sprintf("slot 5: no program listens at %q; slot 7: no program listens at %q", late,
			late+"r")))
		if len(r.procs) != 0 {
			t.Error("a process was started")
		}
		want := []string{"slot 5 with no program at its socket", "slot 7 with no program at its socket"}
		if got := v.Unmet(); !slices.Equal(got, want) {
			t.Errorf("unmet %q, want %q", got, want)
		}
		if n := connected(); n != 0 {
			t.Errorf("the program that is there had %d connections", n)
		}
		r.served("late")
		r.served("later")
		v.Do(order(backend.Kill, 1))
		r.start(v, 2)
		if got := v.Unmet(); len(got) != 0 {
			t.Errorf("unmet %q with all there", got)
		}
		r.wantTold(v)
	})
}

// The virtual functions whose sockets no program is at are named by their numbers, where the slot's own program is there.
func TestFunctionsAbsent(t *testing.T) {
	t.Run("T-HOST-104", func(t *testing.T) {
		r := newRig(t)
		first := r.listens("card")
		for i := range 8 {
			r.served(fmt.Sprintf("card.vf%d", i+1))
		}
		c := r.config()
		c.Slots = Slots{3: {Socket: first.Addr().String(), Functions: Functions{16, r.root + "/card.vf%f"}}}
		v := r.openWith(c)
		fails := func(n uint64, unmet, cause string) {
			t.Helper()
			v.Do(order(backend.Start, n))
			r.wantTold(v, lostFor(n, cause))
			if got := v.Unmet(); !slices.Equal(got, []string{unmet}) {
				t.Errorf("unmet %q, want %q", got, unmet)
			}
			v.Do(order(backend.Kill, n))
		}
		fails(1, "slot 3 with no program at the sockets of 8 of its 16 virtual functions: 9, 10, 11 and 5 more",
			fmt.Sprintf("slot 3: no program listens at %q, nor for 7 more of its 16 virtual functions",
				r.root+"/card.vf9"))
		for i := range 7 {
			r.served(fmt.Sprintf("card.vf%d", i+10))
		}
		fails(2, "slot 3 with no program at the socket of its virtual function 9",
			fmt.Sprintf("slot 3: no program listens at %q", r.root+"/card.vf9"))
		first.Close()
		fails(3, "slot 3 with no program at its socket",
			fmt.Sprintf("slot 3: no program listens at %q", first.Addr()))
		if len(r.procs) != 0 {
			t.Error("a process was started")
		}
	})
}

// A host lost while no program is at a slot's socket has the slot named, before the loss is told, until the next start. One
// that is off by an order or by its guest has not, nor one that had no slots.
func TestSlotGone(t *testing.T) {
	const word = "slot 5 with no program at its socket"
	begun := func(t *testing.T, boot backend.Boot) (*rig, *VM, *fake, net.Listener) {
		r := newRig(t)
		there, _ := r.served("there")
		l := r.listens("gone")
		c := r.config()
		c.Slots = Slots{2: {Socket: there}, 5: {Socket: l.Addr().String()}}
		v := r.openWith(c)
		v.Do(backend.Order{Op: backend.Start, Start: 1, Boot: boot})
		f := r.next()
		f.Sync()
		return r, v, f, l
	}
	t.Run("T-HOST-097", func(t *testing.T) {
		r, v, f, l := begun(t, backend.Boot{})
		var told []string
		r.verdict = func(machine.Act) machine.Result {
			told = v.Unmet()
			return machine.Result{Outcome: machine.Applied}
		}
		l.Close()
		if got := v.Unmet(); len(got) != 0 {
			t.Errorf("unmet %q while the host runs", got)
		}
		f.Die()
		r.wantTold(v, lostFor(1, fmt.Sprintf("slot 5: no program listens at %q", l.Addr())))
		if want := []string{word}; !slices.Equal(told, want) || !slices.Equal(v.Unmet(), want) {
			t.Errorf("unmet %q as the loss is told and %q after, want %q", told, v.Unmet(), want)
		}
		r.listens("gone")
		r.start(v, 2)
		if got := v.Unmet(); len(got) != 0 {
			t.Errorf("unmet %q after the next start", got)
		}
	})
	t.Run("a program that goes before the host's has greeted is named, once", func(t *testing.T) {
		r := newRig(t)
		l := r.listens("gone")
		c := r.config()
		c.Slots = Slots{5: {Socket: l.Addr().String()}}
		v := r.openWith(c)
		r.configure(fakeConf{Hang: "greeting"})
		done := make(chan struct{})
		go func() { v.Do(order(backend.Start, 1)); close(done) }()
		r.next()
		must(t, r.clk.BlockUntil(1, failsafe))
		l.Close()
		r.clk.Advance(time.Hour)
		<-done
		r.wantTold(v, lostFor(1, fmt.Sprintf("slot 5: no program listens at %q", l.Addr())))
		if got := v.Unmet(); !slices.Equal(got, []string{word}) {
			t.Errorf("unmet %q", got)
		}
	})
	t.Run("a program of the host's that does not answer once a slot's is gone has the slot named", func(t *testing.T) {
		r := newRig(t)
		l := r.listens("gone")
		c := r.config()
		c.Slots = Slots{5: {Socket: l.Addr().String()}}
		v := r.openWith(c)
		r.configure(fakeConf{Hang: "system_powerdown"})
		r.start(v, 1)
		l.Close()
		done := make(chan struct{})
		go func() { v.Do(order(backend.Press, 1)); close(done) }()
		must(t, r.clk.BlockUntil(1, failsafe))
		r.clk.Advance(time.Hour)
		<-done
		r.wantTold(v, lostFor(1, fmt.Sprintf("slot 5: no program listens at %q", l.Addr())))
	})
	t.Run("a program of the host's that does not greet or answer has the slots named that may be why", func(t *testing.T) {
		r := newRig(t)
		c := r.config()
		c.Slots = Slots{5: {Socket: r.listens("one").Addr().String()}, 3: {Socket: r.listens("two").Addr().String()}}
		v := r.openWith(c)
		const slots = ": the program at a slot may hang (slot 3, slot 5)"
		late := func(n uint64, o backend.Order, cause string) {
			t.Helper()
			done := make(chan struct{})
			go func() { v.Do(o); close(done) }()
			if o.Op == backend.Start {
				r.next()
			}
			must(t, r.clk.BlockUntil(1, failsafe))
			r.clk.Advance(time.Hour)
			<-done
			r.wantTold(v, lostFor(n, cause))
		}
		r.configure(fakeConf{Hang: "greeting"})
		late(1, order(backend.Start, 1), ungreeted+slots)
		late(2, backend.Order{Op: backend.Start, Start: 2, Boot: backend.Boot{Nothing: true}}, ungreeted) // it is given no slots
		r.configure(fakeConf{Hang: "system_powerdown"})
		r.start(v, 3)
		late(3, order(backend.Press, 3), unanswering+slots)
	})
	t.Run("the last words of a program that ends as it starts are in the log before the loss is told", func(t *testing.T) {
		r := newRig(t)
		l := r.listens("card")
		c := r.config()
		c.Slots = Slots{5: {Socket: l.Addr().String(), Functions: Functions{1, l.Addr().String() + "1"}}}
		r.listens("card1")
		v := r.openWith(c)
		log := ""
		r.verdict = func(machine.Act) machine.Result {
			log = r.log.String()
			return machine.Result{Outcome: machine.Applied}
		}
		r.configure(fakeConf{Die: "the reason"})
		v.Do(order(backend.Start, 1))
		r.wantTold(v, lostFor(1, endedEarly+": the program at a slot may hang (slot 5)"))
		if log != "the reason" {
			t.Errorf("the log says %q", log)
		}
	})
	for name, c := range map[string]struct {
		boot backend.Boot
		end  func(r *rig, v *VM, f *fake, l net.Listener)
	}{
		"a loss with every program there": {end: func(r *rig, v *VM, f *fake, _ net.Listener) {
			f.Die()
			r.wantTold(v, lost(1))
		}},
		"a kill": {end: func(r *rig, v *VM, _ *fake, l net.Listener) {
			l.Close()
			v.Do(order(backend.Kill, 1))
			r.wantTold(v)
		}},
		"a guest that turned itself off": {end: func(r *rig, v *VM, f *fake, l net.Listener) {
			l.Close()
			f.GuestShutdown()
			r.wantTold(v, off(1))
			f.Die()
			v.settled(liveNone)
		}},
		"the loss of a boot that finds nothing": {boot: backend.Boot{Nothing: true},
			end: func(r *rig, v *VM, f *fake, l net.Listener) {
				l.Close()
				f.Die()
				r.wantTold(v, lost(1))
			}},
	} {
		t.Run(name+" names no slot", func(t *testing.T) {
			r, v, f, l := begun(t, c.boot)
			c.end(r, v, f, l)
			if got := v.Unmet(); len(got) != 0 {
				t.Errorf("unmet %q", got)
			}
		})
	}
}

// A slot whose program has gone is why a boot from another program's files does not start, and not the files.
func TestSlotGoneAtOrderedBoot(t *testing.T) {
	var l net.Listener
	r := newOrderedRig(t, func(c *Config) {
		var err error
		l, err = net.Listen("unix", filepath.Join(filepath.Dir(c.Directory), "gone"))
		must(t, err)
		c.Slots = Slots{5: {Socket: l.Addr().String()}}
	})
	r.start(r.v, 1)
	r.awaits(t, 6)
	l.Close()
	r.gives(orderBoot, "a")
	<-r.served
	r.wantTold(r.v, wanted(1), machine.GuestOff{Computer: "host", Start: 1, Resets: 1, Lost: true,
		Cause: fmt.Sprintf("slot 5: no program listens at %q", l.Addr())})
}

func TestSlotsRefused(t *testing.T) {
	r := newRig(t)
	a := filepath.Join(r.root, "a")
	again := r.root + "/../" + filepath.Base(r.root) + "/a"
	card := []Card{{MAC: cardMAC(0), Network: &Network{Socket: a, Peer: "/r/b"}}}
	for _, c := range []struct {
		name  string
		slots Slots
		cards []Card
		want  error
	}{
		{"a slot past the last", Slots{9: {Socket: a}}, nil, ErrSettings},
		{"two slots", Slots{1: {Socket: a}, 2: {Socket: again}}, nil, ErrShared},
		{"a virtual function and its own slot", Slots{1: {Socket: a, Functions: Functions{1, again}}}, nil, ErrShared},
		{"virtual functions of two slots", Slots{1: {Socket: a, Functions: Functions{12, a + "%f"}},
			2: {Socket: a + "x", Functions: Functions{2, a + "1%f"}}}, nil,
			ErrShared},
		{"a virtual function and a card", Slots{1: {Socket: a + "x", Functions: Functions{2, r.root + "/%f"}}},
			[]Card{{MAC: cardMAC(0), Network: &Network{Socket: r.root + "/2", Peer: "/r/b"}}}, ErrShared},
		{"a slot and a card", Slots{1: {Socket: again}}, card, ErrShared},
	} {
		cfg := r.config()
		cfg.Slots, cfg.Cards = c.slots, c.cards
		if _, err := Open(r.settings(), cfg); !errors.Is(err, c.want) {
			t.Errorf("%s: Open = %v, want %v", c.name, err, c.want)
		}
	}
}

// Each of the guest's own devices has its place before a PCI layout has any, and each slot its bus.
func TestLayoutBesideOwnDevices(t *testing.T) {
	r := newRig(t)
	c := r.disked("S-1")
	c.PCI = invented(t, "02:01.0 root 060400", "00:08.0 root 088000", "00:09.0 root 088000", "00:10.0 root 088000",
		"00:11.0 root 088000", "00:12.0 root 088000", "00:1b.0 root 088000", "00:1c.0 root 088000")
	shows := func(want string, root uint8) {
		t.Helper()
		v, err := Open(r.settings(), c)
		must(t, err)
		defer v.Close()
		if got := v.layout.kinds(); got != want || v.layout.numbers[pci.Bus{Number: 2}] != root {
			t.Errorf("shows %s with the root at %02x, want %s and %02x", got, v.layout.numbers[pci.Bus{Number: 2}], want, root)
		}
	}
	c.Slots = Slots{1: {Socket: "/r/a"}}
	shows("00:09.0 end, 00:12.0 end, 00:1b.0 end, 00:1c.0 end, 02:01.0 root", 0x02)
	c.Slots[2] = Slot{Socket: "/r/b"}
	c.Redirects = []string{"/e/usb1.sock"}
	c.State = func() (State, <-chan struct{}) { return State{}, nil }
	shows("00:12.0 end, 02:01.0 root", 0x09)
}
