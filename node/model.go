// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/tyto/admission"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/belief"
	"github.com/sineferro/tyto/controller/capability"
	"github.com/sineferro/tyto/controller/update"
	"github.com/sineferro/tyto/ingest/generate"
	"github.com/sineferro/tyto/ingest/recorded"
	"github.com/sineferro/tyto/internal/framing"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/fw"
	"github.com/sineferro/tyto/operator"
)

var (
	errShownTwice = errors.New("node: the binding writes a resource the staged settings show")
)

// ModelError is why a platform cannot model a capture: the step of the model that refused it, in fixed words, for its
// cause.
type ModelError struct {
	Step string
	Err  error
}

func (e *ModelError) Error() string { return "node: " + e.Step }

func (e *ModelError) Unwrap() error { return e.Err }

// The steps of the model a refusal names.
const (
	stepSets         = "the tree holds no set of the BMC, or of a relay that answered"
	stepDerive       = "the tree's rows and hosts derive no start from the capture"
	stepStart        = "the machine does not start at the state the capture shows"
	stepMachine      = "the hardware is not one the machine can run"
	stepBelief       = "a set's desync rules are not ones its controller can run"
	stepReports      = "a metric report entry is not one the machine can refresh"
	stepShown        = "the binding writes a resource the staged settings show"
	stepCapabilities = "a set's capabilities do not build over the capture"
	stepIPMI         = "the IPMI the BMC's set states cannot be served over the capture"
)

// modelRefused is the refusal of a platform that cannot model the capture, at step, for cause.
func modelRefused(step string, cause error) error {
	return admission.Refuse(admission.KindModel, &ModelError{Step: step, Err: cause})
}

// blueprint is what a platform and its capture give every node of a start alike. Nothing changes it once it is made, so the
// nodes share it.
type blueprint struct {
	pl       *platform.Platform
	bundle   string             // the bundle of the platform tree the start is at
	derived  generate.Derived   // from the capture as it was captured, under no node's identity
	writing  controller.Binding // what the binding writes, on the profile's forms
	computer string             // the computer the BMC powers; "" for none
	host     machine.Host       // the computer the BMC powers, as the machine runs it
	hosted   bool               // that computer has a host, which a backend may run
	systems  map[string]string  // the computer each system resource stands for, by its path
	classes  map[controller.Place]controller.WriteRule
	// hostPower is the computer's power as the capture showed it, rendered as a request names it; taken is when the capture
	// was taken.
	hostPower string
	taken     time.Time
	keysOnce  sync.Once
	keys      map[answerer.ID][]machine.Key // by the controller whose bodies show them
}

// model is what a modelled node keeps across its lives: its machine, which is the hardware and outlives every crash
// of a controller, the binding its controllers write through, and the host whose boot complete opens a gated relay.
type model struct {
	*blueprint
	b       generate.Binding // the blueprint's, under the node's own identity
	m       *machine.Core
	ids     atomic.Int64                    // the ids of the armed and deferred entries of every controller
	beliefs map[answerer.ID]*belief.Machine // the controllers that desync, each over the machine as it believes it
	unset   []profile.Sourced               // the regions at their chart's start, no event or capture having set them
	ports   []string                        // the ids of the network interfaces its system lists, whose cables may be pulled
	ledger  *update.Ledger                  // the node's firmware updates, which outlive the model
	att     attestation                     // what its controllers attest with, which outlives the model

	start map[machine.Key]string // the machine's state as the level starts it, which no later level's is

	remarks []Remark // what the controllers' sets state that the capture makes no thing of
}

// inputsOf is what a start r, its capture as t serves it, gives to derive a machine from.
func inputsOf(r *admission.Resolved, t *recorded.Tree) generate.Inputs {
	var rs []generate.Resource
	for r := range t.Store().Lent() {
		if r.Defect != "" {
			continue
		}
		rs = append(rs, generate.Resource{Path: r.Path, Body: r.Body, Controller: string(cmp.Or(r.Controller, answerer.BMC))})
	}
	var dark []string
	for _, x := range r.Relays() {
		if !x.Answered {
			dark = append(dark, x.ID)
		}
	}
	return generate.Inputs{Resources: rs, Platform: r.Platform(), Aliases: r.Table().Rules[r.Store().Family()].Aliases,
		Dark: dark}
}

