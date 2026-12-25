// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"errors"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/pci"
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

func TestSlots(t *testing.T) {
	t.Run("T-HOST-094", func(t *testing.T) {
		r := newRig(t)
		plain := r.open()
		plainHost := r.start(plain, 1).Args
		plain.Close()

		one, _ := r.served("one")
		odd, _ := r.served(`a,b "c"\<d>`)
		c := r.config()
		c.Slots = Slots{8: odd, 1: one}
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
	t.Run("a program without the device refuses the settings, and is not asked where there is no slot", func(t *testing.T) {
		r := newRig(t)
		r.configure(fakeConf{NoType: "vfio-user-pci"})
		c := r.config()
		v, err := Open(r.settings(), c)
		must(t, err)
		v.Close()
		c.Slots = Slots{1: "/r/a"}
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
		c.Slots = Slots{2: there, 5: late}
		c.State = func() (map[string]string, <-chan struct{}) { return nil, nil } // which a process is given more for
		v := r.openWith(c)
		v.Do(order(backend.Start, 1))
		r.wantTold(v, lost(1))
		if len(r.procs) != 0 {
			t.Error("a process was started")
		}
		if got, want := v.Unmet(), []string{"slot 5 with no program at its socket"}; !slices.Equal(got, want) {
			t.Errorf("unmet %q, want %q", got, want)
		}
		if got, want := r.log.String(), fmt.Sprintf("the host of host: slot 5: no program listens at %q\n", late); got != want {
			t.Errorf("the log says %q, want %q", got, want)
		}
		if n := connected(); n != 0 {
			t.Errorf("the program that is there had %d connections", n)
		}
		r.served("late")
		v.Do(order(backend.Kill, 1))
		r.start(v, 2)
		if got := v.Unmet(); len(got) != 0 {
			t.Errorf("unmet %q with both there", got)
		}
		r.wantTold(v)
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
		c.Slots = Slots{2: there, 5: l.Addr().String()}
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
		r.wantTold(v, lost(1))
		if want := []string{word}; !slices.Equal(told, want) || !slices.Equal(v.Unmet(), want) {
			t.Errorf("unmet %q as the loss is told and %q after, want %q", told, v.Unmet(), want)
		}
		want := fmt.Sprintf("the host of host: slot 5: no program listens at %q\n", l.Addr())
		if got := r.log.String(); got != want {
			t.Errorf("the log says %q, want %q", got, want)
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
		c.Slots = Slots{5: l.Addr().String()}
		v := r.openWith(c)
		r.configure(fakeConf{Hang: "greeting"})
		done := make(chan struct{})
		go func() { v.Do(order(backend.Start, 1)); close(done) }()
		r.next()
		must(t, r.clk.BlockUntil(1, failsafe))
		l.Close()
		r.clk.Advance(time.Hour)
		<-done
		r.wantTold(v, lost(1))
		if got := v.Unmet(); !slices.Equal(got, []string{word}) {
			t.Errorf("unmet %q", got)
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
		{"a slot past the last", Slots{9: a}, nil, ErrSettings},
		{"two slots", Slots{1: a, 2: again}, nil, ErrShared},
		{"a slot and a card", Slots{1: again}, card, ErrShared},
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
	c.Slots = Slots{1: "/r/a"}
	shows("00:09.0 end, 00:12.0 end, 00:1b.0 end, 00:1c.0 end, 02:01.0 root", 0x02)
	c.Slots[2] = "/r/b"
	c.Redirects = []string{"/e/usb1.sock"}
	c.State = func() (map[string]string, <-chan struct{}) { return nil, nil }
	shows("00:12.0 end, 02:01.0 root", 0x09)
}
