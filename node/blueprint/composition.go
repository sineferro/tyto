// SPDX-License-Identifier: BSD-3-Clause

package blueprint

import (
	"maps"
	"slices"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/sineferro/libhootl/clock"
	proto "github.com/sineferro/libhootl/ipmi"
	"github.com/sineferro/libhootl/redfish"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/start/admission"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/capability"
	"github.com/sineferro/tyto/controller/ipmitable"
	"github.com/sineferro/tyto/ingest/generate"
	"github.com/sineferro/tyto/ingest/recorded"
	"github.com/sineferro/tyto/internal/framing"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/fw"
	"github.com/sineferro/tyto/machine/null"
	"github.com/sineferro/tyto/view/https"
	"github.com/sineferro/tyto/view/ipmi"
)

// Life is what a life gives its controllers that neither its platform nor its capture says.
type Life struct {
	Clock     clock.Clock          // the node's
	Seed      []byte               // the life's own
	Accounts  []controller.Account // of the BMC
	Generated bool                 // Accounts is one made for want of any given
	Emulated  bool                 // the BMC's own firmware answers its clients, and no controller of the composition
	Undelayed bool                 // a query that the family answers after a delay is answered at once
	PinWrites bool                 // a write is stored as an operator pin
	Expands   controller.Reads     // the bounds that every expand is held to, with no Queries and no capture

	// Serial over LAN as it starts, and its rows; nil for none.
	SOL     *ipmitable.SOLSettings
	SOLRows []profile.Sourced
}

// Composition is what one life of a node is made of. Its controllers are built in the order that a start is refused in: Compose
// refuses for the BMC, then each Relay for its own, and the BMC's New last, once the ways to the others are there to give it.
type Composition struct {
	BMC     *Controller   // which answers on the listeners and keeps its clients' sessions
	Relayed []answerer.ID // the controllers it relays to, those that answered in the capture
	Reports map[answerer.ID]*controller.Reports
	Limits  https.Limits
	// IPMI is what the engine of the BMC's IPMI is told of the family and the set, and Revision reads a version as it tells of
	// one; the zero ones where the level serves none.
	IPMI     ipmi.Config
	Revision func(version string) proto.Revision
	Remarks  []Remark
	// PostCodes is the code that the host's POST gives at each of its states, as the BMC's set states them; nil for none.
	PostCodes map[string]string

	res      *admission.Resolved
	t        *recorded.Tree
	mo       *Model // nil for a replay
	life     Life
	p        profile.Profile
	answered []admission.Relay
	forms    map[answerer.ID]recorded.NotReady // what each relayed controller's paths answer while it is not ready
	m        machine.Machine
	binding  controller.Binding
	managers []string          // the resources of the managers, whichever controller answers for each
	sourced  []profile.Sourced // the values in use that no capture supplied, in the order status lists them
}

// Remark is what a roost states and the node does without: the set of Controller, where its capture makes no thing of it, or
// Family, where no node serves it. With neither it is of the hardware file. Its Text is to be read after the name of the file.
// Captured says that it is of the capture too, so that another of the same set may give none.
type Remark struct {
	Controller, Family, Text string
	Captured                 bool
}

// Compose makes what a life of the start res is made of, from t, its capture as the node serves it: one controller for each
// that answered in the capture, on its profile, and each relayed one behind the BMC. On the model mo they write through its
// binding from its machine, and the BMC judges writes; a node that replays has none.
func Compose(res *admission.Resolved, t *recorded.Tree, mo *Model, life Life) (*Composition, error) {
	c := &Composition{res: res, t: t, mo: mo, life: life, answered: answeredRelays(res)}
	for _, r := range c.answered {
		c.Relayed = append(c.Relayed, answerer.ID(r.ID))
	}
	unauthorised, err := c.learn()
	if err != nil {
		return nil, err
	}
	c.sourced = append(c.sourced, c.unsupplied()...)
	served, err := c.ipmi()
	if err != nil {
		return nil, err
	}
	own := t.Source(answerer.BMC)
	c.managers = capability.Managers(controller.Opaque(own))
	opts := append(c.shared(answerer.BMC, c.p.Queries), controller.WithSessions(controller.Sessions{Seed: life.Seed,
		Accounts: life.Accounts, Profile: c.p.Sessions, UnauthorizedPath: unauthorised}))
	opts = append(opts, served...)
	if mo != nil {
		w, err := c.writes(own)
		if err != nil {
			return nil, err
		}
		opts = append(opts, w)
		c.Remarks = slices.Concat(c.Remarks, mo.loadless(), mo.contradicted(), mo.unrolled(), c.unread())
	}
	c.BMC = &Controller{own: own, errs: c.p.Errors, m: mo.machineFor(answerer.BMC, c.m), mo: mo, opts: opts,
		tags: func() []byte { return framing.Seed(life.Seed, "etag", string(answerer.BMC)) }}
	c.Limits = https.Limits{Conns: c.p.Listener.Conns.V, Guard: c.p.Listener.Guard.V}
	return c, nil
}

