// SPDX-License-Identifier: BSD-3-Clause

package author

import (
	"cmp"
	"context"
	"errors"
	"io/fs"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/ingest/answerer"
	"github.com/sineferro/tyto/ingest/generate"
	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/machine"
	machinesignal "github.com/sineferro/tyto/machine/signal"
	"github.com/sineferro/tyto/platform"
	"github.com/sineferro/tyto/platform/profile"
	"github.com/sineferro/tyto/roost"
)

// Result is what a scaffold wrote: the paths, relative to the roost and sorted, the bodies strict JSON refuses that it
// declared, and the relayed controllers it wrote, in id order.
type Result struct {
	Files    []string
	Declared []Declared
	Relays   []Relayed
}

// Relayed is a relayed controller a scaffold wrote, at its level: the one the capture's answer gives, or for a dark one,
// which answered nothing, a stand-in.
type Relayed struct {
	ID, Level string
	Dark      bool
}

// Declared is a body a scaffold declared: its path, shown as a gap's pointer is, and the way it breaks.
type Declared struct {
	At     string
	Breaks redfish.Fault
}

// The bounds on a scaffold: its files, the bytes of one file of the tree and of all of them (the platform reader's own
// bounds), and the signals it derives, which a larger capture leaves for the characteriser to bind; and the bytes of the
// machine file, the machine reader's own bound, since a machine holds every answer of the capture.
var (
	maxFiles, maxFileBytes, maxTotalBytes, maxSignals = 128, platform.FileBytes(), platform.TotalBytes(), 1024
	maxMachineBytes                                   = roost.MachineBytes()
)

// Scaffold writes the platform tree req names, and its machine if it names one, from the sanitized capture it names, as
// files that do not exist yet: it writes nothing where any of them does. A value the capture cannot give is left
// unstated, which a node served on the files lists as a stand-in. Where ctx ends before the files are all written, those
// written are removed and the error is ErrInterrupted.
func Scaffold(ctx context.Context, req Request) (Result, error) {
	if !roost.ValidID(req.Platform) || req.Machine != "" && !roost.ValidID(req.Machine) {
		return Result{}, ErrTree
	}
	o, err := open(req, false, nil)
	if err != nil {
		return Result{}, err
	}
	defer o.close()
	if err := step(ctx, "read"); err != nil {
		return Result{}, err
	}
	at := []string{"platforms/" + req.Platform}
	if req.Machine != "" {
		at = append(at, "machines/"+req.Machine+".yaml")
	}
	// What is there already is found before the capture is read for the files, which a machine of the capture may be
	// tens of MiB of.
	for _, p := range at {
		switch _, err := o.roost.Dir().Lstat(p); {
		case err == nil:
			return Result{}, ErrExists
		case !errors.Is(err, fs.ErrNotExist):
			return Result{}, ErrWrite
		}
	}
	files, relays, err := plan(ctx, o, req)
	if err != nil {
		return Result{}, err
	}
	if err := store(ctx, o.roost.Dir(), files); err != nil {
		return Result{}, err
	}
	out := make([]string, len(files))
	for i, f := range files {
		out[i] = f.path
	}
	slices.Sort(out)
	var declared []Declared
	for _, u := range o.rep.Undeclared {
		declared = append(declared, Declared{shown(u.At), u.Breaks})
	}
	return Result{Files: out, Declared: declared, Relays: relays}, nil
}

// step ends one step of a scaffold's read and plan: ErrInterrupted where ctx has ended, so that a signal stops a large
// capture's plan as it stops the write.
func step(ctx context.Context, name string) error {
	stepHook(ctx, name)
	return interrupted(ctx)
}

// interrupted is ErrInterrupted where ctx has ended.
func interrupted(ctx context.Context) error {
	if ctx.Err() != nil {
		return ErrInterrupted
	}
	return nil
}

// file is one file to write, by its path in the roost.
type file struct {
	path string
	data []byte
}

// shape is what the capture shows of the machine, as the files are made of it.
type shape struct {
	name, tree string
	defects    []platform.Defect // the defects the capture's entry declares: other trees', and those of the bodies no set does
	machine    string            // the machine written beside the tree, which its set lists beside the capture
	family     string
	level      string // the BMC's level
	image      importer.Image
	keyed      bool // the family's key reads the image, so the set states it
	relays     []relay
	systems    []system
	firmware   *firmware
	signals    []signal
	states     []string // the named states the capture records, which its entry tags
	unit       string   // the unit the capture records it is of, which its entry tags
	off        bool     // whether the capture shows the host off
}

