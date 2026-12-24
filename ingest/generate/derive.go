// SPDX-License-Identifier: BSD-3-Clause

package generate

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/tyto/controller"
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
	Resources []Resource // every captured resource, as the node serves it
	Platform  *platform.Platform
	Aliases   profile.Aliases
	// Dark are the controllers the capture holds no answer of, whose stated rows it cannot bind.
	Dark []string
}

// Derived is what a capture and a platform give a node before its machine is built. Nothing changes it once it is made, so
// nodes share it.
type Derived struct {
	Binding Binding
	Values  map[machine.Key]machine.Value // the machine's initial state, as the capture holds it
	Systems map[string]string             // the computer each system resource stands for, by its path
	Hosts   map[string]machine.Host
	Delays  map[string]machine.Delays
	// Rows say where the host's timings, the reports' phase and the host-off readings came from, which readings were
	// joined to no sensor as several give their number, and which stated files a dark controller's set had skipped.
	Rows []profile.Sourced
	// Boot says where the BMC's boot time came from; it follows the rows of the start the node settles.
	Boot profile.Sourced

	pl     *platform.Platform
	stated []string // the set each stated row is of, by its index
}

// With is d for a node that serves the bodies own in place of the captured ones of their paths, as one of an identity of its
// own does: Values, and the state and the report entries of Binding, are as they show them, and the rest is d's, shared.
func (d Derived) With(own []Resource) (Derived, error) {
	if len(own) == 0 {
		return d, nil
	}
	b, err := d.Binding.with(own)
	if err != nil {
		return Derived{}, d.refused(err)
	}
	d.Binding = b
	d.Values = valuesOf(b.initial(&d.pl.Hardware, d.pl.Bundle.Components))
	return d, nil
}

// refused is err as the error of the set whose stated row it names, where it names one.
func (d Derived) refused(err error) error {
	at, ok := errors.AsType[*indexed](err)
	if !ok {
		return err
	}
	if at.index >= len(d.stated) {
		return fmt.Errorf("generate: the row derived for a system's boot progress %w", at.err)
	}
	return &StatedError{Set: d.stated[at.index], Row: at.index - slices.Index(d.stated, d.stated[at.index]), Err: at.err}
}

func valuesOf(initial map[machine.Key]string) map[machine.Key]machine.Value {
	out := make(map[machine.Key]machine.Value, len(initial))
	for k, v := range initial {
		out[k] = machine.Value{Text: v, Validity: machine.Valid}
	}
	return out
}

// BootState says whether the machine may hold state as the boot progress of computer, as it may not a surface's form of one of
// its own words.
func BootState(computer, state string) bool {
	return controller.Own(machine.Region(computer, machine.BootProgress), state) == nil
}

