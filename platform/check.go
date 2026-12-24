// SPDX-License-Identifier: BSD-3-Clause

package platform

import (
	"errors"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sineferro/tyto/internal/format/capdir"
)

var (
	joinModes   = []JoinMode{Redirect}
	readinesses = []Readiness{HostBootComplete, Always}
	// exposedWords are the networks a controller may be exposed on.
	exposedWords = []string{"oob"}
	// statedForms and statedTransforms are the words a hand-written binding row writes for how it writes a value and
	// what it does to it first.
	statedForms      = []string{"as-captured", "int-string", "shortest"}
	statedTransforms = []string{"floor"}
	// FromWords are the words that say where a value or a stated difference came from.
	FromWords = []string{"capture", "emulated", "manual", "provisional"}
	// name is a computer, component, kind, class, firmware kind, region or constraint: machine keys are built
	// from these with dots, so none may hold one.
	name = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)
	// Decimal is decimal text, a measured value as the machine holds one.
	Decimal = regexp.MustCompile(`^-?[0-9]+(\.[0-9]+)?([eE][-+]?[0-9]+)?$`)
)

// IsName says whether s is a plain name, as a machine key's owner and words are.
func IsName(s string) bool { return name.MatchString(s) }

func checkTopology(t *Topology) error {
	const name = "topology.yaml"
	if len(t.Controllers) == 0 {
		return fmt.Errorf("platform: %s %w: no controllers", name, ErrMalformed)
	}
	for _, c := range slices.Sorted(maps.Keys(t.Controllers)) {
		ctl := t.Controllers[c]
		if !id.MatchString(c) || len(ctl.Levels) == 0 {
			return fmt.Errorf("platform: %s %w: a controller needs an id and levels", name, ErrMalformed)
		}
		if (ctl.Family == "") != (len(ctl.Exposed) == 0) {
			return fmt.Errorf("platform: %s %w: controller %s is exposed with no family, or is not exposed and names one", name,
				ErrMalformed, c)
		}
		if slices.ContainsFunc(ctl.Exposed, func(w string) bool { return !slices.Contains(exposedWords, w) }) {
			return fmt.Errorf("platform: %s %w: controller %s is exposed on a network tyto does not know", name, ErrMalformed, c)
		}
		for i, level := range ctl.Levels {
			if !id.MatchString(level) || slices.Contains(ctl.Levels[:i], level) {
				return fmt.Errorf("platform: %s %w: controller %s has a bad or repeated level", name, ErrMalformed, c)
			}
		}
	}
	for _, c := range slices.Sorted(maps.Keys(t.Controllers)) {
		if len(t.Controllers[c].Exposed) == 0 && !slices.ContainsFunc(t.Joins, func(j Join) bool { return j.To == c }) {
			return fmt.Errorf("platform: %s %w: controller %s is exposed nowhere and joined by none", name, ErrReference, c)
		}
	}
	joined := map[string]bool{}
	for _, j := range t.Joins {
		if !slices.Contains(joinModes, j.Mode) {
			return fmt.Errorf("platform: %s %w: an unknown join mode", name, ErrMalformed)
		}
		if !slices.Contains(readinesses, j.Readiness) {
			return fmt.Errorf("platform: %s %w: a join with no known readiness", name, ErrMalformed)
		}
		_, from := t.Controllers[j.From]
		_, to := t.Controllers[j.To]
		if !from || !to || j.From == j.To {
			return fmt.Errorf("platform: %s %w: a join between controllers that are not two of its own", name, ErrReference)
		}
		if joined[j.To] {
			return fmt.Errorf("platform: %s %w: a controller joined more than once", name, ErrReference)
		}
		joined[j.To] = true
		if len(t.Controllers[j.From].Exposed) == 0 || len(t.Controllers[j.To].Exposed) > 0 {
			return fmt.Errorf("platform: %s %w: a join that is not from an exposed controller to an unexposed one", name,
				ErrReference)
		}
	}
	return nil
}

func checkDivergences(d *Divergences) error {
	for _, k := range slices.Sorted(maps.Keys(d.Entries)) {
		if !name.MatchString(k) || !slices.Contains(FromWords, d.Entries[k].From) {
			return fmt.Errorf("platform: divergences.yaml %w: a difference with an id that is no name, or from no known source",
				ErrMalformed)
		}
	}
	return nil
}

