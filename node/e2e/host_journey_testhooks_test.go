// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks && linux

package e2e_test

import (
	"bytes"
	"encoding/binary"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/clock/clocktest"
	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/vm"
	"github.com/sineferro/tyto/operator"
	"github.com/sineferro/tyto/testing/guest"
)

const (
	complete = "OSRunning"
	feedA    = `{"feed":"feed-a"}`
	whole    = `{"computer":"host"}`
)

// act sends the operator act to the node.
func (h *hosted) act(path, body string) {
	h.t.Helper()
	adminWant(h.t, h.n, 204, "POST", "/admin/v1/machine/"+path, body)
}

// resets is the count of resets the machine holds for the host.
func (h *hosted) resets() int {
	h.t.Helper()
	text := h.valueOf(statekey.Region(hostComputer, statekey.Resets))
	if text == "" {
		return 0
	}
	n, err := strconv.Atoi(text)
	if err != nil {
		h.t.Fatalf("the reset count is %q", text)
	}
	return n
}

// booted waits for the guest's next boot and for the host to read complete, which its firmware's handover brings and no
// passing of node time. It notes the process that boots, so that the check of what the test leaves knows of every one.
func (h *hosted) booted() {
	h.t.Helper()
	h.settles("on")
	h.console.wait("ready")
	h.pid()
	h.await("a boot that completes", reads(statekey.BootProgress, complete))
}

// use is the test whose subtest runs next: the failures it finds are the subtest's.
func (h *hosted) use(t *testing.T) {
	h.t, h.console.t = t, t
}

// settles waits until the power region reads want, moving the node's time on whenever it is between the two states.
func (h *hosted) settles(want string) {
	h.t.Helper()
	between := func(v machine.Instant) bool {
		got, _ := v.Value(statekey.Region(hostComputer, statekey.PowerRegion))
		return got.Text == want || got.Text != "on" && got.Text != "off"
	}
	for {
		h.await("power "+want+" or on its way", between)
		v := h.n.Machine().View()
		if reads(statekey.PowerRegion, want)(v) {
			return
		}
		if h.real {
			h.changesAfter(v.Seq())
			continue
		}
		h.advance(time.Minute)
	}
}

// changesAfter waits for the machine's next change after the one numbered seq, as the time of a node that runs on its own
// passes.
func (h *hosted) changesAfter(seq uint64) {
	h.t.Helper()
	batches, more, _ := h.n.Machine().Events(seq)
	if len(batches) > 0 {
		return
	}
	select {
	case <-more:
	case <-time.After(failsafe):
		h.t.Fatal("the machine changed no more")
	}
}

// powered waits until the host is in state, and checks that Redfish and IPMI both show it.
func (h *hosted) powered(state string) {
	h.t.Helper()
	h.settles(strings.ToLower(state))
	if got := h.powerOf(); got != state {
		h.t.Errorf("Redfish shows %s, want %s", got, state)
	}
	if got := h.ipmiOn(); got != (state == "On") {
		h.t.Errorf("IPMI shows power on = %v, want %v", got, state == "On")
	}
}

// off sends the reset, and waits for the host to be off with its process gone.
func (h *hosted) off(resetType string) {
	h.t.Helper()
	pid := h.pid()
	h.reset(resetType)
	h.powered("Off")
	exited(h.t, pid)
}

// journeyDate is the date the journeys' clock starts at, as the guest's RTC and the controller read it.
var journeyDate = time.Date(2029, 6, 1, 0, 0, 0, 0, time.UTC)

// journeyClock is the clock of a journey's node: real time that reads as the reference date at the moment it is made, and
// runs at the real rate from there: the rate a guest's RTC runs at, which a driven clock does not.
func journeyClock() clock.Clock { return clocktest.Shifted(clock.Real(), time.Until(journeyDate)) }