// blueprintOf derives the blueprint of the start r, whose capture t is as it was captured.
func blueprintOf(r *admission.Resolved, t *recorded.Tree) (*blueprint, error) {
	pl := r.Platform()
	if _, ok := pl.Sets[string(answerer.BMC)]; !ok || slices.ContainsFunc(answeredRelays(r), func(x admission.Relay) bool {
		return pl.Sets[x.ID] == nil
	}) {
		return nil, modelRefused(stepSets, nil)
	}
	d, err := generate.Derive(inputsOf(r, t))
	if err != nil {
		return nil, modelRefused(stepDerive, err)
	}
	identify := pl.Sets[string(answerer.BMC)].IPMI
	d.Binding.Rows = slices.DeleteFunc(d.Binding.Rows, func(r generate.Row) bool { return identifies(identify, t, r) })
	computer := pl.Hardware.Wiring[string(answerer.BMC)].Power
	bp := &blueprint{pl: pl, bundle: r.Bundle(), derived: d, computer: computer, systems: d.Systems, classes: writeClasses(),
		taken:   r.Taken(),
		writing: d.Binding.Bind(r.Profile().Profile, func(path string) string { return string(t.Owner(path)) })}
	bp.host, bp.hosted = d.Hosts[computer]
	if key := machine.Region(computer, machine.PowerRegion); computer != "" {
		bp.hostPower = controller.Rendered(key, d.Values[key].Text)
	}
	return bp, nil
}

// ownOf are the resources of the start r whose bodies t serves under an identity of its own.
func ownOf(r *admission.Resolved, t *recorded.Tree) []generate.Resource {
	if t.Store() == recorded.Store(r.Store()) {
		return nil
	}
	captured := slices.Collect(r.Store().Lent())
	var own []generate.Resource
	i := 0
	for x := range t.Store().Lent() { // the capture's, in its order
		if !bytes.Equal(x.Body, captured[i].Body) {
			own = append(own, generate.Resource{Path: x.Path, Body: x.Body, Controller: string(x.Controller)})
		}
		i++
	}
	return own
}

// modelOf builds the machine and binding of a node of the blueprint bp and the start r, its capture as t serves it, so that a
// replica's own identity is the state its machine starts in.
func modelOf(bp *blueprint, r *admission.Resolved, t *recorded.Tree, clk clock.Clock, index int, seed []byte,
	ledger *update.Ledger, att attestation) (*model, error) {
	pl := bp.pl
	d, err := bp.derived.With(ownOf(r, t))
	if err != nil {
		return nil, modelRefused(stepDerive, err)
	}
	mo := &model{blueprint: bp, b: d.Binding, ledger: ledger, att: att}
	cfg := machine.Config{SKU: pl.Hardware.SKU, Hardware: &pl.Hardware, State: d.Values, Clock: clk,
		Seed: machineSeed(seed, index), Hosts: d.Hosts, Delays: d.Delays, History: 1 << 12, Supplied: supplied(pl)}
	var untouched []machine.Key
	if cfg.State, untouched, err = machine.Start(cfg, mo.computer); err != nil {
		return nil, modelRefused(stepStart, err)
	}
	// Past the settling, whose own boot would take it.
	if pl.Sets[string(answerer.BMC)].Capabilities.BootOverride != nil {
		for k, v := range capability.BootStart(controller.Opaque(t.Source(answerer.BMC)), mo.system(), mo.computer) {
			cfg.State[k] = machine.Value{Text: v, Validity: machine.Valid}
		}
	}
	if mo.computer != "" {
		var collection string
		if n := pl.Sets[string(answerer.BMC)].Capabilities.NetworkLinks; n != nil {
			collection = n.Collection
		}
		mo.ports = capability.Ports(capability.Context{Source: controller.Opaque(t.Source(answerer.BMC)), System: mo.system(),
			Computer: mo.computer}, collection)
	}
	mo.start = make(map[machine.Key]string, len(cfg.State))
	for k, v := range cfg.State {
		mo.start[k] = v.Text
	}
	if mo.att.start == nil {
		mo.att.start = mo.start
	}
	for _, k := range untouched {
		mo.unset = append(mo.unset, profile.Sourced{Name: "start of " + k.String(), Value: cfg.State[k].Text,
			From: profile.Provisional})
	}
	if mo.m, err = machine.New(cfg); err != nil {
		return nil, modelRefused(stepMachine, err)
	}
	if mo.beliefs, err = mo.believers(clk, seed, index); err != nil {
		mo.m.Stop()
		return nil, modelRefused(stepBelief, err)
	}
	return mo, nil
}

