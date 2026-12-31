// SPDX-License-Identifier: BSD-3-Clause

package board

import (
	"context"
	"net"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/qemu/devices/pldm"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/emulated"
	"github.com/sineferro/tyto/emulated/forward"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/view/fault"
	"github.com/sineferro/tyto/view/ipmi"
	surf "github.com/sineferro/tyto/view/life"
)

// Machine is the model the node runs at one moment: a level move replaces it, and its Core with it.
type Machine struct {
	*machine.Core
	Platform *platform.Platform
	Bundle   string       // the bundle of the platform tree that the machine is of
	Computer string       // the computer the BMC powers, "" for none
	Host     machine.Host // that computer, as the machine runs it
	Hosted   bool         // that computer has a host, which asks its BMC what to boot
	// PostCodes is the code that the host's POST gives at each of its states, nil for none.
	PostCodes map[string]string
}

// acOff says whether the machine has lost AC, which takes the power of its controllers.
func (mo Machine) acOff() bool {
	v, _ := mo.View().Value(statekey.UnitPower)
	return v.Text == statekey.ACOff
}

// powered says whether the controller has power: the machine has AC, and the controller is in it.
func (e *Controller) powered() bool {
	mo := e.node.Machine()
	return !mo.acOff() && !mo.Out(string(e.id))
}

// Node is what a controller takes of the node it is in. Each func may be called from any goroutine. None but Acting takes the
// operator's lock, and the methods of a Controller that say they require it are called inside Acting, or by a node that holds
// what Acting takes.
type Node struct {
	Clock   clock.Clock                   // the node's, which the operator moves
	Machine func() Machine                // the one it runs now
	Sim     func() *controller.Sim        // the simulated BMC it runs now, which keeps the BMC's clock and its FRU devices
	Faults  func() *fault.Table           // what the operator does to its connections and datagrams, set before it serves
	Acting  func(act func())              // carries out act as the operator's acts are: one at a time, and never in a level move
	Suit    func(*surf.Surface)           // returns once the node's sockets suit the surface
	Log     func(format string, a ...any) // writes a line of the node's log
	Fail    func(format string, a ...any) // lists a failure of the controller and logs it under its marker
}

// Controller is an emulated controller on the board of a node.
type Controller struct {
	node Node
	id   answerer.ID // the controller it is: the BMC, or one behind it
	clk  clock.Clock // the base clock, as the firmware runs on wall time
	c    *emulated.Controller
	late emulated.Kind // the miss its service was logged with, unanswered since, or 0; the operator's lock holds it
	run  uint64        // the number of the run the node started last, 0 once it stopped it; the operator's lock holds it
	// started is whether the press of the firmware's power line under way found the computer off; the operator's lock holds it.
	started bool
	// level is what the firmware's level power line last said, under the operator's lock; owed says that the machine has yet to
	// take it, having been in a transition.
	level bool
	owed  atomic.Bool
	// sf is up while the firmware answers and crashed while it does not, so that the node's sockets refuse then.
	sf   *surf.Surface
	fw   forwards
	asks asker // the connections to the firmware's service of a controller the BMC relays to
	// given is what each of the recipe's I2C parts was last given, the feed's alone.
	given []image
	// user and password are the account the BMC logs in to it with, where it is relayed to: none where user is empty.
	user, password string
	// stopFeed ends the goroutine that keeps the controller's parts at what the machine holds, and fed waits for it.
	stopFeed context.CancelFunc
	fed      sync.WaitGroup
	recipe   *platform.Recipe
	moved    chan struct{} // gets a value as the machine is replaced, for the console that follows it
	unread   bool          // a part's flash could not be read at the last start, which was logged; the operator's lock holds it
	bios     *inflight     // the BIOS's asks
	wires    *wires        // how far the eSPI bus was set to the machine
	// ask is the in-band request of the controller, which a test replaces.
	ask askFunc
}

// Begin starts the controller where it has power, and the parts that it finds on its buses. It requires the operator's
// lock held.
func (e *Controller) Begin() {
	if e.stopFeed == nil {
		var ctx context.Context
		ctx, e.stopFeed = context.WithCancel(context.Background())
		if len(e.recipe.I2C) > 0 || len(e.recipe.Lines) > 0 || len(e.recipe.ADC) > 0 || e.recipe.PostCodes {
			e.pushVolts(e.node.Machine().View()) // before the first start, whose firmware reads them at once
			e.fed.Go(func() { e.feed(ctx) })
		}
		if e.c.OnESPI() {
			e.fed.Go(func() { e.followComputer(ctx, e.c.SetComputer) })
		}
		if e.recipe.Console != "" {
			e.fed.Go(func() { e.followConsole(ctx) })
		}
		// Only the BMC is wired to the host; else the host has no one to wait for.
		if mo := e.node.Machine(); e.id == answerer.BMC && mo.Hosted && e.HostIPMI() != nil {
			_ = mo.AttachBIOS(mo.Computer, e)
		}
	}
	if e.powered() {
		e.run = e.c.Start()
	}
}