// relay is a relayed controller the capture shows, at the level it shows; a dark one answered nothing, so no capture shows
// its level and the one it is given stands in.
type relay struct {
	id, level string
	dark      bool
}

// system is one computer system the capture holds, by the controller that answered it.
type system struct {
	path, controller string
	boot             string // the boot progress's last state, if the capture shows one
}

// firmware is where the BMC's image is named, and how.
type firmware struct{ at, text string }

// signal is a measure the capture shows, the controller that answers it, and a signal that holds it.
type signal struct{ id, place, value, controller string }

var (
	systemPath = regexp.MustCompile(`^/redfish/v1/Systems/[A-Za-z0-9][A-Za-z0-9._-]*$`)
	rootMember = regexp.MustCompile(`^/redfish/v1/(Systems|Chassis|Managers)/[^/]+$`)
	// number is what a signal's definition may be: a plain number of the graph's own grammar.
	number = regexp.MustCompile(`^-?[0-9]{1,9}(\.[0-9]{1,6})?$`)
	slug   = regexp.MustCompile(`[^a-z0-9]+`)
	// postStages are the boot progress states the Redfish schema names that a boot passes through before it ends.
	postStages = []string{"PrimaryProcessorInitializationStarted", "BusInitializationStarted", "MemoryInitializationStarted",
		"SecondaryProcessorInitializationStarted", "PCIResourceConfigStarted", "SystemHardwareInitializationComplete",
		"OSBootStarted"}
)

// plan is the files of the scaffold the capture gives, and the relays they hold.
func plan(ctx context.Context, o *opened, req Request) ([]file, []Relayed, error) {
	sh, err := shapeOf(o, req)
	if err != nil {
		return nil, nil, err
	}
	if err := step(ctx, "shaped"); err != nil {
		return nil, nil, err
	}
	sh.machine = req.Machine
	// A body no set declares is declared in the set written, as the declaration by hand would be; but one of a system,
	// chassis or manager of any controller, which the tree is built from, would leave the tree without what it shows, so the
	// capture is refused as strict JSON refuses it. A broken member the family's key reads is refused as unkeyed.
	sh.defects = o.sets.defects()
	for _, u := range o.rep.Undeclared {
		if !roost.DefectPathOK(u.At) || rootMember.MatchString(strings.TrimSuffix(u.At, "/")) {
			return nil, nil, importer.ErrStrict
		}
		sh.defects = append(sh.defects, platform.Defect{Path: u.At, Breaks: u.Breaks})
	}
	slices.SortFunc(sh.defects, func(a, b platform.Defect) int { return strings.Compare(a.Path, b.Path) })
	root := "platforms/" + req.Platform + "/"
	files := []file{
		{root + "topology.yaml", Emit(sh.topology())},
		{root + "hardware.yaml", Emit(sh.hardware())},
		{root + "bundles/b1.yaml", Emit(sh.bundle())},
	}
	for _, c := range sh.controllers() {
		files = append(files, file{root + "controllers/" + c.id + "/" + c.level + ".yaml", Emit(sh.set(c, o.name))})
	}
	if d := sh.divergences(); d != nil {
		files = append(files, file{root + "divergences.yaml", Emit(d)})
	}
	if len(sh.states) > 0 {
		files = append(files, file{root + "states.yaml", Emit(sh.register())})
	}
	total := 0
	for _, f := range files {
		if total += len(f.data); len(f.data) > maxFileBytes || total > maxTotalBytes {
			return nil, nil, ErrBounds
		}
	}
	if err := step(ctx, "emitted"); err != nil {
		return nil, nil, err
	}
	if req.Machine != "" {
		m, err := machineFile(ctx, o, req)
		if err != nil {
			return nil, nil, err
		}
		files = append(files, file{"machines/" + req.Machine + ".yaml", m})
	}
	if len(files) > maxFiles {
		return nil, nil, ErrBounds
	}
	var relays []Relayed
	for _, r := range sh.relays {
		relays = append(relays, Relayed{r.id, r.level, r.dark})
	}
	return files, relays, nil
}

