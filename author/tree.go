// SPDX-License-Identifier: BSD-3-Clause

package author

import (
	"maps"
	"slices"
	"strings"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/tyto/ingest/importer"
)

func (sh *shape) topology() Map {
	bmc := Map{{"family", sh.family}, {"exposed", List{"oob"}}, {"levels", List{sh.level}}}
	cs := Map{{"bmc", bmc}}
	// A relay opens with the host's boot where the capture shows a boot to wait on; with none, it answers always.
	readiness := "always"
	if sh.boot() != "" {
		readiness = "host-boot-complete"
	}
	var joins List
	for _, r := range sh.relays {
		cs = append(cs, Member{r.id, Map{{"levels", List{r.level}}}})
		joins = append(joins, Map{{"from", "bmc"}, {"to", r.id}, {"mode", "redirect"}, {"readiness", readiness}})
	}
	out := document("Topology", Member{"controllers", cs})
	if len(joins) > 0 {
		out = append(out, Member{"joins", joins})
	}
	return out
}

func (sh *shape) bundle() Map {
	cs := Map{{"bmc", sh.level}}
	for _, r := range sh.relays {
		cs = append(cs, Member{r.id, r.level})
	}
	out := document("Bundle", Member{"controllers", cs})
	if sh.firmware != nil {
		out = append(out, Member{"components", Map{{"bmc.image", sh.firmware.text}}})
	}
	return out
}

// boot is the last state of the first system's boot progress, if it shows one.
func (sh *shape) boot() string {
	if len(sh.systems) > 0 {
		return sh.systems[0].boot
	}
	return ""
}

func (sh *shape) hardware() Map {
	out := document("Hardware", Member{"sku", sh.tree}, Member{"computers", Map{{"host", Map{}}}})
	var comps Map
	if len(sh.signals) > 0 {
		comps = append(comps, Member{"chassis", Map{{"kind", "chassis"}}})
	}
	if sh.firmware != nil {
		comps = append(comps, Member{"bmc", Map{{"kind", "bmc"}, {"firmware", List{"image"}}}})
	}
	if len(comps) > 0 {
		out = append(out, Member{"components", comps})
	}
	out = append(out, Member{"power", Map{{"sources", Map{{"feed-a", Map{{"external", true}}}}}}})
	if len(sh.signals) > 0 {
		sigs := Map{}
		for _, s := range sh.signals {
			sigs = append(sigs, Member{s.id, Map{{"from", s.value}}})
		}
		out = append(out, Member{"signals", sigs})
	}
	bmc := Map{}
	if len(sh.signals) > 0 {
		bmc = append(bmc, Member{"sensors", List{"chassis.*"}})
	}
	bmc = append(bmc, Member{"power", "host"})
	if sh.firmware != nil {
		bmc = append(bmc, Member{"flash", List{"bmc"}})
	}
	wiring := Map{{"bmc", bmc}}
	for _, r := range sh.relays {
		wiring = append(wiring, Member{r.id, Map{{"power", "host"}}})
	}
	out = append(out, Member{"wiring", wiring})
	if sh.firmware != nil {
		out = append(out, Member{"firmwareRules", Map{{"bmc.image", Map{{"realisedBy", "controller-reset"}}}}})
	}
	regions := List{"power"}
	events := Map{{"ac-loss", "propagate"}, {"ac-restore", "propagate"}, {"standby", "propagate"}, {"host-reset", "propagate"},
		{"dc-cycle", "propagate"}, {"ac-cycle", "propagate"}}
	if sh.boot() != "" {
		regions = append(regions, "boot-progress")
	}
	out = append(out, Member{"statechart", Map{{"host", Map{{"regions", regions}, {"parentEvents", events}}}}})
	if b := sh.boot(); b != "" {
		out = append(out, Member{"hosts", Map{{"host", Map{{"complete", b}}}}})
	}
	return out
}

// divergences lists the stand-ins a scaffold makes, none where it makes none: every signal, the reading as captured held
// for ever; a join's readiness where the capture shows no boot to wait on; and the level of each dark relay.
func (sh *shape) divergences() Map {
	var entries Map
	if len(sh.signals) > 0 {
		path, _, _ := strings.Cut(sh.signals[0].place, "#")
		entries = append(entries, Member{"scaffolded-signals", Map{{"path", path},
			{"what", "each scaffolded signal holds the captured reading, whose variation is not stated"},
			{"from", "provisional"}}})
	}
	if len(sh.relays) > 0 && sh.boot() == "" {
		entries = append(entries, Member{"relay-readiness", Map{
			{"what", "each relay answers always: the capture shows no boot it waits for"}, {"from", "provisional"}}})
	}
	for _, r := range sh.relays {
		if r.dark {
			entries = append(entries, Member{"dark-" + strings.ReplaceAll(r.id, ".", "-"), Map{
				{"what", "the relay answered nothing in the capture: its level is a stand-in no capture shows"},
				{"from", "provisional"}}})
		}
	}
	if len(entries) == 0 {
		return nil
	}
	return document("Divergences", Member{"entries", entries})
}