func checkStates(s *States) error {
	if len(s.Entries) > maxStates {
		return fmt.Errorf("platform: states.yaml %w: more states than a tree declares", ErrMalformed)
	}
	for _, k := range slices.Sorted(maps.Keys(s.Entries)) {
		if !capdir.ValidState(k) {
			return fmt.Errorf("platform: states.yaml %w: a state that is no id of words joined by hyphens", ErrMalformed)
		}
	}
	return nil
}

const stepsFile = "firmware-steps.yaml"

// checkSteps holds each bundle's list to ids, none twice and none the bundle itself, and the refusal to a name.
func checkSteps(s *Steps) error {
	if s.Refusal != "" && (!name.MatchString(s.Refusal) || len(s.Refusal) > maxCapValue) {
		return fmt.Errorf("platform: %s %w: a refusal that is no name, or too long", stepsFile, ErrMalformed)
	}
	for _, from := range slices.Sorted(maps.Keys(s.Next)) {
		list := s.Next[from]
		if !id.MatchString(from) {
			return fmt.Errorf("platform: %s %w: a bundle that is not an id", stepsFile, ErrMalformed)
		}
		for i, to := range list {
			if !id.MatchString(to) || to == from || slices.Contains(list[:i], to) {
				return fmt.Errorf("platform: %s %w: a bundle listed that is not an id, is its own, or is listed twice", stepsFile,
					ErrMalformed)
			}
		}
	}
	return nil
}

// maxImages is the most images a tree's catalogue holds.
const maxImages = 64

var digest = regexp.MustCompile(`^[0-9a-f]{64}$`)

// checkImages holds the catalogue to its bounds: a digest given once, and each image setting versions of firmware the
// hardware has, or refused by a name.
func checkImages(c *Images, h *Hardware) error {
	bad := func(what string) error { return fmt.Errorf("platform: images.yaml %w: %s", ErrMalformed, what) }
	if len(c.Entries) > maxImages {
		return bad("more images than a tree holds")
	}
	seen := map[string]bool{}
	for _, im := range c.Entries {
		switch {
		case !digest.MatchString(im.SHA256) || seen[im.SHA256]:
			return bad("a digest that is not 64 lower-case hex digits, or one given twice")
		case (len(im.Sets) == 0) == (im.Refuse == ""):
			return bad("an image that sets nothing and is not refused, or does both")
		case im.Refuse != "" && !name.MatchString(im.Refuse), len(im.Sets) > maxImages:
			return bad("a refusal that is no name, or an image setting too many keys")
		}
		seen[im.SHA256] = true
		for k, v := range im.Sets {
			if !firmwareOf(h, k) || !value(v) {
				return fmt.Errorf("platform: images.yaml %w: a version for no component's firmware, or one out of bounds",
					ErrReference)
			}
		}
	}
	return nil
}

// checkStepsBundles holds the steps of a tree to exactly its bundles: no key that is none, and no listed name that is none;
// each bundle's own list is held by its load.
func checkStepsBundles(s *Steps, bundles []string) error {
	if s == nil {
		return nil
	}
	if len(s.Next) != len(bundles) || slices.ContainsFunc(bundles, func(from string) bool {
		return slices.ContainsFunc(s.Next[from], func(to string) bool { return !slices.Contains(bundles, to) })
	}) {
		return fmt.Errorf("platform: %s %w: a key or a listed name that is no bundle of the tree", stepsFile, ErrReference)
	}
	return nil
}

// checkStepsRefusal holds the firmware update of each of the selected sets to the steps' refusal: given where one takes
// updates, and stated by each that does.
func checkStepsRefusal(s *Steps, sets map[string]*Set) error {
	for _, set := range sets {
		fu := set.Capabilities.FirmwareUpdate
		if fu == nil {
			continue
		}
		if s.Refusal == "" {
			return fmt.Errorf("platform: %s %w: no refusal, where a set takes firmware updates", stepsFile, ErrMalformed)
		}
		if _, stated := fu.Refusals[s.Refusal]; !stated {
			return fmt.Errorf("platform: %s %w: a refusal that a set taking firmware updates does not state", stepsFile,
				ErrReference)
		}
	}
	return nil
}