// Derive is the binding of in's capture, the values its machine starts at, and the hosts and defaults it runs on.
func Derive(in Inputs) (Derived, error) {
	pl := in.Platform
	held := map[string]bool{}
	for _, r := range in.Resources {
		held[r.Path] = true
	}
	// A dark controller whose rows name a resource the capture holds is not dark but told apart from no other, and its
	// rows stay, for the binding to refuse.
	heldBy := func(rows []platform.StatedRow) bool {
		return slices.ContainsFunc(rows, func(r platform.StatedRow) bool {
			path, _, _ := strings.Cut(r.At, "#")
			return held[path]
		})
	}
	var stated []platform.StatedRow
	var skipped []profile.Sourced
	d := Derived{Systems: map[string]string{}, Hosts: map[string]machine.Host{}, Delays: map[string]machine.Delays{}, pl: pl}
	for _, id := range slices.Sorted(maps.Keys(pl.Sets)) {
		set := pl.Sets[id]
		if !slices.Contains(in.Dark, id) || len(set.Stated) == 0 || heldBy(set.Stated) {
			stated = append(stated, set.Stated...)
			d.stated = append(d.stated, slices.Repeat([]string{set.ID}, len(set.Stated))...)
			continue
		}
		skipped = append(skipped, profile.Sourced{Name: "stated rows skipped",
			Value: "controllers/" + set.ID + ".yaml", From: profile.Capture, Controller: id})
	}
	stated = append(stated, progressRows(in.Resources, pl, stated)...)
	b, err := Generate(in.Resources, stated, in.Aliases)
	if err != nil {
		return Derived{}, d.refused(err)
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
		if !slices.Contains(pl.Hardware.Statechart[c].Regions, machine.BootProgress) {
			continue
		}
		h := hostOf(pl.Hardware.Hosts[c])
		if set := pl.Sets[string(answerer.BMC)]; c == computer && set != nil && set.Capabilities.StagedSettings != nil &&
			set.Capabilities.StagedSettings.ApplyFailure != nil {
			f := set.Capabilities.StagedSettings.ApplyFailure
			h.Failures, h.FailureEmpties = slices.Clone(f.Messages), f.Settings == "emptied"
		}
		for _, s := range slices.Concat(h.Post, []machine.Step{{State: h.Complete}, {State: cmp.Or(h.NoBoot, h.Complete)}}) {
			if !BootState(c, s.State) || s.State == h.NoBoot &&
				slices.ContainsFunc(h.Post, func(p machine.Step) bool { return p.State == h.NoBoot }) {
				return Derived{}, ErrHost
			}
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
		if power := k.Class() == machine.RegionKey && k.Name() == machine.PowerRegion; ok && power && owned && sys != "" &&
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
func clashes(rows []Row) []profile.Sourced {
	at := map[string][]string{}
	for _, r := range rows {
		if r.Rule == ClashRule {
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
	return g.Gated(machine.Region(computer, machine.PowerRegion).String()), nil
}

// progressPlaces are where a system shows its boot progress, and the region of its computer each place shows.
var progressPlaces = []struct{ pointer, region string }{{"/BootProgress/LastState", machine.BootProgress},
	{"/BootProgress/LastStateTime", machine.BootProgressSince}}

// RowsLeft is how many more rows a bundle whose sets state rows may state before Derive reads them past the bound on
// stated rows: the bound, less the rows, and less the boot progress rows each row of a system's power may derive.
func RowsLeft(rows []platform.StatedRow) int {
	n := len(rows)
	for _, r := range rows {
		if progressing(r) {
			n += len(progressPlaces)
		}
	}
	return rowBound() - n
}

// progressing says whether r may derive boot progress rows: a row of a system's PowerState whose source is a computer's
// power.
func progressing(r platform.StatedRow) bool {
	sys, power := strings.CutSuffix(r.At, "#/PowerState")
	k, _ := machine.ParseKey(r.Source)
	id, system := strings.CutPrefix(sys, "/redfish/v1/Systems/")
	id = strings.TrimSuffix(id, "/")
	return power && system && id != "" && !strings.Contains(id, "/") && k.Class() == machine.RegionKey &&
		k.Name() == machine.PowerRegion
}

// progressRows bind each system's boot progress, at the places its capture shows it, to its computer's: the last
// state to the computer's boot progress, and when it was reached to the instant the machine stamps. A system is the
// path of a stated PowerState row whose computer has a boot progress; a place the platform states already is its own.
func progressRows(rs []Resource, pl *platform.Platform, stated []platform.StatedRow) []platform.StatedRow {
	bodies := map[string][]byte{}
	for _, r := range rs {
		if _, ok := bodies[r.Path]; !ok {
			bodies[r.Path] = r.Body
		}
	}
	at := map[string]bool{}
	for _, r := range stated {
		at[r.At] = true
	}
	var out []platform.StatedRow
	for _, r := range stated {
		sys, _ := strings.CutSuffix(r.At, "#/PowerState")
		k, _ := machine.ParseKey(r.Source)
		c := k.Owner()
		if !progressing(r) || !slices.Contains(pl.Hardware.Statechart[c].Regions, machine.BootProgress) {
			continue
		}
		body, ok := bodies[sys]
		if !ok {
			continue
		}
		for _, p := range progressPlaces {
			if place := sys + "#" + p.pointer; !at[place] && shows(body, p.pointer) {
				out = append(out, platform.StatedRow{At: place, Stated: true, Source: machine.Region(c, p.region).String()})
				at[place] = true
			}
		}
	}
	return out
}

func shows(body []byte, pointer string) bool {
	var v any
	if json.Unmarshal(body, &v) != nil {
		return false
	}
	for _, seg := range strings.Split(pointer, "/")[1:] {
		o, ok := v.(map[string]any)
		if !ok {
			return false
		}
		v = o[seg]
	}
	_, ok := v.(string)
	return ok
}