// Power over Redfish and AC loss each start and end the guest with the power region. The guest is up when it begins.
func (h *hosted) powerAndLoss(t *testing.T) {
	h.use(t)
	h.off("ForceOff")
	h.reset("On")
	h.booted()
	h.powered("On")
	pid := h.pid()
	h.act("ac-loss", feedA)
	h.settles("off")
	exited(t, pid)
	h.act("ac-restore", feedA)
	h.serving()
	h.reset("On")
	h.booted()
	h.powered("On")
	h.pid()
}

// serving waits until the controller answers again after a loss of AC. Its coming back is no event of the machine, and no
// passing of the node's time that a test can bring: it is tried again, as its refusals ask.
func (h *hosted) serving() {
	h.t.Helper()
	for range 20 {
		resp, _, err := h.Client.Do(h.t.Context(), h.Request("GET", h.system, h.Extra),
			func(_ *wire.Response, b io.Reader) error { _, err := io.Copy(io.Discard, b); return err })
		if err == nil && resp.Status != 503 {
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	h.t.Fatal("the controller did not answer after the power was back")
}

// A host reset keeps the guest's process and has it boot again; a DC cycle ends it and boots another.
func (h *hosted) resetAndCycle(t *testing.T) {
	h.use(t)
	pid, before := h.pid(), h.resets()
	h.reset("ForceRestart")
	h.booted()
	if got := h.pid(); got != pid {
		t.Errorf("a host reset left process %d for %d", pid, got)
	}
	if got := h.resets(); got != before+1 {
		t.Errorf("the host reset moved the count from %d to %d", before, got)
	}
	before = h.resets()
	h.reset("PowerCycle")
	exited(t, pid)
	h.booted()
	if got := h.pid(); got == pid {
		t.Error("a DC cycle kept the process")
	}
	if got := h.resets(); got != before+2 {
		t.Errorf("the DC cycle, a loss of power and a reset, moved the count from %d to %d", before, got)
	}
}

// A graceful shutdown is a press the guest answers by turning off.
func (h *hosted) gracefulShutdown(t *testing.T) {
	h.use(t)
	pid := h.pid()
	h.reset("GracefulShutdown")
	if got := h.console.wait("button"); len(got) != 2 || got[1] != "poweroff" {
		t.Errorf("the guest reported the press as %q", got)
	}
	h.powered("Off")
	exited(t, pid)
}

// A graceful restart is a shutdown and a boot.
func (h *hosted) gracefulRestart(t *testing.T) {
	h.use(t)
	h.reset("On")
	h.booted()
	pid := h.pid()
	h.reset("GracefulRestart")
	h.console.wait("button")
	h.await("the host going down", func(v machine.Instant) bool {
		got, _ := v.Value(statekey.Region(hostComputer, statekey.PowerRegion))
		return got.Text != "on"
	})
	h.booted()
	exited(t, pid)
	h.pid()
	h.powered("On")
}

// A guest that powers itself off is off to Redfish and IPMI both, and one that reboots itself is on, booting again.
func (h *hosted) selfPower(t *testing.T) {
	h.use(t)
	pid := h.pid()
	testkit.Must(t, h.n.Host().Type("poweroff\n"))
	h.console.wait("poweroff")
	h.powered("Off")
	exited(t, pid)
	h.reset("On")
	h.booted()
	resets := h.resets()
	testkit.Must(t, h.n.Host().Type("reboot\n"))
	h.console.wait("reboot")
	h.console.wait("ready")
	h.await("the reset counted", func(machine.Instant) bool { return h.resets() == resets+1 })
	h.powered("On")
	h.await("the boot done", reads(statekey.BootProgress, complete))
	if got := h.resets(); got != resets+1 {
		t.Errorf("the guest's reboot moved the count from %d to %d", resets, got)
	}
}

// A guest killed from outside is a lost host: power off, listed, and the next power-on boots a guest.
func (h *hosted) killedGuest(t *testing.T) {
	h.use(t)
	pid := h.pid()
	testkit.Must(t, syscall.Kill(pid, syscall.SIGKILL))
	h.powered("Off")
	exited(t, pid)
	listed := false
	for _, f := range h.n.Validity().Failures {
		listed = listed || f.Kind == operator.KindHost
	}
	if !listed {
		t.Errorf("the run's validity lists no lost host: %+v", h.n.Validity().Failures)
	}
	h.reset("On")
	h.booted()
	h.pid()
}

// The platform has its console on the second serial port, and so has the guest: what the firmware and the guest write
// there is what serial over LAN shows, the firmware's handover there completes each boot, and what is typed reaches the
// guest.
func (h *hosted) secondPortConsole(t *testing.T) {
	h.use(t)
	h.reset("ForceOff")
	h.powered("Off")
	term := h.openSerial()
	h.reset("On")
	h.settles("on")
	term.until("@@guest ready")
	if at := strings.Index(term.shown, "BdsDxe: starting"); at < 0 || at > strings.Index(term.shown, "@@guest ready") {
		t.Errorf("the console showed the firmware at %d, want it before the guest", at)
	}
	term.type_("nmi\n")
	term.until("@@guest nmi 0")
	h.booted()
}

// An NMI reaches the guest and nothing else: it counts one, and the host stays on.
func (h *hosted) nmi(t *testing.T) {
	h.use(t)
	count := func() uint64 {
		testkit.Must(t, h.n.Host().Type("nmi\n"))
		got := h.console.wait("nmi")
		n, err := strconv.ParseUint(got[0], 10, 64)
		if len(got) != 1 || err != nil {
			t.Fatalf("the guest counts its NMIs as %q", got)
		}
		return n
	}
	before, pid, resets := count(), h.pid(), h.resets()
	h.reset("Nmi")
	h.issued("inject-nmi", 1) // the answer to the reset does not wait for it
	h.console.wait(kernelNMI) // or what the kernel writes of it lands in the middle of the count
	if got := count(); got != before+1 {
		t.Errorf("the guest counts %d NMIs after one was sent, want %d", got, before+1)
	}
	h.powered("On")
	if got := h.pid(); got != pid || h.resets() != resets {
		t.Errorf("the NMI left process %d and %d resets as %d and %d", pid, resets, got, h.resets())
	}
}

// leg runs a case of a journey, and ends the journey at the first that fails: the cases after it start where it ends.
func leg(t *testing.T, id string, f func(*testing.T)) {
	t.Helper()
	if !t.Run(id, f) {
		t.FailNow()
	}
}

// A first boot by network, as it was asked for once, whose POST hangs, of a guest that writes to its disk and turns itself
// off; the next boot is from that disk, which holds what was written. The console over LAN, open across the power-on, shows
// the firmware's text and then the guest's. Identity and disks are what the model shows. The host is off at the start. Its cards
// are of the model e1000e, those of the other journeys virtio.
func TestHostProvisionJourney(t *testing.T) {
	qemu, img := realHost(t)
	t.Run("T-HOST-080", func(t *testing.T) {
		cfg := hostRig(t, qemu, img, sentAtOnce(), machines.Replace(countedFile, `PowerState: "On"`, `PowerState: "Off"`))
		cfg.Host.Disk = extraDisk
		first := *netBooted(t, img, "")
		first.Model = vm.ModelE1000E
		cfg.Host.Cards = map[string]vm.Network{"1": first, "2": {Nowhere: true, Model: vm.ModelE1000E}}
		h := serveHostOn(t, cfg, img, "hang.rec", journeyClock())
		h.use(t)
		h.act("host-fault", `{"computer":"host","fault":"post-hang","state":"`+memInit+`"}`)
		term := h.openSerial()
		h.requestNetwork(t)
		h.reset("On")
		leg(t, "the hang holds the handover", func(t *testing.T) { h.hangingBoot(t, term) })
		leg(t, "T-HOST-030", func(t *testing.T) { h.consoleOverLAN(t, term) })
		h.bootedFromNetwork(t)
		leg(t, "T-HOST-020", h.clockRead)
		leg(t, "the guest reads the model's SMBIOS", h.smbios)
		leg(t, "the cards have the model's MACs", h.macs)
		leg(t, "the guest has the model's disk files", func(t *testing.T) { h.diskFiles(t, cfg.Host.Directory) })
		marks := map[string]string{"SYN-DRV-0001": "boot-disk-mark", "SYN-DRV-0002": "second-disk-mark"}
		h.writeMarks(t, marks)
		pid := h.pid()
		testkit.Must(t, h.n.Host().Type("poweroff\n"))
		h.console.wait("poweroff")
		h.powered("Off")
		exited(t, pid)
		h.reset("On")
		leg(t, "T-HOST-041", func(t *testing.T) { h.use(t); h.bootedFrom("the boot after the request", "disk0") })
		leg(t, "the marks are read back after the power cycle", func(t *testing.T) { h.readMarks(t, marks) })
	})
}

// Power, reset and boot of a guest that runs, and what it is given while it does: the host reset, the cycle and the
// graceful acts, a guest that powers itself off and reboots, the boot as it is asked for over Redfish and as the guest
// leaves it, a disc and sticks, a cable, and the controller's clock set by the guest. The recording of the boots is of
// processes 1 to 5 before them, and of the others after; the media and the NMI have a recording each, made as their
// first process begins.
func TestHostRunJourney(t *testing.T) {
	qemu, img := realHost(t)
	t.Run("T-HOST-081", func(t *testing.T) {
		cfg := hostRig(t, qemu, img, hostAttached()...)
		cfg.Host.Network = netBooted(t, img, filepath.Base(img.Boot))
		h := serveHostOn(t, cfg, img, "boot.rec", journeyClock())
		h.booted()
		leg(t, "the cards have the model's MACs", h.macs)
		leg(t, "continuous boot", h.continuousBoot)
		leg(t, "ignored boot", h.ignoredBoot)
		leg(t, "boot over http", h.httpBoot)
		leg(t, "T-HOST-011", h.resetAndCycle)
		leg(t, "graceful shutdown", h.gracefulShutdown)
		leg(t, "T-HOST-013", h.gracefulRestart)
		leg(t, "T-HOST-014", h.selfPower)
		leg(t, "T-HOST-044", h.setupBoot)
		leg(t, "T-HOST-045", h.orderWritten)
		leg(t, "T-HOST-046", h.orderByGuest)
		leg(t, "T-HOST-021", h.clockSet)
		leg(t, "T-HOST-010", h.powerAndLoss)
		h.use(t)
		h.off("ForceOff")
		h.rec.record("media.rec")
		h.reset("On")
		h.booted()
		leg(t, "T-HOST-054", h.sticksAndDiscs(img))
		leg(t, "T-HOST-053", h.discBoot(img))
		leg(t, "T-HOST-052", h.cable)
		h.use(t)
		h.off("ForceOff")
		h.rec.record("nmi.rec")
		h.reset("On")
		h.booted()
		leg(t, "NMI", h.nmi)
	})
}

// A host that fails: a guest killed, nothing to boot, then something, the power lost while it runs and tyto stopped, and
// a node opened again on the same directory, whose guest finds on its disk what was written. The platform has its console
// on the second serial port.
func TestHostFailJourney(t *testing.T) {
	qemu, img := realHostOf(t, secondPort)
	t.Run("T-HOST-082", func(t *testing.T) {
		cfg := hostRig(t, qemu, img, append(taggable(), sentAtOnce(), machines.Replace("platforms/counted/hardware.yaml",
			"noBoot: "+noBootState+"}", "noBoot: "+noBootState+", consolePort: ttyS1}"))...)
		site := testkit.SocketDir(t)
		cfg.Host.Cards = map[string]vm.Network{"2": {Socket: filepath.Join(site, "near"), Peer: filepath.Join(site, "far"),
			Speed: 25000}}
		h := serveHostOn(t, cfg, img, "", journeyClock())
		h.booted()
		leg(t, "T-HOST-086", func(t *testing.T) { h.cabled(t, filepath.Join(site, "far")) })
		leg(t, "T-HOST-117", h.taggedAnew)
		leg(t, "killed guest", h.killedGuest)
		leg(t, "the power-on after it has the tag written last", h.smbios)
		leg(t, "T-HOST-036", h.secondPortConsole)
		leg(t, "T-HOST-048", h.nothingToBoot)
		marks := map[string]string{"SYN-DRV-0001": "boot-disk-mark"}
		h.writeMarks(t, marks)
		pid := h.pid()
		h.act("ac-loss", feedA)
		h.settles("off")
		exited(t, pid)
		leg(t, "tyto stopped leaves no process", func(t *testing.T) {
			h.use(t)
			h.mu.Lock()
			pids := slices.Clone(h.pids)
			h.mu.Unlock()
			h.stop(t)
			for _, pid := range pids {
				exited(t, pid)
			}
		})
		again := serveHostOn(t, cfg, img, "", journeyClock())
		again.booted()
		leg(t, "the marks are read back by a new node", func(t *testing.T) { again.readMarks(t, marks) })
	})
}

// An Arm computer's host, run by the program beside the other: its firmware is heard on the first serial port, though the
// platform says the second, and so a boot that finds nothing is known to.
func TestHostArm(t *testing.T) {
	qemu := os.Getenv("TYTO_TEST_QEMU")
	if qemu == "" {
		t.Skip("PENDING: TYTO_TEST_QEMU names no QEMU; no firmware is run")
	}
	t.Run("T-HOST-120", func(t *testing.T) {
		img := guest.Image{Path: filepath.Join(t.TempDir(), "empty")}
		testkit.Must(t, os.WriteFile(img.Path, nil, 0o600))
		cfg := hostRig(t, filepath.Join(filepath.Dir(qemu), "qemu-system-aarch64"), img, sentAtOnce(),
			machines.Replace(countedFile, `PowerState: "On"`, `PowerState: "Off"`),
			machines.Replace("platforms/counted/hardware.yaml", "noBoot: "+noBootState+"}", "noBoot: "+noBootState+
				", consolePort: ttyS1}"))
		cfg.Host.Architecture = vm.ArchitectureArm
		// The firmware has no driver for these, and so is not minutes at booting from the network.
		none := vm.Network{Model: vm.ModelE1000E, Nowhere: true}
		cfg.Host.Cards = map[string]vm.Network{"1": none, "2": none}
		h := serveHostOn(t, cfg, img, "", journeyClock())
		h.reset("On")
		h.awaitWithin(6*failsafe, "the no-boot state", reads(statekey.BootProgress, noBootState)) // it is emulated, without KVM
		h.off("ForceOff")
	})
}

// A host with a slot that nobody serves: its settings are proved all the same, and the power-on is a loss that names the slot.
func TestHostSlotUnserved(t *testing.T) {
	qemu, img := realHost(t)
	t.Run("T-HOST-098", func(t *testing.T) {
		cfg := hostRig(t, qemu, img, sentAtOnce(), machines.Replace(countedFile, `PowerState: "On"`, `PowerState: "Off"`))
		cfg.Host.Slots = vm.Slots{1: {Socket: filepath.Join(testkit.SocketDir(t), "card")}}
		h := serveHostOn(t, cfg, img, "", journeyClock())
		named := operator.Divergence{Kind: operator.HostBoot, Where: hostComputer, What: "slot 1 with no program at its socket"}
		names := func(machine.Instant) bool { return slices.Contains(h.n.Validity().Divergences, named) }
		if names(h.n.Machine().View()) {
			t.Error("the slot is named before the power-on")
		}
		h.reset("On")
		h.await("the slot named", names)
		h.powered("Off")
	})
}

// A power-on has QEMU connect to the program at a slot's socket and speak vfio-user first. One that hangs up on it then loses the
// host, with no slot named, as the program is still there.
func TestHostSlotServed(t *testing.T) {
	qemu, img := realHost(t)
	t.Run("T-HOST-099", func(t *testing.T) {
		cfg := hostRig(t, qemu, img, sentAtOnce(), machines.Replace(countedFile, `PowerState: "On"`, `PowerState: "Off"`))
		path := filepath.Join(testkit.SocketDir(t), `a,b "c"`)
		l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
		testkit.Must(t, err)
		defer l.Close()
		cfg.Host.Slots = vm.Slots{1: {Socket: path}}
		h := serveHostOn(t, cfg, img, "", journeyClock())
		h.reset("On")
		testkit.Must(t, l.SetDeadline(time.Now().Add(failsafe)))
		c, err := l.Accept()
		if err != nil {
			t.Fatalf("QEMU did not connect: %v", err)
		}
		defer c.Close()
		testkit.Must(t, c.SetDeadline(time.Now().Add(failsafe)))
		var head [16]byte // the message's id, its command, its size with this head, its flags and its error
		_, err = io.ReadFull(c, head[:])
		testkit.Must(t, err)
		const version = 1
		if got := binary.LittleEndian.Uint16(head[2:]); got != version {
			t.Errorf("the first message is command %d, want %d, the version", got, version)
		}
		if reads(statekey.PowerRegion, "off")(h.n.Machine().View()) {
			t.Error("the host is off while QEMU waits for the program's answer")
		}
		c.Close()
		h.powered("Off")
		if got := h.n.Validity(); !slices.ContainsFunc(got.Failures, func(f operator.Failure) bool {
			return f.Kind == operator.KindHost
		}) || slices.ContainsFunc(got.Divergences, func(d operator.Divergence) bool { return d.Kind == operator.HostBoot }) {
			t.Errorf("failures %+v and divergences %+v, want a lost host and no slot named", got.Failures, got.Divergences)
		}
	})
}

// A level move carries the guest over: it runs on with its console, and what it does after is the new machine's to see.
func TestHostLevelJourney(t *testing.T) {
	qemu, img := realHost(t)
	cfg := withHost(t, levelRig(t, "levels", levelsDisks()...), qemu, img)
	h := serveHost(t, cfg, img, "level.rec")
	h.system = levelsHost
	h.console.wait("ready")
	t.Run("the level move carries the guest over", func(t *testing.T) {
		h.use(t)
		pid, old := h.pid(), h.n.Machine()
		activate(t, h.replay, imageL2)
		if at := h.n.Bundle(); at != "b2" {
			t.Fatalf("the node is at %s, want b2", at)
		}
		if h.n.Machine() == old {
			t.Fatal("the node kept its machine")
		}
		if got := h.powerOf(); got != "On" {
			t.Errorf("Redfish shows %s after the level move, want On", got)
		}
		if got := h.pid(); got != pid {
			t.Errorf("the level move left process %d for %d", pid, got)
		}
		testkit.Must(t, h.n.Host().Type("nmi\n"))
		h.console.wait("nmi")
		testkit.Must(t, h.n.Host().Type("poweroff\n"))
		h.console.wait("poweroff")
		h.settles("off")
		exited(t, pid)
		if got := h.powerOf(); got != "Off" {
			t.Errorf("Redfish shows %s after the guest turned itself off, want Off", got)
		}
	})
}

// cabled takes the far end of the cable of the guest's second card, which nobody had until then: a frame that the guest sends
// comes there, from the card's own address. The guest sends some of its own accord as the card's carrier comes.
func (h *hosted) cabled(t *testing.T, far string) {
	h.use(t)
	end, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: far, Net: "unixgram"})
	testkit.Must(t, err)
	defer end.Close()
	mac, err := net.ParseMAC(h.shown(h.system+"/EthernetInterfaces/2", "MACAddress")[0])
	testkit.Must(t, err)
	h.act("cable", `{"computer":"host","port":"2","out":true}`)
	h.act("cable", `{"computer":"host","port":"2","out":false}`)
	testkit.Must(t, end.SetReadDeadline(time.Now().Add(failsafe)))
	frame := make([]byte, 1<<16)
	for {
		n, err := end.Read(frame)
		if err != nil {
			t.Fatalf("no frame of the card's came: %v", err)
		}
		if n >= 14 && bytes.Equal(frame[6:12], mac) {
			return
		}
	}
}
