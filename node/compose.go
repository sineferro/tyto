// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"cmp"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/tyto/admission"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/ingest/generate"
	"github.com/sineferro/tyto/ingest/recorded"
	"github.com/sineferro/tyto/internal/nodeclock"
	"github.com/sineferro/tyto/internal/rfbody"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/null"
	"github.com/sineferro/tyto/operator"
	"github.com/sineferro/tyto/view/https"
	surf "github.com/sineferro/tyto/view/life"
)

// answeredRelays are the relays of r that a controller of the capture answered, in id order: the others are dark and no
// controller serves them.
func answeredRelays(r *admission.Resolved) []admission.Relay {
	return slices.DeleteFunc(slices.Clone(r.Relays()), func(x admission.Relay) bool { return !x.Answered })
}

// composition is what the parts of one life share: the start res, its capture t as the node serves it, the profile and the
// machine they answer from, and what status will say of them.
type composition struct {
	n         *Node
	res       *admission.Resolved
	t         *recorded.Tree
	mo        *model // nil for a replay
	seed      []byte // the life's own
	p         profile.Profile
	answered  []admission.Relay
	forms     map[answerer.ID]recorded.NotReady // what each relayed controller's paths answer while it is not ready
	m         machine.Machine
	binding   controller.Binding
	reps      map[answerer.ID]*controller.Reports
	expanding *controller.Tokens
	pinned    controller.Option
	sourced   []profile.Sourced // the values in use that no capture supplied, in the order status lists them
}

// compose builds the controllers of the node's life number, of the start res, from t, its capture as the node serves it: one
// per answering controller of the capture, each on its profile, the BMC's, which answers on the listener and keeps its
// clients' sessions, and each relayed controller's behind its own relay where the capture holds its answers. All answer
// through the node's pins. On the model mo they write through its binding from its machine, the BMC judges writes, and each
// relay opens as its join's readiness says, watched by n. What refuses first is what the start is refused with.
func (n *Node) compose(res *admission.Resolved, t *recorded.Tree, mo *model, number int) (_ *life, lim https.Limits,
	v operator.Validity, err error) {
	c := &composition{n: n, res: res, t: t, mo: mo, seed: n.lifeSeed(number), answered: answeredRelays(res),
		expanding: controller.NewTokens(expandSlots, clock.Real(), expandWait),
		pinned:    controller.WithPins(t.Pins(n.pins), res.Pinned())}
	unauthorised, err := c.learn()
	if err != nil {
		return nil, lim, v, err
	}
	c.sourced = append(c.sourced, c.unsupplied()...)
	ipmiOpts, sdr, err := c.ipmi()
	if err != nil {
		return nil, lim, v, err
	}
	l := newLife(n.index)
	clk := nodeclock.Guarded(n.clk, n.guard(l, "surface")) // the controllers guard their own
	own := t.Source(answerer.BMC)
	opts := []controller.Option{c.reads(answerer.BMC, c.p.Queries), controller.WithBinding(c.binding),
		controller.WithTagSeed(seedOf(c.seed, "etag", string(answerer.BMC))), c.pinned,
		controller.WithSessions(controller.Sessions{Seed: c.seed, Accounts: n.cfg.Accounts, Profile: c.p.Sessions,
			UnauthorizedPath: unauthorised})}
	opts = append(opts, ipmiOpts...)
	if mo != nil {
		w, rows, err := mo.writes(own, t.Held(answerer.BMC), c.p)
		if err != nil {
			return nil, lim, v, err
		}
		opts = append(opts, controller.WithReports(c.reps[answerer.BMC]), controller.WithGuard(n.guard(l, string(answerer.BMC))),
			controller.WithBootTime(string(answerer.BMC), mo.bootTime(answerer.BMC)), mo.image(answerer.BMC), w,
			controller.WithACCycle(n.cycle), controller.WithClockOf(mo.computer))
		c.sourced = append(c.sourced, rows...)
	}
	relays, err := c.relays(l, clk)
	if err != nil {
		return nil, lim, v, err
	}
	opts = append(opts, relays)
	l.surface = surfaceOf(mo, clk, mo.freeze(clk, c.reps, l.controllers), l.ladder(mo.ladder(answerer.BMC), c.seed, answerer.BMC))
	if l.surface != nil {
		// The service holds the sessions in memory, so they go with a process that does not exit cleanly.
		l.surface.OnLoss(func(lost int) { l.ctl.EndSessions(lost) })
	}
	if l.ipmi, err = n.ipmiOf(l, mo, c.p.IPMI, sdr, c.seed, clk); err != nil {
		return nil, lim, v, err
	}
	if len(l.surfaces()) > 0 {
		opts = append(opts, controller.WithRebooted(func(by string) { n.rebooted(l, by) }))
	}
	if l.ctl, err = controller.New(own, c.p.Errors, mo.machineFor(answerer.BMC, c.m), clk, opts...); err != nil {
		return nil, lim, v, mo.built(err)
	}
	for _, r := range l.relays {
		r.bmc = l.ctl
	}
	if h := l.ctl.IPMI().SensorHook(); h != nil {
		mo.m.Hook(sensorHook, h)
	}
	return l, https.Limits{Conns: c.p.Listener.Conns.V, Guard: c.p.Listener.Guard.V}, c.validity(l.ctl), nil
}

