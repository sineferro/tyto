// SPDX-License-Identifier: BSD-3-Clause

package platform

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strings"

	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/redfish"
)

// Load reads the platform tree at the root of fsys for sel, and refuses it unless every file it reads is known
// and valid and every selected set has its templates. fsys must keep every path within the tree, as an
// os.Root's FS does: a file is checked to be regular before it is opened and again once open, and a FIFO swapped
// in between the two blocks the open.
func Load(fsys fs.FS, sel Selection) (*Platform, error) {
	l := &loader{r: reader{fsys: fsys}, sets: map[string]*setFile{}}
	p, err := l.load(sel)
	if err != nil {
		return nil, err
	}
	return p, nil
}

// LoadBundles loads the tree at the root of fsys for each of bundles, with no variant, as Load would, and returns what it
// loaded, one platform for each bundle in order. It reads and decodes each file once: the bundles share one reader's
// limits, so the whole check costs what one tree read does, and the platforms share what they hold in common.
func LoadBundles(fsys fs.FS, bundles []string) ([]*Platform, error) {
	l := &loader{r: reader{fsys: fsys}, sets: map[string]*setFile{}}
	out := make([]*Platform, 0, len(bundles))
	for _, b := range bundles {
		p, err := l.load(Selection{Bundle: b})
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	if len(out) > 0 {
		if err := errors.Join(checkStepsBundles(out[0].Steps, bundles), checkStepsRead(out)); err != nil {
			return nil, err
		}
	}
	all := make(map[string]Bundle, len(out))
	ipmi := map[string]map[string]*Set{}
	for i, p := range out {
		all[bundles[i]] = p.Bundle
		for c, sets := range p.ipmi {
			if ipmi[c] == nil {
				ipmi[c] = map[string]*Set{}
			}
			maps.Copy(ipmi[c], sets)
		}
	}
	for _, p := range out {
		p.Bundles, p.ipmi = all, ipmi
	}
	return out, nil
}

// Covered reports whether each exposing controller's primary capture was taken in the selected combination: it names every
// controller's level, the exposing controller's own included, as the bundle does.
func (p *Platform) Covered() bool { return p.covered }

type loader struct {
	r    reader
	p    *Platform
	sets map[string]*setFile // every set read, by id
	// whole, when not nil, is the tree's own files, read once for every bundle LoadBundles loads.
	whole *Platform
}

type setFile struct {
	id, controller, level string
	ControllerSet
	own        bool // it lists captures
	templates  string
	resolved   bool
	resolveErr error
}

func (s *setFile) sources() int {
	n := 0
	for _, has := range []bool{s.own, s.CapturedIn != "", s.TemplatesFrom != ""} {
		if has {
			n++
		}
	}
	return n
}

func (l *loader) load(sel Selection) (*Platform, error) {
	if !id.MatchString(sel.Bundle) {
		return nil, fmt.Errorf("platform: the selection %w: a bundle that is not an id", ErrMalformed)
	}
	l.p = &Platform{Sets: map[string]*Set{}}
	p := l.p
	if l.whole != nil {
		p.Topology, p.Hardware, p.Divergences, p.States, p.Images = l.whole.Topology, l.whole.Hardware,
			l.whole.Divergences, l.whole.States, l.whole.Images
		p.Steps, p.Emulation = l.whole.Steps, l.whole.Emulation
	} else {
		if err := l.r.decode("topology.yaml", "Topology", &p.Topology, false); err != nil {
			return nil, err
		}
		if err := checkTopology(&p.Topology); err != nil {
			return nil, err
		}
		if err := l.r.stray(p.Topology.Controllers); err != nil {
			return nil, err
		}
		if err := l.steps(); err != nil {
			return nil, err
		}
	}
	if p.Steps != nil {
		if _, ok := p.Steps.Next[sel.Bundle]; !ok {
			return nil, fmt.Errorf("platform: %s %w: no list for a bundle of the tree", stepsFile, ErrReference)
		}
	}
	name := "bundles/" + sel.Bundle + ".yaml"
	if err := l.r.decode(name, "Bundle", &p.Bundle, false); err != nil {
		return nil, err
	}
	if err := checkBundle(name, &p.Bundle, &p.Topology); err != nil {
		return nil, err
	}
	if l.whole != nil {
		if err := checkHardware(&p.Hardware, &p.Topology, &p.Bundle); err != nil {
			return nil, err
		}
	} else {
		if err := l.hardware(); err != nil {
			return nil, err
		}
		if err := l.emulations(); err != nil {
			return nil, err
		}
		if err := l.r.decode("divergences.yaml", "Divergences", &p.Divergences, true); err != nil {
			return nil, err
		}
		if err := checkDivergences(&p.Divergences); err != nil {
			return nil, err
		}
		if err := l.r.decode("states.yaml", "States", &p.States, true); err != nil {
			return nil, err
		}
		if err := checkStates(&p.States); err != nil {
			return nil, err
		}
		if err := l.r.decode("images.yaml", "Images", &p.Images, true); err != nil {
			return nil, err
		}
		if err := checkImages(&p.Images, &p.Hardware); err != nil {
			return nil, err
		}
		l.whole = p
	}
	controllers := slices.Sorted(maps.Keys(p.Topology.Controllers))
	selected := map[string]*setFile{}
	for _, c := range controllers {
		s, err := l.set(c + "/" + p.Bundle.Controllers[c])
		if err != nil {
			return nil, err
		}
		selected[c] = s
	}
	for _, c := range controllers {
		if err := l.selectSet(selected[c], selected); err != nil {
			return nil, err
		}
	}
	p.ipmi = map[string]map[string]*Set{}
	for c, s := range p.Sets {
		if s.IPMI != nil {
			p.ipmi[c] = map[string]*Set{sel.Bundle: s}
		}
	}
	if p.Steps != nil {
		if err := checkStepsRefusal(p.Steps, p.Sets); err != nil {
			return nil, err
		}
	}
	if err := l.emulatedFRUs(); err != nil {
		return nil, err
	}
	l.cover(selected)
	return p, nil
}

// steps reads the firmware step graph where the tree has one.
func (l *loader) steps() error {
	var s Steps
	if err := l.r.decode(stepsFile, "FirmwareSteps", &s, true); err != nil {
		return err
	}
	if s.Kind == "" {
		return nil
	}
	if err := checkSteps(&s); err != nil {
		return err
	}
	l.p.Steps = &s
	return nil
}

// emulations reads the emulation file of each controller that has one.
func (l *loader) emulations() error {
	for _, c := range slices.Sorted(maps.Keys(l.p.Topology.Controllers)) {
		name := "emulation/" + c + ".yaml"
		var e Emulation
		if err := l.r.decode(name, "Emulation", &e, true); err != nil {
			return err
		}
		if e.Kind == "" {
			continue
		}
		if err := checkEmulation(name, c, &e, &l.p.Topology, &l.p.Hardware); err != nil {
			return err
		}
		if l.p.Emulation == nil {
			l.p.Emulation = map[string]*Emulation{}
		}
		l.p.Emulation[c] = &e
	}
	return nil
}

// emulatedFRUs holds each EEPROM of the recipe that runs the controller at the selected bundle to the FRU devices that the
// controller's set of every level the recipe holds for serves over IPMI, as the controller goes on with that recipe at any
// level the node moves to. A level that has no set file is one that no bundle selects.
func (l *loader) emulatedFRUs() error {
	for _, c := range slices.Sorted(maps.Keys(l.p.Emulation)) {
		e := l.p.Emulation[c]
		i := e.at(l.p.Bundle.Controllers[c])
		if i < 0 {
			continue
		}
		for _, level := range l.p.Topology.Controllers[c].Levels {
			if e.at(level) != i {
				continue
			}
			s, err := l.set(c + "/" + level)
			if errors.Is(err, ErrMissing) {
				continue
			}
			if err != nil {
				return err
			}
			for j, x := range e.Recipes[i].I2C {
				if x.Kind == PartEEPROM && !s.IPMI.ServesFRU(*x.FRU) {
					return fmt.Errorf("platform: emulation/%s.yaml %w: /recipes/%d/i2c/%d/fru: %s %s", c, ErrReference, i, j,
						"a FRU device the controller does not serve at level", level)
				}
			}
		}
	}
	return nil
}

// hardware reads the hardware model, then checks it.
func (l *loader) hardware() error {
	const name = "hardware.yaml"
	data, ok, err := l.r.file(name)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("platform: %s %w", name, ErrMissing)
	}
	doc, err := l.r.parse(name, data)
	if err != nil {
		return err
	}
	if err := header(name, "Hardware", doc); err != nil {
		return err
	}
	if err := decodeNode(name, "Hardware", doc, data, &l.p.Hardware); err != nil {
		return err
	}
	return checkHardware(&l.p.Hardware, &l.p.Topology, &l.p.Bundle)
}

