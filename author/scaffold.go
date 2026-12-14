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
	"github.com/sineferro/tyto/platform"
	"github.com/sineferro/tyto/platform/profile"
	"github.com/sineferro/tyto/roost"
)

// Result is what a scaffold wrote: the paths, relative to the roost and sorted.
type Result struct{ Files []string }

// The bounds on a scaffold: its files, the bytes of one file of the tree (the platform reader's own bound on a file), all of
// the tree's, and the signals it derives, which a larger capture leaves for the characteriser to bind; and the bytes of the
// machine file, the machine reader's own bound, since a machine holds every answer of the capture.
var (
	maxFiles, maxFileBytes, maxTotalBytes, maxSignals = 128, 384 << 10, 8 << 20, 1024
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
	o, err := open(req, false)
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
	files, err := plan(ctx, o, req)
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
	return Result{Files: out}, nil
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
	defects    []platform.Defect // the defects the roost's other trees declare of the capture
	machine    string            // the machine written beside the tree, which its set names in place of the capture
	family     string
	level      string // the BMC's level
	image      importer.Image
	keyed      bool // the family's key reads the image, so the set states it
	relays     []relay
	systems    []system
	firmware   *firmware
	signals    []signal
	states     []string // the named states the capture records, which its entry tags
	off        bool     // whether the capture shows the host off
}

// relay is a relayed controller, at the level the capture shows; a dark one answered nothing, so no capture shows its
// level and the one it is given stands in.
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

// signal is a measure the capture shows and a signal that holds it.
type signal struct{ id, place, value string }

var (
	systemPath = regexp.MustCompile(`^/redfish/v1/Systems/[A-Za-z0-9][A-Za-z0-9._-]*$`)
	// number is what a signal's definition may be: a plain number of the graph's own grammar.
	number = regexp.MustCompile(`^-?[0-9]{1,9}(\.[0-9]{1,6})?$`)
	slug   = regexp.MustCompile(`[^a-z0-9]+`)
	// postStages are the boot progress states the Redfish schema names that a boot passes through before it ends.
	postStages = []string{"PrimaryProcessorInitializationStarted", "BusInitializationStarted", "MemoryInitializationStarted",
		"SecondaryProcessorInitializationStarted", "PCIResourceConfigStarted", "SystemHardwareInitializationComplete",
		"OSBootStarted"}
)

// plan is the files of the scaffold the capture gives.
func plan(ctx context.Context, o *opened, req Request) ([]file, error) {
	sh, err := shapeOf(o, req)
	if err != nil {
		return nil, err
	}
	if err := step(ctx, "shaped"); err != nil {
		return nil, err
	}
	sh.machine = req.Machine
	sh.defects = o.sets.defects()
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
			return nil, ErrBounds
		}
	}
	if err := step(ctx, "emitted"); err != nil {
		return nil, err
	}
	if req.Machine != "" {
		m, err := machineFile(ctx, o, req)
		if err != nil {
			return nil, err
		}
		files = append(files, file{"machines/" + req.Machine + ".yaml", m})
	}
	if len(files) > maxFiles {
		return nil, ErrBounds
	}
	return files, nil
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
	if sh.keyed = rules.Key.Image.Pattern != ""; sh.keyed && sh.image.Version == "" {
		return nil, ErrKey
	}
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
	// The profile the capture's image selects says which controllers its BMC relays; one the capture holds no answer of is
	// dark in it, as a level that relays none shows it, and one the capture answered that it does not relay no tree admits.
	p, _ := o.table.Select(profile.Key{Family: sh.family, Line: sh.image.Line, Channel: sh.image.Channel,
		Version: sh.image.Version})
	for id := range relays {
		if _, ok := p.Relays[id]; !ok {
			return nil, ErrRelays
		}
	}
	for id := range p.Relays {
		if _, ok := relays[id]; !ok {
			relays[id] = false
		}
	}
	for _, id := range slices.Sorted(maps.Keys(relays)) {
		if !roost.ValidID(id) {
			return nil, ErrCapture
		}
		r := relay{id: id, level: "L1", dark: !relays[id]}
		// A relay that answered is at the level its family's key reads, the one a tree's entry must give it; a capture
		// whose relay's level the key does not read can be keyed by no tree.
		if !r.dark {
			img, ok := s.RelayImage(id)
			if !ok {
				return nil, ErrKey
			}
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
	sh.states = slices.Sorted(slices.Values(o.rep.States))
	hosts := s.HostState()
	sh.off = len(sh.systems) > 0 && !slices.ContainsFunc(sh.systems, func(x system) bool { return hosts[x.path] != "Off" })
	return sh, nil
}

// signalsOf are the measures the capture shows as a signal each, holding the reading as captured: the numbers a signal can
// be, in the order of the table, up to the bound.
func signalsOf(rs []generate.Resource, aliases profile.Aliases) []signal {
	var out []signal
	seen := map[string]bool{}
	for _, q := range generate.Aliases(rs, aliases).Quantities {
		if q.Kind != generate.Gauge && q.Kind != generate.Discrete || !number.MatchString(q.Value) || len(out) == maxSignals {
			continue
		}
		name := strings.Trim(slug.ReplaceAllString(strings.ToLower(strings.TrimPrefix(q.ID(), "/redfish/v1/")), "-"), "-")
		name = name[:min(len(name), 96)]
		base := strings.TrimRight(name[:min(len(name), 90)], "-")
		for n := 2; seen[name]; n++ {
			name = base + "-" + strconv.Itoa(n)
		}
		seen[name] = true
		out = append(out, signal{id: "chassis." + name, place: q.ID(), value: q.Value})
	}
	return out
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

func (sh *shape) stateList() List {
	var out List
	for _, st := range sh.states {
		out = append(out, st)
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
		held := Map{{"sanitized", capture}}
		if sh.machine != "" {
			held = Map{{"machine", sh.machine}}
		} else if len(sh.defects) > 0 {
			var ds List
			for _, d := range sh.defects {
				ds = append(ds, Map{{"path", d.Path}, {"breaks", string(d.Breaks)}})
			}
			held = append(held, Member{"defects", ds})
		}
		// A machine's power is what its file says, so its entry is not tagged with one.
		if sh.off && sh.machine == "" {
			held = append(held, Member{"hostPower", "off"})
		}
		if len(sh.states) > 0 {
			held = append(held, Member{"states", sh.stateList()})
		}
		var levels Map
		for _, r := range sh.relays {
			if !r.dark {
				levels = append(levels, Member{r.id, r.level})
			}
		}
		if len(levels) > 0 {
			held = append(held, Member{"levels", levels})
		}
		out = append(out, Member{"captures", List{held}})
	}
	if rows := sh.rows(c.id); len(rows) > 0 {
		out = append(out, Member{"stated", rows})
	}
	return out
}

// rows are the binding rows of controller id's set: the host's power, shown by every system the capture holds, and so
// shared by every row but the first; the BMC's image; and the signals, which the BMC's set binds.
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
	if id != "bmc" {
		return out
	}
	if sh.firmware != nil {
		out = append(out, Map{{"at", sh.firmware.at}, {"source", "bmc.image.active"}})
	}
	for _, s := range sh.signals {
		out = append(out, Map{{"at", s.place}, {"source", "q:" + s.id}})
	}
	return out
}
