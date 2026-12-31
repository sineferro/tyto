// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"context"
	"errors"
	"hash/fnv"
	"io"
	"net"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"sync/atomic"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/start/admission"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/belief"
	"github.com/sineferro/tyto/emulated"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/node/blueprint"
	"github.com/sineferro/tyto/node/board"
	"github.com/sineferro/tyto/nodeapi/bodies"
	"github.com/sineferro/tyto/operator"
	"github.com/sineferro/tyto/view/fault"
	"github.com/sineferro/tyto/view/https"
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
	// ErrNoController is a node told to emulate a controller that its platform's topology does not list.
	ErrNoController = errors.New("node: the platform's topology lists no such controller")
	// ErrEmulated is a controller that did not open; the error wraps package emulated's, which names the step.
	ErrEmulated = errors.New("node: the emulated controller did not open")

	errBMCTime = errors.New("node: the emulated controller runs on wall time, which no scale or advance of the node's moves")
)

// EmulationError is a controller that cannot be emulated, by its id, and why.
type EmulationError struct {
	Controller string
	Err        error
}

func (e *EmulationError) Error() string { return e.Err.Error() + ": " + e.Controller }

// Unwrap is why.
func (e *EmulationError) Unwrap() error { return e.Err }

// hmcID is the id of the controller behind the BMC that a node can emulate.
const hmcID answerer.ID = "hmc"

// emulatedBMC is an emulated controller as the node drives it: the BMC, or the one behind it. Package board is what it does;
// here is what of it needs the node's life, sockets or operator API.
type emulatedBMC struct {
	*board.Controller
	n      *Node
	id     answerer.ID
	recipe *platform.Recipe
	level  string // that the recipe was chosen for
	// other tells the addresses made up for this one's ports from those of the first one, 0 for that one.
	other atomic.Uint32
}

// Around is the board's; and the BMC's simulated relayed controllers lose their power with it, its own simulated one serving
// nothing.
func (e *emulatedBMC) Around(cuts, cycles bool, act func() machine.Result) machine.Result {
	follow := func() machine.Result { return e.Controller.Around(cuts, cycles, act) }
	if e.id != answerer.BMC {
		return follow()
	}
	return e.n.acHeld(false, cycles, follow)
}

func (e *emulatedBMC) reset(factory bool) error {
	if e.n.model.m.Out(string(e.id)) {
		return errOut
	}
	if !e.Reset(factory) {
		return errLost
	}
	return nil
}

// The sockets of a node that emulates its BMC follow its firmware.
func (e *emulatedBMC) surfaces() (redfish, ipmi func() *surf.Surface) { return e.Surface, e.Surface }

// serve takes what comes on the gates to the firmware: the life serves nothing on these sockets.
func (e *emulatedBMC) serve(ctx context.Context, _ *life, gates []*gate, _ https.Limits) error {
	var packets func(context.Context, func(board.Packet)) error
	if len(gates) > 1 {
		packets = func(ctx context.Context, take func(board.Packet)) error {
			return gates[1].each(ctx, e.n.index, func(c net.Conn) {
				in := c.(*datagram)
				take(board.Packet{From: in.from, Body: in.b, Reply: func(b []byte) { _, _ = in.Write(b) }})
			})
		}
	}
	return e.Serve(ctx, func(ctx context.Context, take func(net.Conn)) error {
		return gates[0].each(ctx, e.n.index, take)
	}, packets)
}

// emulatedRelay is the BMC's way to a relayed controller that runs its own firmware: what the controller's simulated
// form would answer is asked of the firmware, and the rest of the relay, when it is open and what it says while it is
// not, is the simulated one's.
type emulatedRelay struct {
	*relay
	e *emulatedBMC
}

// Open is the simulated one's but for its being down: the firmware's own state stands for that.
func (r emulatedRelay) Open(snap machine.Instant) bool {
	return r.host == "" || machine.BootComplete(belief.Truth(snap), r.host, r.ready)
}

// Relay asks the firmware. The BMC's not-ready answer stands for a firmware that has not answered yet, is lost, or
// gives no whole answer.
func (r emulatedRelay) Relay(ctx context.Context, req *controller.Request, view controller.View) controller.Answer {
	a, err := r.e.Relay(ctx, req)
	if err != nil {
		return r.bmc.Shut(req.Path, view.Machine)
	}
	return a
}

func (n *Node) closeHMC() {
	if n.behind != nil {
		n.behind.Close()
	}
}