// supplied are the components a part played for an emulated controller is the configuration port of: it has to learn each
// time they get their power back.
func supplied(pl *platform.Platform) []string {
	var out []string
	for _, file := range pl.Emulation {
		for _, r := range file.Recipes {
			for _, x := range r.I2C {
				if x.Kind == platform.PartCPLDConfig {
					out = append(out, x.Of)
				}
			}
		}
	}
	return out
}

// believers are the wrappers of the machine for the controllers whose sets switch desync on, each with its own rules,
// drawing from the node's seed, and each hooked to the machine; they live as long as the node, so a controller built
// anew over one keeps what it held.
func (mo *model) believers(clk clock.Clock, seed []byte, index int) (map[answerer.ID]*belief.Machine, error) {
	out := map[answerer.ID]*belief.Machine{}
	for id, set := range mo.pl.Sets {
		d := set.Capabilities.Desync
		if d == nil {
			continue
		}
		b, err := belief.New(mo.m, belief.Config{ID: id, Computer: mo.pl.Hardware.Wiring[id].Power, Effects: d.Effects,
			Seed: seedOf(seed, "desync", strconv.Itoa(index)), Clock: clk, Next: func() int { return int(mo.ids.Add(1)) }})
		if err != nil {
			return nil, err
		}
		mo.m.Hook(id, b)
		out[answerer.ID(id)] = b
	}
	return out, nil
}

// image is the option that has controller id answer nothing while a part holding its own image is dark.
func (mo *model) image(id answerer.ID) controller.Option {
	return controller.WithImage(fw.Own(&mo.pl.Hardware, string(id))...)
}

// dark says whether a part holding the own image of controller id is dark, which leaves it answering nothing.
func (mo *model) dark(id answerer.ID) bool {
	view := mo.m.View()
	return slices.ContainsFunc(fw.Own(&mo.pl.Hardware, string(id)), func(part string) bool {
		_, dark := view.Value(machine.Faulted(part, machine.FaultDark))
		return dark
	})
}

// machineFor is the machine controller id reads: the node's as the controller believes it where its set desyncs, else
// m, which is the node's machine, or its stand-in where the node has no model.
func (mo *model) machineFor(id answerer.ID, m machine.Machine) machine.Machine {
	if mo != nil && mo.beliefs[id] != nil {
		return mo.beliefs[id]
	}
	return m
}

// viewFor is the view relayed controller id answers on, given the exposing controller's: the truth beneath it, or the
// controller's own view where its set desyncs.
func (mo *model) viewFor(id answerer.ID) func(machine.Instant) machine.Instant {
	if mo != nil && mo.beliefs[id] != nil {
		return func(machine.Instant) machine.Instant { return mo.beliefs[id].View() }
	}
	return belief.Truth
}

// The bounds on the copy a stale surface keeps, beside the views, which the machine holds already: the report entries it
// takes samples of, and the bytes of each value. An entry past either answers from the key it reports on, as the copy
// holds it, with its captured stamp.
const (
	maxSamples    = 1 << 14
	maxSampleText = 4 << 10
)

// samplesOf are the samples a surface's copy keeps of held, the most it may and each within its bytes.
func samplesOf(held []controller.ReportValue) map[string]belief.Sample {
	samples := map[string]belief.Sample{}
	for _, h := range held {
		if len(samples) < maxSamples && len(h.Value.Text) <= maxSampleText {
			samples[h.ID] = belief.Sample{Value: h.Value, At: h.Shown}
		}
	}
	return samples
}

// freeze is how a stale surface takes its copy as it goes stale: the view the exposing controller answers on, that of each
// relayed controller that keeps a view of its own, the metric report entries of every controller as they stand, and what
// each of controllers holds of its own. The views lie over one truth, read after every belief and every controller, so that
// the machine in the copy is of one instant. A surface calls it with its own locked, which a reset does in its controller's
// turn to write: so it takes no such turn, and a write under way may be in the copy in part.
func (mo *model) freeze(clk clock.Clock, reps map[answerer.ID]*controller.Reports,
	controllers func() map[string]*controller.Sim) func() any {
	return func() any {
		memories := map[string]*controller.Memory{}
		for id, c := range controllers() {
			memories[id] = c.Memory()
		}
		var held []controller.ReportValue
		for _, id := range slices.Sorted(maps.Keys(reps)) {
			if reps[id] != nil {
				held = append(held, reps[id].Held()...)
			}
		}
		samples := samplesOf(held)
		beliefs := map[answerer.ID]belief.Beliefs{}
		for id, b := range mo.beliefs {
			beliefs[id] = b.Beliefs()
		}
		truth := mo.m.View()
		f := &controller.Frozen{At: truth.Now(), Own: belief.Frozen(beliefs[answerer.BMC].Over(truth), clk, samples, memories),
			Relayed: map[string]machine.Instant{}}
		for id, h := range beliefs {
			if id != answerer.BMC {
				f.Relayed[string(id)] = belief.Frozen(h.Over(truth), clk, samples, memories)
			}
		}
		return f
	}
}

