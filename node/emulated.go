// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"context"
	"errors"
	"io"
	"net"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/emulated"
	"github.com/sineferro/tyto/emulated/endpoint"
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
	// User and Password are the account the BMC logs in to a controller behind it with; none where User is empty.
	User, Password string
	forwards       []int     // further TCP services of the firmware to forward, which only a journey at its shell asks for
	record         io.Writer // given the firmware's console as it is read, which only a live test asks for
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
	i2c  []platform.RecipeI2C
	// within is the recipe's bound for the service to answer.
	within time.Duration
	given  []image // what each of the i2c parts was last given, the feed's alone
	lines  map[string]platform.Line
	// user and password are the account the BMC logs in to it with, where it is relayed to: none where user is empty.
	user, password string
	// stopFeed ends the goroutine that keeps the controller's parts at what the machine holds, and fed waits for it.
	stopFeed context.CancelFunc
	fed      sync.WaitGroup
	console  bool          // the recipe joins a port of the firmware to the host's console
	moved    chan struct{} // gets a value as the machine is replaced, for the console that follows it
	unread   bool          // the last power on could not read a part's flash, which was logged; the operator's lock holds it
	bios     *inflight     // the BIOS's asks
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
		// Only the BMC is wired to the host; else the host has no one to wait for.
		if mo := e.n.modelNow(); e.id == answerer.BMC && mo != nil && mo.hosted && e.hostIPMI() != nil {
			_ = mo.m.AttachBIOS(mo.computer, e)
		}
	}
	if !e.n.acOff() {
		e.run = e.c.Start()
	}
}

// around carries out act and then follows AC as the act left it, as the simulated controller does: the controller is started
// where AC came back or an applied cycle took and returned it, stopped first where it ran, and stopped where AC went. The
// BMC's simulated relayed controllers lose their power with it; its own simulated one serves nothing.
func (e *emulatedBMC) around(cuts, cycles bool, act func() machine.Result) machine.Result {
	if cuts || cycles {
		// A write relayed to a firmware that answers nothing holds the BMC's turn, which the act waits for.
		defer e.asks.hold()()
	}
	if e.id == answerer.BMC {
		return e.n.acHeld(false, cycles, func() machine.Result { return e.followAC(cycles, act) })
	}
	return e.followAC(cycles, act)
}