// parseSet splits a set id into its controller and level, each a valid name.
func parseSet(sid string) (controller, level string, ok bool) {
	controller, level, ok = strings.Cut(sid, "/")
	return controller, level, ok && id.MatchString(controller) && id.MatchString(level)
}

func (l *loader) set(sid string) (*setFile, error) {
	if s, ok := l.sets[sid]; ok {
		return s, nil
	}
	controller, level, _ := parseSet(sid) // every id was checked before it was joined into one
	file := setPath(sid)
	s := &setFile{id: sid, controller: controller, level: level}
	if err := l.r.decode(file, "ControllerSet", &s.ControllerSet, false); err != nil {
		return nil, err
	}
	if k := s.Key; k != nil && k.Image.Version == "" {
		return nil, fmt.Errorf("platform: %s %w: a key with no version", file, ErrMalformed)
	}
	if s.Key != nil && l.joined(controller) {
		return nil, fmt.Errorf("platform: %s %w: a key on a set seen only through a join, which nothing reads", file,
			ErrMalformed)
	}
	if s.Capabilities.SurfaceLife != nil && l.joined(controller) {
		return nil, fmt.Errorf("platform: %s %w: a surface life on a set seen only through a join, which has no surface",
			file, ErrMalformed)
	}
	if s.IPMI != nil && l.joined(controller) {
		return nil, fmt.Errorf("platform: %s %w: /ipmi: a set seen only through a join, which has no address to serve it at",
			file, ErrMalformed)
	}
	if sl := s.Capabilities.SurfaceLife; sl != nil && sl.IPMI != nil && s.IPMI == nil {
		return nil, fmt.Errorf("platform: %s %w: a life of the ipmi surface on a set that states no ipmi", file, ErrMalformed)
	}
	if err := checkSet(file, &s.ControllerSet); err != nil {
		return nil, err
	}
	if i := s.IPMI; i != nil && i.Firmware != nil && !firmwareOf(&l.p.Hardware, *i.Firmware) {
		return nil, fmt.Errorf("platform: %s %w: /ipmi/firmware: no firmware of a component", file, ErrReference)
	}
	if i := s.IPMI; i != nil && i.SOL != nil && !i.SOL.on(&l.p.Hardware, l.p.Hardware.Wiring[controller].Power) {
		return nil, fmt.Errorf("platform: %s %w: /ipmi/sol/computer: no computer of the hardware", file, ErrReference)
	}
	if ld := s.Capabilities.Ladder; ld != nil && !ld.fits(l.joined(controller)) {
		return nil, fmt.Errorf("platform: %s %w: a load ladder counting connections a relayed controller never holds, "+
			"or requests past a silent step that reads none", file, ErrMalformed)
	}
	if d := s.Capabilities.Desync; d != nil && l.p.Hardware.Wiring[controller].Power == "" &&
		slices.ContainsFunc(d.Effects, func(e DesyncEffect) bool { return slices.Contains(hostEvents, e.Until) }) {
		return nil, fmt.Errorf("platform: %s %w: a desync rule that waits for an event of a computer the controller "+
			"does not power", file, ErrMalformed)
	}
	if a := s.Capabilities.Attestation; a != nil && slices.ContainsFunc(a.Parts, func(p AttestedPart) bool {
		_, ok := l.p.Hardware.Components[p.Part]
		return !ok
	}) {
		return nil, fmt.Errorf("platform: %s %w: an attested part the hardware does not hold", file, ErrReference)
	}
	if u := s.Capabilities.FirmwareUpdate; u != nil {
		for _, im := range l.p.Images.Entries {
			if _, stated := u.Refusals[im.Refuse]; im.Refuse != "" && !stated {
				return nil, fmt.Errorf("platform: %s %w: an image refused by a refusal the set does not state", file,
					ErrReference)
			}
		}
	}
	for i := range s.Stated {
		s.Stated[i].Stated = true
	}
	if s.Captures != nil && len(s.Captures) == 0 {
		return nil, fmt.Errorf("platform: %s %w: a list of captures with none", file, ErrMalformed)
	}
	s.own = len(s.Captures) > 0
	if s.sources() > 1 {
		return nil, fmt.Errorf("platform: set %s %w", sid, ErrTwoSources)
	}
	l.sets[sid] = s
	if !s.own {
		return s, nil
	}
	if l.joined(controller) {
		return nil, fmt.Errorf("platform: set %s %w: a capture belongs to the exposing controller's set", sid, ErrMalformed)
	}
	if err := l.checkCaptures(s); err != nil {
		return nil, err
	}
	return s, nil
}

