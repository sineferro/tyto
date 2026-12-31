// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/pcie/pci"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/software"
	"github.com/sineferro/tyto/machine/vm"
	"github.com/sineferro/tyto/operator"
)

// HostVM says that a node runs the host of the computer its BMC powers as a virtual machine, as package vm does. Node
// i keeps its VM's files in the directory Directory/node-i.
type HostVM struct {
	vm.Settings
	Directory string
	// Network is where the first of the host's cards leads, with the number of the node in the tap's name where it has "%n"; nil
	// leaves every card on a network that leads nowhere.
	Network *vm.Network
	// Cards is where cards lead by the Id of the EthernetInterface that each stands for, with the node's number as in Network,
	// which it excludes; a card that it lacks leads nowhere.
	Cards map[string]vm.Network
	// Unlisted are cards that no EthernetInterface stands for, with the node's number as in Network.
	Unlisted []vm.Card
	// Slots are what is in the guest's PCIe slots, with the node's number as in Network.
	Slots vm.Slots
	// Console is the unix socket at which another program listens for a console of the guest, with the node's number as in
	// Network; "" gives it none.
	Console string
	// Ports are virtio serial ports of the guest, with the node's number as in Network.
	Ports []vm.Port
	// Orders is the unix socket at which another program has orders for the computer, in the same way.
	Orders string
	// StatePort gives the guest a port on which it reads the state of its machine.
	StatePort bool
	// PCILayout shows the guest the PCI layout that the platform tree has for the computer at the node's bundle.
	PCILayout bool
}

// For is h as the node numbered index has it, with that number in each name that takes one. It leaves h alone.
func (h *HostVM) For(index int) *HostVM {
	out := *h
	if h.Network != nil {
		n := h.Network.For(index)
		out.Network = &n
	}
	out.Cards = maps.Clone(h.Cards)
	for port, n := range out.Cards {
		out.Cards[port] = n.For(index)
	}
	out.Unlisted = slices.Clone(h.Unlisted)
	for i, c := range out.Unlisted {
		n := c.Network.For(index)
		out.Unlisted[i].Network = &n
	}
	out.Slots = h.Slots.For(index)
	out.Ports = slices.Clone(h.Ports)
	for i, p := range out.Ports {
		out.Ports[i].Socket = vm.WithNumber(p.Socket, index)
	}
	out.Console, out.Orders = vm.WithNumber(h.Console, index), vm.WithNumber(h.Orders, index)
	return &out
}

// OwnNames are the taps and the sockets, these in their shortest form, that no two nodes may have in common. The peer of a card's
// socket and the socket of a metadata service are not among them: the other side makes these, and may serve several nodes.
func (h *HostVM) OwnNames() (taps, sockets []string) {
	networks := slices.Collect(maps.Values(h.Cards))
	if h.Network != nil {
		networks = append(networks, *h.Network)
	}
	for _, c := range h.Unlisted {
		networks = append(networks, *c.Network)
	}
	paths := []string{h.Console, h.Orders}
	for _, p := range h.Ports {
		paths = append(paths, p.Socket)
	}
	for _, n := range networks {
		if n.Tap != "" {
			taps = append(taps, n.Tap)
		}
		paths = append(paths, n.Socket)
	}
	sockets = append(h.Slots.Sockets(), h.Slots.Controls()...)
	for _, path := range paths {
		if path != "" {
			sockets = append(sockets, filepath.Clean(path))
		}
	}
	return taps, sockets
}

// CardError is a card in the settings that the computer does not have. The port is the user's own setting.
type CardError struct{ Port string }

func (e *CardError) Error() string {
	return "node: no network card stands for the port " + strconv.Quote(e.Port)
}

// PartError is a slot in the settings that names a part that the machine does not have.
type PartError struct {
	Slot int
	Part string
}

func (e *PartError) Error() string {
	return fmt.Sprintf("node: slot %d names no part of the machine: %q", e.Slot, e.Part)
}

var (
	// ErrNoHost is a node told to run a host, in a virtual machine or by a program, that is not modelled, or whose BMC powers no
	// computer that has a host.
	ErrNoHost = errors.New("node: the node has no host to run")
	// ErrHost is a host that did not open; the error wraps package vm's, which names the step, or package software's, or
	// ErrStorage.
	ErrHost = errors.New("node: the host's virtual machine or program did not open")
	// ErrStorage is a computer whose storage links more than the node follows to find its drives.
	ErrStorage = errors.New("node: the computer's storage links more than is followed")

	// ErrNoPCILayout is a node told to show a PCI layout where its platform tree has none for the computer at its bundle.
	ErrNoPCILayout = errors.New("node: no PCI layout for the computer at this bundle")

	errHostRuns = errors.New("node: the host runs or is changing its power")
	errHostTime = errors.New("node: the host's RTC is the machine clock, which no scale or advance of the node's moves")
)

