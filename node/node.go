// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sineferro/tyto/admission"
	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/capability"
	"github.com/sineferro/tyto/controller/pins"
	"github.com/sineferro/tyto/ingest/generate"
	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/ingest/recorded"
	"github.com/sineferro/tyto/internal/identity"
	rf "github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/internal/testca"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/fw"
	"github.com/sineferro/tyto/machine/null"
	"github.com/sineferro/tyto/machine/vm"
	"github.com/sineferro/tyto/operator"
	"github.com/sineferro/tyto/platform"
	"github.com/sineferro/tyto/platform/answerer"
	"github.com/sineferro/tyto/platform/profile"
	"github.com/sineferro/tyto/view/fault"
	"github.com/sineferro/tyto/view/https"
	surf "github.com/sineferro/tyto/view/life"
)

// Config is one node's settings.
type Config struct {
	RedfishAddr string // host:port
	AdminAddr   string // host:port, or unix:<path>
	IPMIAddr    string // host:port, over UDP; read only where the platform serves IPMI over LAN at one of its levels
	AdminToken  string
	Seed        []byte // every draw of the node derives from it; empty draws one for the node, which status reports
	Accounts    []controller.Account
	Generated   bool           // Accounts is the one account serve generated for want of any given
	TestCA      *testca.CA     // the test CA the node's attested parts sign with; nil serves their evidence as captured
	Index       int            // the node's number among its replicas, from 1; 0 is a lone node's 1
	Log         io.Writer      // where the node writes its crash markers; nil for nowhere
	view        recorded.Store // the capture under the node's own identity; nil serves it as captured
	// Undelayed answers a query at once where the family answers it after a delay: compare holds the node's time still,
	// on which the delay would never pass.
	Undelayed bool
	// Level resolves a bundle of the node's platform tree, for the operator's act that moves the node to it: the start
	// of that bundle, admission.ErrNoBundle for one the tree lacks. A node without it has no such act. It is called with the
	// node's acts held off, once a call.
	Level func(bundle string) (*admission.Resolved, error)

	// RoostDigest and RoostRevision name the roost the node was started from, as status reports them; empty for none.
	RoostDigest, RoostRevision string

	// Host runs the host of the computer the BMC powers as a virtual machine, which only a modelled node whose BMC
	// powers a computer that has a host can; nil leaves it to the timers, and nothing of a VM is touched.
	Host *HostVM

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
	ErrConfig = errors.New("node: a setting is missing or too short")
	ErrListen = errors.New("node: cannot listen on an address")
	ErrAddr   = errors.New("node: an address is empty")
	ErrTestCA = errors.New("node: a test CA for a node that attests nothing")
)

// Node is one node, listening once New returns. Serve must be called to serve it and release its listeners.
//
// A node is supervised: a panic in any of its units is recovered at its boundary, listed in its run validity's
// failures under a crash marker its log names too, and ends the node's life. A node that models a machine then starts
// again as after a reset of its controllers, not a loss of their power: each keeps its durable state (its configuration
// store, lockdown, accounts and metric report entries) and loses its sessions and its request log. A replay starts
// again as after an AC restore, keeping nothing. Either way the node's listeners, certificate, clock, identity, operator
// overrides and run validity carry on.
type Node struct {
	// Who waits for more than one of a node's locks takes them in the order levelmu, opmu, mu. Its fields stand by their guard.

	// Set before the node serves, and fixed from then on.
	redfish, admin net.Listener
	ipmi           net.Listener  // nil for a platform that serves no IPMI over LAN
	unserved       *surf.Surface // what the IPMI socket suits at a level that serves none
	cert           tls.Certificate
	token          string
	clk            *clock.Scaled
	cfg            Config
	index          int
	faults         *fault.Table       // kept across lives, as the operator set them
	pins           *pins.Pins         // operator state: a restart keeps them
	ledger         *controller.Ledger // the firmware updates the controllers took, and the images expected
	vm             vm.Host            // the virtual machine that runs the host, nil for none
	hostDisks      int                // the drives the VM was given
	bmc            bmc                // how the node drives the controller that answers as its BMC
	behind         *emulatedBMC       // the emulated controller behind it, nil for none
	att            attestation        // what the controllers attest with, and the symptoms the operator armed
	sched          *schedule          // operator state: a restart keeps it, and a snapshot does not hold it
	levels         bool               // the node levels itself: modelled, with a tree to move in
	retry          chan struct{}      // wakes the watch of the node's firmware after a restart
	levelled       *sync.Cond         // on mu: signalled as a move or a restore begins to drain, and as it ends

	// Safe for use without a lock of the node's.
	refusedExpands atomic.Int64  // expands refused at the node's own bounds
	solLost        atomic.Uint64 // the characters that serial over LAN lost
	firing         atomic.Int32  // the schedule's firings an advance makes, whose acts the advance settles
	apiOnce        sync.Once
	api            http.Handler

	// opmu serialises the operator's acts, calls, snapshots and restores, and each restart. levelmu serialises the level
	// moves and restores, which hold opmu only to take the state.
	opmu, levelmu sync.Mutex

	// Guarded by mu; those of the node's level are written by a move with opmu held too, so that either reads them.
	mu       sync.Mutex
	res      *admission.Resolved
	tree     *recorded.Tree
	limits   https.Limits
	validity operator.Validity
	captures []operator.Captured // the roost's sanitized captures the node has served, in the order served
	model    *model              // nil for a replay
	// dark is by controller id: the map is replaced whole, and only the desync states it points to change in place,
	// under the operator lock.
	dark     map[string]darkState
	life     *life
	gates    []*gate // its sockets', while the node serves
	failures []operator.Failure
	crashes  int
	timeout  time.Duration         // the operator's session timeout override; 0 for none
	carried  []operator.Unmodelled // the unmodelled writes of the lives before this one
	unlisted int                   // and those that found no room
	// dropped and ipmiDropped are the entries of each request log that the controllers of the lives before this one gave way.
	dropped, ipmiDropped int
	// seen is the active firmware versions the node last took into account, and held the status row of those that its bundle
	// does not state, nil for none; both are set under levelmu too, by a move or a self-levelling.
	seen map[fw.Slot]string
	held *operator.Unvalidated
	// drains says a move or a restore waits for the requests under way.
	drains bool
	served context.Context // Serve's: a node it has ended moves no more
}

// answeredRelays are the relays of r that a controller of the capture answered, in id order: the others are dark and no
// controller serves them.
func answeredRelays(r *admission.Resolved) []admission.Relay {
	return slices.DeleteFunc(slices.Clone(r.Relays()), func(x admission.Relay) bool { return !x.Answered })
}