// entry is the capture's entry in its set, as a scaffold lists it and a proposal adds it: the conditions it shows, and the
// defects it declares.
func (sh *shape) entry(capture string) platform.Capture {
	c := platform.Capture{Sanitized: capture, States: sh.states, Levels: sh.levels(), Defects: sh.defects, Unit: sh.unit}
	if sh.off {
		c.HostPower = platform.PowerOff
	}
	return c
}

// levels are the levels of the relays that answered, none where none did.
func (sh *shape) levels() map[string]string {
	var out map[string]string
	for _, r := range sh.relays {
		if r.dark {
			continue
		}
		if out == nil {
			out = map[string]string{}
		}
		out[r.id] = r.level
	}
	return out
}

// entryMap is a set's entry as its file gives it.
func entryMap(c platform.Capture) Map {
	out := Map{{"sanitized", c.Sanitized}}
	if c.Machine != "" {
		out = Map{{"machine", c.Machine}}
	}
	if len(c.On) > 0 {
		var on List
		for _, sw := range c.On {
			on = append(on, sw)
		}
		out = append(out, Member{"on", on})
	}
	if len(c.Defects) > 0 {
		var ds List
		for _, d := range c.Defects {
			ds = append(ds, Map{{"path", d.Path}, {"breaks", string(d.Breaks)}})
		}
		out = append(out, Member{"defects", ds})
	}
	if c.HostPower != "" {
		out = append(out, Member{"hostPower", string(c.HostPower)})
	}
	if len(c.States) > 0 {
		var states List
		for _, st := range c.States {
			states = append(states, st)
		}
		out = append(out, Member{"states", states})
	}
	if len(c.Levels) > 0 {
		var levels Map
		for _, id := range slices.Sorted(maps.Keys(c.Levels)) {
			levels = append(levels, Member{id, c.Levels[id]})
		}
		out = append(out, Member{"levels", levels})
	}
	if c.Unit != "" {
		out = append(out, Member{"unit", c.Unit})
	}
	return out
}

// register declares each state the capture records, which a tree must do before a capture names it.
func (sh *shape) register() Map {
	return document("States", Member{"entries", stateEntries(sh.states)})
}

// stateEntries are the states the capture records, each as yet to be said what it is.
func stateEntries(names []string) Map {
	entries := Map{}
	for _, st := range names {
		entries = append(entries, Member{st, stateWhat()})
	}
	return entries
}

// stateWhat is what a state is until the characteriser says.
func stateWhat() Map { return Map{{"what", "named by the capture's tag: say what it is"}} }

// setOf is one controller's set file to write.
type setOf struct{ id, level string }

func (sh *shape) controllers() []setOf {
	out := []setOf{{"bmc", sh.level}}
	for _, r := range sh.relays {
		out = append(out, setOf{r.id, r.level})
	}
	return out
}

// imageParts are the parts of the image img that it has, each as a member.
func imageParts(img importer.Image) Map {
	var out Map
	for _, part := range []Member{{"line", img.Line}, {"channel", img.Channel}, {"version", img.Version}} {
		if part.Val != "" {
			out = append(out, part)
		}
	}
	return out
}

// set is the controller set of c: the BMC's holds the capture, a relayed controller's is taken from it.
func (sh *shape) set(c setOf, capture string) Map {
	out := document("ControllerSet")
	if c.id != "bmc" {
		out = append(out, Member{"capturedIn", "bmc/" + sh.level})
	} else {
		if sh.keyed {
			out = append(out, Member{"key", Map{{"image", imageParts(sh.image)}}})
		}
		// The capture is the primary, which compare holds the tree to; the machine made of it is listed beside it, for
		// scenarios to start.
		held := List{entryMap(sh.entry(capture))}
		if sh.machine != "" {
			held = append(held, entryMap(platform.Capture{Machine: sh.machine, States: sh.states, Levels: sh.levels()}))
		}
		out = append(out, Member{"captures", held})
	}
	if rows := sh.rows(c.id); len(rows) > 0 {
		out = append(out, Member{"stated", rows})
	}
	return out
}

// rows are the binding rows of controller id's set: the host's power, shown by every system the capture holds, and so
// shared by every row but the first; the BMC's image; and the signals of the measures the controller answers, which its
// own set binds, as it serves them.
func (sh *shape) rows(id string) List {
	var out List
	for i, s := range sh.systems {
		if s.controller != id {
			continue
		}
		row := Map{{"at", s.path + "#/PowerState"}, {"source", "host.power"}}
		if i > 0 {
			row = append(row, Member{"shared", true})
		}
		out = append(out, row)
	}
	if sh.firmware != nil && id == string(answerer.BMC) {
		out = append(out, Map{{"at", sh.firmware.at}, {"source", "bmc.image.active"}})
	}
	for _, s := range sh.signals {
		if s.controller == id {
			out = append(out, Map{{"at", s.place}, {"source", "q:" + s.id}})
		}
	}
	return out
}