// CaptureSets are the sets of the tree at the root of fsys whose files list captures, as controller/level ids, sorted:
// those that no bundle selects too, which a load never reads. Each such file is read as a load reads a set's, within the
// tree's limits, and only its captures are taken from it.
func CaptureSets(fsys fs.FS) ([]string, error) {
	files, err := fs.Glob(fsys, setPath("*/*"))
	if err != nil {
		return nil, fmt.Errorf("platform: controllers %w", ErrRead)
	}
	r := reader{fsys: fsys}
	var out []string
	for _, f := range files {
		sid := strings.TrimSuffix(strings.TrimPrefix(f, "controllers/"), ".yaml")
		var s ControllerSet
		if _, _, ok := parseSet(sid); !ok {
			continue // the layout holds no such file; a load refuses it
		}
		if err := r.decode(f, "ControllerSet", &s, false); err != nil {
			return nil, err
		}
		if len(s.Captures) > 0 {
			out = append(out, sid)
		}
	}
	return out, nil
}

// setPath is the file of the set sid.
func setPath(sid string) string { return "controllers/" + sid + ".yaml" }

// ref reads the set that from names, refusing a name that is not a set's.
func (l *loader) ref(from *setFile, sid string) (*setFile, error) {
	controller, level, ok := parseSet(sid)
	if !ok {
		return nil, fmt.Errorf("platform: set %s %w: it names a set by something that is not a set id", from.id, ErrMalformed)
	}
	c, known := l.p.Topology.Controllers[controller]
	if _, err := fs.Stat(l.r.fsys, setPath(sid)); !known || !slices.Contains(c.Levels, level) || err != nil {
		return nil, fmt.Errorf("platform: set %s %w", from.id, ErrReference)
	}
	return l.set(sid)
}