// Controller is what one controller of a life is made of.
type Controller struct {
	own  controller.Recorded
	errs profile.Errors
	m    machine.Machine
	mo   *Model
	opts []controller.Option
	tags func() []byte // the seed of the entity tags of the next that is built
}

// New builds the controller on clk, with what more the running life gives it, and refuses what its capture or its machine
// cannot bear. A relayed one may be built again, as after a panic, and each that is built makes entity tags of its own.
func (c *Controller) New(clk clock.Clock, more ...controller.Option) (*controller.Sim, error) {
	ctl, err := controller.New(c.own, c.errs, c.m, clk,
		slices.Concat(c.opts, []controller.Option{controller.WithTagSeed(c.tags())}, more)...)
	return ctl, c.mo.built(err)
}

// Relay is what a relayed controller of a life is made of, and the BMC's way to it.
type Relay struct {
	*Controller
	Skew    time.Duration // how far its Date is behind
	Queries profile.Queries
	// View is the view it answers on, given the BMC's: the truth beneath it, or its own where its set desyncs.
	View func(machine.Instant) machine.Instant
	// Host is the computer whose boot complete, Ready, opens the way; "" for one always open.
	Host, Ready string
	NotReady    []byte // what the BMC answers its paths with while the way is shut; nil on a replay
}

// Relay is what the controller id is made of, which is one of Relayed.
func (c *Composition) Relay(id answerer.ID) (*Relay, error) {
	mo, p := c.mo, c.p.Relays[string(id)]
	r := &Relay{Skew: p.Skew.V, Queries: p.Queries, View: mo.viewFor(id)}
	opts := c.shared(id, p.Queries)
	if mo != nil {
		w, err := c.relayWrites(id, c.t.Source(id))
		if err != nil {
			return nil, err
		}
		opts = append(opts, w...)
		if mo.Host.Complete != "" && slices.ContainsFunc(c.answered, func(x admission.Relay) bool {
			return x.ID == string(id) && x.Readiness == platform.HostBootComplete
		}) {
			r.Host, r.Ready = mo.Computer, mo.Host.Complete
		}
		r.NotReady = c.forms[id].Body
	}
	var builds atomic.Int64
	r.Controller = &Controller{own: c.t.Source(id), errs: p.Errors, m: mo.machineFor(id, c.m), mo: mo, opts: opts,
		tags: func() []byte {
			return framing.Seed(c.life.Seed, "etag", string(id), strconv.FormatInt(builds.Add(1)-1, 10))
		}}
	return r, nil
}

// shared are the options that each controller of the life has, of controller id, which answers the queries q.
func (c *Composition) shared(id answerer.ID, q profile.Queries) []controller.Option {
	opts := []controller.Option{c.reads(id, q), controller.WithBinding(c.binding)}
	if c.mo == nil {
		return opts
	}
	part := fw.Part(&c.mo.pl.Hardware, string(id))
	return append(opts, controller.WithReports(c.Reports[id]), controller.WithManagers(c.managers...),
		controller.WithBootTime(string(id), generate.BootTime(&c.mo.pl.Hardware, string(id))),
		// It answers nothing while a part that holds its own image is dark.
		controller.WithImage(fw.Own(&c.mo.pl.Hardware, string(id))...), controller.WithClockOf(c.mo.Computer),
		controller.WithPart(part, func() bool { return c.mo.Machine.StartPart(part) }))
}

