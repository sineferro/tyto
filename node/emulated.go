// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"errors"
	"net"
	"path"
	"path/filepath"
	"strconv"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/emulated"
	"github.com/sineferro/tyto/ingest/recorded"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/operator"
	"github.com/sineferro/tyto/platform"
	"github.com/sineferro/tyto/platform/answerer"
)

// EmulatedBMC says that a node runs its BMC's own firmware image in an emulator, as the platform's emulation file for the
// BMC says. Node i keeps the controller's files in the directory Directory/node-i/bmc.
type EmulatedBMC struct {
	QEMU      string // the emulator program
	Directory string
	Image     string // the firmware image
}

var (
	// ErrNoEmulation is a node told to emulate its BMC that is not modelled, or whose platform has no emulation file for it.
	ErrNoEmulation = errors.New("node: the node is not modelled, or its platform has no emulation file for the controller")
	// ErrNoRecipe is a node whose BMC's level has no recipe in its emulation file.
	ErrNoRecipe = errors.New("node: no recipe of the emulation file holds for the controller's level")
	// ErrEmulated is a controller that did not open; the error wraps package emulated's, which names the step.
	ErrEmulated = errors.New("node: the emulated controller did not open")

	errFactory = errors.New("node: the emulated controller's firmware is not yet reset to its factory state")
	errBMCTime = errors.New("node: the emulated controller runs on wall time, which no scale or advance of the node's moves")
)

// emulatedBMC is the emulated controller as the node drives it.
type emulatedBMC struct {
	n    *Node
	c    *emulated.Controller
	late bool // its service was logged as not ready and has not answered since; the operator's lock holds it
}

// begin starts the controller where the machine has AC.
func (e *emulatedBMC) begin() {
	if !e.n.acOff() {
		e.c.Start()
	}
}

// around carries out act and then follows AC as the act left it, as the simulated controller does: the controller is started
// where AC came back or an applied cycle took and returned it, stopped first where it ran, and stopped where AC went.
func (e *emulatedBMC) around(_, cycles bool, act func() machine.Result) machine.Result {
	off := e.n.acOff()
	r := act()
	switch on := !e.n.acOff(); {
	case on && (off || cycles && r.Outcome == machine.Applied):
		if !off {
			e.c.Stop()
		}
		e.c.Start()
	case !on && !off:
		e.c.Stop()
	}
	return r
}

func (e *emulatedBMC) reset(factory bool) error {
	if factory {
		return operator.Conflict("bmc-factory-default", errFactory)
	}
	e.c.Reset()
	return nil
}

func (e *emulatedBMC) addr() net.Addr { return e.c.Addr() }
func (e *emulatedBMC) close()         { e.c.Close() }

// openEmulated opens the emulated controller of a node whose settings ask for one, before any listener is bound, and takes
// it as the node's BMC. The controller runs on the base clock, as its firmware does on wall time.
func (n *Node) openEmulated(clk clock.Clock) error {
	e := n.cfg.Emulate
	if e == nil {
		return nil
	}
	if n.model == nil {
		return ErrNoEmulation
	}
	file := n.model.pl.Emulation[string(answerer.BMC)]
	if file == nil {
		return ErrNoEmulation
	}
	recipe, ok := file.For(n.model.pl.Bundle.Controllers[string(answerer.BMC)])
	if !ok {
		return ErrNoRecipe
	}
	dir := filepath.Join(e.Directory, "node-"+strconv.Itoa(n.index), "bmc")
	b := &emulatedBMC{n: n}
	c, err := emulated.Open(emulated.Config{QEMU: e.QEMU, Directory: dir, Image: e.Image, Recipe: recipe,
		MACs: bmcMACs(n.tree, n.index, recipe.Network), Addr: n.cfg.RedfishAddr, Clock: clk, Log: n.cfg.Log, Tell: b.word})
	if err != nil {
		return errors.Join(ErrEmulated, err)
	}
	if c.Unlisted() {
		n.log("the image of the BMC is not listed in its emulation file: it runs as the recipe says, untried with it")
	}
	b.c, n.bmc = c, b
	return nil
}

// word is the emulated controller's word to the node, on the operator's lock as the host's is. A controller that was lost,
// or not started, is listed among the failures; one whose service did not answer in time is only logged, as is its answer
// after that.
func (e *emulatedBMC) word(w emulated.Word) {
	n := e.n
	n.opmu.Lock()
	defer n.opmu.Unlock()
	switch w.Kind {
	case emulated.Lost:
		e.late = false
		n.log("%s: the emulator of the BMC was lost: its process ended or its monitor broke though nothing told it to",
			n.failedAs(operator.KindController, string(answerer.BMC)))
	case emulated.Unstarted:
		e.late = false
		n.log("%s: the emulator of the BMC was not started: the boot environment of its flash could not be written",
			n.failedAs(operator.KindController, string(answerer.BMC)))
	case emulated.NotReady:
		e.late = true
		n.log("the service of the BMC is not ready: it did not answer within the recipe's bound, after %d restarts of the "+
			"firmware", w.Restarts)
	case emulated.Ready:
		if e.late {
			e.late = false
			n.log("the service of the BMC answered, after it was logged as not ready")
		}
	}
}

// bmcMACs are the addresses of the recipe's ports: those of the interfaces of the first manager of the capture as the node
// serves it, by their Id, with the MACAddress or else the PermanentMACAddress; or, where the capture has none for a port,
// a locally administered one made of the node's number and the port's place, so that no two nodes share one.
func bmcMACs(t *recorded.Tree, index int, ports []platform.RecipePort) map[string][6]byte {
	have := map[string][6]byte{}
	manager := objectAt(t, linkOf(firstMember(objectAt(t, "/redfish/v1/Managers"))))
	members, _ := objectAt(t, linkOf(manager["EthernetInterfaces"]))["Members"].([]any)
	for _, m := range members[:min(len(members), maxLinks)] {
		at := linkOf(m)
		nic := objectAt(t, at)
		mac, ok := addressOf(nic, "MACAddress")
		if !ok {
			mac, ok = addressOf(nic, "PermanentMACAddress")
		}
		if ok {
			have[idOf(nic, at)] = mac
		}
	}
	out := make(map[string][6]byte, len(ports))
	for i, p := range ports {
		mac, ok := have[p.Port]
		if !ok {
			mac = [6]byte{0x02, 0, 0, 0xb0, byte(index), byte(i)} //nolint:gosec // at most 64 nodes and few ports
		}
		out[p.Port] = mac
	}
	return out
}

// firstMember is the first member of the collection c.
func firstMember(c map[string]any) any {
	members, _ := c["Members"].([]any)
	if len(members) == 0 {
		return nil
	}
	return members[0]
}

// idOf is the Id of the resource o, else the last element of its path at.
func idOf(o map[string]any, at string) string {
	if id := textOf(o, "Id"); id != "" {
		return id
	}
	return path.Base(at)
}