// shownKeys are the machine keys the bodies of controller id show, which the rows of a stale surface compare for it: each
// row's key, and the absent and dark faults of each part a row shows the presence of.
func (bp *blueprint) shownKeys(id answerer.ID) []machine.Key {
	bp.keysOnce.Do(func() {
		sets := map[answerer.ID]map[machine.Key]bool{}
		for _, r := range bp.derived.Binding.Rows {
			c := answerer.ID(r.Controller)
			set := sets[c]
			if set == nil {
				set = map[machine.Key]bool{}
				sets[c] = set
			}
			if part, ok := r.Source.Part(); ok {
				set[machine.Faulted(part, machine.FaultAbsent)], set[machine.Faulted(part, machine.FaultDark)] = true, true
			} else if k, ok := r.Source.Key(); ok {
				set[k] = true
			}
		}
		bp.keys = map[answerer.ID][]machine.Key{}
		for c, set := range sets {
			bp.keys[c] = slices.Sorted(maps.Keys(set))
		}
	})
	return bp.keys[id]
}

// raise makes every id handed out after past top, as one restored entry holds.
func (mo *model) raise(top int) {
	for {
		if cur := mo.ids.Load(); cur >= int64(top) || mo.ids.CompareAndSwap(cur, int64(top)) {
			return
		}
	}
}

// bootTime is how long controller id boots after its reset, as the platform states it or by default.
func (mo *model) bootTime(id answerer.ID) time.Duration {
	return generate.BootTime(&mo.pl.Hardware, string(id))
}

// machineSeed is the seed of a node's machine: its own for each node of the replicas' seed.
func machineSeed(seed []byte, index int) uint64 {
	sum := sha256.Sum256(framing.Message("machine", string(seed), strconv.Itoa(index)))
	return binary.BigEndian.Uint64(sum[:8])
}

// sourced are the values a modelled node runs on that no capture supplied: the host's and the BMC's timings as
// the platform states them, or by default, and the regions nothing set.
func (mo *model) sourced() []profile.Sourced {
	return slices.Concat(mo.derived.Rows, mo.unset, []profile.Sourced{mo.derived.Boot})
}

// unvalidated is the row that says no capture covers the combination the node runs, with the host as it is, or nil when
// one does; held is the row of a node at a bundle that does not state the firmware its machine holds, which then says it.
func (mo *model) unvalidated(held *operator.Unvalidated) *operator.Unvalidated {
	if held != nil {
		return held
	}
	key := machine.Region(mo.computer, machine.PowerRegion)
	on, _ := mo.m.View().Value(key)
	if mo.pl.Covered() && controller.Rendered(key, on.Text) == mo.hostPower {
		return nil
	}
	var levels []string
	for _, c := range slices.Sorted(maps.Keys(mo.pl.Bundle.Controllers)) {
		levels = append(levels, c+" "+mo.pl.Bundle.Controllers[c])
	}
	return &operator.Unvalidated{Controller: "node", Key: strings.Join(levels, ", "),
		Why: unstated}
}

// fixtures are the captures each controller's set was taken from, aged on the node clock now.
func (mo *model) fixtures(now time.Time) []operator.Fixture {
	var out []operator.Fixture
	for _, id := range slices.Sorted(maps.Keys(mo.pl.Sets)) {
		_, level, _ := strings.Cut(mo.pl.Sets[id].ID, "/")
		level, _, _ = strings.Cut(level, "/")
		out = append(out, operator.Fixture{Controller: id, Level: level, Taken: mo.taken, Age: now.Sub(mo.taken).String()})
	}
	return out
}