// checkStepsRead holds the refusal of steps to a tree that has some set take updates: where none does, nothing reads it.
func checkStepsRead(pls []*Platform) error {
	if s := pls[0].Steps; s != nil && s.Refusal != "" && !slices.ContainsFunc(pls, func(p *Platform) bool {
		return slices.ContainsFunc(slices.Collect(maps.Values(p.Sets)), func(set *Set) bool {
			return set.Capabilities.FirmwareUpdate != nil
		})
	}) {
		return fmt.Errorf("platform: %s %w: a refusal, where no set takes firmware updates", stepsFile, ErrMalformed)
	}
	return nil
}

func checkBundle(name string, b *Bundle, t *Topology) error {
	for _, c := range slices.Sorted(maps.Keys(b.Controllers)) {
		level := b.Controllers[c]
		if !id.MatchString(level) {
			return fmt.Errorf("platform: %s %w: a level that is not an id", name, ErrMalformed)
		}
		ctl, ok := t.Controllers[c]
		if !ok || !slices.Contains(ctl.Levels, level) {
			return fmt.Errorf("platform: %s %w: a controller or level the topology does not list", name, ErrReference)
		}
	}
	for _, c := range slices.Sorted(maps.Keys(t.Controllers)) {
		if _, ok := b.Controllers[c]; !ok {
			return fmt.Errorf("platform: %s %w: no level for controller %s", name, ErrReference, c)
		}
	}
	return nil
}

func checkHardware(h *Hardware, t *Topology, b *Bundle) error {
	const file = "hardware.yaml"
	malformed := func(what string) error { return fmt.Errorf("platform: %s %w: %s", file, ErrMalformed, what) }
	reference := func(what string) error { return fmt.Errorf("platform: %s %w: %s", file, ErrReference, what) }
	if err := checkNames(h); err != nil {
		return malformed(err.Error())
	}
	for _, k := range slices.Sorted(maps.Keys(h.FirmwareRules)) {
		if !h.FirmwareRules[k].Check() {
			return malformed("a firmware rule whose apply time or outcome is not well formed")
		}
	}
	for _, c := range slices.Sorted(maps.Keys(h.Components)) {
		comp := h.Components[c]
		for _, fw := range comp.Firmware {
			_, byClass := h.FirmwareRules[comp.Kind+"/"+comp.Class+"."+fw]
			byClass = byClass && comp.Class != ""
			if _, byKind := h.FirmwareRules[comp.Kind+"."+fw]; !byKind && !byClass {
				return reference("firmware with no realising reset")
			}
		}
		if _, ok := h.Components[comp.Board]; comp.Board != "" && !ok {
			return reference("a board that is not a component")
		}
		for b, n := comp.Board, 0; b != ""; b, n = h.Components[b].Board, n+1 {
			if b == c || n > len(h.Components) {
				return malformed("a part carried, at any depth, by itself")
			}
		}
	}
	for _, c := range slices.Sorted(maps.Keys(h.Links)) {
		if _, ok := h.Components[c]; !ok {
			return reference("a link of a part that is not a component")
		}
		if w := h.Links[c].Width; w < 1 || w > MaxWidth {
			return malformed("a link width that is not a whole number of lanes the bus carries")
		}
		if bad := h.Links[c].Misseated; bad != nil && (*bad < 0 || *bad >= h.Links[c].Width) {
			return malformed("a width seated badly that is not below the width seated well")
		}
	}
	if err := checkFaults(h.Faults); err != nil {
		return malformed(err.Error())
	}
	if err := checkWiring(h, t); err != nil {
		return err
	}
	if err := checkHosts(h); err != nil {
		return err
	}
	for _, src := range slices.Sorted(maps.Keys(h.Power.Graph)) {
		if _, ok := h.Power.Sources[src]; !ok {
			return reference("a power graph from a source it does not declare")
		}
		for _, c := range h.Power.Graph[src] {
			if _, ok := h.Components[c]; !ok {
				return reference("a power graph to a part that is not a component")
			}
		}
	}
	for _, sig := range slices.Sorted(maps.Keys(h.Signals)) {
		owner, _, _ := strings.Cut(sig, ".")
		_, computer := h.Computers[owner]
		if _, component := h.Components[owner]; !computer && !component {
			return reference("a signal of nothing the model holds")
		}
		if s := h.Signals[sig]; s.Input && !plainNumber.MatchString(s.From) {
			return malformed("an input whose from is no plain number")
		}
	}
	if err := checkCharts(h); err != nil {
		return err
	}
	if err := checkCounters(h, t); err != nil {
		return err
	}
	for _, k := range slices.Sorted(maps.Keys(b.Components)) {
		if !firmwareOf(h, k) {
			return fmt.Errorf("platform: bundle %w: a version for no component's firmware", ErrReference)
		}
	}
	return nil
}