// learn is the profile the life answers by, with what its capture teaches of it, and the machine and binding it answers
// from. It gives the path of the capture's own answer to a client that has no login.
func (c *composition) learn() (unauthorised string, err error) {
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
		c.p, c.m = p, null.New(c.n.clk)
		c.binding = controller.Binding{ETag: func(path string) profile.ETag {
			return generate.Bodies(p, string(c.t.Owner(path))).ETag.V
		}}
		return unauthorised, nil
	}
	if c.reps, err = c.mo.reports(c.t, c.answered, c.n.clk); err != nil {
		return "", err
	}
	c.m, c.binding = c.mo.m, c.mo.binding(c.t, c.reps)
	c.sourced = append(c.sourced, c.mo.sourced()...)
	if set := c.mo.ipmi(); set != nil {
		p.IPMI.Device.V = claimed(p.IPMI.Device.V, set)
	}
	c.p = p
	return unauthorised, nil
}

// reads are how the controller id answers the queries q.
func (c *composition) reads(id answerer.ID, q profile.Queries) controller.Option {
	if c.n.cfg.Undelayed {
		q.AllAfter = profile.Value[time.Duration]{}
	}
	return controller.WithQueries(controller.Reads{Queries: q, From: c.t.Reader(id, c.forms),
		Bounds: rfbody.Bounds{Bodies: expandBodies, Bytes: expandBytes}, Bounded: func() { c.n.refusedExpands.Add(1) },
		Expanding: c.expanding})
}

// ipmi is what the BMC's IPMI answers from, and the sensor records it holds; no option where its tree serves none.
func (c *composition) ipmi() (opts []controller.Option, sdr []platform.StoredRecord, err error) {
	mo, p := c.mo, c.p.IPMI
	if mo == nil || !mo.pl.ServesIPMI(string(answerer.BMC)) {
		return nil, nil, nil
	}
	devices, deviceRows, err := mo.ipmiDevices(c.t.Source(answerer.BMC))
	if err != nil {
		return nil, nil, err
	}
	if sdr, err = mo.ipmiRecords(); err != nil {
		return nil, nil, err
	}
	chassis, err := mo.ipmiChassis(p)
	if err != nil {
		return nil, nil, err
	}
	sensors, err := mo.ipmiSensors(sdr)
	if err != nil {
		return nil, nil, err
	}
	oem, err := mo.ipmiOEM(p)
	if err != nil {
		return nil, nil, err
	}
	if i := mo.ipmi(); i != nil {
		c.sourced = append(c.sourced, slices.Concat(channelRows(i.Channel), chassisRows(i, &mo.pl.Hardware), sensorRows(sdr),
			deviceRows)...)
		if i.SOL != nil {
			c.sourced = append(c.sourced, solRows(i.SOL, consoleOf(mo.pl, string(answerer.BMC), i), solSettings(i.SOL))...)
		}
	}
	return []controller.Option{controller.WithIPMI(controller.IPMISettings{LAN: mo.lanSwitch(),
		SplitUsers: c.res.SplitUsers(), Levels: ipmiLevels(p), Channel: mo.ipmiChannel(p),
		Chassis: chassis, Sensors: sensors, Devices: devices, LANParameters: mo.ipmiLAN(), Locks: p.Lockout.V,
		BadPasswords: p.BadPasswords.V, Suites: suiteIDs(p),
		SEL: mo.ipmiSEL(), SOL: mo.sol(), OEM: oem, Revision: p.Versions()})}, sdr, nil
}

// The names of the profile's rows that an answer of the capture stands in for.
const (
	pageRow    = "not-found page"
	headRow    = " error head" // after its form
	relayedRow = "relayed "    // before the name of a relayed controller's
)

// unsupplied are the profile's values in use that no answer of the capture stands in for.
func (c *composition) unsupplied() []profile.Sourced {
	scope := profile.Scope{Modelled: c.mo != nil, IPMI: c.mo.ipmi() != nil}
	own := c.t.Source(answerer.BMC)
	_, page := own.Example(profile.Page)
	supplied := map[[2]string]bool{{"", pageRow}: page || !paged(c.p.Errors)} // by controller and name
	for _, r := range c.answered {
		scope.Relays = append(scope.Relays, r.ID)
	}
	for _, f := range []profile.Form{profile.Page, profile.Empty, profile.Redfish} {
		_, supplied[[2]string{"", f.String() + headRow}] = own.Example(f)
		for _, id := range scope.Relays {
			_, supplied[[2]string{id, relayedRow + f.String() + headRow}] = c.t.Source(answerer.ID(id)).Example(f)
		}
	}
	return slices.DeleteFunc(c.p.Sourced(scope), func(s profile.Sourced) bool {
		return supplied[[2]string{s.Controller, s.Name}]
	})
}

