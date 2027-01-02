// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sineferro/libhootl/api/endpoint"
	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/start/admission"
	"github.com/sineferro/roost/start/importer"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/capability"
	"github.com/sineferro/tyto/controller/pins"
	"github.com/sineferro/tyto/controller/update"
	"github.com/sineferro/tyto/ingest/placement"
	"github.com/sineferro/tyto/ingest/recorded"
	"github.com/sineferro/tyto/internal/cloudinit"
	"github.com/sineferro/tyto/internal/framing"
	"github.com/sineferro/tyto/internal/testca"
	"github.com/sineferro/tyto/machine/fw"
	"github.com/sineferro/tyto/node/blueprint"
	"github.com/sineferro/tyto/nodeapi/bodies"
	"github.com/sineferro/tyto/operator"
	"github.com/sineferro/tyto/view/fault"
	"github.com/sineferro/tyto/view/https"
	surf "github.com/sineferro/tyto/view/life"
	"github.com/sineferro/updraft/edgeapi/edgeserver"
)

// Config is one node's settings.
type Config struct {
	RedfishAddr string // host:port
	IPMIAddr    string // host:port, over UDP; read only where the platform serves IPMI over LAN at one of its levels
	// Admin is what the user gave for the operator API: its address, tokens and certificate. The node sets the log, and that
	// plain text may leave the computer.
	Admin     endpoint.Config
	Seed      []byte // every draw of the node derives from it; empty draws one for the node, which status reports
	Accounts  []controller.Account
	Generated bool       // Accounts is the one account serve generated for want of any given
	TestCA    *testca.CA // the test CA the node's attested parts sign with; nil serves their evidence as captured
	Index     int        // the node's number in its deployment, from 1; 0 is a lone node's 1
	Log       io.Writer  // where the node writes its crash markers; nil for nowhere
	// Place are the values the node shows at the places its platform declares, by name; one not given shows as captured.
	Place   map[string]string
	view    *recorded.Tree          // the capture under the node's own identity; nil serves it as captured
	numbers map[statekey.Key]string // those that the node starts with in place of the capture's
	// resources are the numbers stated of resources among them.
	resources []operator.NumberAt
	// blueprint is the one that the nodes bound together share, derived when first asked for; nil has the node derive its own.
	blueprint func() (*blueprint.Blueprint, error)
	// GraphQL has the operator API of a modelled node answer questions about its machine.
	GraphQL bool
	// AlarmsOff starts the machine of a modelled node with every alarm of its platform turned off.
	AlarmsOff bool
	// Undelayed answers a query at once where the family answers it after a delay: compare holds the node's time still,
	// on which the delay would never pass.
	Undelayed bool
	// PinWrites has a replay store a write as an operator pin, where the family refuses it. A modelled node cannot.
	PinWrites bool
	// Level resolves a bundle of the node's platform tree, for the operator's act that moves the node to it: the start
	// of that bundle, admission.ErrNoBundle for one the tree lacks. A node without it has no such act. It is called with the
	// node's acts held off, once a call.
	Level func(bundle string) (*admission.Resolved, error)

	// RoostDigest and RoostRevision name the roost the node was started from, as status reports them; empty for none.
	RoostDigest, RoostRevision string

	// Host runs the host of the computer the BMC powers as a virtual machine, which only a modelled node whose BMC
	// powers a computer that has a host can; nil leaves it to the timers, and nothing of a VM is touched.
	Host *HostVM

	// HostProgram is a program of the user's that is that host's software instead, as package software runs it: a path, or a
	// name looked up on the path of programs; empty for none. A node has one of the two at most.
	HostProgram string

	// Emulate runs the BMC's own firmware image in an emulator, which only a modelled node whose platform has an emulation
	// file for its BMC can; nil leaves the BMC to the simulated controller.
	Emulate *EmulatedBMC

	// EmulateHMC does the same for the controller the topology names hmc, which the BMC relays to.
	EmulateHMC *EmulatedBMC
}

var listen = net.Listen

// drawnSeed is how many bytes a node draws for its seed where it is given none.
const drawnSeed = 32

// The errors New returns for a configuration it cannot bind.
var (
	ErrConfig = errors.New("node: a setting is missing")
	ErrListen = errors.New("node: cannot listen on an address")
	ErrAddr   = errors.New("node: an address is empty")
	ErrTestCA = errors.New("node: a test CA for a node that attests nothing")
	ErrPlaced = errors.New("node: a place for a node whose BMC runs its own firmware")
)

// The listeners of a node, as a ListenError names them.
const (
	RedfishListener = "redfish"
	AdminListener   = "admin"
	IPMIListener    = "ipmi"
)

// ListenError is ErrListen at a node's start, and which listener could not be bound.
type ListenError struct {
	Listener string
	Err      error // of the operator listener alone, with the exit code of package program
}