// shapeOf reads what the files are made of from the capture and the family's rules for it.
func shapeOf(o *opened, req Request) (*shape, error) {
	s := o.store
	rules := o.table.Rules[s.Family()]
	sh := &shape{name: o.name, tree: req.Platform, family: s.Family(), level: "L1"}
	if img, ok := s.Image(); ok {
		sh.image = img
		if roost.ValidID(img.Version) {
			sh.level = img.Version
		}
	}
	if len(o.unread()) > 0 {
		return nil, ErrKey
	}
	sh.keyed = rules.Key.Image.Pattern != ""
	var rs []generate.Resource
	relays := map[string]bool{}
	bodies := map[string][]byte{}
	for _, r := range s.Resources() {
		// A controller answered where it gave a body strict JSON refuses, as a start counts it, though nothing is read of it.
		c := string(cmp.Or(r.Controller, answerer.BMC))
		if c != string(answerer.BMC) {
			relays[c] = true
		}
		if r.Defect != "" {
			continue
		}
		rs = append(rs, generate.Resource{Path: r.Path, Body: r.Body, Controller: c})
		bodies[r.Path] = r.Body
	}
	// The tree holds the controllers the capture shows: those it answered for, and those dark in it, of which it shows a
	// trace and no answer. A relay the profile names that the capture shows no trace of is of a machine without one. One the
	// capture answered that the profile the capture's image selects does not relay, no tree admits.
	p, _ := o.table.Select(profile.Key{Family: sh.family, Line: sh.image.Line, Channel: sh.image.Channel,
		Version: sh.image.Version})
	for id := range relays {
		if _, ok := p.Relays[id]; !ok {
			return nil, ErrRelays
		}
	}
	for _, id := range slices.Sorted(maps.Keys(p.Relays)) {
		shown := s.Relay(rules, id)
		if shown == importer.Absent {
			continue
		}
		if !roost.ValidID(id) {
			return nil, ErrCapture
		}
		// A relay that answered is at the level its family's key reads, the one a tree's entry must give it.
		r := relay{id: id, level: "L1", dark: shown == importer.Dark}
		if !r.dark {
			img, _ := s.RelayImage(id)
			r.level = img.Version
		}
		sh.relays = append(sh.relays, r)
	}
	for _, r := range rs {
		if !systemPath.MatchString(r.Path) {
			continue
		}
		power, _ := textAt(r.Body, "/PowerState")
		if power != "On" && power != "Off" {
			continue
		}
		sys := system{path: r.Path, controller: r.Controller}
		// A boot completes at the last state only where the host is on and past its POST: a host that is off shows the
		// state it was left at, and one mid-POST a stage its boot goes through.
		boot := machine.Region("host", machine.BootProgress)
		b, ok := textAt(r.Body, "/BootProgress/LastState")
		if ok && power == "On" && controller.Own(boot, b) == nil && !slices.Contains(postStages, b) {
			sys.boot = b
		}
		sh.systems = append(sh.systems, sys)
	}
	slices.SortFunc(sh.systems, func(a, b system) int {
		rank := func(x system) int {
			if x.controller == string(answerer.BMC) {
				return 0
			}
			return 1
		}
		return cmp.Or(cmp.Compare(rank(a), rank(b)), strings.Compare(a.path, b.path))
	})
	if k := rules.Key.Image; sh.keyed {
		at := rules.Roles[k.Role]
		if text, ok := textAt(bodies[at], k.Pointer); ok && at != "" && k.Pointer != "" {
			sh.firmware = &firmware{at: at + "#" + k.Pointer, text: text}
		}
	}
	sh.signals = signalsOf(rs, rules.Aliases)
	sh.states, sh.unit = slices.Sorted(slices.Values(o.rep.States)), o.rep.Unit
	hosts := s.HostState()
	sh.off = len(sh.systems) > 0 && !slices.ContainsFunc(sh.systems, func(x system) bool { return hosts[x.path] != "Off" })
	return sh, nil
}

// signalsOf are the measures the capture shows as a signal each, at the value signalValue gives the reading, in the order
// of the table, up to the bound.
func signalsOf(rs []generate.Resource, aliases profile.Aliases) []signal {
	var out []signal
	seen := map[string]bool{}
	owners := map[string]string{}
	for _, r := range rs {
		owners[r.Path] = r.Controller
	}
	for _, q := range generate.Aliases(rs, aliases).Quantities {
		if q.Kind != generate.Gauge && q.Kind != generate.Discrete || len(out) == signalBound() {
			continue
		}
		value, _ := readingOf(rs, q)
		if value == "" {
			continue
		}
		id, ok := signalName(q.ID(), func(id string) bool { return seen[id] })
		if !ok {
			continue
		}
		seen[id] = true
		path, _, _ := strings.Cut(q.ID(), "#")
		out = append(out, signal{id: id, place: q.ID(), value: value, controller: owners[path]})
	}
	return out
}