// relays gives l the relayed controllers that the capture holds answers of, each behind its relay, and the BMC its way to
// them.
func (c *composition) relays(l *life, clk clock.Clock) (controller.Option, error) {
	n, mo := c.n, c.mo
	relayed := map[answerer.ID]*relay{}
	var all []controller.Relayer
	for _, ar := range c.answered {
		id, rl := answerer.ID(ar.ID), c.p.Relays[ar.ID]
		opts := []controller.Option{c.reads(id, rl.Queries), c.pinned, controller.WithBinding(c.binding)}
		r := &relay{n: n, id: id, skew: rl.Skew.V, queries: rl.Queries, view: mo.viewFor(id)}
		if mo != nil {
			opts = append(opts, controller.WithBootTime(string(id), mo.bootTime(id)), controller.WithReports(c.reps[id]),
				mo.image(id), controller.WithClockOf(mo.computer))
			w, rows, err := mo.relayWrites(id, c.t.Source(id), c.t.Held(id), c.p)
			if err != nil {
				return nil, err
			}
			opts = append(opts, w...)
			c.sourced = append(c.sourced, rows...)
			if mo.host.Complete != "" && ar.Readiness == platform.HostBootComplete {
				r.host, r.ready = mo.computer, mo.host.Complete
			}
			r.rep, r.notReady = c.reps[id], c.forms[id].Body
			if ld := l.ladder(mo.ladder(id), c.seed, id); ld != nil {
				r.load = surf.New(clk, platform.Surface{}, nil, ld)
				opts = append(opts, controller.WithRebooted(r.load.Rebooted))
			}
		}
		// Each build is the controller composed again after a panic: its lives go on under a seed of their own.
		var builds atomic.Int64
		build := func() (*controller.Sim, error) {
			seed := seedOf(c.seed, "etag", string(id), strconv.FormatInt(builds.Add(1)-1, 10))
			var (
				rc  *controller.Sim
				err error
			)
			guard := func(f func()) {
				defer caught(func() { r.crashed(rc) })
				f()
			}
			rc, err = controller.New(c.t.Source(id), rl.Errors, mo.machineFor(id, c.m), clk,
				append(slices.Clip(opts), controller.WithTagSeed(seed), controller.WithGuard(guard))...)
			return rc, mo.built(err)
		}
		var err error
		if r.rc, err = build(); err != nil {
			return nil, err
		}
		if n.emulatedOf(id) != nil {
			r.load = nil // the firmware bears its own load
		}
		if mo != nil {
			r.rebuild = build
			l.relays[id] = r
		}
		relayed[id], all = r, append(all, r)
	}
	l.loads = func(path string) *surf.Surface {
		if r, ok := relayed[c.t.Owner(path)]; ok {
			return r.load
		}
		return nil
	}
	if len(relayed) == 0 {
		return controller.WithRelays(nil), nil
	}
	return controller.WithRelays(func(path string) controller.Relayer {
		if r, ok := relayed[c.t.Owner(path)]; ok {
			if e := n.emulatedOf(r.id); e != nil {
				return emulatedRelay{r, e}
			}
			return r
		}
		return nil
	}, all...), nil
}

// validity is what status says of the life whose BMC is ctl.
func (c *composition) validity(ctl *controller.Sim) operator.Validity {
	rep, sel := c.res.Report(), c.res.Profile()
	v := operator.Validity{Mode: operator.Mode{Run: operator.RunReplay}, Unknown: rep.Unknown, Uncalibrated: uncalibrated(c.p)}
	if c.mo != nil {
		v.Mode.Run = operator.RunModelled
	}
	for _, w := range rep.Warnings {
		v.Warnings = append(v.Warnings, w.String())
	}
	if sel.Why != "" {
		v.Unvalidated = []operator.Unvalidated{{Controller: "bmc", Key: sel.Key, Why: sel.Why}}
	}
	if c.res.Pinned() {
		c.sourced = append(c.sourced, profile.Sourced{Name: "pinned write answer", Value: "204 with no body",
			From: profile.Provisional})
	}
	if c.n.cfg.Generated {
		c.sourced = append(c.sourced, profile.Sourced{Name: "accounts", Value: "1 generated Administrator", From: "generated"})
	}
	for _, s := range c.sourced {
		v.Source = append(v.Source, operator.Sourced{Controller: cmp.Or(s.Controller, string(answerer.BMC)), Name: s.Name,
			Value: s.Value, From: string(s.From)})
	}
	declared := c.t.Store().Defects()
	for _, at := range slices.Sorted(maps.Keys(declared)) {
		path, _, _ := strings.Cut(at, "?")
		v.Source = append(v.Source, operator.Sourced{Controller: string(c.t.Owner(path)), Name: "captured defect",
			Value: at + " " + string(declared[at]), From: "capture"})
	}
	if i := c.mo.ipmi(); i != nil {
		v.Source = append(v.Source, bootRow(i.Boot, ctl.BootFlags()))
		v.Source = append(v.Source, lanRows(ctl.IPMI().LANPlaced())...)
		v.Source = append(v.Source, c.mo.selRows(ctl)...)
	}
	return v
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