// divergences are the platform's register of stated differences.
func (mo *model) divergences() []operator.Divergence {
	var out []operator.Divergence
	view := mo.m.View()
	for _, c := range slices.Sorted(maps.Keys(mo.pl.Hardware.Computers)) {
		if part, ok := view.Value(machine.Region(c, machine.SettingsEmptied)); ok {
			out = append(out, operator.Divergence{Kind: operator.SettingsEmptied, Where: c, What: part.Text})
		}
	}
	for _, id := range slices.Sorted(maps.Keys(mo.pl.Divergences.Entries)) {
		d := mo.pl.Divergences.Entries[id]
		out = append(out, operator.Divergence{Kind: id, Where: d.Path, What: d.What, From: d.From})
	}
	return out
}

// reports are the metric report entries each controller of t, and each relay in relays, refreshes from the machine, by
// controller.
func (mo *model) reports(t *recorded.Tree, relays []admission.Relay, clk clock.Clock) (
	map[answerer.ID]*controller.Reports, error) {
	by := map[answerer.ID][]controller.Entry{}
	for _, e := range mo.b.Entries() {
		path, _, _ := strings.Cut(e.ID, "#")
		c := t.Owner(path)
		by[c] = append(by[c], e)
	}
	out := map[answerer.ID]*controller.Reports{}
	ids := []answerer.ID{answerer.BMC}
	for _, r := range relays {
		ids = append(ids, answerer.ID(r.ID))
	}
	for _, c := range ids {
		r, err := controller.NewReports(mo.m, clk, by[c])
		if err != nil {
			return nil, modelRefused(stepReports, err)
		}
		out[c] = r
	}
	return out, nil
}

// binding is the controllers' binding: each path's rows found under its kept form, and each report entry read from the
// reports of the controller that owns it.
func (mo *model) binding(t *recorded.Tree, reps map[answerer.ID]*controller.Reports) controller.Binding {
	b := mo.writing
	b.At = func(path string) []controller.BoundProperty { return mo.writing.At(t.Kept(path)) }
	b.Report = func(id string) (machine.Value, time.Time, bool) {
		path, _, _ := strings.Cut(id, "#")
		return reps[t.Owner(path)].Read(id)
	}
	return b
}

// identifies says whether r is the state that the capture alone gives an indicator at the place where set, the BMC's, has IPMI
// show the identify state, which takes that row's place.
func identifies(set *platform.IPMI, t *recorded.Tree, r generate.Row) bool {
	if set == nil || set.Identify == nil || r.Rule != generate.StateRule || r.Pointer != "/IndicatorLED" {
		return false
	}
	at := placeOf(&set.Identify.At)
	return controller.Place{Path: r.Path, Pointer: r.Pointer} == controller.Place{Path: t.Kept(at.Path), Pointer: at.Pointer}
}

// cabled says whether c names a port of the computer the BMC powers, which the system it serves lists.
func (mo *model) cabled(c machine.Cable) bool {
	return c.Computer == mo.computer && slices.Contains(mo.ports, c.Port)
}

// system is the first system resource that stands for the computer the BMC powers; "" for none.
func (mo *model) system() string {
	for _, path := range slices.Sorted(maps.Keys(mo.systems)) {
		if mo.systems[path] == mo.computer {
			return path
		}
	}
	return ""
}

// writes are the BMC's write path over own, its capture holding paths: the family's forms, its systems' resets, and the classes
// and code of the capabilities its set names, or fail-closed classes where it names none.
func (mo *model) writes(own controller.Recorded, paths []string, p profile.Profile) (controller.Option, []profile.Sourced,
	error) {
	sys := mo.system()
	w := controller.Writes{Properties: maps.Clone(mo.classes), Systems: mo.systems,
		Forms: p.Writes, Manager: capability.ManagerOf(own, sys)}
	var post []string
	for _, s := range mo.host.Post {
		post = append(post, s.State)
	}
	set, err := mo.capabilities(answerer.BMC, mo.updating(capability.Context{Source: controller.Opaque(own), Paths: paths,
		System: sys, Computer: mo.computer, Post: post, Complete: mo.host.Complete, Systems: mo.systems}))
	if set == nil || err != nil {
		return controller.WithWrites(w), nil, err
	}
	mo.remark(answerer.BMC, set)
	// The staged settings show the live values from the machine; a row there would show them again in the binding's
	// own encoding.
	if live := set.Live(); live != "" && slices.ContainsFunc(mo.b.Rows, func(r generate.Row) bool { return r.Path == live }) {
		return nil, nil, modelRefused(stepShown, errShownTwice)
	}
	return controller.WithWrites(set.Writes(w)), set.Sourced(), nil
}