// What keeps a reading from a signal, by its shape.
const (
	notNumber    = "the reading is no number: say what it shows"
	nullReading  = "the reading is null, so the capture shows no value: give the signal one"
	tooWide      = "the reading has more digits than a signal can hold: give the signal a value by hand"
	pastExponent = "the reading's exponent form is past what a signal holds and gives back as captured: " +
		"give the signal a value by hand"
)

// signalValue is the value of a signal that holds the reading text, or why none does: a number a signal can be as it
// stands, and one in exponent form as the plain decimal that is written back as the capture has it, or where that is past a
// plain signal, as the signal fixed at it. A quoted literal is written back in no exponent form.
func signalValue(text string, quoted bool) (string, string) {
	if number.MatchString(text) {
		return text, ""
	}
	switch {
	case text == "null" && !quoted:
		return "", nullReading
	case !platform.Decimal.MatchString(text):
		return "", notNumber
	case !strings.ContainsAny(text, "eE"):
		return "", tooWide
	}
	if v, ok := controller.Plain(text); ok && !quoted {
		if number.MatchString(v) {
			return v, ""
		}
		if fixed, ok := machinesignal.Fixed(text); ok {
			return fixed, ""
		}
	}
	return "", pastExponent
}

// readingOf is signalValue of the measure q, as the body of its resource holds it.
func readingOf(rs []generate.Resource, q generate.Quantity) (string, string) {
	quoted := false
	if !number.MatchString(q.Value) {
		path, pointer, _ := strings.Cut(q.ID(), "#")
		if i := slices.IndexFunc(rs, func(r generate.Resource) bool { return r.Path == path }); i >= 0 {
			_, quoted = textAt(rs[i].Body, pointer)
		}
	}
	return signalValue(q.Value, quoted)
}

// signalName is the id of the signal that holds the measure at place: a chassis signal named from the place's path and
// pointer, numbered on from 2 past any id taken, and whether one is free. A pattern can take every number, so the
// numbers tried are bounded.
func signalName(place string, taken func(string) bool) (string, bool) {
	name := strings.Trim(slug.ReplaceAllString(strings.ToLower(strings.TrimPrefix(place, "/redfish/v1/")), "-"), "-")
	name = name[:min(len(name), 96)]
	base := strings.TrimRight(name[:min(len(name), 90)], "-")
	for n := 2; taken("chassis." + name); n++ {
		if n > signalBound()+1 {
			return "", false
		}
		name = base + "-" + strconv.Itoa(n)
	}
	return "chassis." + name, true
}

// textAt is the string a JSON body holds at pointer, and whether it holds one.
func textAt(body []byte, pointer string) (string, bool) {
	at, err := redfish.Locate(body, pointer)
	var text string
	if err != nil || body[at.Start] != '"' || redfish.Strict(body[at.Start:at.End], at.End-at.Start, &text) != nil {
		return "", false
	}
	return text, true
}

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
	out := Map{{"apiVersion", "tyto/v1"}, {"kind", "Topology"}, {"controllers", cs}}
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
	out := Map{{"apiVersion", "tyto/v1"}, {"kind", "Bundle"}, {"controllers", cs}}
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
	out := Map{{"apiVersion", "tyto/v1"}, {"kind", "Hardware"}, {"sku", sh.tree}, {"computers", Map{{"host", Map{}}}}}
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
	return Map{{"apiVersion", "tyto/v1"}, {"kind", "Divergences"}, {"entries", entries}}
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
	entries := Map{}
	for _, st := range sh.states {
		entries = append(entries, Member{st, Map{{"what", "named by the capture's tag: say what it is"}}})
	}
	return Map{{"apiVersion", "tyto/v1"}, {"kind", "States"}, {"entries", entries}}
}

// setOf is one controller's set file to write.
type setOf struct{ id, level string }

func (sh *shape) controllers() []setOf {
	out := []setOf{{"bmc", sh.level}}
	for _, r := range sh.relays {
		out = append(out, setOf{r.id, r.level})
	}
	return out
}

// set is the controller set of c: the BMC's holds the capture, a relayed controller's is taken from it.
func (sh *shape) set(c setOf, capture string) Map {
	out := Map{{"apiVersion", "tyto/v1"}, {"kind", "ControllerSet"}}
	if c.id != "bmc" {
		out = append(out, Member{"capturedIn", "bmc/" + sh.level})
	} else {
		if sh.keyed {
			key := Map{}
			for _, p := range []struct{ name, v string }{{"line", sh.image.Line}, {"channel", sh.image.Channel},
				{"version", sh.image.Version}} {
				if p.v != "" {
					key = append(key, Member{p.name, p.v})
				}
			}
			out = append(out, Member{"key", Map{{"image", key}}})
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
