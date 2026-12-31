// SPDX-License-Identifier: BSD-3-Clause

package generate

import (
	"cmp"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/start/quantity"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/signal"
)

// ErrHost is a host whose boot states the machine does not hold for its boot progress.
var ErrHost = errors.New("generate: a host states a boot state its machine does not hold")

// The host every computer with a boot progress runs where the platform states none of its own: two POST states held a
// second each, then boot complete, and an OS that honours a graceful request after a second.
const (
	bootComplete   = "SystemHardwareInitializationComplete"
	postStep       = time.Second
	osShutdown     = time.Second
	powerDelay     = 2 * time.Second // to power on or off
	controllerBoot = 30 * time.Second
)

// postStates are the default POST states.
var postStates = []string{"PrimaryProcessorInitializationStarted", "MemoryInitializationStarted"}

// Inputs are what a modelled node derives its machine's start from.
type Inputs struct {
	Resources []quantity.Resource // every captured resource, as the node serves it
	Platform  *platform.Platform
	Aliases   profile.Aliases
	// Dark are the controllers the capture holds no answer of, whose stated rows it cannot bind.
	Dark []string
}

// Derived is what a capture and a platform give a node before its machine is built. Nothing changes it once it is made, so
// nodes share it.
type Derived struct {
	Binding Binding
	Values  map[statekey.Key]machine.Value // the machine's initial state, as the capture holds it
	Systems map[string]string              // the computer each system resource stands for, by its path
	Hosts   map[string]machine.Host
	Delays  map[string]machine.Delays
	// Rows say where the host's timings, the reports' phase and the host-off readings came from, which readings were
	// joined to no sensor as several give their number, and which stated files a dark controller's set had skipped.
	Rows []profile.Sourced
	// Boot says where the BMC's boot time came from; it follows the rows of the start the node settles.
	Boot profile.Sourced

	pl     *platform.Platform
	stated quantity.Rows
}

// With is d for a node that serves the bodies own in place of the captured ones of their paths, as one of an identity of its
// own does: Values, and the state and the report entries of Binding, are as they show them, and the rest is d's, shared.
func (d Derived) With(own []quantity.Resource) (Derived, error) {
	if len(own) == 0 {
		return d, nil
	}
	b, err := d.Binding.with(own)
	if err != nil {
		return Derived{}, d.stated.Refused(err)
	}
	d.Binding = b
	d.Values = valuesOf(b.initial(&d.pl.Hardware, d.pl.Bundle.Components))
	return d, nil
}

func valuesOf(initial map[statekey.Key]string) map[statekey.Key]machine.Value {
	out := make(map[statekey.Key]machine.Value, len(initial))
	for k, v := range initial {
		out[k] = machine.Value{Text: v, Validity: machine.Valid}
	}
	return out
}