// life is one run of a node's controllers, from its start or its last restart to its end, which ends its context.
type life struct {
	ctl     *controller.Sim
	relays  map[answerer.ID]*relay          // a modelled node's way to each relayed controller it serves
	surface *surf.Surface                   // the life of the Redfish service the BMC serves, nil where its set states none
	ipmi    *ipmiLife                       // the IPMI over LAN it serves, nil for none
	loads   func(path string) *surf.Surface // the load ladder of the relayed controller that owns a path, nil for none
	// pending are the controllers whose load drew a recovery, at most once each, which the life's recoveries restart;
	// recovering is signalled as one is added.
	pmu        sync.Mutex
	pending    map[answerer.ID]bool
	recovering chan struct{}
	number     int // 0 for the first
	ctx        context.Context
	end        context.CancelFunc
	crashed    bool
	left       bool          // the node moved to another level, which made the life that serves it next
	serving    bool          // the node's accept loop took the life to serve
	stopped    chan struct{} // closed when the life has stopped serving
	door       *barrier      // every request of the life passes it
}

// newLife is a life of node index with no controllers yet. What its controllers do before it begins may crash it.
func newLife(index int) *life {
	l := &life{relays: map[answerer.ID]*relay{}, pending: map[answerer.ID]bool{}, recovering: make(chan struct{}, 1),
		stopped: make(chan struct{}), door: &barrier{index: index}}
	l.ctx, l.end = context.WithCancel(context.Background())
	return l
}

func (l *life) begin(number int) *life {
	l.number = number
	for _, sim := range l.controllers() {
		sim.Follow(l.ctx)
	}
	return l
}

// errRestart is a node that could not start its next life: it serves no more, and the others carry on.
var errRestart = errors.New("node: a node could not restart")

// maxFailures bounds the failures a node lists; the log names every crash.
const maxFailures = 64

// MinToken is the fewest bytes the operator API's token may hold.
const MinToken = 16

// New builds the node of a start resolved and binds its listeners.
func New(r *admission.Resolved, cfg Config, clk clock.Clock) (*Node, error) {
	if len(cfg.AdminToken) < MinToken || !made(r) {
		return nil, ErrConfig
	}
	if cfg.RedfishAddr == "" || cfg.AdminAddr == "" || cfg.IPMIAddr == "" && servesIPMI(r) {
		return nil, ErrAddr
	}
	n, err := start(r, cfg, clk)
	if err != nil {
		return nil, err
	}
	if err := n.open(clk); err != nil {
		n.Close()
		return nil, err
	}
	return n, nil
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
	if err := started(); err != nil {
		return nil, err
	}
	if len(cfg.Seed) == 0 {
		cfg.Seed = make([]byte, drawnSeed)
		if _, err := rand.Read(cfg.Seed); err != nil {
			return nil, ErrConfig
		}
	}
	n := &Node{clk: clock.NewScaled(clk), token: cfg.AdminToken, cfg: cfg, res: r, index: max(cfg.Index, 1), tree: treeOf(r, cfg),
		ledger: controller.NewLedger()}
	n.bmc = &simBMC{n}
	n.att = attestation{ca: cfg.TestCA, node: max(cfg.Index, 1), armed: capability.NewArmed()}
	n.pins = pins.NewPins(n.clk.Now)
	n.sched = newSchedule(n)
	if r.Platform() != nil {
		var err error
		if n.model, err = modelOf(r, n.tree, n.clk, n.index, cfg.Seed, n.ledger, n.att); err != nil {
			return nil, err
		}
		n.att.start = n.model.att.start
	}
	if cfg.TestCA != nil && !n.attestsAny() {
		n.Close()
		return nil, ErrTestCA
	}
	return n, nil
}

// bind composes the node's first life and binds its listeners.
func (n *Node) bind(clk clock.Clock) error {
	l, lim, v, err := n.compose(n.res, n.tree, n.model, 0)
	if err != nil {
		return err
	}
	c, err := n.capturedOf(n.res)
	if err != nil {
		return err
	}
	n.captures = capturesWith(nil, c)
	n.life, n.limits, n.validity = l.begin(0), lim, v
	n.levelled, n.retry = sync.NewCond(&n.mu), make(chan struct{}, 1)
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
	if n.admin, err = listenAdmin(n.cfg.AdminAddr); err != nil {
		return ErrListen
	}
	n.validity.Exposure = operator.Exposed(n.admin.Addr())
	return nil
}

