// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/internal/qemu/qemutest"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/machinetest"
	"github.com/sineferro/tyto/machine/vm"
	"github.com/sineferro/tyto/node/nodetest"
)

// carried is a VM that tells of each order once it has carried it out.
type carried struct {
	*machinetest.Carried
	v *vm.VM
}

func (c *carried) Close()          { c.v.Close() }
func (c *carried) Unmet() []string { return c.v.Unmet() }

// bootReplay is a node whose VM plays the recorded boots, a process of them at a time.
type bootReplay struct {
	t     *testing.T
	r     *replay
	prog  *qemutest.Program
	path  string
	vars  string
	host  *carried
	run   int
	proc  *qemutest.Proc
	mu    sync.Mutex
	said  strings.Builder
	read  int
	spoke chan struct{}
}

func replayedBoots(t *testing.T) *bootReplay {
	t.Helper()
	cfg, p := hostRunnable(t)
	// Open, as the program would else be asked for more than it was as it was recorded.
	cfg.Host.Network = &vm.Network{HTTP: bootAddress, Metadata: vm.MetadataOpen}
	path, err := filepath.Abs(filepath.Join("..", "machine", "vm", "testdata", "boot.rec"))
	testkit.Must(t, err)
	b := &bootReplay{t: t, prog: p, path: path, vars: filepath.Join(cfg.Host.Directory, "node-1", "vars.fd"),
		spoke: make(chan struct{}, 1)}
	openVMWith(func(s vm.Settings, c vm.Config) (vm.Host, error) {
		c.Tap = &vm.Tap{Out: &strings.Builder{}, Console: b.hear}
		v, err := vm.Open(s, c)
		if err != nil {
			return nil, err
		}
		b.host = &carried{&machinetest.Carried{B: v, Out: make(chan string, 64)}, v}
		return b.host, nil
	})
	t.Cleanup(func() { openVMWith(nil) })
	b.plays(1)
	b.r = modelServed(t, cfg)
	p.Next() // the proof of the settings
	b.begun()
	return b
}

// plays has the next process be the nth of the recording.
func (b *bootReplay) plays(n int) {
	b.run = n
	b.prog.Configure(b.prog.Path, qemutest.Conf{Recording: b.path, Run: n})
}

func (b *bootReplay) begun() {
	b.t.Helper()
	b.proc = b.prog.Next()
}

func (b *bootReplay) hear(text []byte) {
	b.mu.Lock()
	b.said.Write(text)
	b.mu.Unlock()
	select {
	case b.spoke <- struct{}{}:
	default:
	}
}

// until waits for the console to say what, and is all that it said up to there since the wait before.
func (b *bootReplay) until(what string) string {
	b.t.Helper()
	for {
		b.mu.Lock()
		text := b.said.String()[b.read:]
		i := strings.Index(text, what)
		if i >= 0 {
			b.read += i + len(what)
		}
		b.mu.Unlock()
		if i >= 0 {
			return text[:i]
		}
		nodetest.Within(b.t, b.spoke)
	}
}

// booted is started, with the guest then asked for its boot order as it was in the recording.
func (b *bootReplay) booted(what, node string) {
	b.t.Helper()
	b.started(what, node)
	b.reads(statekey.BootProgress, "SystemHardwareInitializationComplete")
	testkit.Must(b.t, b.host.v.Type("boots\n"))
	b.until("guest boots")
	if m := b.proc.Mismatch(); m != "" {
		b.t.Errorf("%s: the VM sent what was not recorded: %s", what, m)
	}
}

// started waits for a boot to end, and requires it to have been from a device whose path has node.
func (b *bootReplay) started(what, node string) {
	b.t.Helper()
	said := b.until("guest ready")
	if i := strings.LastIndex(said, "starting Boot"); i < 0 || !strings.Contains(said[i:], node) {
		b.t.Errorf("%s: the firmware said %q, want a boot by %s", what, said, node)
	}
}

func (b *bootReplay) reads(region, want string) {
	b.t.Helper()
	m := b.r.n.Machine()
	for {
		_, more, _ := m.Events(m.View().Seq()) // before the look, or a change between the two is never waited for
		if v, _ := m.View().Value(statekey.Region(theComputer, region)); v.Text == want {
			return
		}
		nodetest.Within(b.t, more)
	}
}