// hostBackend is what runs a computer's host, a virtual machine or a program, which the node ends with itself.
type hostBackend interface {
	machine.Backend
	Close()
}

// openHost opens the VM or the program of a node whose settings ask for one, before any listener is bound, and takes it as
// the node's. A VM reads the computer's identity at each launch, and is given its drives as the capture the node serves shows
// them now, and not again when the node moves to another level. Where that lists none it has the disk that the platform says
// the installed system is on. A program is given the identity once.
func (n *Node) openHost() error {
	h := n.cfg.Host
	if h == nil && n.cfg.HostProgram == "" {
		return nil
	}
	if n.model == nil || !n.model.hosted {
		return ErrNoHost
	}
	if h == nil {
		return n.openProgram()
	}
	h = h.For(n.index)
	disks, bays, err := hostDrives(n.tree, n.model.made.System())
	if err != nil {
		return errors.Join(ErrHost, err)
	}
	if in := n.model.pl.Hardware.Hosts[n.model.computer].Install; !bays && in != nil &&
		n.model.pl.Hardware.Components[in.Part].Kind == "disk" {
		disks = []string{in.Part}
	}
	cards, err := h.cards(hostCards(n.tree, n.model.made.System(), n.index))
	if err != nil {
		return errors.Join(ErrHost, err)
	}
	for _, slot := range slices.Sorted(maps.Keys(h.Slots)) {
		part := h.Slots[slot].Part
		if _, known := n.model.pl.Hardware.Components[part]; part != "" && !known {
			return errors.Join(ErrHost, &PartError{slot, part})
		}
	}
	var setup http.Handler
	if dir := h.setup(); dir != "" {
		if n.setup, err = n.openSetup(dir, cards); err != nil {
			return errors.Join(ErrHost, err)
		}
		setup = n.setup
	}
	options, order := hostOptions(n.tree, n.model.made.System())
	var state func() (vm.State, <-chan struct{})
	if h.StatePort {
		state = n.hostState
	}
	var functions []platform.PCIFunction
	var gone func() map[pci.Address]bool
	if h.PCILayout {
		layout := n.model.pl.PCI[n.model.computer]
		if layout == nil {
			return errors.Join(ErrHost, ErrNoPCILayout)
		}
		functions = layout.Functions
		tree := machine.NewPCITree(n.model.computer, functions) // the one that the guest keeps through a move to another level
		gone = func() map[pci.Address]bool { return n.modelNow().m.Gone(tree) }
	}
	v, err := openVM(h.Settings, hostConfig(vm.Config{Directory: filepath.Join(h.Directory, "node-"+strconv.Itoa(n.index)),
		Computer: n.model.computer, Clock: clock.Real(), Log: n.cfg.Log, Tell: n.tell, Identity: n.guestIdentity, Disks: disks,
		Cards: cards, Unlisted: h.Unlisted, Address: n.cardAddress, Network: h.Network, Setup: setup,
		Warn:    func(words string) { n.log("%s", words) },
		Options: options, Order: order, RTC: n.rtc, State: state, Slots: h.Slots, PartIdentity: n.partIdentity,
		Console: h.Console, Ports: h.Ports, Orders: h.Orders, PCI: functions, Boards: boardsOf(n.model.pl), Gone: gone,
		Redirects: n.bmc.USBSockets(), IPMI: n.bmc.HostIPMI(),
		SecondPort: n.model.pl.Hardware.Hosts[n.model.computer].ConsolePort == platform.SecondPort}, n.index))
	if err != nil {
		return errors.Join(ErrHost, err)
	}
	n.host, n.hostDisks = v, len(disks)
	return nil
}

// boardsOf is the part that carries each part.
func boardsOf(pl *platform.Platform) map[string]string {
	boards := map[string]string{}
	for part, c := range pl.Hardware.Components {
		boards[part] = c.Board
	}
	return boards
}