func (e *ListenError) Error() string { return ErrListen.Error() + ": " + e.Listener }

func (e *ListenError) Unwrap() []error { return []error{ErrListen, e.Err} }

// Node is one node, listening once New returns. Serve must be called to serve it and release its listeners.
//
// A node is supervised: a panic in any of its units is recovered at its boundary, listed in its run validity's
// failures under a crash marker its log names too, and ends the node's life. A node that models a machine then starts
// again as after a reset of its controllers, not a loss of their power: each keeps its durable state (its configuration
// store, lockdown, accounts and metric report entries) and loses its sessions and its request log. A replay starts
// again as after an AC restore, keeping nothing. Either way the node's listeners, certificate, clock, identity, operator
// overrides and run validity carry on.
type Node struct {
	// The fields stand by their guard; the package comment has the order of the locks.

	// Set before the node serves, and fixed from then on.
	redfish   net.Listener
	admin     *endpoint.Server
	first     *Node         // of those that start together, whose tokens and certificate the others share; nil for itself
	ipmi      net.Listener  // nil for a platform that serves no IPMI over LAN
	unserved  *surf.Surface // what the IPMI socket suits at a level that serves none
	cert      tls.Certificate
	clk       *clock.Scaled
	cfg       Config
	index     int
	run       string             // drawn for each node, so that one that was started again tells itself apart
	faults    *fault.Table       // kept across lives, as the operator set them
	pins      *pins.Pins         // operator state: a restart keeps them
	ledger    *update.Ledger     // the firmware updates the controllers took, and the images expected
	host      hostBackend        // the virtual machine or the program that runs the host, nil for none
	hostDisks int                // the drives the VM was given
	setup     *cloudinit.Service // what sets the VM's guest up; nil without a setup
	bmc       bmc                // how the node drives the controller that answers as its BMC
	behind    *emulatedBMC       // the emulated controller behind it, nil for none
	// att is what the controllers attest with, which outlives each life and each model: the test CA, the node's number, the
	// symptoms the operator armed, which a restart keeps and a snapshot does not hold, and the machine's state as the node
	// first started, which the captured measurements are of. The parts stay the ones measured then across a level move.
	att    capability.Attesting
	sched  *schedule     // operator state: a restart keeps it, and a snapshot does not hold it
	levels bool          // the node levels itself: modelled, with a tree to move in
	retry  chan struct{} // wakes the watch of the node's firmware after a restart

	// Safe for use without a lock of the node's.
	refusedExpands atomic.Int64  // expands refused at the node's own bounds
	solLost        atomic.Uint64 // the characters that serial over LAN lost
	news           bell          // rung where the changes of the machine are answered with another thing than changes
	base           clock.Clock   // real time, which the node's clock scales: fixed once the node is built
	apiOnce        sync.Once
	edge           *plantLink // nil for a machine that no plant can drive
	edges          *edgeserver.Server
	api            http.Handler

	turn *turn
	opmu sync.Mutex

	// Guarded by mu; those of the node's level are written by a move with opmu held too, so that either reads them.
	mu       sync.Mutex
	res      *admission.Resolved
	tree     *recorded.Tree
	places   *placement.Placement // which tree shows
	limits   https.Limits
	validity operator.Validity
	captures []bodies.Captured // the roost's sanitized captures the node has served, in the order served
	model    *model            // nil for a replay
	// dark is by controller id: the map is replaced whole, and only the desync states it points to change in place,
	// under the operator lock.
	dark     map[string]darkState
	life     *life
	gates    []*gate // its sockets', while the node serves
	failures []operator.Failure
	crashes  int
	timeout  time.Duration                // the operator's session timeout override; 0 for none
	carried  []controller.UnmodelledWrite // the unmodelled writes of the lives before this one
	unlisted int                          // and those that found no room
	// dropped and ipmiDropped are the entries of each request log that the controllers of the lives before this one gave way.
	dropped, ipmiDropped int
	// seen is the active firmware versions the node last took into account, and held the status row of those that its bundle
	// does not state, nil for none; both are set in the turn too, by a move or a self-levelling.
	seen   map[fw.Slot]string
	held   *operator.Unvalidated
	served context.Context // Serve's: a node it has ended moves no more
}

// New builds the node of a start resolved and binds its listeners.
func New(r *admission.Resolved, cfg Config, clk clock.Clock) (*Node, error) {
	n, err := unopened(r, cfg, clk)
	if err != nil {
		return nil, err
	}
	if err := n.open(clk); err != nil {
		n.Close()
		return nil, err
	}
	return n, nil
}