// plainNumber is a number as a signal's expression takes one.
var plainNumber = regexp.MustCompile(`^-?[0-9]{1,9}(\.[0-9]{1,6})?$`)

// checkNames requires every name machine keys are built from to be a plain name, and none to be the node's.
func checkNames(h *Hardware) error {
	ids := slices.Concat(slices.Collect(maps.Keys(h.Computers)), slices.Collect(maps.Keys(h.Components)))
	for _, c := range h.Components {
		ids = append(ids, c.Kind)
		if c.Class != "" {
			ids = append(ids, c.Class)
		}
		ids = append(ids, c.Firmware...)
	}
	for _, c := range h.Statechart {
		ids = append(ids, c.Regions...)
	}
	ids = append(ids, slices.Collect(maps.Keys(h.Power.Constraints))...)
	for _, n := range ids {
		if !name.MatchString(n) {
			return errors.New("a name that is not a plain name")
		}
	}
	_, computer := h.Computers["node"]
	if _, component := h.Components["node"]; computer || component {
		return errors.New("a part named for the node")
	}
	for id := range h.Computers {
		if _, both := h.Components[id]; both {
			return errors.New("a computer and a component with one id")
		}
	}
	return nil
}

// checkWiring requires every controller of the topology to be wired, since a controller's reset is of its own wiring,
// each pattern to be one and to match a component, power to be wired to a computer, and each flash to be written by at
// most one controller, which reports its slots.
func checkWiring(h *Hardware, t *Topology) error {
	const file = "hardware.yaml"
	comps := slices.Sorted(maps.Keys(h.Components))
	matching := func(pattern string) ([]string, error) {
		if _, err := path.Match(pattern, ""); err != nil || strings.ContainsAny(pattern, "/.") {
			return nil, fmt.Errorf("platform: %s %w: a wiring pattern that is not one", file, ErrMalformed)
		}
		m := slices.DeleteFunc(slices.Clone(comps), func(c string) bool { ok, _ := path.Match(pattern, c); return !ok })
		if len(m) == 0 {
			return nil, fmt.Errorf("platform: %s %w: a wiring pattern that matches no component", file, ErrReference)
		}
		return m, nil
	}
	for _, c := range slices.Sorted(maps.Keys(t.Controllers)) {
		if _, ok := h.Wiring[c]; !ok {
			return fmt.Errorf("platform: %s %w: a controller the wiring does not name", file, ErrReference)
		}
	}
	flashedBy := map[string]string{}
	for _, ctl := range slices.Sorted(maps.Keys(h.Wiring)) {
		w := h.Wiring[ctl]
		if _, ok := t.Controllers[ctl]; !ok {
			return fmt.Errorf("platform: %s %w: wiring for a controller the topology does not list", file, ErrReference)
		}
		if _, ok := h.Computers[w.Power]; w.Power != "" && !ok {
			return fmt.Errorf("platform: %s %w: power wired to something that is not a computer", file, ErrReference)
		}
		for _, s := range w.Sensors {
			comp, sig, _ := strings.Cut(s, ".")
			if _, err := path.Match(sig, ""); err != nil {
				return fmt.Errorf("platform: %s %w: a wiring pattern that is not one", file, ErrMalformed)
			}
			if _, err := matching(comp); err != nil {
				return err
			}
		}
		for _, f := range w.Flash {
			m, err := matching(f)
			if err != nil {
				return err
			}
			for _, c := range m {
				if other, ok := flashedBy[c]; ok && other != ctl {
					return fmt.Errorf("platform: %s %w: a flash two controllers write", file, ErrMalformed)
				}
				flashedBy[c] = ctl
			}
		}
	}
	return nil
}