// Around carries out act, a machine act that may take, give back or cycle AC (cuts says that it takes it, cycles that it is a
// cycle of it), and then has the controller follow its power as the act left it. It requires the operator's lock held.
func (e *Controller) Around(cuts, cycles bool, act func() machine.Result) machine.Result {
	off := e.node.Machine().acOff()
	return e.across(cuts || cycles, cycles, act, func(r machine.Result) {
		if !off && (e.node.Machine().acOff() || cycles && r.Outcome == machine.Applied) {
			e.unpower()
		}
	}, e.c.Start)
}

// Exchange is Around for an act that takes the controller out of the machine or puts it in, by itself or with what carries it,
// while the computers and the parts run on. In, it has lost its power, and another one, where another says that the act puts
// that in, is as one that has never run.
func (e *Controller) Exchange(in, another bool, act func() machine.Result) machine.Result {
	return e.across(true, in, act, func(r machine.Result) {
		if another && r.Outcome == machine.Applied {
			e.late = 0
			e.c.Renew()
		}
	}, e.c.Seat)
}

// across carries out act, with nothing asked of the firmware meanwhile where quiet is set, and then follows the controller's
// power as the act left it: the controller is started, by start, where its power came back or an applied cycle took and returned
// it, stopped first where it ran, and stopped where its power went. between comes after the stop and before the start. An act
// that panics is followed as an applied one, since the machine may have taken it.
func (e *Controller) across(quiet, cycles bool, act func() machine.Result, between func(machine.Result),
	start func() uint64) (r machine.Result) {
	if quiet {
		// A write relayed to a firmware that answers nothing holds the BMC's turn, which the act waits for.
		defer e.asks.hold()()
	}
	was := e.powered()
	r.Outcome = machine.Applied
	defer func() {
		on, cycled := e.powered(), cycles && r.Outcome == machine.Applied
		if was && (!on || cycled) {
			e.c.Stop()
			e.run = 0 // a word of the stopped run that was on its way is of no run the node has
			e.cut()
		}
		between(r)
		if on && (!was || cycled) {
			e.run = start()
		}
	}()
	return act()
}

// answers has the node's sockets suit the firmware: they refuse where it does not answer.
func (e *Controller) answers(up bool) {
	want := surf.Crashed
	if up {
		want = surf.Up
	}
	if e.sf.Status().State == want {
		return
	}
	_ = e.sf.Set(want, 0)
	e.node.Suit(e.sf)
}

// unpower tells each part that keeps its own state that its power went with the node's.
func (e *Controller) unpower() {
	for _, p := range e.c.Parts() {
		if d, ok := p.Device.(*pldm.Device); ok {
			d.PowerLost()
		}
	}
}

// cut is the end of what the firmware held: its connections and flows are over, and it answers no more.
func (e *Controller) cut() {
	e.answers(false)
	e.drop()
}

// drop ends the connections and flows that the firmware's process held, which a reset of it ends too, and drops the datagrams
// held back for it.
func (e *Controller) drop() {
	e.asks.drop()
	e.owed.Store(false) // a firmware that was reset or stopped holds no line
	e.fw.conns.Reset()
	e.fw.delayed.stop()
	if e.fw.flows != nil {
		e.fw.flows.Drop()
	}
}

// realise tells the machine that the controller resets, which makes the images that wait for it active.
func (e *Controller) realise() {
	e.node.Machine().Do(machine.Command{From: machine.Source{Kind: machine.Controller, ID: string(e.id)},
		Act: machine.Reset{Target: string(e.id), Class: machine.ControllerReset, Spares: true}})
}

// Reset is the operator's reset of the controller; factory clears its state too. It is false for a controller that was lost or
// did not start, which runs nothing until its power comes again. It requires the operator's lock held.
func (e *Controller) Reset(factory bool) bool {
	if e.c.Lost() {
		return false
	}
	e.realise() // before the firmware starts again and asks its parts what they run
	if factory {
		e.late = 0
		run := e.c.Factory()
		if e.run != 0 {
			e.run = run
		}
		e.cut()
		return true
	}
	if e.c.Reset() {
		e.cut()
	} else {
		e.drop()
	}
	return true
}

// Waiting is the network ports whose address the firmware gets at its next start.
func (e *Controller) Waiting() []string { return e.c.Waiting() }

// USBSockets are the sockets of the USB ports the controller exports to the host.
func (e *Controller) USBSockets() []string { return e.c.USBSockets() }

// Close ends the emulator and all that the controller runs. The operator's lock is not held: what is under way may wait for it.
func (e *Controller) Close() {
	if e.stopFeed != nil {
		e.stopFeed()
	}
	e.fed.Wait()
	e.bios.stop() // before the controller, so that what it then refuses is not taken for the firmware's failure
	e.c.Close()
	e.bios.wg.Wait()
	e.asks.close()
	e.fw.conns.Close()
	if e.fw.flows != nil {
		e.fw.flows.Close()
	}
}