// bindSurfaces binds the sockets of the surfaces the node serves: its Redfish one and, for a platform that serves IPMI, or
// a node whose BMC is emulated and has an address for it, its IPMI one.
func (n *Node) bindSurfaces() (err error) {
	if n.redfish, err = bindRedfish(n.cfg.RedfishAddr); err != nil {
		return ErrListen
	}
	if wantsIPMI(n.res, n.cfg) {
		pc, err := boundPackets(n.cfg.IPMIAddr)
		if err != nil {
			return ErrListen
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

// compose builds the controllers of the node's life number, of the start res, its capture as t serves it, and its model
// mo. A seed it is given is its own for each node and life, so no two hand out one session's token.
func (n *Node) compose(res *admission.Resolved, t *recorded.Tree, mo *model, number int) (*life, https.Limits,
	operator.Validity, error) {
	cfg := n.cfg
	cfg.Seed = n.lifeSeed(number)
	return compose(res, cfg, t, mo, n.clk, &n.refusedExpands, t.Pins(n.pins), n)
}

// lifeSeed is the seed of the node's life number, or none where the node has none.
func (n *Node) lifeSeed(number int) []byte {
	if len(n.cfg.Seed) == 0 {
		return nil
	}
	h := hmac.New(sha256.New, n.cfg.Seed)
	h.Write(identity.Message("node", strconv.Itoa(n.index), strconv.Itoa(number)))
	return h.Sum(nil)
}

// treeOf is the capture of r as cfg's node serves it: with the node's own identity where it has one.
func treeOf(r *admission.Resolved, cfg Config) *recorded.Tree {
	var s recorded.Store = r.Store()
	if cfg.view != nil {
		s = cfg.view
	}
	return recorded.New(s)
}

// faultSeed is the seed a node's fault draws take from the node's seed, its own for each node.
func faultSeed(seed []byte, index int) []byte { return seedOf(seed, "faults", strconv.Itoa(index)) }

// seedOf is the seed for the draws named by words, taken from the node's seed.
func seedOf(seed []byte, words ...string) []byte {
	h := hmac.New(sha256.New, seed)
	h.Write(identity.Message(words...))
	return h.Sum(nil)
}

// Close releases a node that will not be served, one that New could not finish among them.
func (n *Node) Close() {
	n.sched.stop()
	for _, ln := range []net.Listener{n.redfish, n.ipmi, n.admin} {
		if ln != nil {
			ln.Close()
		}
	}
	if mo := n.modelNow(); mo != nil {
		mo.m.Stop()
	}
	n.closeHost()
	n.closeHMC()
	n.bmc.close()
}

// compose builds the node's controllers from t, one per answering controller of the capture, each on its profile: the
// BMC's, which answers on the listener and keeps its clients' sessions, and each relayed controller's behind its own
// relay where the capture holds its answers. All answer through pins. On n's model they write through its binding from
// its machine, the BMC judges writes, and each relay opens as its join's readiness says, watched by n.
func compose(res *admission.Resolved, cfg Config, t *recorded.Tree, mo *model, clk clock.Clock, refused *atomic.Int64,
	pins controller.Pins, n *Node) (*life, https.Limits, operator.Validity, error) {
	rep := res.Report()
	v := operator.Validity{Mode: operator.Mode{Run: operator.RunReplay}, Unknown: rep.Unknown}
	for _, w := range rep.Warnings {
		v.Warnings = append(v.Warnings, w.String())
	}
	table, sel := res.Table(), res.Profile()
	served, p := sel.Family, sel.Profile
	if sel.Why != "" {
		v.Unvalidated = []operator.Unvalidated{{Controller: "bmc", Key: sel.Key, Why: sel.Why}}
	}
	answered := answeredRelays(res)
	forms := map[answerer.ID]recorded.NotReady{}
	for _, r := range res.Relays() {
		forms[answerer.ID(r.ID)] = recorded.NotReady{Body: []byte(r.Profile.NotReady.V), Match: r.Profile.NotReadyMatch.V}
	}
	own := t.Source(answerer.BMC)
	p, unauthorised := generate.Learn(p, own, t.Store().Probes())
	p.Queries.Expand = reached(p.Queries.Expand, t.Reader(answerer.BMC, forms))
	p.Relays = maps.Clone(p.Relays)
	for id, r := range p.Relays {
		r.Queries.Expand = reached(r.Queries.Expand, t.Reader(answerer.ID(id), forms))
		p.Relays[id] = r
	}
	sourced := []profile.Sourced{{Name: "served on family", Value: served, From: profile.From(table.Origins[served])},
		{Name: "uncaptured slash form", Value: "answers as the captured form", From: profile.Provisional}}
	lim := https.Limits{Conns: p.Listener.Conns.V, Guard: p.Listener.Guard.V}
	if lim.Conns < 0 || lim.Guard < 0 {
		return nil, https.Limits{}, v, admission.Refuse(admission.KindLimits, nil)
	}
	v.Uncalibrated = uncalibrated(p)
	var (
		m       machine.Machine
		binding controller.Binding
		reps    map[answerer.ID]*controller.Reports
		err     error
	)
	if mo != nil {
		v.Mode.Run = operator.RunModelled
		m = mo.m
		if reps, err = mo.reports(t, answered, clk); err != nil {
			return nil, https.Limits{}, v, err
		}
		binding = mo.binding(t, p, reps)
		sourced = append(sourced, mo.sourced()...)
	} else {
		m = null.New(clk)
		binding = controller.Binding{ETag: func(path string) profile.ETag {
			return generate.Bodies(p, string(t.Owner(path))).ETag.V
		}}
	}

	slots := controller.NewTokens(expandSlots, clock.Real(), expandWait)
	reads := func(c answerer.ID, q profile.Queries) controller.Option {
		if cfg.Undelayed {
			q.AllAfter = profile.Value[time.Duration]{}
		}
		return controller.WithQueries(controller.Reads{Queries: q, From: t.Reader(c, forms),
			Bounds: rf.Bounds{Bodies: expandBodies, Bytes: expandBytes}, Bounded: func() { refused.Add(1) },
			Expanding: slots})
	}
	scope := profile.Scope{Modelled: mo != nil, IPMI: mo.ipmi() != nil}
	for _, r := range answered {
		scope.Relays = append(scope.Relays, r.ID)
	}
	devices, deviceRows, err := mo.ipmiDevices(own)
	if err != nil {
		return nil, https.Limits{}, v, err
	}
	if set := mo.ipmi(); set != nil {
		p.IPMI.Device.V = claimed(p.IPMI.Device.V, set)
	}
	rows := p.Sourced(scope)
	if _, ok := own.Example(profile.Page); ok || !paged(p.Errors) {
		rows = slices.DeleteFunc(rows, func(s profile.Sourced) bool { return s.Name == "not-found page" })
	}
	for _, f := range []profile.Form{profile.Page, profile.Empty, profile.Redfish} {
		if _, ok := own.Example(f); ok {
			rows = slices.DeleteFunc(rows, func(s profile.Sourced) bool { return s.Name == f.String()+" error head" })
		}
		for _, ar := range answered {
			if _, ok := t.Source(answerer.ID(ar.ID)).Example(f); ok {
				rows = slices.DeleteFunc(rows, func(s profile.Sourced) bool {
					return s.Controller == ar.ID && s.Name == "relayed "+f.String()+" error head"
				})
			}
		}
	}
	sourced = append(sourced, rows...)
	sdr, err := mo.ipmiRecords()
	if err != nil {
		return nil, https.Limits{}, v, err
	}
	if i := mo.ipmi(); i != nil {
		sourced = append(sourced, slices.Concat(channelRows(i.Channel), chassisRows(i, &mo.pl.Hardware), sensorRows(sdr),
			deviceRows)...)
		if i.SOL != nil {
			sourced = append(sourced, solRows(i.SOL, consoleOf(mo.pl, string(answerer.BMC), i), solSettings(i.SOL))...)
		}
	}
	chassis, err := mo.ipmiChassis(p.IPMI)
	if err != nil {
		return nil, https.Limits{}, v, err
	}
	sensors, err := mo.ipmiSensors(sdr)
	if err != nil {
		return nil, https.Limits{}, v, err
	}
	oem, err := mo.ipmiOEM(p.IPMI)
	if err != nil {
		return nil, https.Limits{}, v, err
	}
	pinned := controller.WithPins(pins, res.Pinned())
	opts := []controller.Option{reads(answerer.BMC, p.Queries), controller.WithBinding(binding),
		controller.WithTagSeed(seedOf(cfg.Seed, "etag", string(answerer.BMC))),
		controller.WithSessions(controller.Sessions{Seed: cfg.Seed, Accounts: cfg.Accounts, Profile: p.Sessions,
			UnauthorizedPath: unauthorised, IPMI: mo != nil && mo.pl.ServesIPMI(string(answerer.BMC)), LAN: mo.lanSwitch(),
			SplitUsers: res.SplitUsers(), Levels: ipmiLevels(p.IPMI), Channel: mo.ipmiChannel(p.IPMI),
			Chassis: chassis, Sensors: sensors, Devices: devices, LANParameters: mo.ipmiLAN(), Locks: p.IPMI.Lockout.V,
			BadPasswords: p.IPMI.BadPasswords.V, Suites: suiteIDs(p.IPMI),
			SEL: mo.ipmiSEL(), SOL: mo.sol(), OEM: oem, Revision: p.IPMI.Versions()}),
		pinned}
	l := newLife(max(cfg.Index, 1))
	clk = clock.Guarded(clk, n.guard(l, "surface")) // the controllers guard their own
	held := map[answerer.ID][]string{}
	for _, r := range t.Store().Resources() {
		held[t.Owner(r.Path)] = append(held[t.Owner(r.Path)], r.Path)
	}
	if mo != nil {
		w, rows, err := mo.writes(own, held[answerer.BMC], p)
		if err != nil {
			return nil, https.Limits{}, v, err
		}
		opts = append(opts, controller.WithReports(reps[answerer.BMC]), controller.WithGuard(n.guard(l, string(answerer.BMC))),
			controller.WithBootTime(string(answerer.BMC), mo.bootTime(answerer.BMC)), mo.image(answerer.BMC), w,
			controller.WithACCycle(n.cycle), controller.WithClockOf(mo.computer))
		sourced = append(sourced, rows...)
	}
	relayed := map[answerer.ID]*relay{}
	for _, ar := range answered {
		id, rl := answerer.ID(ar.ID), p.Relays[ar.ID]
		relayOpts := []controller.Option{reads(id, rl.Queries), pinned, controller.WithBinding(binding)}
		r := &relay{n: n, id: id, skew: rl.Skew.V, queries: rl.Queries, view: mo.viewFor(id)}
		if mo != nil {
			relayOpts = append(relayOpts, controller.WithBootTime(string(id), mo.bootTime(id)), controller.WithReports(reps[id]),
				mo.image(id), controller.WithClockOf(mo.computer))
			w, rows, err := mo.relayWrites(id, t.Source(id), held[id], p)
			if err != nil {
				return nil, https.Limits{}, v, err
			}
			relayOpts = append(relayOpts, w...)
			sourced = append(sourced, rows...)
			if mo.host.Complete != "" && ar.Readiness == platform.HostBootComplete {
				r.host, r.ready = mo.computer, mo.host.Complete
			}
			r.rep, r.notReady = reps[id], forms[id].Body
			if ld := l.ladder(mo.ladder(id), cfg.Seed, id); ld != nil {
				r.load = surf.New(clk, platform.Surface{}, nil, ld)
				relayOpts = append(relayOpts, controller.WithRebooted(r.load.Rebooted))
			}
		}
		// Each build is the controller composed again after a panic: its lives go on under a seed of their own.
		var builds atomic.Int64
		build := func() (*controller.Sim, error) {
			seed := seedOf(cfg.Seed, "etag", string(id), strconv.FormatInt(builds.Add(1)-1, 10))
			var (
				rc  *controller.Sim
				err error
			)
			guard := func(f func()) {
				defer caught(func() { r.crashed(rc) })
				f()
			}
			rc, err = controller.New(t.Source(id), rl.Errors, mo.machineFor(id, m), clk,
				append(slices.Clip(relayOpts), controller.WithTagSeed(seed), controller.WithGuard(guard))...)
			return rc, mo.built(err)
		}
		if r.rc, err = build(); err != nil {
			return nil, https.Limits{}, v, err
		}
		if n != nil && n.emulatedOf(id) != nil {
			r.load = nil // the firmware bears its own load
		}
		if mo != nil {
			r.rebuild = build
			l.relays[id] = r
		}
		relayed[id] = r
	}
	opts = append(opts, controller.WithRelays(func(path string) controller.Relayer {
		if r, ok := relayed[t.Owner(path)]; ok {
			if n != nil {
				if e := n.emulatedOf(r.id); e != nil {
					return emulatedRelay{r, e}
				}
			}
			return r
		}
		return nil
	}))
	l.loads = func(path string) *surf.Surface {
		if r, ok := relayed[t.Owner(path)]; ok {
			return r.load
		}
		return nil
	}
	if res.Pinned() {
		sourced = append(sourced, profile.Sourced{Name: "pinned write answer", Value: "204 with no body",
			From: profile.Provisional})
	}
	if cfg.Generated {
		sourced = append(sourced, profile.Sourced{Name: "accounts", Value: "1 generated Administrator", From: "generated"})
	}
	for _, s := range sourced {
		v.Source = append(v.Source, operator.Sourced{Controller: cmp.Or(s.Controller, string(answerer.BMC)), Name: s.Name,
			Value: s.Value, From: string(s.From)})
	}
	declared := t.Store().Defects()
	for _, at := range slices.Sorted(maps.Keys(declared)) {
		path, _, _ := strings.Cut(at, "?")
		v.Source = append(v.Source, operator.Sourced{Controller: string(t.Owner(path)), Name: "captured defect",
			Value: at + " " + string(declared[at]), From: "capture"})
	}
	l.surface = surfaceOf(mo, clk, mo.freeze(clk, reps, l.controllers), l.ladder(mo.ladder(answerer.BMC), cfg.Seed, answerer.BMC))
	if l.surface != nil {
		// The service holds the sessions in memory, so they go with a process that does not exit cleanly.
		l.surface.OnLoss(func(lost int) { l.ctl.EndSessions(lost) })
	}
	if l.ipmi, err = n.ipmiOf(l, mo, p.IPMI, sdr, cfg.Seed, clk); err != nil {
		return nil, https.Limits{}, v, err
	}
	if len(l.surfaces()) > 0 {
		opts = append(opts, controller.WithRebooted(func(by string) { n.rebooted(l, by) }))
	}
	if l.ctl, err = controller.New(own, p.Errors, mo.machineFor(answerer.BMC, m), clk, opts...); err != nil {
		return nil, https.Limits{}, v, mo.built(err)
	}
	if i := mo.ipmi(); i != nil {
		v.Source = append(v.Source, bootRow(i.Boot, l.ctl.BootFlags()))
		v.Source = append(v.Source, lanRows(l.ctl.LANPlaced())...)
		v.Source = append(v.Source, mo.selRows(l.ctl)...)
	}
	for _, r := range l.relays {
		r.bmc = l.ctl
	}
	if h := l.ctl.SensorHook(); h != nil {
		mo.m.Hook(sensorHook, h)
	}
	return l, lim, v, nil
}

// built is err, the failure of a controller to build, as a refusal where it is a family with no form for a write.
func (mo *model) built(err error) error {
	if errors.Is(err, controller.ErrWrites) {
		return admission.Refuse(admission.KindWrites, err)
	}
	if l, ok := errors.AsType[*controller.LANError](err); ok {
		return modelRefused(stepIPMI, &ParameterError{mo.pl.Sets[string(answerer.BMC)].ID, l})
	}
	if c, ok := errors.AsType[*controller.OEMError](err); ok {
		return mo.oemRefused(c)
	}
	if slices.ContainsFunc([]error{controller.ErrLAN, controller.ErrChassis, controller.ErrIdentifyPlace,
		controller.ErrIdentifyValue, controller.ErrBootStore, controller.ErrClockPlace,
		controller.ErrNTPPlace}, func(refusal error) bool {
		return errors.Is(err, refusal)
	}) {
		return modelRefused(stepIPMI, err)
	}
	return err
}

// paged says whether errs answers any path not found with the not-found page.
func paged(errs profile.Errors) bool {
	return errs.NotFound.V == profile.Page || slices.ContainsFunc(slices.Collect(maps.Values(errs.Members)),
		func(f profile.Value[profile.Form]) bool { return f.V == profile.Page })
}

// listenAdmin binds a TCP address or, given unix:<path>, a socket only its owner may open.
func listenAdmin(addr string) (net.Listener, error) {
	path, ok := strings.CutPrefix(addr, "unix:")
	if !ok {
		return listen("tcp", addr)
	}
	if path == "" {
		return nil, ErrListen
	}
	if strings.HasPrefix(path, "@") {
		return nil, ErrListen // an abstract socket has no file and no mode, so any local user may connect to it
	}
	return listenSocket(path)
}

// backend is the node as the operator API reads and acts on it.
func (n *Node) backend() operator.Backend {
	b := operator.Backend{Validity: n.Validity, Seed: hex.EncodeToString(n.cfg.Seed), Requests: readable(n.requests),
		RedfishLog:  readable(n.redfishLog),
		RoostDigest: n.cfg.RoostDigest, RoostRevision: n.cfg.RoostRevision, Captures: n.Served,
		Clock: acted{n.clk, &n.opmu, n.sched, n}, SessionTimeout: n.setTimeout,
		Faults: faultTable{n.faults, n.ipmi != nil}, Pin: n.pin, Unpin: n.unpin, Schedule: n.sched,
		ReadGuard: readGuard}
	if n.ipmi != nil {
		b.IPMILog = readable(n.ipmiLog)
	}
	if n.model != nil {
		b.Attestation = attests{n}
		b.Power, b.Machine, b.Changes, b.Clocks = n.computerPower, n.machineState, n.machineChanges, n.controllerClocks
	}
	if n.model != nil {
		b.Act, b.Controller, b.Snapshot, b.Restore, b.Log = n.act, n.call, n.snapshot, n.restore, n.appendLog
		b.ApplyFails = n.applyFails
		b.Console = n.console
		b.Desync = desyncs{n}
		b.Surfaces = surfaces{n}
		b.Updates = updates{n}
		b.RestoreBytes = machine.MaxSnapshot + maxDurable
		if n.cfg.Level != nil && n.cfg.view == nil {
			b.Level = n.level
		}
		if n.behind != nil {
			refuseSimulatedHMC(&b)
		}
		n.bmc.refuse(&b) // after the one behind it, so that the BMC's word wins
	}
	return b
}

// acted is the node clock as the operator drives it: an advance waits for the operator's other acts, so that none
// steps the clock between a level's taking of the machine's state and its new machine's taking it up.
//
// An advance past the due instant of an entry of the schedule is made in steps, each ending at the next instant an entry
// falls due, where it lets go of the operator's lock and fires what is due, waiting for what another goroutine's firing
// makes of it: so the act sees the clock at its entry's instant, what it starts counts from there, and the advance
// answers once every entry it brought due has answered. With nothing due in the advance it is one step.
type acted struct {
	*clock.Scaled
	opmu  *sync.Mutex
	sched *schedule
	n     *Node
}

// Advance answers once the node has taken into account the firmware the advance made active, as an act does.
func (c acted) Advance(d time.Duration) error {
	if err := c.n.hostTime(); err != nil {
		return err
	}
	before := c.n.activesNow()
	err := c.advance(d)
	if !maps.Equal(before, c.n.activesNow()) {
		c.n.settle()
	}
	return err
}

// SetScale is refused for a node whose host the guest's RTC runs.
func (c acted) SetScale(f float64) error {
	if err := c.n.hostTime(); err != nil {
		return err
	}
	return c.Scaled.SetScale(f)
}

func (c acted) advance(d time.Duration) error {
	for {
		step := d
		now := c.Now()
		// One past the last instant is refused whole, by a single step, before it moves the clock or fires an entry.
		if due, ok := c.sched.after(now); ok && !now.Add(d).After(clock.Last) {
			step = min(d, due.Sub(now))
		}
		err := c.step(step)
		// Outside the operator's lock: the socket follows the surface by itself, and a move needs that lock.
		c.n.suitNow()
		// Fired on a refused step too: the base clock may have reached an entry while the step waited.
		c.n.firing.Add(1)
		c.sched.drain()
		c.n.firing.Add(-1)
		if err != nil {
			return err
		}
		if d -= step; d <= 0 {
			return nil
		}
	}
}

func (c acted) step(d time.Duration) error {
	c.sched.advancing.Add(1)
	defer c.sched.advancing.Add(-1)
	c.opmu.Lock()
	defer c.opmu.Unlock()
	return c.Scaled.Advance(d)
}

// Serve serves until ctx ends, then closes every listener.
func (n *Node) Serve(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer n.closeHost() // after the machine has stopped, and with no lock held
	defer n.bmc.close()
	defer n.closeHMC()
	if n.model != nil {
		defer n.stop()
	}
	defer n.sched.stop()
	gates := n.newGates()
	n.mu.Lock()
	n.gates = gates
	n.mu.Unlock()
	n.opmu.Lock()
	n.bmc.begin()
	if n.behind != nil {
		n.behind.begin()
	}
	n.opmu.Unlock()
	n.suitNow() // the port of a level that serves no IPMI refuses from the start
	crashPoint(n.index, "sockets-made")
	admin := adminServer(n.handler())
	var (
		wg       sync.WaitGroup
		adminErr error
	)
	wg.Go(func() {
		defer cancel()
		if err := admin.Serve(capped(n.admin, maxAdmin)); !errors.Is(err, http.ErrServerClosed) {
			adminErr = err
		}
	})
	if n.levels {
		n.mu.Lock()
		n.served = ctx
		n.mu.Unlock()
		wg.Go(func() { n.watch(ctx) })
	}
	rfErr := n.lives(ctx, gates)
	cancel()
	closeErr := admin.Close()
	for _, g := range gates {
		g.close()
	}
	wg.Wait()
	return errors.Join(rfErr, adminErr, closeErr)
}

// newGates are the gates of the node's own sockets, made before the operator can act so that an act that changes a surface
// finds the socket to wait for: the Redfish one first.
func (n *Node) newGates() []*gate {
	redfish, ipmiOf := n.bmc.surfaces()
	g := newGate(n.redfish, n.index, redfish, func() {
		n.log("%s: the Redfish port could not be listened on again", n.failedAs(operator.KindListen, "redfish"))
	}, func() {
		n.log("the Redfish port could not be kept: a crashed surface takes each connection and resets it")
	})
	gates := []*gate{g}
	if n.ipmi != nil {
		gates = append(gates, packetGate(n.ipmi, n.index, ipmiOf, func() {
			n.log("%s: the IPMI port could not be listened on again", n.failedAs(operator.KindListen, ipmiSurface))
		}, func() {
			n.log("the IPMI port could not be kept: a crashed surface drops each datagram")
		}))
	}
	return gates
}

// stop stops the node's machine once no act of the operator is under way: a level under way makes the machine stopped.
func (n *Node) stop() {
	crashPoint(n.index, "shutdown")
	n.opmu.Lock()
	defer n.opmu.Unlock()
	n.model.m.Stop()
}

// lives serves one life after another, each ended by a crash, until ctx ends, the listener fails or a life cannot
// start. A run of lives that each end within a second waits a little more before each next, on wall time, as the
// socket guard does: the node clock may stand still.
func (n *Node) lives(ctx context.Context, gates []*gate) error {
	wall := livesClock()
	for quick := 0; ; {
		n.mu.Lock()
		l, lim := n.life, n.limits
		l.serving = true
		n.mu.Unlock()
		lctx, cancel := context.WithCancel(l.ctx)
		stop := context.AfterFunc(ctx, cancel)
		started := wall.Now()
		err := n.serveLife(lctx, gates, l, lim)
		stop()
		cancel()
		crashPoint(n.index, "stopped")
		close(l.stopped)
		n.mu.Lock()
		crashed, left := l.crashed, l.left
		n.mu.Unlock()
		switch {
		case ctx.Err() != nil:
			return nil
		case left:
			quick = 0
			continue
		case !crashed:
			return err
		}
		quick++
		if wall.Now().Sub(started) >= time.Second {
			quick = 0
		}
		if !pause(ctx, wall, restartPause(quick)) {
			return nil
		}
		if err := n.relive(); err != nil {
			return err
		}
	}
}

// restartPause is the wait before a node's next life once quick lives in a row have each ended within a second.
func restartPause(quick int) time.Duration {
	if quick <= 8 {
		return 0
	}
	return min(5*time.Millisecond<<min(quick-9, 8), 100*time.Millisecond)
}

func pause(ctx context.Context, clk clock.Clock, d time.Duration) bool {
	return d <= 0 || surf.Wait(ctx, clk, d)
}

// serveLife serves the BMC of l on gates, the Redfish one first, until ctx ends or a socket is lost; a panic in its accept
// loop is l's crash.
func (n *Node) serveLife(ctx context.Context, gates []*gate, l *life, lim https.Limits) (err error) {
	defer caught(func() { n.crash(l, "accept"); err = nil })
	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	defer func() {
		cancel()
		wg.Wait()
	}()
	wg.Go(func() { n.recoveries(ctx, l) })
	return n.bmc.serve(ctx, l, gates, lim)
}

// caught has told tell of a panic in the function that defers it, which ends there. Each unit of the node defers it at its
// boundary.
func caught(tell func()) {
	if recover() != nil {
		tell()
	}
}

// guard runs what l runs of itself, off any request: a panic in it is l's crash in unit.
func (n *Node) guard(l *life, unit string) func(func()) {
	return func(f func()) {
		defer caught(func() { n.crash(l, unit) })
		f()
	}
}

// crashNow is the crash, in a unit of the node's own, of the life it is in.
func (n *Node) crashNow(unit string) {
	n.mu.Lock()
	l := n.life
	n.mu.Unlock()
	n.crash(l, unit)
}

// crash lists a panic in unit during l, writes its crash marker to the log, and ends l.
func (n *Node) crash(l *life, unit string) {
	marker := n.failed(unit)
	n.mu.Lock()
	l.crashed = true
	n.mu.Unlock()
	// Ended before a move waiting at the door is let go, so that a connection made once the move is refused is never
	// taken by the life that crashed.
	l.end()
	crashPoint(n.index, "ended")
	l.door.fail()
	if n.modelNow() != nil {
		n.log("%s: a panic in its %s; restarting its controllers, as after their reset, with what they keep across one: "+
			"the machine carries on", marker, unit)
		return
	}
	n.log("%s: a panic in its %s; restarting as after an AC restore", marker, unit)
}

// failed lists a panic in unit, and gives its marker.
func (n *Node) failed(unit string) string { return n.failedAs(operator.KindPanic, unit) }

// failedAs lists a failure of kind in unit, and gives its marker, which names a panic a crash.
func (n *Node) failedAs(kind, unit string) string {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.crashes++
	word := "crash-"
	if kind != operator.KindPanic {
		word = kind + "-"
	}
	marker := word + strconv.Itoa(n.crashes)
	if len(n.failures) < maxFailures {
		n.failures = append(n.failures, operator.Failure{Kind: kind, Unit: unit, Marker: marker, At: n.clk.Now()})
	}
	return marker
}

func (n *Node) log(format string, a ...any) {
	if n.cfg.Log != nil {
		fmt.Fprintf(n.cfg.Log, "node %d: "+format+"\n", append([]any{n.index}, a...)...)
	}
}

// relive starts the node's next life: its controllers composed again from the capture, as after their reset, each
// taking the durable state the one it replaces held. A panic composing them is listed, and the node stops.
func (n *Node) relive() (err error) {
	defer caught(func() {
		n.log("%s: a panic in its restart; it serves no more", n.failed("restart"))
		err = errRestart
	})
	crashPoint(n.index, "restart")
	n.opmu.Lock()
	defer n.opmu.Unlock()
	n.mu.Lock()
	was := n.life
	number := was.number + 1
	n.mu.Unlock()
	n.mu.Lock()
	carried, over, dropped, ipmiDropped := slices.Clone(n.carried), n.unlisted, n.dropped, n.ipmiDropped
	n.mu.Unlock()
	kept := map[string]controller.Durable{}
	olds := was.controllers()
	for _, id := range slices.Sorted(maps.Keys(olds)) {
		h, ok := n.leave(id, olds[id], n.model != nil)
		// Even where leave panicked: an update the dead controller still held could be woken by a later stall-clear.
		n.end(id, olds[id])
		if !ok {
			continue
		}
		carried, over = folded(carried, over, h.unmodelled, h.unlisted)
		dropped += h.dropped // the new life's controllers start with empty logs
		ipmiDropped += h.ipmiDropped
		if n.model != nil {
			kept[id] = h.kept
		}
	}
	l, _, _, err := n.compose(n.res, n.tree, n.model, number)
	if err != nil {
		return errors.Join(errRestart, err)
	}
	for id, sim := range l.controllers() {
		d, ok := kept[id]
		if !ok {
			continue
		}
		// A panic may leave the state torn, and a restart that stopped on it would turn a crash into the node's end.
		err := keptFault()
		if err == nil {
			err = sim.Restore(d)
		}
		if err != nil {
			n.log("%s: its state could not be given back after the restart; it starts as composed", id)
		}
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.timeout > 0 {
		if err := l.ctl.SetTimeout(n.timeout); err != nil {
			return errors.Join(errRestart, err)
		}
	}
	n.life.stopSurfaces()
	n.life, n.carried, n.unlisted = l.begin(number), carried, over
	n.dropped, n.ipmiDropped = dropped, ipmiDropped
	n.restarted()
	for _, g := range n.gates {
		g.poke()
	}
	return nil
}

// handed is what a controller being replaced hands on: its durable state, the unmodelled writes it listed and how many
// found no room, and how many entries of each request log go with it, given way or held.
type handed struct {
	kept                 controller.Durable
	unmodelled           []controller.Unmodelled
	unlisted             int
	dropped, ipmiDropped int
}

// leave is what sim, the controller id being replaced, hands on, its durable state only where durable is set; or false
// where taking it panicked, which is listed. A controller whose life crashed may be torn, and a replacement that starts
// as composed, its writes and log entries lost, is no reason to end the node.
func (n *Node) leave(id string, sim *controller.Sim, durable bool) (h handed, ok bool) {
	defer caught(func() {
		n.log("%s: a panic taking the state of %s; it starts as composed", n.failed(id), id)
		h, ok = handed{}, false
	})
	if durable {
		crashPoint(n.index, "keeping")
		h.kept = sim.Save()
		h.kept.Sensors = nil // only memory holds them, which goes with the crash
	}
	crashPoint(n.index, "handing")
	h.unmodelled, h.unlisted, h.dropped = sim.Unmodelled(), sim.Unlisted(), sim.Dropped()+len(sim.Log())
	h.ipmiDropped = sim.IPMIDropped() + len(sim.IPMILog())
	return h, true
}

// end ends the updates sim, the controller id being replaced, held, as its reset does; a panic doing so is listed, and
// the restart goes on, as one taking a torn controller's state does.
func (n *Node) end(id string, sim *controller.Sim) {
	defer caught(func() { n.log("%s: a panic ending the updates of %s", n.failed(id), id) })
	crashPoint(n.index, "ending")
	sim.Crashed()
}

// logDropped is how many entries of each request log the node's controllers gave way, across its lives.
func (n *Node) logDropped() (redfish, ipmi int) {
	n.mu.Lock()
	l, dropped, ipmiDropped := n.life, n.dropped, n.ipmiDropped
	n.mu.Unlock()
	for _, c := range l.controllers() {
		dropped += c.Dropped()
		ipmiDropped += c.IPMIDropped()
	}
	return dropped, ipmiDropped
}

func (n *Node) current() *controller.Sim {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.life.ctl
}

// setTimeout overrides the session timeout of this life and of every one after it.
func (n *Node) setTimeout(d time.Duration) error {
	n.opmu.Lock()
	defer n.opmu.Unlock()
	n.mu.Lock()
	defer n.mu.Unlock()
	if err := n.life.ctl.SetTimeout(d); err != nil {
		return err
	}
	n.timeout = d
	return nil
}

// guarded is h with a panic in it recovered as the node's crash, and the request it was serving aborted.
func (n *Node) guarded(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer caught(func() { n.crashNow("admin"); panic(http.ErrAbortHandler) })
		crashPoint(n.index, "admin")
		h.ServeHTTP(w, r)
	})
}

// hooked is a life's controller, entered through the life's door and the node's fault hook: a request it answers, or a
// fault answers in its place, waits at the door while the node moves to another level.
type hooked struct {
	*controller.Sim
	index int
	door  *barrier
	// now is the controller the node serves now, which takes what a fault records once the node has moved.
	now func() *controller.Sim
	// surface is the life of the Redfish service, nil for none: a read it meets while stale is answered from its copy,
	// and a request it meets while loaded answers as its ladder says.
	surface *surf.Surface
	// loads is the load ladder of the relayed controller that owns a path, nil for none.
	loads func(path string) *surf.Surface
	clk   clock.Clock
}

// The listener finds these by type assertion, so a renamed method would turn its part off without a word.
var (
	_ https.Faultable = hooked{}
	_ https.Streamer  = hooked{}
	_ https.Delayer   = hooked{}
	_ https.Certified = hooked{}
	_ https.Shared    = (*door)(nil)
)

// stale is the copy the surface answers from while it is stale, and nil while it is not.
func (h hooked) stale() *controller.Frozen {
	if cp, stale := h.surface.Copy(); stale {
		f, _ := cp.(*controller.Frozen)
		return f
	}
	return nil
}

// Delay is the delay of the slow relayed controller r goes to, which the listener waits out before the BMC takes
// anything for r, as it does a slow surface's, so that the wait holds nothing of either controller's and the answer is
// made, and dated, once it is over. A request the BMC answers itself, one it refuses for its credentials among them,
// waits nothing of the relayed controller's.
func (h hooked) Delay(r *controller.Request) (time.Duration, clock.Clock) {
	if ow := h.loads(r.Path); ow != nil {
		if st := ow.Status(); st.State == surf.Slow && h.Relays(r) {
			return st.Step.Delay, h.clk
		}
	}
	return 0, nil
}

// Do answers r, whose delays the listener has waited out.
func (h hooked) Do(ctx context.Context, r *controller.Request) controller.Answer {
	if h.surface == nil {
		return h.do(ctx, r)
	}
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		r.Stale = h.stale
	}
	if st := h.surface.Status(); st.State == surf.Refusing {
		return h.refuse(ctx, r, st.Step)
	}
	a := h.do(ctx, r)
	if !a.Unanswered {
		h.surface.Answered(a.Status != http.StatusNotFound)
	}
	return a
}

// refuse is the refusal of r while the surface's ladder is on the refusing step st, through the door and logged as
// answered in the controller's place, which counts on the ladder. A controller that is down answers as it does while
// down: a ladder state that outlives its reboot answers nothing for it.
func (h hooked) refuse(ctx context.Context, r *controller.Request, st *platform.LadderStep) controller.Answer {
	return h.answered(nil, func() {}, func() controller.Answer {
		if h.Down() {
			return h.Sim.Do(ctx, r)
		}
		a := refusal(h.Sim, st)
		h.Sim.Taken(r, a.Status)
		h.surface.Answered(true)
		return a
	})
}

// refusal is c's refusal of a request while its ladder is on the refusing step st.
func refusal(c *controller.Sim, st *platform.LadderStep) controller.Answer {
	a := c.Unavailable(cmp.Or(st.Status, http.StatusServiceUnavailable))
	if st.RetryAfter > 0 {
		a.Header = append(a.Header, wire.Header{Name: "Retry-After", Value: strconv.Itoa(int(st.RetryAfter / time.Second))})
	}
	return a
}

// do is Do through the door.
func (h hooked) do(ctx context.Context, r *controller.Request) controller.Answer {
	abort, done := r.Abort, func() {}
	if abort != nil {
		// A request that streams its body may go on to fetch, which a move must end as it ends the body.
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		abort, done = func() { r.Abort(); cancel() }, cancel
	}
	return h.answered(abort, done, func() controller.Answer { return h.Sim.Do(ctx, r) })
}

// answered is the answer of a request that passes the door, or none where the node has moved: abort is as enter takes
// it, and left is called once the request has left or was refused. A move that waits for the answer to be written
// hurries it.
func (h hooked) answered(abort, left func(), answer func() controller.Answer) controller.Answer {
	id, ok := h.door.pass(abort)
	if !ok {
		left()
		return controller.Answer{Unanswered: true}
	}
	a := h.through(func() { left(); h.door.leave(id) }, func() controller.Answer {
		crashPoint(h.index, "redfish")
		return answer()
	})
	if a.Feed == nil {
		a.Waited = func(hurry func()) { h.door.waited(id, hurry) }
	}
	return a
}

func (h hooked) Failure(path string, status int) controller.Answer {
	return h.answered(nil, func() {}, func() controller.Answer { return h.Sim.Failure(path, status) })
}

// Taken records r as a fault took it in the controller's place, in the log of the level the node is at.
func (h hooked) Taken(r *controller.Request, status int) {
	h.recorded(func(s *controller.Sim) { s.Taken(r, status) })
}

// Expire ends the session r presents at the level the node is at.
func (h hooked) Expire(r *controller.Request) { h.recorded(func(s *controller.Sim) { s.Expire(r) }) }

func (h hooked) recorded(f func(*controller.Sim)) {
	if !h.door.record() {
		f(h.now())
		return
	}
	defer h.door.leave(0)
	f(h.Sim)
}

// through is the answer of a request let in at the door, which leaves it once the answer is done with, as the listener
// says once it has written it: a move must not end the life while one of its answers is still on its way out. One that
// panics never leaves: the crash it causes opens the door, once the life is marked crashed.
func (h hooked) through(leave func(), answer func() controller.Answer) controller.Answer {
	leave = sync.OnceFunc(leave)
	a := answer()
	if a.Feed != nil {
		// A stream never ends of itself, so it holds no move back: the end of its life ends it.
		leave()
	}
	done := a.Done
	a.Done = func() {
		if done != nil {
			done()
		}
		crashPoint(h.index, "sent")
		leave()
	}
	return a
}

// door is one life's listener on a gate: closing it ends that life's accepts, not the socket.
func (g *gate) door(index int) net.Listener {
	return &door{g: g, index: index, shut: make(chan struct{})}
}

type door struct {
	g     *gate
	index int
	shut  chan struct{}
	once  sync.Once
	took  accepted // the last that Accept gave
}

// errDue is what next gives where a word comes first.
var errDue = errors.New("node: due before a connection came")

func (d *door) Accept() (net.Conn, error) { return d.next(nil, wakes{}) }

// next is Accept until a word comes on due or one of on, of which each may be nil.
func (d *door) next(due <-chan time.Time, on wakes) (net.Conn, error) {
	crashPoint(d.index, d.g.hook+"accept")
	select {
	case a := <-d.g.conns:
		crashPoint(d.index, d.g.hook+"handed")
		d.took = a
		return a.c, a.err
	case <-due:
		return nil, errDue
	case <-on[0]:
		return nil, errDue
	case <-on[1]:
		return nil, errDue
	case <-on[2]:
		return nil, errDue
	case <-on[3]:
		return nil, errDue
	case <-on[4]:
		return nil, errDue
	case <-d.shut:
		return nil, net.ErrClosed
	}
}

func (d *door) Took() (https.Surface, int) { return d.took.of, d.took.restarts }

// Return hands a connection the life took but never served back to the gate, for the next life to answer.
func (d *door) Return(c net.Conn) {
	go func() {
		select {
		case d.g.conns <- accepted{c: c}:
		case <-d.g.shut:
			c.Close()
		}
	}()
}

func (d *door) Close() error {
	d.once.Do(func() { close(d.shut) })
	return nil
}

func (d *door) Addr() net.Addr { return d.g.addr }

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

// Validity is the run-validity block as status serves it.
func (n *Node) Validity() operator.Validity {
	n.mu.Lock()
	v, mo, held := n.validity, n.model, n.held
	v.Failures = slices.Clone(n.failures)
	if len(n.dark) > 0 {
		v.Dark = slices.Sorted(maps.Keys(n.dark))
	}
	n.mu.Unlock()
	v.Unvalidated, v.Source = slices.Clone(v.Unvalidated), slices.Clone(v.Source)
	v.Pins = n.pins.List()
	v.Dropped, v.IPMIDropped = n.logDropped()
	v.SOLLost = n.solLost.Load()
	v.ScheduleFailed = n.sched.failures()
	if c := n.refusedExpands.Load(); c > 0 {
		v.Divergences = []operator.Divergence{{Kind: operator.ExpandBounds, Count: int(c)}}
	}
	if mo != nil {
		if u := mo.unvalidated(held); u != nil {
			v.Unvalidated = append(v.Unvalidated, *u)
		}
		v.Fixtures = mo.fixtures(n.clk.Now())
		v.Divergences = append(v.Divergences, mo.divergences()...)
		if n.vm != nil {
			for _, what := range n.vm.Unmet() {
				v.Divergences = append(v.Divergences,
					operator.Divergence{Kind: operator.HostBoot, Where: mo.computer, What: what})
			}
		}
		if set := mo.ipmi(); set != nil {
			ctl := n.current()
			channel, _ := ctl.IPMITable(context.Background(), nil).Channel()
			limitNow(v.Source, set.Channel, channel.Limit)
			mo.solNow(v.Source, ctl)
			for _, r := range ctl.IPMIRefusals() {
				v.Divergences = append(v.Divergences,
					operator.Divergence{Kind: operator.NoIPMILogin, Where: r.Where, What: r.Why})
			}
			if set.Identify == nil {
				v.Divergences = append(v.Divergences, operator.Divergence{Kind: operator.IPMIOnly, What: "the identify state"})
			}
		}
		v.Unmodelled, v.Unlisted = n.unmodelled()
	}
	return operator.Present(v)
}

// requests are the requests of every surface, in the order they came.
func (n *Node) requests() []operator.Request {
	log := n.current().Requests()
	out := make([]operator.Request, len(log))
	for k, e := range log {
		if e.Redfish != nil {
			out[k] = requested(*e.Redfish)
			continue
		}
		i := ipmiLogged(*e.IPMI)
		out[k] = operator.Request{At: i.At, Done: i.Done, IPMI: &i.IPMIRequest}
	}
	return out
}

func (n *Node) redfishLog() []operator.Request { return listed(n.current().Log(), requested) }

func (n *Node) ipmiLog() []operator.IPMILogged { return listed(n.current().IPMILog(), ipmiLogged) }

// readable is a log that is read with no error.
func readable[R any](log func() []R) func() ([]R, error) {
	return func() ([]R, error) { return log(), nil }
}

func listed[E, R any](log []E, row func(E) R) []R {
	out := make([]R, len(log))
	for k, e := range log {
		out[k] = row(e)
	}
	return out
}

func requested(e controller.LogEntry) operator.Request {
	return operator.Request{Method: e.Method, Path: e.Path, Query: e.RawQuery, Auth: e.Auth, Status: e.Status,
		At: e.At, Done: e.Done, Fault: e.Fault, Pinned: e.Pinned}
}

func ipmiLogged(e controller.IPMIRequest) operator.IPMILogged {
	r := operator.IPMIRequest{Channel: e.Channel, Session: e.Session, Privilege: e.Privilege, NetFn: e.NetFn, Command: e.Command,
		Length: e.Length, Fault: e.Fault}
	if !e.Lost {
		r.Code = &e.Code
	}
	return operator.IPMILogged{At: e.At, Done: e.Done, IPMIRequest: r}
}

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
func (n *Node) Served() []operator.Captured {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.captures)
}

// capturedOf is the sanitized capture res serves, by name and digest; none where it serves none. A capture the node has
// served keeps the digest it was first taken with, so each is hashed once in the node's life, and never holding the
// node's lock.
func (n *Node) capturedOf(res *admission.Resolved) (operator.Captured, error) {
	c := operator.Captured{Name: res.Sanitized()}
	if c.Name == "" {
		return c, nil
	}
	n.mu.Lock()
	i := slices.IndexFunc(n.captures, func(h operator.Captured) bool { return h.Name == c.Name })
	if i >= 0 {
		c = n.captures[i]
	}
	n.mu.Unlock()
	if i >= 0 {
		return c, nil
	}
	var err error
	c.Digest, err = res.SanitizedDigest()
	return c, err
}

// capturesWith is held with c added, unless it is none or held holds it already.
func capturesWith(held []operator.Captured, c operator.Captured) []operator.Captured {
	if c.Name == "" || slices.Contains(held, c) {
		return held
	}
	return append(slices.Clone(held), c)
}