// Derive is the binding of in's capture, the values its machine starts at, and the hosts and defaults it runs on.
func Derive(in Inputs) (Derived, error) {
	pl := in.Platform
	d := Derived{Systems: map[string]string{}, Hosts: map[string]machine.Host{}, Delays: map[string]machine.Delays{}, pl: pl,
		stated: quantity.RowsOf(in.Resources, pl, in.Dark)}
	var skipped []profile.Sourced
	for _, id := range slices.Sorted(maps.Keys(d.stated.Skipped)) {
		skipped = append(skipped, profile.Sourced{Name: "stated rows skipped",
			Value: "controllers/" + d.stated.Skipped[id].ID + ".yaml", From: profile.Capture, Controller: id})
	}
	b, err := Generate(in.Resources, d.stated.All, in.Aliases)
	if err != nil {
		return Derived{}, d.stated.Refused(err)
	}
	if err := b.limits(&pl.Hardware, in.Resources, d.stated.All); err != nil {
		return Derived{}, d.stated.Refused(err)
	}
	b, initial, err := b.Initial(&pl.Hardware, pl.Bundle.Components)
	if err != nil {
		return Derived{}, err
	}
	d.Binding, d.Values = b, valuesOf(initial)
	computer := pl.Hardware.Wiring[string(answerer.BMC)].Power
	gated, err := hostOff(pl.Hardware.Signals, computer)
	if err != nil {
		return Derived{}, err
	}
	for c := range pl.Hardware.Computers {
		if !slices.Contains(pl.Hardware.Statechart[c].Regions, statekey.BootProgress) {
			continue
		}
		h := hostOf(pl.Hardware.Hosts[c])
		if set := pl.Sets[string(answerer.BMC)]; c == computer && set != nil && set.Capabilities.StagedSettings != nil &&
			set.Capabilities.StagedSettings.ApplyFailure != nil {
			f := set.Capabilities.StagedSettings.ApplyFailure
			h.Failures, h.FailureEmpties = slices.Clone(f.Messages), f.Settings == "emptied"
		}
		for _, s := range slices.Concat(h.Post, []machine.Step{{State: h.Complete}, {State: cmp.Or(h.NoBoot, h.Complete)}}) {
			if !quantity.BootState(c, s.State) || s.State == h.NoBoot &&
				slices.ContainsFunc(h.Post, func(p machine.Step) bool { return p.State == h.NoBoot }) {
				return Derived{}, ErrHost
			}
		}
		if in := pl.Hardware.Hosts[c].Install; in != nil && (!quantity.BootState(c, in.State) ||
			slices.ContainsFunc(h.Post, func(p machine.Step) bool { return p.State == in.State })) {
			return Derived{}, ErrHost
		}
		d.Hosts[c] = h
		power := orElse(pl.Hardware.Hosts[c].PowerTime, powerDelay)
		d.Delays[c] = machine.Delays{On: power, Off: power}
	}
	for _, r := range b.Rows {
		sys, ok := strings.CutPrefix(r.Path, "/redfish/v1/Systems/")
		k, _ := r.Source.Key()
		_, owned := pl.Hardware.Computers[k.Owner()]
		sys = strings.TrimSuffix(sys, "/")
		if power := k.Class() == statekey.RegionKey && k.Name() == statekey.PowerRegion; ok && power && owned && sys != "" &&
			!strings.Contains(sys, "/") {
			// An action's path is cut from the system's unslashed form, whichever form was captured.
			d.Systems[r.Path], d.Systems["/redfish/v1/Systems/"+sys] = k.Owner(), k.Owner()
		}
	}
	d.Rows = slices.Concat(rowsOf(pl, computer, d.Hosts, len(b.Entries()) > 0, gated), clashes(b.Rows), skipped)
	boot := BootTime(&pl.Hardware, string(answerer.BMC))
	d.Boot = profile.Sourced{Name: "controller boot", Value: boot.String(), From: profile.Provisional}
	if pl.Hardware.Wiring[string(answerer.BMC)].Boot != nil {
		d.Boot.From = profile.Manual
	}
	return d, nil
}

// orElse is the duration a platform states, or the default where it states none.
func orElse(stated *time.Duration, def time.Duration) time.Duration {
	if stated == nil {
		return def
	}
	return *stated
}

// BootTime is how long controller id boots after its reset, as the platform states it or by default.
func BootTime(hw *platform.Hardware, id string) time.Duration {
	return orElse(hw.Wiring[id].Boot, controllerBoot)
}

// hostOf is the host a computer runs as stated, the defaults where it states nothing.
func hostOf(stated platform.Host) machine.Host {
	complete := cmp.Or(stated.Complete, bootComplete)
	h := machine.Host{Complete: complete, NoBoot: stated.NoBoot, OS: machine.OSHonours,
		Shutdown: orElse(stated.ShutdownTime, osShutdown)}
	for _, s := range postOf(stated) {
		if s.State != complete {
			h.Post = append(h.Post, machine.Step{State: s.State, For: s.For})
		}
	}
	h.Post = append(h.Post, machine.Step{State: complete})
	if s := stated.Settings; s != nil {
		h.SettingsPart, h.SettingsFirmware, h.KeepSettings = s.Part, s.Firmware, s.Kept
	}
	return h
}

