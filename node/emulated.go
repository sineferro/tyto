// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"context"
	"errors"
	"net"
	"path"
	"path/filepath"
	"strconv"
	"sync"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/emulated"
	"github.com/sineferro/tyto/emulated/forward"
	"github.com/sineferro/tyto/ingest/recorded"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/operator"
	"github.com/sineferro/tyto/platform"
	"github.com/sineferro/tyto/platform/answerer"
	"github.com/sineferro/tyto/view/ipmi"
	surf "github.com/sineferro/tyto/view/life"
)

// EmulatedBMC says that a node runs its BMC's own firmware image in an emulator, as the platform's emulation file for the
// BMC says. Node i keeps the controller's files in the directory Directory/node-i/bmc.
type EmulatedBMC struct {
	QEMU      string // the emulator program
	Directory string
	Image     string // the firmware image
	NoSandbox bool   // runs the emulator outside its seccomp sandbox
}

var (
	// ErrNoEmulation is a node told to emulate its BMC that is not modelled, or whose platform has no emulation file for it.
	ErrNoEmulation = errors.New("node: the node is not modelled, or its platform has no emulation file for the controller")
	// ErrNoRecipe is a node whose BMC's level has no recipe in its emulation file.
	ErrNoRecipe = errors.New("node: no recipe of the emulation file holds for the controller's level")
	// ErrEmulated is a controller that did not open; the error wraps package emulated's, which names the step.
	ErrEmulated = errors.New("node: the emulated controller did not open")

	errBMCTime = errors.New("node: the emulated controller runs on wall time, which no scale or advance of the node's moves")
)

// emulatedBMC is the emulated controller as the node drives it.
type emulatedBMC struct {
	n    *Node
	c    *emulated.Controller
	late bool   // its service was logged as not ready and has not answered since; the operator's lock holds it
	run  uint64 // the number of the run the node started last, 0 once it stopped it; the operator's lock holds it
	// started is whether the press of the firmware's power line under way found the computer off; the operator's lock holds it.
	started bool
	// sf is up while the firmware answers and crashed while it does not, so that the node's sockets refuse then.
	sf    *surf.Surface
	fw    forwards
	i2c   []platform.RecipeI2C
	lines map[string]platform.Line
	// stopFeed ends the goroutine that keeps the controller's parts at what the machine holds, and fed waits for it.
	stopFeed context.CancelFunc
	fed      sync.WaitGroup
	console  bool          // the recipe joins a port of the firmware to the host's console
	moved    chan struct{} // gets a value as the machine is replaced, for the console that follows it
	// ask is the in-band request of the controller, which a test replaces.
	ask func(context.Context, emulated.Request) (emulated.Reply, error)
}

// begin starts the controller where the machine has AC, and the parts that it finds on its buses.
func (e *emulatedBMC) begin() {
	if e.stopFeed == nil {
		var ctx context.Context
		ctx, e.stopFeed = context.WithCancel(context.Background())
		if len(e.i2c) > 0 || len(e.lines) > 0 {
			e.fed.Go(func() { e.feed(ctx) })
		}
		if e.console {
			e.fed.Go(func() { e.followConsole(ctx) })
		}
		if mo := e.n.modelNow(); mo != nil && mo.hosted && e.n.hostIPMI() != nil { // else the host has no one to wait for
			_ = mo.m.AttachBIOS(mo.computer, e)
		}
	}
	if !e.n.acOff() {
		e.run = e.c.Start()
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
			e.cut()
		}
		e.run = e.c.Start()
	case !on && !off:
		e.c.Stop()
		e.run = 0 // a word of the stopped run that was on its way is of no run the node has
		e.cut()
	}
	return r
}

// answers has the node's sockets suit the firmware: they refuse where it does not answer.
func (e *emulatedBMC) answers(up bool) {
	want := surf.Crashed
	if up {
		want = surf.Up
	}
	if e.sf.Status().State == want {
		return
	}
	_ = e.sf.Set(want, 0)
	e.n.suit(e.sf)
}

// cut is the end of what the firmware held: its connections and flows are over, and it answers no more.
func (e *emulatedBMC) cut() {
	e.answers(false)
	e.drop()
}