// checkCounters requires each row of the counter table to hold counters by patterns that are ones and each match
// one, matching no signal that is not a counter, no signal held by two rows, to live in the machine or a controller of
// the topology, and to name each event once, an event a part goes through.
func checkCounters(h *Hardware, t *Topology) error {
	const file = "hardware.yaml"
	held := map[string]bool{}
	for _, k := range slices.Sorted(maps.Keys(h.Counters)) {
		r := h.Counters[k]
		_, ctl := t.Controllers[r.Lives]
		switch {
		case !ctl && r.Lives != InMachine:
			return fmt.Errorf("platform: %s %w: a counter living neither in the machine nor in a controller", file,
				ErrReference)
		case ctl && r.Lives == InMachine:
			return fmt.Errorf("platform: %s %w: a counter living in the machine, which a controller is named", file,
				ErrMalformed)
		}
		seen := map[string]bool{}
		for _, ev := range r.ResetOn {
			if !slices.Contains(Events, ev) || seen[ev] {
				return fmt.Errorf("platform: %s %w: a reset event no part goes through, or one named twice", file, ErrMalformed)
			}
			seen[ev] = true
		}
		if len(r.Signals) == 0 {
			return fmt.Errorf("platform: %s %w: a counter row holding no signals", file, ErrMalformed)
		}
		mine := map[string]bool{} // what this row holds; one pattern of it may overlap another
		for _, p := range r.Signals {
			if _, err := path.Match(p, ""); err != nil {
				return fmt.Errorf("platform: %s %w: a counter pattern that is not one", file, ErrMalformed)
			}
			matched := false
			for sig := range h.Signals {
				if ok, _ := path.Match(p, sig); ok {
					matched, mine[sig] = true, true
					if !strings.HasPrefix(strings.TrimSpace(h.Signals[sig].From), "counter(") {
						return fmt.Errorf("platform: %s %w: a counter pattern matching a signal that is not a counter", file,
							ErrMalformed)
					}
				}
			}
			if !matched {
				return fmt.Errorf("platform: %s %w: a counter pattern that matches no signal", file, ErrReference)
			}
		}
		for sig := range mine {
			if held[sig] {
				return fmt.Errorf("platform: %s %w: a signal two counter rows hold", file, ErrMalformed)
			}
			held[sig] = true
		}
	}
	return nil
}

// checkCharts requires the statechart's parents to run node, then computer, then component, with no cycle, and
// its parent events and actions to be known ones.
func checkCharts(h *Hardware) error {
	const file = "hardware.yaml"
	for _, c := range slices.Sorted(maps.Keys(h.Statechart)) {
		chart := h.Statechart[c]
		_, isComputer := h.Computers[c]
		_, isComponent := h.Components[c]
		_, parentComputer := h.Computers[chart.Parent]
		_, parentComponent := h.Components[chart.Parent]
		switch {
		case !isComputer && !isComponent, chart.Parent != "" && !parentComputer && !parentComponent:
			return fmt.Errorf("platform: %s %w: a statechart for something the model does not hold", file, ErrReference)
		case isComputer && chart.Parent != "", chart.Parent == c:
			return fmt.Errorf("platform: %s %w: a statechart parent out of order", file, ErrMalformed)
		}
		for p, seen := chart.Parent, 0; p != ""; p, seen = h.Statechart[p].Parent, seen+1 {
			if p == c || seen > len(h.Statechart) {
				return fmt.Errorf("platform: %s %w: a statechart parent cycle", file, ErrMalformed)
			}
		}
	}
	return nil
}

// firmwareOf reports whether "<kind>[/<class>].<firmware>" names a firmware of some component.
func firmwareOf(h *Hardware, key string) bool {
	part, fw, ok := strings.Cut(key, ".")
	kind, class, _ := strings.Cut(part, "/")
	return ok && slices.ContainsFunc(slices.Collect(maps.Values(h.Components)), func(c Component) bool {
		return c.Kind == kind && (class == "" || c.Class == class) && slices.Contains(c.Firmware, fw)
	})
}