// learn is the profile the life answers by, with what its capture teaches of it, and the machine and binding it answers
// from. It gives the path of the capture's own answer to a client that has no login.
func (c *Composition) learn() (unauthorised string, err error) {
	c.forms = map[answerer.ID]recorded.NotReady{}
	for _, r := range c.res.Relays() {
		c.forms[answerer.ID(r.ID)] = recorded.NotReady{Body: []byte(r.Profile.NotReady.V), Match: r.Profile.NotReadyMatch.V}
	}
	sel := c.res.Profile()
	p, unauthorised := generate.Learn(sel.Profile, c.t.Source(answerer.BMC), c.t.Store().Probes())
	p.Queries.Expand = reached(p.Queries.Expand, c.t.Reader(answerer.BMC, c.forms))
	p.Relays = maps.Clone(p.Relays)
	for id, r := range p.Relays {
		r.Queries.Expand = reached(r.Queries.Expand, c.t.Reader(answerer.ID(id), c.forms))
		p.Relays[id] = r
	}
	if p.Listener.Conns.V < 0 || p.Listener.Guard.V < 0 {
		return "", admission.Refuse(admission.KindLimits, nil)
	}
	c.sourced = []profile.Sourced{
		{Name: "served on family", Value: sel.Family, From: profile.From(c.res.Table().Origins[sel.Family])},
		{Name: "uncaptured slash form", Value: "answers as the captured form", From: profile.Provisional}}
	if c.mo == nil {
		c.p, c.m = p, null.New(c.life.Clock)
		c.binding = controller.Binding{ETag: func(path string) profile.ETag {
			return generate.Bodies(p, string(c.t.Owner(path))).ETag.V
		}}
		return unauthorised, nil
	}
	if c.Reports, err = c.mo.reports(c.t, c.Relayed, c.life.Clock); err != nil {
		return "", err
	}
	c.m, c.binding = c.mo.Machine, c.mo.binding(c.t, c.Reports)
	c.sourced = append(c.sourced, c.mo.sourced()...)
	if set := c.mo.ipmi(); set != nil {
		family := c.mo.pl.Topology.Controllers[string(answerer.BMC)].Family
		var without []Remark
		p.IPMI, without, err = servable(family, p.IPMI)
		if !c.life.Emulated { // where the firmware does what it does, whatever tyto serves
			if err != nil {
				return "", err
			}
			c.Remarks = without
		}
		p.IPMI.Device.V = claimed(p.IPMI.Device.V, set)
	}
	c.p = p
	return unauthorised, nil
}

// reached is rules with each type's levels marked captured where the capture holds an expand of a resource of that
// type, answered 2xx by r's controller, that reaches them: that depth is the capture's, not the profile's.
func reached(rules map[string]profile.Value[profile.Expansion], r controller.Reader) (
	out map[string]profile.Value[profile.Expansion]) {
	out = maps.Clone(rules)
	for _, c := range r.Expands() {
		q, err := redfish.ParseQuery(c.Query)
		res, ok := r.Resource(c.Path)
		if err != nil || q.Expand == nil || !ok || res.Defect || c.Answer.Status/100 != 2 {
			continue
		}
		name := redfish.ResourceTypeOf(res.Body)
		if e, ok := out[name]; ok && name != "" && q.Expand.Levels >= e.V.Levels {
			e.From = profile.Capture
			out[name] = e
		}
	}
	return out
}

// reads are how the controller id answers the queries q.
func (c *Composition) reads(id answerer.ID, q profile.Queries) controller.Option {
	if c.life.Undelayed {
		q.AllAfter = profile.Value[time.Duration]{}
	}
	r := c.life.Expands
	r.Queries, r.From = q, c.t.Reader(id, c.forms)
	return controller.WithQueries(r)
}

// ipmi is what the BMC's IPMI answers from; no option where its tree serves none.
func (c *Composition) ipmi() ([]controller.Option, error) {
	mo, p := c.mo, c.p.IPMI
	if mo == nil || !mo.pl.ServesIPMI(string(answerer.BMC)) {
		return nil, nil
	}
	devices, deviceRows, err := mo.ipmiDevices(c.t.Source(answerer.BMC))
	if err != nil {
		return nil, err
	}
	sdr, err := mo.ipmiRecords()
	if err != nil {
		return nil, err
	}
	chassis, err := mo.ipmiChassis(p)
	if err != nil {
		return nil, err
	}
	sensors, err := mo.ipmiSensors(sdr)
	if err != nil {
		return nil, err
	}
	oem, err := mo.ipmiOEM(p)
	if err != nil {
		return nil, err
	}
	if i := mo.ipmi(); i != nil {
		c.sourced = append(c.sourced, slices.Concat(channelRows(i.Channel), chassisRows(i, &mo.pl.Hardware), sensorRows(sdr),
			deviceRows)...)
		c.sourced = append(c.sourced, c.life.SOLRows...)
		c.IPMI, c.Revision = ipmiConfig(p, *i), revisionsOf(p)
		for _, r := range sdr {
			c.IPMI.Records = append(c.IPMI.Records, r.Stored)
		}
	}
	return []controller.Option{controller.WithIPMI(controller.IPMISettings{Elsewhere: mo.ipmi() == nil, LAN: mo.lanSwitch(),
		SplitUsers: c.res.SplitUsers(), Levels: ipmiLevels(p), Channel: mo.ipmiChannel(p),
		Chassis: chassis, Sensors: sensors, Devices: devices, LANParameters: mo.ipmiLAN(), Locks: p.Lockout.V,
		BadPasswords: p.BadPasswords.V, Suites: suiteIDs(p),
		SEL: mo.ipmiSEL(), SOL: c.life.SOL, OEM: oem, Revision: p.Versions()})}, nil
}

// answeredRelays are the relays of r that a controller of the capture answered, in id order: the others are dark and no
// controller serves them.
func answeredRelays(r *admission.Resolved) []admission.Relay {
	return slices.DeleteFunc(slices.Clone(r.Relays()), func(x admission.Relay) bool { return !x.Answered })
}