// drop ends the connections and flows that the firmware's process held, which a reset of it ends too, and drops the datagrams
// held back for it.
func (e *emulatedBMC) drop() {
	e.fw.conns.Reset()
	e.fw.delayed.stop()
	if e.fw.flows != nil {
		e.fw.flows.Drop()
	}
}

func (e *emulatedBMC) reset(factory bool) error {
	if factory {
		e.late = false
		run := e.c.Factory()
		if e.run != 0 {
			e.run = run
		}
		e.cut()
		return nil
	}
	e.c.Reset()
	e.drop()
	return nil
}

func (e *emulatedBMC) addr() net.Addr { return e.n.redfish.Addr() }

func (e *emulatedBMC) close() {
	if e.stopFeed != nil {
		e.stopFeed()
	}
	e.fed.Wait()
	e.c.Close()
	e.fw.conns.Close()
	if e.fw.flows != nil {
		e.fw.flows.Close()
	}
}

// openEmulated opens the emulated controller of a node whose settings ask for one, before any listener is bound, and takes
// it as the node's BMC. The controller runs on the base clock, as its firmware does on wall time.
func (n *Node) openEmulated(clk clock.Clock) error {
	e := n.cfg.Emulate
	if e == nil {
		return nil
	}
	if n.model == nil || n.model.pl.Emulation[string(answerer.BMC)] == nil {
		return ErrNoEmulation
	}
	recipe, ok := n.recipeOf()
	if !ok {
		return ErrNoRecipe
	}
	dir := filepath.Join(e.Directory, "node-"+strconv.Itoa(n.index), "bmc")
	b := &emulatedBMC{n: n, sf: surf.New(n.clk, platform.Surface{}, nil, nil), fw: forwards{conns: forward.NewTable(maxRelayed)},
		i2c: recipe.I2C, lines: recipe.Lines, console: recipe.Console != "", moved: make(chan struct{}, 1)}
	_ = b.sf.Set(surf.Crashed, 0) // until the firmware answers
	cfg := emulated.Config{QEMU: e.QEMU, NoSandbox: e.NoSandbox, Directory: dir, Image: e.Image, Recipe: recipe,
		MACs: bmcMACs(n.tree, n.index, recipe.Network), Clock: clk, Log: n.cfg.Log,
		Time: b.date, TimeSet: b.dateSet, Tell: b.word, Typed: b.typed}
	if n.cfg.IPMIAddr != "" {
		cfg.PacketAddr = "127.0.0.1:0"
	}
	c, err := emulated.Open(cfg)
	if err != nil {
		return errors.Join(ErrEmulated, err)
	}
	if c.PacketAddr() != nil {
		to := func() *net.UDPAddr { a, _ := c.PacketAddr().(*net.UDPAddr); return a }
		b.fw.flows = forward.NewFlows(n.clk, to, maxFlows, flowIdle, ipmi.MaxDatagram)
	}
	if c.Unlisted() {
		n.log("the image of the BMC is not listed in its emulation file: it runs as the recipe says, untried with it")
	}
	b.c, n.bmc, b.ask = c, b, c.Ask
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
		e.cut()
		n.log("%s: the emulator of the BMC was lost: its process ended or its monitor broke though nothing told it to",
			n.failedAs(operator.KindController, string(answerer.BMC)))
	case emulated.Unstarted:
		e.late = false
		e.cut()
		n.log("%s: the emulator of the BMC was not started: the boot environment of its flash could not be written",
			n.failedAs(operator.KindController, string(answerer.BMC)))
	case emulated.Unbuilt:
		e.late = false
		e.cut()
		n.log("%s: the storage of the emulator of the BMC could not be built again from the image",
			n.failedAs(operator.KindController, string(answerer.BMC)))
	case emulated.PowerOut, emulated.PowerOutHeld, emulated.ResetOut, emulated.NMIOut:
		lineTaken(w, e.line(w))
	case emulated.NotReady:
		e.late = true
		n.log("the service of the BMC is not ready: it did not answer within the recipe's bound, after %d restarts of the "+
			"firmware", w.Restarts)
	case emulated.Ready:
		// A run that was ended may have answered before its end and been told after it: its answer is not the firmware's now.
		if w.Run == e.run && !e.n.acOff() {
			e.answers(true)
		}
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