func (e *emulatedBMC) followAC(cycles bool, act func() machine.Result) machine.Result {
	off := e.n.acOff()
	r := act()
	switch on := !e.n.acOff(); {
	case on && (off || cycles && r.Outcome == machine.Applied):
		if !off {
			e.c.Stop()
			e.cut()
			e.unpower()
		}
		e.run = e.c.Start()
	case !on && !off:
		e.c.Stop()
		e.run = 0 // a word of the stopped run that was on its way is of no run the node has
		e.cut()
		e.unpower()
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

// unpower tells each part that keeps its own state that its power went with the node's.
func (e *emulatedBMC) unpower() {
	for _, p := range e.c.Parts() {
		if d, ok := p.(*endpoint.Endpoint); ok {
			d.PowerLost()
		}
	}
}

// cut is the end of what the firmware held: its connections and flows are over, and it answers no more.
func (e *emulatedBMC) cut() {
	e.answers(false)
	e.drop()
}

// drop ends the connections and flows that the firmware's process held, which a reset of it ends too, and drops the datagrams
// held back for it.
func (e *emulatedBMC) drop() {
	e.asks.drop()
	e.owed.Store(false) // a firmware that was reset or stopped holds no line
	e.fw.conns.Reset()
	e.fw.delayed.stop()
	if e.fw.flows != nil {
		e.fw.flows.Drop()
	}
}

// realise tells the machine that the controller resets, which makes the images that wait for it active.
func (e *emulatedBMC) realise() {
	mo := e.n.modelNow()
	if mo == nil {
		return
	}
	mo.m.Do(machine.Command{From: machine.Source{Kind: machine.Controller, ID: string(e.id)},
		Act: machine.Reset{Target: string(e.id), Class: machine.ControllerReset, Spares: true}})
}

func (e *emulatedBMC) reset(factory bool) error {
	if e.c.Lost() {
		return errLost
	}
	e.realise() // before the firmware starts again and asks its parts what they run
	if factory {
		e.late = 0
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

func (e *emulatedBMC) usbSockets() []string { return e.c.USBSockets() }

func (e *emulatedBMC) close() {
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

// openEmulated opens the emulated controllers of a node whose settings ask for them, before any listener is bound, and
// takes the BMC's as the node's BMC. A controller runs on the base clock, as its firmware does on wall time.
func (n *Node) openEmulated(clk clock.Clock) error {
	asked := map[answerer.ID]*EmulatedBMC{answerer.BMC: n.cfg.Emulate, hmcID: n.cfg.EmulateHMC}
	recipes := map[answerer.ID]*platform.Recipe{}
	for _, id := range []answerer.ID{answerer.BMC, hmcID} {
		if asked[id] == nil {
			continue
		}
		r, err := n.recipeFor(id)
		if err != nil {
			return &EmulationError{string(id), err}
		}
		recipes[id] = r
	}
	for _, id := range []answerer.ID{answerer.BMC, hmcID} {
		if recipes[id] == nil {
			continue
		}
		c, err := n.openController(id, asked[id], recipes[id], linkPorts(recipes, id), clk)
		if err != nil {
			return &EmulationError{string(id), err}
		}
		if id == answerer.BMC {
			n.bmc = c
		} else {
			n.behind = c
		}
	}
	return nil
}

// linkPorts are the ports other than 443 that the links of the recipes name toward the controller id.
func linkPorts(recipes map[answerer.ID]*platform.Recipe, id answerer.ID) []int {
	var out []int
	for _, r := range recipes {
		for _, l := range r.Links {
			if answerer.ID(l.To) == id && l.Port != 443 && !slices.Contains(out, l.Port) {
				out = append(out, l.Port)
			}
		}
	}
	return out
}

// forwardPorts are the ports linked and those more asks for, each once.
func forwardPorts(linked, more []int) []int {
	out := slices.Clone(linked)
	for _, p := range more {
		if !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}

// recipeFor is the recipe of the emulation file of the controller id for its level.
func (n *Node) recipeFor(id answerer.ID) (*platform.Recipe, error) {
	if n.model == nil {
		return nil, ErrNoEmulation
	}
	if _, listed := n.model.pl.Topology.Controllers[string(id)]; !listed {
		return nil, ErrNoController
	}
	file := n.model.pl.Emulation[string(id)]
	if file == nil {
		return nil, ErrNoEmulation
	}
	recipe, ok := file.For(n.model.pl.Bundle.Controllers[string(id)])
	if !ok {
		return nil, ErrNoRecipe
	}
	return recipe, nil
}

// openController opens the emulator of the controller id as its recipe and the settings e say, with a forward of each of
// the firmware's TCP ports linked.
func (n *Node) openController(id answerer.ID, e *EmulatedBMC, recipe *platform.Recipe, linked []int,
	clk clock.Clock) (*emulatedBMC, error) {
	dir := filepath.Join(e.Directory, "node-"+strconv.Itoa(n.index), string(id))
	b := &emulatedBMC{n: n, id: id, clk: clk, sf: surf.New(n.clk, platform.Surface{}, nil, nil),
		fw: forwards{conns: forward.NewTable(maxRelayed)}, asks: newAsker(), bios: newInflight(), i2c: recipe.I2C,
		within:  recipe.Ready.Within,
		given:   make([]image, len(recipe.I2C)),
		lines:   recipe.Lines,
		console: recipe.Console != "", moved: make(chan struct{}, 1), user: e.User, password: e.Password}
	_ = b.sf.Set(surf.Crashed, 0) // until the firmware answers
	cfg := emulated.Config{QEMU: e.QEMU, NoSandbox: e.NoSandbox, Directory: dir, Image: e.Image, Recipe: recipe,
		Links: n.linkPeers(recipe, clk), Forwards: forwardPorts(linked, e.forwards), Clock: clk, Log: n.cfg.Log, Time: b.date,
		Console: e.record, Tell: b.word, Version: n.activeVersion}
	if id == answerer.BMC {
		// Only the BMC's firmware sets the controller's clock that the node shows; another's setting stays its own.
		cfg.MACs, cfg.TimeSet, cfg.Typed = bmcMACs(n.tree, n.index, recipe.Network), b.dateSet, b.typed
		if n.cfg.IPMIAddr != "" {
			cfg.PacketAddr = "127.0.0.1:0"
		}
	} else {
		cfg.MACs = map[string][6]byte{}
		for i, p := range recipe.Network {
			cfg.MACs[p.Port] = localMAC(0xb1, n.index, i)
		}
	}
	c, err := emulated.Open(cfg)
	if err != nil {
		return nil, errors.Join(ErrEmulated, err)
	}
	if c.PacketAddr() != nil {
		to := func() *net.UDPAddr { a, _ := c.PacketAddr().(*net.UDPAddr); return a }
		b.fw.flows = forward.NewFlows(n.clk, to, maxFlows, flowIdle, ipmi.MaxDatagram)
	}
	if c.Unlisted() {
		n.log("the image of the %s is not listed in its emulation file: it runs as the recipe says, untried with it", b.name())
	}
	for i, p := range c.Parts() {
		if d, ok := p.(*endpoint.Endpoint); ok {
			d.Bind(devicePart{n: n, id: id, x: recipe.I2C[i]})
		}
	}
	b.c, b.ask = c, c.Ask
	return b, nil
}

// name is the controller as the log names it.
func (e *emulatedBMC) name() string { return strings.ToUpper(string(e.id)) }

// localMAC is a locally administered address made of the node's number and the port's place, of a kind of controller.
func localMAC(kind byte, index, port int) [6]byte {
	return [6]byte{0x02, 0, 0, kind, byte(index), byte(port)} //nolint:gosec // at most 64 nodes and few ports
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
		// A run that was lost before the node started another is told after: the loss is logged, but the new run is not cut.
		if w.Run == e.run {
			e.late = 0
			e.cut()
		}
		n.log("%s: the emulator of the %s was lost: its process ended or its monitor broke though nothing told it to",
			n.failedAs(operator.KindController, string(e.id)), e.name())
	case emulated.Unstarted:
		e.late = 0
		e.cut()
		n.log("%s: the emulator of the %s was not started: the boot environment of its flash could not be written",
			n.failedAs(operator.KindController, string(e.id)), e.name())
	case emulated.Unbuilt:
		e.late = 0
		e.cut()
		n.log("%s: the storage of the emulator of the %s could not be built again from the image",
			n.failedAs(operator.KindController, string(e.id)), e.name())
	case emulated.Restarted:
		if w.Run == e.run {
			e.owed.Store(false) // as drop does: the firmware that starts holds no line yet
			e.realise()
		}
		restartTaken()
	case emulated.PowerOut, emulated.PowerOutHeld, emulated.PowerRaised, emulated.PowerDropped, emulated.ResetOut,
		emulated.NMIOut:
		lineTaken(w, e.line(w))
	case emulated.NotReady:
		e.late = w.Kind
		n.log("the service of the %s is not ready: it did not answer within the recipe's bound, after %d restarts of the "+
			"firmware", e.name(), w.Restarts)
	case emulated.Silent:
		if w.Run == e.run {
			e.late = w.Kind
			n.log("the service of the %s answered before its firmware restarted and has not answered again within the recipe's "+
				"bound of %v", e.name(), e.within)
		}
	case emulated.Ready:
		// A run that was ended may have answered before its end and been told after it: its answer is not the firmware's now.
		if w.Run == e.run && !e.n.acOff() {
			e.answers(true)
		}
		switch e.late {
		case emulated.NotReady:
			n.log("the service of the %s answered, after it was logged as not ready", e.name())
		case emulated.Silent:
			n.log("the service of the %s answered again, after it was logged as not answering since its firmware restarted",
				e.name())
		}
		e.late = 0
	}
}

// activeVersion is the version active in a firmware of a part of the machine.
func (n *Node) activeVersion(component, firmware string) string {
	v, _ := n.model.m.View().Value(machine.Slot(component, firmware, machine.Active))
	return v.Text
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
			mac = localMAC(0xb0, index, i)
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