func checkSet(file string, s *ControllerSet) error {
	if err := s.Capabilities.check(); err != nil {
		return fmt.Errorf("platform: %s %w: %s", file, ErrMalformed, err.Error())
	}
	if s.IPMI != nil {
		if err := s.IPMI.check(); err != nil {
			return fmt.Errorf("platform: %s %w: %s", file, ErrMalformed, err.Error())
		}
		if s.IPMI.Boot != nil && s.Capabilities.BootOverride == nil {
			return fmt.Errorf("platform: %s %w: /ipmi/boot: a store for a set without the boot-override capability", file,
				ErrMalformed)
		}
		if err := s.IPMI.checkSEL(&s.Capabilities); err != nil {
			return fmt.Errorf("platform: %s %w: %s", file, ErrMalformed, err.Error())
		}
	}
	at := map[string]bool{}
	for _, r := range s.Stated {
		if r.At == "" || at[r.At] {
			return fmt.Errorf("platform: %s %w: a stated row unplaced or repeated", file, ErrMalformed)
		}
		badForm := r.Form != "" && !slices.Contains(statedForms, r.Form)
		if badForm || r.Transform != "" && !slices.Contains(statedTransforms, r.Transform) {
			return fmt.Errorf("platform: %s %w: a stated row of a form or transform no row has", file, ErrMalformed)
		}
		at[r.At] = true
	}
	return nil
}

// The most POST states a host steps through, and the longest any host or controller timing may be.
const maxPost, maxTiming = 64, 24 * time.Hour

// The serial ports a host's console can be on.
var consolePorts = []string{FirstPort, SecondPort}

// checkHosts holds each host's timings to a computer the hardware has, each at most a day and none below zero (a
// stated delay or boot is over zero: where there is none, it is left out), its console to a port it has, its
// POST to states named once and apart from the one that completes the boot, and each controller's boot alike.
func checkHosts(h *Hardware) error {
	malformed := func(what string) error { return fmt.Errorf("platform: hardware.yaml %w: %s", ErrMalformed, what) }
	timing := func(d time.Duration) bool { return d >= 0 && d <= maxTiming }
	stated := func(d *time.Duration) bool { return d == nil || *d > 0 && timing(*d) }
	for _, c := range slices.Sorted(maps.Keys(h.Hosts)) {
		host := h.Hosts[c]
		if _, ok := h.Computers[c]; !ok {
			return fmt.Errorf("platform: hardware.yaml %w: a host for something that is not a computer", ErrReference)
		}
		if len(host.Post) > maxPost || !stated(host.ShutdownTime) || !stated(host.PowerTime) {
			return malformed("a host timing out of bounds")
		}
		if host.ConsolePort != "" && !slices.Contains(consolePorts, host.ConsolePort) {
			return malformed("a console on a serial port the host does not have")
		}
		seen := map[string]bool{host.Complete: true}
		for _, s := range host.Post {
			if s.State == "" || seen[s.State] || !timing(s.For) {
				return malformed("a POST state unnamed, named twice or held out of bounds")
			}
			seen[s.State] = true
		}
		if host.NoBoot != "" && seen[host.NoBoot] {
			return malformed("a no-boot state that is a POST state")
		}
		if s := host.Settings; s != nil && !slices.Contains(h.Components[s.Part].Firmware, s.Firmware) {
			return fmt.Errorf("platform: hardware.yaml %w: settings held by no firmware of a part", ErrReference)
		}
	}
	for _, w := range h.Wiring {
		if !stated(w.Boot) {
			return malformed("a host timing out of bounds")
		}
	}
	return nil
}

// checkFaults checks what a platform says its faults do: an outcome of a reseat with power that is one, and events a
// part goes through, each named once.
func checkFaults(f Faults) error {
	if !slices.Contains([]string{"", ReseatClears, ReseatMisseats, ReseatUnchanged}, f.PoweredReseat) {
		return errors.New("an outcome of a reseat with power that is none")
	}
	for _, evs := range [][]string{f.ConditionClearedOn, f.KeptClearedOn} {
		for i, ev := range evs {
			if !slices.Contains(Events, ev) {
				return errors.New("an event no part goes through")
			}
			if slices.Contains(evs[:i], ev) {
				return errors.New("an event named twice")
			}
		}
	}
	return nil
}