// updating gives ctx what a controller of the node judges a firmware update by, the same for each: the hardware, the
// images, the node's ledger, and the platform's firmware steps over its bundles from the one the node is at.
func (mo *model) updating(ctx capability.Context) capability.Context {
	ctx.Hardware, ctx.Images, ctx.Ledger = &mo.pl.Hardware, mo.pl.Images.Entries, mo.ledger
	ctx.Steps, ctx.Bundles, ctx.Bundle = mo.pl.Steps, mo.pl.Bundles, mo.bundle
	ctx.Attesting = mo.attesting()
	return ctx
}

// relayWrites is the write path of the relayed controller id over its capture src, holding paths: the classes and code
// of the capabilities its set names, in the BMC's family's forms, and the values they run on that no capture supplied;
// none where it names none, when its writes keep the replay's refusal.
func (mo *model) relayWrites(id answerer.ID, src controller.Recorded, paths []string, p profile.Profile) (
	[]controller.Option, []profile.Sourced, error) {
	set, err := mo.capabilities(id, mo.updating(capability.Context{Source: controller.Opaque(src), Paths: paths}))
	if set == nil || err != nil {
		return nil, nil, err
	}
	mo.remark(id, set)
	rows := set.Sourced()
	for i := range rows {
		rows[i].Controller = string(id)
	}
	return []controller.Option{controller.WithWrites(set.Writes(controller.Writes{Forms: p.Writes}))}, rows, nil
}

// remark keeps what the set of controller id remarks on, once each over the node's lives.
func (mo *model) remark(id answerer.ID, set *capability.Set) {
	for _, text := range set.Remarks() {
		r := Remark{Controller: string(id), Text: text}
		if !slices.Contains(mo.remarks, r) {
			mo.remarks = append(mo.remarks, r)
		}
	}
}

// capabilities are the capabilities the set of controller id names, built over ctx with the id and the tier-3
// enumerations it holds; nil where it names none.
func (mo *model) capabilities(id answerer.ID, ctx capability.Context) (*capability.Set, error) {
	s := mo.pl.Sets[string(id)]
	if s == nil || s.Capabilities.On() == nil {
		return nil, nil
	}
	ctx.ID = string(id)
	if st := s.Capabilities.StagedSettings; st != nil {
		ctx.Enumerations = st.Enumerations
	}
	set, err := capability.New(ctx, s.Capabilities)
	if err != nil {
		return nil, modelRefused(stepCapabilities, err)
	}
	return set, nil
}

// uncalibrated is the row naming the capacity values of p no capture calibrated, or nil when every one was.
func uncalibrated(p profile.Profile) []operator.Uncalibrated {
	var vals []string
	for _, v := range []struct {
		name string
		from profile.From
	}{{"session cap", p.Sessions.Cap.From}, {"connection cap", p.Listener.Conns.From},
		{"socket guard", p.Listener.Guard.From}} {
		if v.from != profile.Capture {
			vals = append(vals, v.name)
		}
	}
	if len(vals) == 0 {
		return nil
	}
	return []operator.Uncalibrated{{Controller: string(answerer.BMC), Values: vals}}
}

// updaters are the controllers that take firmware updates, or the one named alone where it does, each as its set states it.
func (mo *model) updaters(controller string) map[string]*platform.FirmwareUpdate {
	out := map[string]*platform.FirmwareUpdate{}
	for id, s := range mo.pl.Sets {
		if u := s.Capabilities.FirmwareUpdate; u != nil && (controller == "" || id == controller) {
			out[id] = u
		}
	}
	return out
}

// refusesAs says whether the controller, or any controller where none is named, states the refusal name.
func (mo *model) refusesAs(controller, name string) bool {
	for _, u := range mo.updaters(controller) {
		if _, ok := u.Refusals[name]; ok {
			return true
		}
	}
	return false
}

// flashes says whether the controller, or any controller where none is named, takes updates and flashes the component.
func (mo *model) flashes(controller, component string) bool {
	for id := range mo.updaters(controller) {
		if slices.ContainsFunc(fw.Reported(&mo.pl.Hardware, id), func(sl fw.Slot) bool { return sl.Component == component }) {
			return true
		}
	}
	return false
}

// phased says whether the controller, or any controller where none is named, takes firmware updates in phases.
func (mo *model) phased(controller string) bool {
	for _, u := range mo.updaters(controller) {
		if u.Phases != nil {
			return true
		}
	}
	return false
}

// updates says whether any controller of the node takes firmware updates.
func (mo *model) updates() bool { return len(mo.updaters("")) > 0 }