// emulatedOf is the emulated controller of id, nil for one that is simulated.
func (n *Node) emulatedOf(id answerer.ID) *emulatedBMC {
	if n.behind != nil && id == n.behind.id {
		return n.behind
	}
	if e, ok := n.bmc.(*emulatedBMC); ok && id == e.id {
		return e
	}
	return nil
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
	if err := n.ownStated(recipes); err != nil {
		return err
	}
	for _, id := range []answerer.ID{answerer.BMC, hmcID} {
		if recipes[id] == nil {
			continue
		}
		c, err := n.openController(id, asked[id], recipes[id], forwardPorts(recipes, id, asked[id].forwards), clk)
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

// forwardPorts are the ports other than 443 that the links of the recipes name toward the controller id, and those more asks
// for, each once.
func forwardPorts(recipes map[answerer.ID]*platform.Recipe, id answerer.ID, more []int) []int {
	out := slices.Clone(more)
	for _, r := range recipes {
		for _, l := range r.Links {
			if answerer.ID(l.To) == id && l.Port != 443 {
				out = append(out, l.Port)
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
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
	at := slices.IndexFunc(file.Recipes, func(r platform.Recipe) bool { return slices.Equal(r.Levels, recipe.Levels) })
	if err := Emulates(id, "/recipes/"+strconv.Itoa(at), recipe); err != nil {
		ref := admission.Refuse(blueprint.KindUnable, err)
		ref.Where = path.Join(n.model.tree, "emulation", string(id)+".yaml")
		return nil, ref
	}
	return recipe, nil
}

// Emulates refuses what a node cannot do of the recipe r of the controller id, whose place in its file is at, as a start that
// emulates the controller refuses it.
func Emulates(id answerer.ID, at string, r *platform.Recipe) error {
	if id != answerer.BMC && len(r.I2C) > 0 {
		return &emulated.RecipeError{At: at + "/i2c", Why: "parts that tyto plays on the BMC's board alone"}
	}
	if id != answerer.BMC && len(r.ADC) > 0 {
		return &emulated.RecipeError{At: at + "/adc", Why: "analog inputs that tyto plays on the BMC's board alone"}
	}
	return emulated.Playable(at, r)
}

// openController opens the emulator of the controller id as its recipe and the settings e say, with a forward of each of
// the firmware's TCP ports.
func (n *Node) openController(id answerer.ID, e *EmulatedBMC, recipe *platform.Recipe, ports []int,
	clk clock.Clock) (*emulatedBMC, error) {
	cfg := emulated.Config{QEMU: e.QEMU, NoSandbox: e.NoSandbox, Image: e.Image, Recipe: recipe, Forwards: ports, Clock: clk,
		Directory: filepath.Join(e.Directory, "node-"+strconv.Itoa(n.index), string(id)),
		Links:     n.linkPeers(recipe, clk), Log: n.cfg.Log, Console: e.record,
		MACs: func() map[string][6]byte { return n.portAddresses(id, recipe.Network) }}
	if id == answerer.BMC && n.cfg.IPMIAddr != "" {
		cfg.PacketAddr = "127.0.0.1:0"
	}
	c, err := board.Open(id, n.board(id), cfg, e.User, e.Password)
	if err != nil {
		return nil, errors.Join(ErrEmulated, err)
	}
	return &emulatedBMC{Controller: c, n: n, id: id, recipe: recipe, level: n.model.pl.Bundle.Controllers[string(id)]}, nil
}

// emulates is what the node's emulated controllers run, the BMC first.
func (n *Node) emulates() (out []bodies.Emulated) {
	for _, id := range []answerer.ID{answerer.BMC, hmcID} {
		if e := n.emulatedOf(id); e != nil {
			out = append(out, bodies.Emulated{Controller: string(id), Image: e.Image(), Level: e.level, Emulator: e.Version()})
		}
	}
	return out
}

// board is the node as the emulated controller id on it knows it.
func (n *Node) board(id answerer.ID) board.Node {
	return board.Node{Clock: n.clk, Sim: n.current, Suit: n.suit, Log: n.log,
		Machine: func() board.Machine {
			n.mu.Lock()
			defer n.mu.Unlock()
			mo := n.model // an emulated controller is a modelled node's, so there is one
			out := board.Machine{Core: mo.m, Platform: mo.pl, Bundle: mo.bundle, Computer: mo.computer, Host: mo.host,
				Hosted: mo.hosted}
			if n.life != nil { // none while the emulator is opened
				out.PostCodes = n.life.codes
			}
			return out
		},
		Faults: func() *fault.Table { return n.faults },
		Acting: func(act func()) {
			n.opmu.Lock()
			defer n.opmu.Unlock()
			act()
		},
		Fail: func(format string, a ...any) {
			n.log("%s: "+format, append([]any{n.failedAs(operator.KindController, string(id))}, a...)...)
		}}
}

// localMAC is a locally administered address made of the node's number and the port's place, of a kind of controller and, where
// other is not 0, of one that is in the first one's place.
func localMAC(kind byte, other uint32, index, port int) [6]byte {
	//nolint:gosec // at most 64 nodes and few ports
	return [6]byte{0x02, byte(other >> 8), byte(other), kind, byte(index), byte(port)}
}

// otherOf is what a new controller with the serial number has its made-up addresses made of, never 0.
func otherOf(serial string) uint32 {
	h := fnv.New32a()
	_, _ = io.WriteString(h, serial)
	return h.Sum32()%0xffff + 1
}

// idOf is the Id of the resource o, else the last element of its path at.
func idOf(o map[string]any, at string) string {
	if id := textOf(o, "Id"); id != "" {
		return id
	}
	return path.Base(at)
}