// unopened is the node that New builds, before it opens anything. Nodes of one start may be built side by side.
func unopened(r *admission.Resolved, cfg Config, clk clock.Clock) (*Node, error) {
	if !made(r) || cfg.Host != nil && cfg.HostProgram != "" {
		return nil, ErrConfig
	}
	if cfg.RedfishAddr == "" || cfg.Admin.Address == "" || cfg.IPMIAddr == "" && servesIPMI(r) {
		return nil, ErrAddr
	}
	return start(r, cfg, clk)
}

// open starts what the node runs outside its model and binds its listeners. Close releases what one that failed made.
func (n *Node) open(clk clock.Clock) error {
	// The controller first: the host's machine joins the sockets that its emulator listens at.
	if err := n.openEmulated(clk); err != nil {
		return err
	}
	if err := n.openHost(); err != nil {
		return err
	}
	if err := n.bind(clk); err != nil {
		return err
	}
	return n.attachHost()
}

// made says whether r is a start that Resolve made, which a zero one is not.
func made(r *admission.Resolved) bool { return r != nil && r.Store() != nil }

// start is the node of the start r and cfg with its model built, before its first life is composed or any listener bound.
// It is the one start that Check, New and Bind share.
func start(r *admission.Resolved, cfg Config, clk clock.Clock) (*Node, error) {
	if !made(r) {
		return nil, ErrConfig
	}
	if cfg.PinWrites && r.Platform() != nil {
		return nil, admission.Refuse(blueprint.KindPin, nil)
	}
	if err := started(); err != nil {
		return nil, err
	}
	if len(cfg.Seed) == 0 {
		cfg.Seed = make([]byte, drawnSeed)
		if _, err := rand.Read(cfg.Seed); err != nil {
			return nil, ErrConfig
		}
	}
	own, tree, places, err := treesOf(r, cfg)
	if err != nil {
		return nil, err
	}
	run := make([]byte, 4) // of no seed, which a run may share with the one before
	if _, err := rand.Read(run); err != nil {
		return nil, ErrConfig
	}
	n := &Node{clk: clock.NewScaled(clk), base: clk, cfg: cfg, res: r, index: max(cfg.Index, 1),
		tree: tree, places: places, ledger: update.NewLedger(), turn: newTurn(), run: hex.EncodeToString(run)}
	n.bmc = &simBMC{n}
	n.att = capability.Attesting{CA: cfg.TestCA, Node: max(cfg.Index, 1), Armed: capability.NewArmed()}
	n.pins = pins.NewPins(n.clk.Now)
	n.sched = newSchedule(n.scheduling())
	if r.Platform() != nil {
		derive := cfg.blueprint
		if derive == nil {
			derive = func() (*blueprint.Blueprint, error) { return blueprint.Of(r, own, writeClasses()) }
		}
		bp, err := derive()
		if err != nil {
			return nil, err
		}
		n.tree = tagged(cfg, bp, n.tree)
		if n.model, err = n.modelOf(bp, r, n.tree); err != nil {
			return nil, err
		}
		n.att = n.model.made.Attesting
	}
	n.serveEdge()
	if cfg.TestCA != nil && !n.attestsAny() {
		n.Close()
		return nil, ErrTestCA
	}
	return n, nil
}

// bind composes the node's first life and binds its listeners.
func (n *Node) bind(clk clock.Clock) error {
	l, made, err := n.compose(n.res, n.tree, n.model, 0)
	if err != nil {
		return err
	}
	c, err := n.capturedOf(n.res)
	if err != nil {
		return err
	}
	n.captures = capturesWith(nil, c)
	n.life, n.limits, n.validity = l.begin(0), made.Limits, made.Validity(l.ctl)
	n.retry = make(chan struct{}, 1)
	if n.levels = n.model != nil && n.cfg.Level != nil && n.cfg.view == nil; n.levels {
		n.seen = n.model.actives()
	}
	if n.faults, err = fault.New(n.clk, faultSeed(n.cfg.Seed, n.index)); err != nil {
		return err
	}
	if n.cert, err = https.Certificate(clk.Now()); err != nil {
		return err
	}
	if err = n.bindSurfaces(); err != nil {
		return err
	}
	if n.admin, err = n.openAdmin(); err != nil {
		return &ListenError{AdminListener, err}
	}
	n.validity.Exposure = operator.Exposed(n.admin.Addr())
	return nil
}

// bindSurfaces binds the sockets of the surfaces the node serves: its Redfish one and, for a platform that serves IPMI, or
// a node whose BMC is emulated and has an address for it, its IPMI one.
func (n *Node) bindSurfaces() (err error) {
	if n.redfish, err = listen("tcp", n.cfg.RedfishAddr); err != nil {
		return &ListenError{Listener: RedfishListener}
	}
	if wantsIPMI(n.res, n.cfg) {
		pc, err := boundPackets(n.cfg.IPMIAddr)
		if err != nil {
			return &ListenError{Listener: IPMIListener}
		}
		n.ipmi, n.unserved = packets{pc}, surf.New(n.clk, platform.Surface{}, nil, nil)
		_ = n.unserved.Set(surf.Crashed, 0) // which is a state to set
	}
	return nil
}