func (b *bootReplay) do(from machine.Source, a machine.Act) {
	b.t.Helper()
	if got := b.r.n.Machine().Do(machine.Command{From: from, Act: a}); got.Outcome != machine.Applied {
		b.t.Fatalf("%+v = %+v", a, got)
	}
}

// reset resets the host, and returns once the VM has carried that out.
func (b *bootReplay) reset() {
	b.t.Helper()
	b.do(bmcSource, machine.Reset{Target: theComputer, Class: machine.HostReset})
	hostSettled(b.t, b.r)
	for nodetest.Within(b.t, b.host.Out) != "reset" {
	}
}

// bootAddress is the address that the host's network gives an HTTP boot.
const bootAddress = "http://10.0.2.2:8080/boot.efi"

// networkFirst is whether the store that the process was started with has the network entry at the front of its order, and
// networkNext whether it is asked for once.
func (b *bootReplay) networkFirst() bool { return b.network("BootOrder") }
func (b *bootReplay) networkNext() bool  { return b.network("BootNext") }

func (b *bootReplay) network(name string) bool {
	return bytes.Contains(b.first(name), []byte{0x03, 0x0b, 0x25, 0x00})
}

// first is the boot entry that the variable name, BootOrder or BootNext, puts first, as the store that the process was started
// with has it.
func (b *bootReplay) first(name string) []byte {
	b.t.Helper()
	img, err := os.ReadFile(b.vars)
	testkit.Must(b.t, err)
	numbers := qemutest.Numbers(qemutest.NVStanding(img, name))
	if len(numbers) == 0 {
		return nil
	}
	return qemutest.NVStanding(img, qemutest.EntryName(numbers[0]))
}

// Boots of a real firmware play through the node's VM as they were recorded: the program is given a store that asks for what
// the machine was asked for, and the machine follows what the firmware then did.
func TestHostBootReplay(t *testing.T) {
	b := replayedBoots(t)
	b.started("with nothing asked", "NVMe(")
	pxe := func(continuous bool) {
		b.do(bmcSource, machine.Boot{Computer: theComputer, Target: "Pxe", Mode: "UEFI", Continuous: continuous})
	}
	t.Run("T-HOST-043", func(t *testing.T) {
		b.t = t
		pxe(true)
		for n := range 2 {
			b.plays(2 + n)
			b.reset()
			b.begun()
			if b.networkFirst() || !b.networkNext() {
				t.Error("the store does not ask for the network, or has it first in the guest's order")
			}
			b.booted("with the override", "MAC(")
		}
		b.do(bmcSource, machine.Boot{Computer: theComputer, Disabled: true})
		b.reset()
		b.proc.GoOn()
		b.booted("with none", "NVMe(")
	})
	t.Run("T-HOST-047", func(t *testing.T) {
		b.t = t
		b.do(machine.Source{Kind: machine.Operator}, machine.Fault{Target: theComputer, Name: statekey.FaultIgnoreOverride})
		pxe(false)
		was, err := os.ReadFile(b.vars)
		testkit.Must(t, err)
		b.reset()
		if is, err := os.ReadFile(b.vars); err != nil || !bytes.Equal(is, was) {
			t.Errorf("the store was given the request that is to be ignored, %v", err)
		}
		b.proc.GoOn()
		b.booted("with the request ignored", "NVMe(")
		b.reads(statekey.BootIgnored, "Pxe")
		pxe(false)
		b.plays(4)
		b.reset()
		b.begun()
		if !b.networkNext() {
			t.Error("the store does not ask for the request")
		}
		b.booted("with the request after it", "MAC(")
		b.reads(statekey.BootIgnored, "")
	})
	t.Run("T-HOST-051", func(t *testing.T) {
		b.t = t
		b.do(bmcSource, machine.Boot{Computer: theComputer, Target: "UefiHttp", Mode: "UEFI"})
		b.plays(5)
		b.reset()
		b.begun()
		if entry := b.first("BootNext"); !bytes.HasSuffix(entry, append([]byte(bootAddress), 0x7f, 0xff, 0x04, 0x00)) {
			t.Errorf("the store does not ask for the boot at %s: its entry is % x", bootAddress, entry)
		}
		b.booted("with the HTTP boot", "Uri(")
	})
}