// Open opens the emulator of the controller id of node as cfg says, whose words, times and versions the controller sees to
// itself. The BMC's firmware logs in to it with user and password, or with none where user is empty.
func Open(id answerer.ID, node Node, cfg emulated.Config, user, password string) (*Controller, error) {
	b := &Controller{node: node, id: id, clk: cfg.Clock, sf: surf.New(node.Clock, platform.Surface{}, nil, nil),
		fw: forwards{conns: forward.NewTable(maxRelayed)}, asks: newAsker(), bios: newInflight(), recipe: cfg.Recipe,
		given: make([]image, len(cfg.Recipe.I2C)), moved: make(chan struct{}, 1), wires: newWires(),
		user: user, password: password}
	_ = b.sf.Set(surf.Crashed, 0) // until the firmware answers
	cfg.Time, cfg.Tell, cfg.Version = b.date, b.word, b.activeVersion
	if id == answerer.BMC {
		// Only the BMC's firmware sets the controller's clock that the node shows; another's setting stays its own.
		cfg.TimeSet, cfg.Typed = b.dateSet, b.typed
	}
	if cfg.Recipe.ESPI != nil {
		cfg.Chipset = b.chipset()
	}
	c, err := emulated.Open(cfg)
	if err != nil {
		return nil, err
	}
	if c.PacketAddr() != nil {
		to := func() *net.UDPAddr { a, _ := c.PacketAddr().(*net.UDPAddr); return a }
		b.fw.flows = forward.NewFlows(node.Clock, to, maxFlows, flowIdle, ipmi.MaxDatagram)
	}
	if c.Unlisted() {
		node.Log("the image of the %s is not listed in its emulation file: it runs as the recipe says, untried with it", b.name())
	}
	for _, p := range c.Parts() {
		if d, ok := p.Device.(*pldm.Device); ok {
			d.Bind(devicePart{node: node, id: id, x: p.RecipeI2C})
		}
	}
	b.c, b.ask = c, c.Ask
	return b, nil
}

// Image is the SHA-256 of the firmware image, in hex.
func (e *Controller) Image() string { return e.c.Image() }

// Version is the version of the emulator that the controller runs in.
func (e *Controller) Version() string { return e.c.Version() }

// Surface is up while the firmware answers and crashed while it does not, so that the node's sockets refuse then.
func (e *Controller) Surface() *surf.Surface { return e.sf }

// name is the controller as the log names it.
func (e *Controller) name() string { return strings.ToUpper(string(e.id)) }

// word is the emulator's word, taken as an act of the node, as the word of the host is. A controller that was lost,
// or not started, is listed among the failures; one whose service did not answer in time is only logged, as is its answer
// after that.
func (e *Controller) word(w emulated.Word) {
	e.node.Acting(func() { e.heard(w) })
}

func (e *Controller) heard(w emulated.Word) {
	switch w.Kind {
	case emulated.Lost:
		// A run that was lost before the node started another is told after: the loss is logged, but the new run is not cut.
		if w.Run == e.run {
			e.late = 0
			e.cut()
		}
		e.node.Fail("the emulator of the %s was lost: its process ended or its monitor broke though nothing told it to", e.name())
	case emulated.Unstarted:
		e.late = 0
		e.cut()
		e.node.Fail("the emulator of the %s was not started: the boot environment of its flash could not be written", e.name())
	case emulated.Unbuilt:
		e.late = 0
		e.cut()
		e.node.Fail("the storage of the emulator of the %s could not be built again from the image", e.name())
	case emulated.Restarted:
		if w.Run == e.run {
			e.owed.Store(false) // as drop does: the firmware that starts holds no line yet
			e.realise()
		}
		restartTaken()
	case emulated.StartedOver:
		if w.Run == e.run {
			e.cut() // what the process held is gone with it, also where the firmware reset itself
		}
	case emulated.PowerOut, emulated.PowerOutHeld, emulated.PowerRaised, emulated.PowerDropped, emulated.ResetOut,
		emulated.NMIOut:
		lineTaken(w, e.line(w))
	case emulated.NotReady:
		e.late = w.Kind
		e.node.Log("the service of the %s is not ready: it did not answer within the recipe's bound, after %d restarts of the "+
			"firmware", e.name(), w.Restarts)
	case emulated.Silent:
		if w.Run == e.run {
			e.late = w.Kind
			e.node.Log("the service of the %s answered before its firmware restarted and has not answered again within the "+
				"recipe's bound of %v", e.name(), e.recipe.Ready.Within)
		}
	case emulated.Ready:
		// A run that was ended may have answered before its end and been told after it: its answer is not the firmware's now.
		if w.Run == e.run && e.powered() {
			e.answers(true)
		}
		switch e.late {
		case emulated.NotReady:
			e.node.Log("the service of the %s answered, after it was logged as not ready", e.name())
		case emulated.Silent:
			e.node.Log("the service of the %s answered again, after it was logged as not answering since its firmware restarted",
				e.name())
		}
		e.late = 0
	}
}

// activeVersion is the version active in a firmware of a part of the machine.
func (e *Controller) activeVersion(component, firmware string) string {
	v, _ := e.node.Machine().View().Value(statekey.Slot(component, firmware, statekey.Active))
	return v.Text
}