func (l *loader) joined(controller string) bool {
	return len(l.p.Topology.Controllers[controller].Exposed) == 0
}

// joinedBy reports whether exposing joins to controller.
func (p *Platform) joinedBy(exposing, controller string) bool {
	return slices.ContainsFunc(p.Topology.Joins, func(j Join) bool { return j.From == exposing && j.To == controller })
}

// resolve finds the set whose capture supplies s's templates, from its one template source.
func (l *loader) resolve(s *setFile) (string, error) {
	if s.resolved {
		return s.templates, s.resolveErr
	}
	s.resolved = true
	s.templates, s.resolveErr = l.source(s)
	return s.templates, s.resolveErr
}

func (l *loader) source(s *setFile) (string, error) {
	switch {
	case s.own:
		return s.id, nil
	case s.CapturedIn != "":
		if !l.joined(s.controller) {
			return "", fmt.Errorf("platform: set %s %w: only a joined set is captured in another", s.id, ErrReference)
		}
		t, err := l.ref(s, s.CapturedIn)
		if err != nil {
			return "", err
		}
		if !l.p.joinedBy(t.controller, s.controller) {
			return "", fmt.Errorf("platform: set %s %w: its capturedIn does not expose it", s.id, ErrReference)
		}
		if !t.own {
			return "", fmt.Errorf("platform: set %s %w", s.id, ErrChain)
		}
		// A controller that answered nothing in the capture may have no level recorded there.
		if lv, ok := t.Captures[0].Levels[s.controller]; ok && lv != s.level {
			return "", fmt.Errorf("platform: set %s %w", s.id, ErrKey)
		}
		return t.id, nil
	case s.TemplatesFrom != "":
		t, err := l.ref(s, s.TemplatesFrom)
		if err != nil {
			return "", err
		}
		if t.controller != s.controller {
			return "", fmt.Errorf("platform: set %s %w: a stand-in is a set of the same controller", s.id, ErrReference)
		}
		if t.TemplatesFrom != "" || t.sources() == 0 {
			return "", fmt.Errorf("platform: set %s %w", s.id, ErrChain)
		}
		templates, err := l.resolve(t)
		if err != nil {
			return "", err
		}
		return templates, nil
	}
	return "", fmt.Errorf("platform: set %s %w", s.id, ErrTemplates)
}