// openProgram has the node's program be the host's software, which is told the computer's identity and not its drives.
func (n *Node) openProgram() error {
	id := n.hostIdentity()
	computer := n.model.computer // the crash is told with no lock held, as a move may be replacing the model
	p, err := software.Open(software.Config{Path: n.cfg.HostProgram, Node: n.index, Computer: computer,
		Serial: id.Serial, UUID: id.UUID, Tell: n.tell, Crashed: func(how string) {
			n.log("%s: the software of the host of %s crashed, and the computer stays on: %s",
				n.failedAs(operator.KindHost, computer), computer, how)
		}})
	if err != nil {
		return errors.Join(ErrHost, err)
	}
	n.host = p
	return nil
}

// cards are the cards of the computer, each with where the settings have it lead.
func (h *HostVM) cards(cards []vm.Card) ([]vm.Card, error) {
	for _, port := range slices.Sorted(maps.Keys(h.Cards)) {
		i := slices.IndexFunc(cards, func(c vm.Card) bool { return c.ID == port })
		if i < 0 {
			return nil, &CardError{port}
		}
		n := h.Cards[port]
		cards[i].Network = &n
	}
	return cards, nil
}

// attachHost has the VM or the program run the host, once the node is bound.
func (n *Node) attachHost() error {
	if n.host == nil {
		return nil
	}
	if err := n.model.m.Attach(n.model.computer, n.host); err != nil {
		return errors.Join(ErrHost, err)
	}
	return nil
}

// closeHost closes the VM or the program, once the node's machine has stopped and with no lock held, since what it tells
// waits for the operator's lock. It is safe to call again.
func (n *Node) closeHost() {
	if n.host != nil {
		n.host.Close()
	}
}

// tell is the guest's word to the machine, from its computer, on the machine the node runs once the operator's acts allow:
// a word never lands between a move to another level taking the machine's state and putting the new machine in its
// place, and goes to the new machine after. A host that was lost is listed among the failures, unless the machine took
// the word as stale or as one it would not take.
func (n *Node) tell(a machine.Act) machine.Result {
	n.opmu.Lock()
	defer n.opmu.Unlock()
	mo := n.modelNow()
	r := mo.m.Do(machine.Command{From: machine.Source{Kind: machine.Computer, ID: mo.computer}, Act: a})
	if off, ok := a.(machine.GuestOff); ok && off.Lost && r.Outcome == machine.Applied {
		n.log("%s: the host of %s was lost: %s", n.failedAs(operator.KindHost, off.Computer), off.Computer,
			cmp.Or(off.Cause, "its virtual machine ended though nothing told it to"))
	}
	return r
}

// rtc is the machine clock for the launch of the host's process: the node's time, and the offset of the RTC that the machine
// holds then. It reads the machine's published view, and takes no lock of the operator's.
func (n *Node) rtc() (time.Time, time.Duration) {
	at := n.clk.Now()
	if mo := n.modelNow(); mo != nil {
		return at, machine.ClockOffsetOf(mo.m.View(), mo.computer)
	}
	return at, 0
}

// hostTime refuses, for a node with a VM or an emulated BMC, the act that scales or advances the node's clock, which the
// guest's RTC and the firmware's own clock cannot follow, and an entry of the schedule that would make the scale. A program is
// given no clock of the node's to follow.
func (n *Node) hostTime() error {
	switch {
	case n.cfg.Host != nil:
		return operator.Conflict("host-vm-clock", errHostTime)
	case n.cfg.Emulate != nil || n.cfg.EmulateHMC != nil:
		return operator.Conflict("bmc-emulator-clock", errBMCTime)
	}
	return nil
}

// hostRuns refuses a restore of a node with a VM or a program while the computer the BMC powers is on or changing its power:
// its process is no part of what a snapshot holds. It requires opmu held.
func (n *Node) hostRuns() error {
	if n.host != nil && n.model.m.Powered(n.model.computer) {
		return operator.Conflict("host-on", errHostRuns)
	}
	return nil
}

// holdsHost says whether img, of a node with a VM or a program, holds that computer on or changing its power, which no
// snapshot of such a node may.
func (n *Node) holdsHost(img *machine.Image) bool {
	return n.host != nil && img.Powered(n.model.computer)
}

// Settled says whether the machine the node serves has come to rest, as machine.Core.Settled does, and gives a channel that
// closes at its next change. A node with no model is always at rest.
// The scenario runner waits on it.
func (n *Node) Settled() (bool, <-chan struct{}) {
	if mo := n.modelNow(); mo != nil {
		return mo.m.Settled()
	}
	return true, nil
}

// HostDisks is how many drives the node's VM was given, as openHost has them; none for a node with no VM.
// The scenario runner reads it.
func (n *Node) HostDisks() int { return n.hostDisks }
