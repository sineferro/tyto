// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"errors"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/machine"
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
	// StatePort gives the guest a port on which it reads the state of its machine.
	StatePort bool
}

// CardError is a card in the settings that the computer does not have. The port is the user's own setting.
type CardError struct{ Port string }

func (e *CardError) Error() string {
	return "node: no network card stands for the port " + strconv.Quote(e.Port)
}

var (
	// ErrNoHost is a node told to run a host in a virtual machine that is not modelled, or whose BMC powers no computer that
	// has a host.
	ErrNoHost = errors.New("node: the node has no host for a virtual machine to run")
	// ErrHost is a virtual machine that did not open; the error wraps package vm's, which names the step, or ErrStorage.
	ErrHost = errors.New("node: the host's virtual machine did not open")
	// ErrStorage is a computer whose storage links more than the node follows to find its drives.
	ErrStorage = errors.New("node: the computer's storage links more than is followed")

	errHostRuns = errors.New("node: the host runs or is changing its power")
	errHostTime = errors.New("node: the host's RTC is the machine clock, which no scale or advance of the node's moves")
)

// openHost opens the VM of a node whose settings ask for one, before any listener is bound, and takes it as the node's. The
// VM is given the identity and the drives of the computer as the capture the node serves shows them, and is not given
// them again when the node moves to another level.
func (n *Node) openHost() error {
	h := n.cfg.Host
	if h == nil {
		return nil
	}
	if n.model == nil || !n.model.hosted {
		return ErrNoHost
	}
	id, disks, err := hostIdentity(n.tree, n.model.made.System())
	if err != nil {
		return errors.Join(ErrHost, err)
	}
	cards, err := h.cards(hostCards(n.tree, n.model.made.System(), n.index), n.index)
	if err != nil {
		return errors.Join(ErrHost, err)
	}
	options, order := hostOptions(n.tree, n.model.made.System())
	var state func() (map[string]string, <-chan struct{})
	if h.StatePort {
		state = n.hostState
	}
	v, err := openVM(h.Settings, hostConfig(vm.Config{Directory: filepath.Join(h.Directory, "node-"+strconv.Itoa(n.index)),
		Computer: n.model.computer, Clock: clock.Real(), Log: n.cfg.Log, Tell: n.tell, Identity: id, Disks: disks,
		Cards: cards, Network: h.network(n.index),
		Options: options, Order: order, RTC: n.rtc, State: state, Redirects: n.bmc.USBSockets(), IPMI: n.bmc.HostIPMI(),
		SecondPort: n.model.pl.Hardware.Hosts[n.model.computer].ConsolePort == platform.SecondPort}, n.index))
	if err != nil {
		return errors.Join(ErrHost, err)
	}
	n.vm, n.hostDisks = v, len(disks)
	return nil
}

// network is the network that node index's VM is given.
func (h *HostVM) network(index int) *vm.Network {
	if h.Network == nil {
		return nil
	}
	n := h.Network.For(index)
	return &n
}

// cards are the cards of node index's VM, each with where the settings have it lead.
func (h *HostVM) cards(cards []vm.Card, index int) ([]vm.Card, error) {
	for _, port := range slices.Sorted(maps.Keys(h.Cards)) {
		i := slices.IndexFunc(cards, func(c vm.Card) bool { return c.ID == port })
		if i < 0 {
			return nil, &CardError{port}
		}
		n := h.Cards[port].For(index)
		cards[i].Network = &n
	}
	return cards, nil
}

// attachHost has the VM run the host, once the node is bound.
func (n *Node) attachHost() error {
	if n.vm == nil {
		return nil
	}
	if err := n.model.m.Attach(n.model.computer, n.vm); err != nil {
		return errors.Join(ErrHost, err)
	}
	return nil
}

// closeHost closes the VM, once the node's machine has stopped and with no lock held, since what the VM tells waits for
// the operator's lock. It is safe to call again.
func (n *Node) closeHost() {
	if n.vm != nil {
		n.vm.Close()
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
		n.log("%s: the host of %s was lost: its virtual machine ended though nothing told it to",
			n.failedAs(operator.KindHost, off.Computer), off.Computer)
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
// guest's RTC and the firmware's own clock cannot follow, and an entry of the schedule that would make the scale.
func (n *Node) hostTime() error {
	switch {
	case n.vm != nil:
		return operator.Conflict("host-vm-clock", errHostTime)
	case n.cfg.Emulate != nil || n.cfg.EmulateHMC != nil:
		return operator.Conflict("bmc-emulator-clock", errBMCTime)
	}
	return nil
}

// hostRuns refuses a restore of a node with a VM while the computer the BMC powers is on or changing its power: the VM's
// process is no part of what a snapshot holds. It requires opmu held.
func (n *Node) hostRuns() error {
	if n.vm != nil && n.model.m.Powered(n.model.computer) {
		return operator.Conflict("host-on", errHostRuns)
	}
	return nil
}

// holdsHost says whether img, of a node with a VM, holds that computer on or changing its power, which no snapshot of such a
// node may.
func (n *Node) holdsHost(img *machine.Image) bool {
	return n.vm != nil && img.Powered(n.model.computer)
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

// HostDisks is how many drives the node's VM was given, as the capture it serves showed them; none for a node with no VM.
// The scenario runner reads it.
func (n *Node) HostDisks() int { return n.hostDisks }