// selectSet resolves a selected set and records where its templates come from. A joined set takes its records from
// the active combination's capture when that capture saw it at its level.
func (l *loader) selectSet(s *setFile, selected map[string]*setFile) error {
	templates, err := l.resolve(s)
	if err != nil {
		return err
	}
	if l.joined(s.controller) {
		for _, c := range slices.Sorted(maps.Keys(selected)) {
			e := selected[c]
			if e.own && l.p.joinedBy(c, s.controller) && e.Captures[0].Levels[s.controller] == s.level {
				templates = e.id
				break
			}
		}
	}
	holder := l.sets[templates]
	l.p.Sets[s.controller] = &Set{ID: s.id, ControllerSet: s.ControllerSet, CaptureSet: templates, Captures: holder.Captures,
		ReferenceKey: holder.Key}
	return nil
}

func (l *loader) checkCaptures(s *setFile) error {
	return l.p.CheckCaptures(s.controller, s.id, s.Captures)
}

// CheckCaptures holds the captures the set id of controller lists to the platform's topology and states, as its loader
// does: at most maxCaptures, each of one capture, with levels of controllers the set's controller joins, each at a level
// the topology has, and no two the same capture or showing the same conditions.
func (p *Platform) CheckCaptures(controller, id string, cs []Capture) error {
	bad := func(err error, what string) error { return fmt.Errorf("platform: set %s %w: %s", id, err, what) }
	if len(cs) > maxCaptures {
		return bad(ErrMalformed, "more captures than a set lists")
	}
	for i, c := range cs {
		if err := p.checkCapture(controller, c, bad); err != nil {
			return err
		}
		for _, d := range cs[:i] {
			if sameCapture(c, d) {
				return bad(ErrMalformed, "a capture listed twice")
			}
			if SameConditions(c, d) {
				return bad(ErrMalformed, "two captures that show the same conditions")
			}
		}
	}
	return nil
}