// wantsIPMI says whether a node of the start r and cfg listens for IPMI.
func wantsIPMI(r *admission.Resolved, cfg Config) bool {
	return servesIPMI(r) || cfg.Emulate != nil && cfg.IPMIAddr != ""
}

// lifeSeed is the seed of the node's life number: its own for each node and life, so no two hand out one session's token.
func (n *Node) lifeSeed(number int) []byte {
	return framing.Seed(n.cfg.Seed, "node", strconv.Itoa(n.index), strconv.Itoa(number))
}

// treesOf is the capture of r under the identity of cfg's node, which is the captured one unless the node has its own, and as
// the node serves it: with the values given at the platform's places over that, which places are.
func treesOf(r *admission.Resolved, cfg Config) (own, served *recorded.Tree, places *placement.Placement, err error) {
	var declared platform.Placement
	if pl := r.Platform(); pl != nil {
		declared = pl.Placement
	}
	if places, err = placement.New(declared, cfg.Place); err != nil {
		return nil, nil, nil, err
	}
	if len(cfg.Place) > 0 && cfg.Emulate != nil {
		return nil, nil, nil, ErrPlaced
	}
	if own = cfg.view; own == nil {
		own = recorded.New(r.Store())
	}
	return own, places.Under(own), places, nil
}

// faultSeed is the seed a node's fault draws take from the node's seed, its own for each node.
func faultSeed(seed []byte, index int) []byte {
	return framing.Seed(seed, "faults", strconv.Itoa(index))
}

// Close releases a node that will not be served, one that New could not finish among them.
func (n *Node) Close() {
	n.sched.stop()
	if n.edges != nil {
		n.edges.Close()
	}
	if n.admin != nil {
		n.admin.Close()
	}
	for _, ln := range []net.Listener{n.redfish, n.ipmi} {
		if ln != nil {
			ln.Close()
		}
	}
	if mo := n.modelNow(); mo != nil {
		mo.m.Stop()
	}
	n.closeHost()
	n.closeHMC()
	n.bmc.Close()
}

func (n *Node) log(format string, a ...any) {
	if n.cfg.Log != nil {
		fmt.Fprintf(n.cfg.Log, "node %d: "+format+"\n", append([]any{n.index}, a...)...)
	}
}

// BoundTo is the pointers of the resource at path that the node's binding writes, with or without the path's one trailing
// slash; none for a node that replays.
func (n *Node) BoundTo(path string) []string {
	mo := n.modelNow()
	if mo == nil {
		return nil
	}
	path = strings.TrimSuffix(path, "/")
	var out []string
	for _, row := range mo.b.Rows {
		if row.Path == path {
			out = append(out, row.Pointer)
		}
	}
	return out
}

// RedfishAddr is where the node's Redfish listener is bound, whether its BMC is simulated or emulated.
func (n *Node) RedfishAddr() net.Addr { return n.redfish.Addr() }

// AdminAddr is where the operator listener is bound.
func (n *Node) AdminAddr() net.Addr { return n.admin.Addr() }

// AdminReady says how to reach the operator API, with its token if nobody gave one.
func (n *Node) AdminReady() endpoint.Ready { return n.admin.Ready() }

// modelNow is the model the node runs now, nil for a replay: a level change replaces it.
func (n *Node) modelNow() *model {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.model
}

// treeNow is the capture the node serves now, as it serves it.
func (n *Node) treeNow() *recorded.Tree {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.tree
}

// Capture is the capture the node's start resolved at its level now.
func (n *Node) Capture() *importer.Store {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.res.Store()
}

// Served are the roost's sanitized captures the node has served, by name and digest, in the order it first served each.
func (n *Node) Served() []bodies.Captured {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.captures)
}

// capturedOf is the sanitized capture res serves, by name and digest; none where it serves none. A capture the node has
// served keeps the digest it was first taken with, so each is hashed once in the node's life, and never holding the
// node's lock.
func (n *Node) capturedOf(res *admission.Resolved) (bodies.Captured, error) {
	c := bodies.Captured{Name: res.Sanitized()}
	if c.Name == "" {
		return c, nil
	}
	for _, held := range n.Served() {
		if held.Name == c.Name {
			return held, nil
		}
	}
	var err error
	c.Digest, err = res.SanitizedDigest()
	return c, err
}

// capturesWith is held with c added, unless it is none or held holds it already.
func capturesWith(held []bodies.Captured, c bodies.Captured) []bodies.Captured {
	if c.Name == "" || slices.Contains(held, c) {
		return held
	}
	return append(slices.Clone(held), c)
}