// postOf is the POST a host states, else the default one.
func postOf(stated platform.Host) []platform.PostStep {
	if len(stated.Post) > 0 {
		return stated.Post
	}
	out := make([]platform.PostStep, len(postStates))
	for i, s := range postStates {
		out[i] = platform.PostStep{State: s, For: postStep}
	}
	return out
}

// rowsOf are the rows that say where the host's timings, the reports' phase and the host-off readings of a node came
// from.
func rowsOf(pl *platform.Platform, computer string, hosts map[string]machine.Host, reports bool,
	gated []string) []profile.Sourced {
	var out []profile.Sourced
	if len(hosts) > 0 {
		c := computer
		if _, ok := hosts[c]; !ok {
			c = slices.Sorted(maps.Keys(hosts))[0]
		}
		stated := pl.Hardware.Hosts[c]
		from := func(given bool) profile.From {
			if given {
				return profile.Manual
			}
			return profile.Provisional
		}
		out = append(out, profile.Sourced{Name: "host POST sequence", Value: postText(postOf(stated)),
			From: from(len(stated.Post) > 0)},
			profile.Sourced{Name: "host OS response", Value: string(machine.OSHonours) + " after " +
				orElse(stated.ShutdownTime, osShutdown).String(), From: from(stated.ShutdownTime != nil)},
			profile.Sourced{Name: "host power delay", Value: orElse(stated.PowerTime, powerDelay).String(),
				From: from(stated.PowerTime != nil)})
	}
	if reports {
		out = append(out, profile.Sourced{Name: "report phase", Value: "each entry refreshes where epoch seconds modulo " +
			"its interval equal its captured Timestamp's", From: profile.Provisional})
	}
	if len(gated) > 0 {
		out = append(out, profile.Sourced{Name: "host-off readings", Value: strings.Join(gated, ", ") +
			": the signal graph's values with the host off", From: profile.Provisional})
	}
	return out
}

// clashes are the rows, one a controller, that list the readings joined to none of the sensors that give their number, each of
// which moves apart from its sensor; one a stated row binds is not among them.
func clashes(rows []quantity.Row) []profile.Sourced {
	at := map[string][]string{}
	for _, r := range rows {
		if r.Rule == quantity.ClashRule {
			at[r.Controller] = append(at[r.Controller], r.Place())
		}
	}
	var out []profile.Sourced
	for _, id := range slices.Sorted(maps.Keys(at)) {
		out = append(out, profile.Sourced{Name: "readings of a number several sensors give", Value: at[id],
			From: profile.Provisional, Controller: id})
	}
	return out
}

// postText is a POST as a source row gives it: its states, then boot complete, and how long each is held.
func postText(post []platform.PostStep) string {
	var states []string
	same := true
	for _, s := range post {
		states = append(states, s.State)
		same = same && s.For == post[0].For
	}
	if same {
		return strings.Join(states, ", ") + ", boot complete, " + post[0].For.String() + " each"
	}
	for i, s := range post {
		states[i] += " " + s.For.String()
	}
	return strings.Join(states, ", ") + ", boot complete"
}

// hostOff lists the signals the power of computer, the BMC's, gates: no capture shows their values with the host off.
func hostOff(signals map[string]platform.Signal, computer string) ([]string, error) {
	if computer == "" {
		return nil, nil
	}
	defs := map[string]string{}
	for id, s := range signals {
		defs[id] = s.From
	}
	g, err := signal.Compile(defs)
	if err != nil {
		return nil, err
	}
	return g.Gated(statekey.Region(computer, statekey.PowerRegion).String()), nil
}