func (p *Platform) checkCapture(controller string, c Capture, bad func(error, string) error) error {
	t := &p.Topology
	if (c.Machine == "") == (c.Sanitized == "") {
		return bad(ErrMalformed, "a capture of a machine or of a sanitized capture, and not of both or neither")
	}
	if name := c.Machine + c.Sanitized; !id.MatchString(name) {
		return bad(ErrMalformed, "a capture that is not named by an id")
	}
	if len(c.On) > 0 && c.Sanitized != "" {
		return bad(ErrMalformed, "switches of a sanitized capture")
	}
	if len(c.On) > maxRefEntries || len(c.Levels) > maxRefEntries || len(c.Defects) > maxRefEntries {
		return bad(ErrMalformed, "a capture over its limits")
	}
	if c.HostPower != "" && (c.HostPower != PowerOff || c.Machine != "") {
		return bad(ErrMalformed, "a host power that is not off, or of a machine, whose power is what its file says")
	}
	if c.Unit != "" && !capdir.ValidUnit(c.Unit) {
		return bad(ErrMalformed, "a unit that is not a lower-case label of at most 32 characters")
	}
	if !capdir.ValidStates(c.States) {
		return bad(ErrMalformed, "states that are not at most 8 distinct ids")
	}
	for _, name := range c.States {
		if _, ok := p.States.Entries[name]; !ok {
			return bad(ErrReference, "a state the platform does not declare")
		}
	}
	paths := map[string]bool{}
	for _, d := range c.Defects {
		if d.Path == "" || paths[d.Path] || d.Breaks != redfish.DuplicateName && d.Breaks != redfish.InvalidText {
			return bad(ErrMalformed, "a defect with no path, or of a path named twice, or of a way to break there is none of")
		}
		paths[d.Path] = true
	}
	seen := map[string]bool{}
	for _, sw := range c.On {
		if !id.MatchString(sw) || seen[sw] {
			return bad(ErrMalformed, "a capture switch that is not an id, or named twice")
		}
		seen[sw] = true
	}
	for _, k := range slices.Sorted(maps.Keys(c.Levels)) {
		if !p.joinedBy(controller, k) || !slices.Contains(t.Controllers[k].Levels, c.Levels[k]) {
			return bad(ErrReference, "a capture level of a controller it does not join, or of a level it lacks")
		}
	}
	return nil
}

// sameCapture says whether a and b name one capture: the same sanitized capture, or the same machine on the same switches.
func sameCapture(a, b Capture) bool {
	return a.Sanitized == b.Sanitized && a.Machine == b.Machine &&
		slices.Equal(slices.Sorted(slices.Values(a.On)), slices.Sorted(slices.Values(b.On)))
}

// SameConditions says whether a and b show the same conditions, which no two captures of a set may: levels, host power,
// states as a set, and unit. A machine and a sanitized capture never do: a machine made of a capture is listed beside it,
// for scenarios to start while compare holds the tree to the capture.
func SameConditions(a, b Capture) bool {
	return (a.Machine == "") == (b.Machine == "") && maps.Equal(a.Levels, b.Levels) && a.HostPower == b.HostPower &&
		a.Unit == b.Unit &&
		slices.Equal(slices.Sorted(slices.Values(a.States)), slices.Sorted(slices.Values(b.States)))
}

// cover records whether each exposing controller's primary capture was taken in the selected combination.
func (l *loader) cover(selected map[string]*setFile) {
	p := l.p
	p.covered = false
	for _, c := range slices.Sorted(maps.Keys(selected)) {
		if l.joined(c) {
			continue
		}
		s := selected[c]
		if !s.own || p.Sets[c].CaptureSet != s.id {
			p.covered = false
			return
		}
		levels := maps.Clone(s.Captures[0].Levels)
		if levels == nil {
			levels = map[string]string{}
		}
		levels[c] = s.level
		if !maps.Equal(levels, p.Bundle.Controllers) {
			p.covered = false
			return
		}
		p.covered = true
	}
}
