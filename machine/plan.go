// SPDX-License-Identifier: BSD-3-Clause

package machine

import (
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sineferro/tyto/machine/fw"
	"github.com/sineferro/tyto/platform"
)

type plan struct {
	kids    map[string][]string         // a part's children by id; the node's are under ""
	guards  map[string]map[string]guard // a part's guards, by the event they gate
	held    map[Key]struct{}            // every region and slot key
	slots   map[Key]string              // every slot key, to the class that realises its firmware
	flashes map[string][]string         // by controller, the parts with firmware its wiring flashes, sorted
	owner   map[Key]string              // the part each power region belongs to
	regions []Key                       // every region key, sorted, then the node's
	start   map[Key]Value               // each region's default
	boots   map[Key]struct{}
	parts   []string            // every component, sorted
	under   map[string][]string // by computer, the components with no chart that its controllers flash, sorted
	rules   []rule              // the power constraints, by id
	holding map[Key]string      // the key of each signal's hold, whose text is the value it is held at, to its signal
	offsets map[Key]string      // the key of each signal's offset to its signal
	links   map[string]link     // each part with a link, by id
	carries map[string][]string // the parts each part carries, sorted
}

// link is what a part's link trains at: its width seated well, and seated badly.
type link struct{ width, misseated int }

// rule is a power constraint read: while the part when names is present, or always when it names none, a
// request ev needs at least least healthy parts of kind.
type rule struct {
	id, when, kind, ev string
	least              int
}

type guard struct {
	key   Key
	text  string
	equal bool
}

var (
	guardForm  = regexp.MustCompile(`^mirror\(([^()\s]+)\) (==|!=) ([A-Za-z0-9_.-]+)$`)
	hasForm    = regexp.MustCompile(`^has\(([^()\s]+)\)$`)
	countForm  = regexp.MustCompile(`^count\(([^()\s,]+), healthy\) >= ([0-9]+)$`)
	validities = []Validity{Valid, Unpowered, Absent, Failed, NotSampled}
)

// build derives the plan from the hardware, and says whether the machine can run it.
func (m *Core) build() bool {
	hw := m.hw
	ext := 0
	for _, s := range hw.Power.Sources {
		if s.External {
			ext++
		}
	}
	if ext > 1 {
		return false
	}
	pl := plan{kids: map[string][]string{}, guards: map[string]map[string]guard{}, held: map[Key]struct{}{UnitPower: {}},
		owner: map[Key]string{UnitPower: Unit}, start: map[Key]Value{}, boots: map[Key]struct{}{},
		slots: map[Key]string{}, flashes: map[string][]string{}, holding: map[Key]string{}, offsets: map[Key]string{},
		links: map[string]link{}, carries: map[string][]string{}}
	for id, ch := range hw.Statechart {
		_, comp := hw.Computers[id]
		_, part := hw.Components[id]
		if !comp && !part || id == Unit || comp && ch.Parent != "" {
			return false
		}
		if _, ok := hw.Statechart[ch.Parent]; ch.Parent != "" && (!ok || ch.Parent == id) {
			return false
		}
		pl.kids[ch.Parent] = append(pl.kids[ch.Parent], id)
		for i, r := range ch.Regions {
			if !slices.Contains(chartRegions, r) || slices.Contains(ch.Regions[:i], r) {
				return false
			}
			k := Region(id, r)
			switch r {
			case PowerRegion:
				pl.owner[k], pl.start[k] = id, Value{Text: PowerOff, Validity: Valid}
			case BootProgress:
				pl.boots[k], pl.start[k] = struct{}{}, Value{Text: BootNone, Validity: Valid}
				pl.held[Region(id, BootProgressSince)] = struct{}{}
			default:
				continue
			}
			pl.held[k] = struct{}{}
		}
	}
	for id := range hw.Computers {
		if _, both := hw.Components[id]; both {
			return false
		}
		if ch, ok := hw.Statechart[id]; !ok || !slices.Contains(ch.Regions, PowerRegion) {
			return false
		}
	}
	for id := range hw.Statechart {
		for p, n := hw.Statechart[id].Parent, 0; p != ""; p, n = hw.Statechart[p].Parent, n+1 {
			if n > len(hw.Statechart) {
				return false
			}
		}
	}
	for id, c := range hw.Components {
		for _, k := range []Key{Faulted(id, FaultAbsent), Faulted(id, FaultDark), Faulted(id, FaultFallback),
			Faulted(id, FaultMisseat), Region(id, HealthRegion), Region(id, KeptHealth)} {
			pl.held[k] = struct{}{}
		}
		if c.Board != "" {
			pl.carries[c.Board] = append(pl.carries[c.Board], id)
		}
		for b, n := c.Board, 0; b != ""; b, n = hw.Components[b].Board, n+1 {
			if b == id || n > len(hw.Components) {
				return false
			}
		}
		if l, ok := hw.Links[id]; ok {
			bad := l.Width / 2
			if l.Misseated != nil {
				bad = *l.Misseated
			}
			if l.Width < 1 || bad < 0 || bad >= l.Width {
				return false
			}
			pl.links[id] = link{width: l.Width, misseated: bad}
			pl.held[Region(id, LinkSet)], pl.held[Region(id, LinkWidth)] = struct{}{}, struct{}{}
		}
		for _, f := range c.Firmware {
			class := fw.Class(hw, id, f)
			if class == "" || slices.Contains(classWords, f) {
				return false
			}
			for _, s := range []Key{Slot(id, f, Active), Slot(id, f, Pending), Slot(id, f, Applying)} {
				pl.held[s], pl.slots[s] = struct{}{}, class
			}
		}
	}
	for ctl := range hw.Wiring {
		for _, s := range fw.Reported(hw, ctl) {
			pl.flashes[ctl] = append(pl.flashes[ctl], s.Component)
		}
		pl.flashes[ctl] = slices.Compact(pl.flashes[ctl])
	}
	for id := range hw.Computers {
		pl.held[Region(id, Resets)], pl.held[Region(id, ClockOffset)] = struct{}{}, struct{}{}
		for _, item := range []string{BootTarget, BootMode, BootNext, BootEnabled, BootEntries, BootConsumed,
			BootConsumedNext, BootIgnored, SettingsEmptied, ApplyFailed} {
			pl.held[Region(id, item)] = struct{}{}
		}
	}
	for id, h := range m.hosts {
		for _, f := range append(slices.Clone(HostFaults), FaultApplyFails) {
			if len(h.Post) > 0 && (f != FaultNoBoot || h.NoBoot != "") {
				pl.held[Faulted(id, f)] = struct{}{}
			}
		}
		pl.held[Region(id, OSResponse)] = struct{}{}
	}
	pl.parts = slices.Sorted(maps.Keys(hw.Components))
	pl.under = map[string][]string{}
	for _, id := range pl.parts {
		if _, ok := hw.Statechart[id]; !ok {
			if c := flasher(hw, id); c != "" {
				pl.under[c] = append(pl.under[c], id)
			}
		}
	}
	for _, k := range pl.kids {
		slices.Sort(k)
	}
	for _, k := range pl.carries {
		slices.Sort(k)
	}
	for id, ch := range hw.Statechart {
		for ev, text := range ch.Guards {
			g, ok := guardForm.FindStringSubmatch(text), slices.Contains(eventWords, ev)
			if g == nil || !ok {
				return false
			}
			k, err := ParseKey(g[1])
			if err != nil || !pl.holds(k) || !vocabulary(k, g[3]) {
				return false
			}
			if pl.guards[id] == nil {
				pl.guards[id] = map[string]guard{}
			}
			pl.guards[id][ev] = guard{key: k, text: g[3], equal: g[2] == "=="}
		}
	}
	pl.regions = slices.Sorted(maps.Keys(pl.start))
	pl.regions = append(pl.regions, UnitPower)
	for id, d := range m.delays {
		if _, ok := hw.Computers[id]; !ok || d.On < 0 || d.Off < 0 {
			return false
		}
		for class, t := range d.Resets {
			if !slices.Contains(resets, class) || t < 0 {
				return false
			}
		}
	}
	for id, c := range hw.Power.Constraints {
		r, ok := readRule(hw, id, c)
		if !ok {
			return false
		}
		pl.rules = append(pl.rules, r)
	}
	slices.SortFunc(pl.rules, func(a, b rule) int { return strings.Compare(a.id, b.id) })
	for id, h := range m.hosts {
		if !m.runs(id, h) {
			return false
		}
	}
	m.pl = pl
	return true
}

func readRule(hw *platform.Hardware, id string, c platform.Constraint) (rule, bool) {
	var when string
	if c.When != "" {
		g := hasForm.FindStringSubmatch(c.When)
		if g == nil {
			return rule{}, false
		}
		if _, ok := hw.Components[g[1]]; !ok {
			return rule{}, false
		}
		when = g[1]
	}
	g := countForm.FindStringSubmatch(c.Require)
	if g == nil || !slices.ContainsFunc(slices.Collect(maps.Values(hw.Components)), func(p platform.Component) bool {
		return p.Kind == g[1]
	}) {
		return rule{}, false
	}
	least, err := strconv.Atoi(g[2])
	return rule{id: id, when: when, kind: g[1], ev: c.For, least: least}, err == nil
}

func (m *Core) runs(id string, h Host) bool {
	ch, ok := m.hw.Statechart[id]
	if _, computer := m.hw.Computers[id]; !computer || !ok ||
		!slices.Contains([]Response{OSHonours, OSIgnores, OSDelays}, h.OS) || h.Shutdown < 0 || h.Delay < 0 ||
		len(h.Post) > 0 && !slices.Contains(ch.Regions, BootProgress) ||
		(h.SettingsPart != "" || h.SettingsFirmware != "") &&
			!slices.Contains(m.hw.Components[h.SettingsPart].Firmware, h.SettingsFirmware) ||
		len(h.Failures) > 0 && len(h.Post) == 0 || slices.ContainsFunc(h.Failures, func(id string) bool {
		return !messageID.MatchString(id)
	}) {
		return false
	}
	if len(h.Post) == 0 && h.Complete != "" || len(h.Post) > 0 && h.Complete != h.Post[len(h.Post)-1].State {
		return false
	}
	if h.NoBoot != "" && (len(h.Post) == 0 || h.NoBoot == BootNone || !savable(h.NoBoot) ||
		slices.ContainsFunc(h.Post, func(s Step) bool { return s.State == h.NoBoot })) {
		return false
	}
	for i, s := range h.Post {
		if s.State == "" || s.State == BootNone || !savable(s.State) || s.For < 0 ||
			slices.ContainsFunc(h.Post[:i], func(o Step) bool { return o.State == s.State }) {
			return false
		}
	}
	return true
}

var resets = []ResetClass{HostReset, DCCycle, ACCycle}

// flasher is the computer a part with no chart sits under: the one the controllers that flash it are wired to,
// or "" for the node when they name none or more than one.
func flasher(hw *platform.Hardware, part string) string {
	var at string
	for _, w := range hw.Wiring {
		if w.Power == "" || !slices.ContainsFunc(w.Flash, func(p string) bool { ok, _ := path.Match(p, part); return ok }) {
			continue
		}
		if at != "" && at != w.Power {
			return ""
		}
		at = w.Power
	}
	return at
}

func (p *plan) holds(k Key) bool {
	if _, ok := p.held[k]; ok {
		return true
	}
	return k.Class() == QuantityKey
}

// MayHold says whether a state of the hardware can have a value at k, whatever the machine has there now: a quantity is one of a
// signal, or one that it started with.
func (m *Core) MayHold(k Key) bool {
	h := m.hosts[k.Owner()]
	switch k.Class() {
	case StagedKey, SettingKey, MediaKey, CableKey:
		_, computer := m.hw.Computers[k.Owner()]
		return computer
	case SlotKey:
		if k.Slot() == Pending && m.pl.slots[k] == fw.None {
			return false
		}
	case RegionKey:
		if k.Name() == SettingsEmptied && (h.SettingsPart == "" || h.KeepSettings) || k.Name() == ApplyFailed &&
			len(h.Failures) == 0 {
			return false
		}
	}
	_, held := m.pl.held[k]
	return held
}

// setting reads a key of a computer's settings, staged or applied, as the computer and the setting's name.
func (m *Core) setting(k Key) (computer, name string, ok bool) {
	if c := k.Class(); c != StagedKey && c != SettingKey {
		return "", "", false
	}
	_, known := m.hw.Computers[k.Owner()]
	return k.Owner(), k.Name(), known
}

// attachment reads a key of a computer's virtual media attachment, as the computer.
func (m *Core) attachment(k Key) (computer string, ok bool) {
	_, known := m.hw.Computers[k.Owner()]
	return k.Owner(), known && k.Class() == MediaKey
}

// cabled reads a key of a computer's network cable that is out, as the computer.
func (m *Core) cabled(k Key) (computer string, ok bool) {
	_, known := m.hw.Computers[k.Owner()]
	return k.Owner(), known && k.Class() == CableKey
}

// StateWords are the states a key may hold, nil where it holds any text.
func StateWords(k Key) []string {
	switch {
	case k == UnitPower:
		return UnitStates
	case k.Class() != RegionKey:
		return nil
	case k.Name() == PowerRegion:
		return PowerStates
	case k.Name() == BootEnabled:
		return Enablements
	case k.Name() == HealthRegion || k.Name() == KeptHealth:
		return Healths
	}
	return nil
}

// vocabulary says whether word is one the key's states allow.
func vocabulary(k Key, word string) bool {
	w := StateWords(k)
	return w == nil || slices.Contains(w, word)
}

// unreadable says whether k is an active image that was found not valid, the one state that is not a signal's and may be
// other than valid.
func unreadable(k Key, v Validity) bool {
	return v == Failed && k.Class() == SlotKey && k.Slot() == Active
}

// mailboxText says whether text is one the mailbox can hold at k: a computer's boot order a list of entries, none
// empty, its hang a state of its POST short of boot complete, a failed apply armed or shown one its host states, the
// settings emptied by the part that holds them, and its other faults no text.
func (m *Core) mailboxText(k Key, text string) bool {
	for c, h := range m.hosts {
		if k == Faulted(c, FaultPostHang) {
			return text != h.Complete && slices.ContainsFunc(h.Post, func(s Step) bool { return s.State == text })
		}
		if k == Faulted(c, FaultApplyFails) || k == Region(c, ApplyFailed) {
			return slices.Contains(h.Failures, text)
		}
		if k == Region(c, SettingsEmptied) {
			return h.SettingsPart != "" && text == h.SettingsPart
		}
		if k.Owner() == c && k.Class() == FaultKey && slices.Contains(HostFaults, k.Name()) {
			return text == ""
		}
	}
	if _, computer := m.hw.Computers[k.Owner()]; !computer {
		return true
	}
	switch {
	case k.Class() == RegionKey && (k.Name() == ApplyFailed || k.Name() == SettingsEmptied):
		return false
	case k.Class() == RegionKey && k.Name() == BootEntries:
		return stagedText(BootEntries, text)
	case k.Class() == StagedKey:
		return stagedText(k.Name(), text)
	}
	return true
}

// check says whether vals is a state the machine can hold. ends names, per computer, the request or reset a
// pending transition ends; nil allows none. Every region must be present, and only a quantity may be other than
// valid. Without AC every power region is off and nothing is pending; on standby every computer is off and idle.
func (m *Core) check(vals map[Key]Value, ends map[string]string) bool {
	names, size, attached, pulled := map[string]map[string]struct{}{}, map[string]int{}, map[string]int{}, map[string]int{}
	for k, v := range vals {
		c, name, isSetting := m.setting(k)
		owner, isMedia := m.attachment(k)
		cabler, isCable := m.cabled(k)
		if !m.pl.holds(k) && !isSetting && !isMedia && !isCable || !slices.Contains(validities, v.Validity) ||
			v.Validity != Valid && k.Class() != QuantityKey && !unreadable(k, v.Validity) || !m.mailboxText(k, v.Text) {
			return false
		}
		if isMedia {
			if attached[owner]++; v.Text == "" || attached[owner] > maxMedia {
				return false
			}
		}
		if isCable {
			if pulled[cabler]++; v.Text != "" || pulled[cabler] > maxCables {
				return false
			}
		}
		if isSetting {
			if names[c] == nil {
				names[c] = map[string]struct{}{}
			}
			names[c][name] = struct{}{}
			if size[c] += len(name) + len(v.Text); len(names[c]) > maxSettings || size[c] > maxSettingBytes {
				return false
			}
		}
		if l, link := m.pl.links[k.Owner()]; link && k.Class() == RegionKey && k.Name() == LinkSet &&
			!widthText(v.Text, l.width) {
			return false
		}
		if k.Class() == RegionKey && slices.Contains([]string{BootEnabled, HealthRegion, KeptHealth}, k.Name()) &&
			!vocabulary(k, v.Text) ||
			k.Class() == RegionKey && k.Name() == OSResponse && v.Text != osText(respond(Host{}, v.Text)) ||
			k.Class() == RegionKey && (k.Name() == Resets || k.Name() == Supplies) && !countText(v.Text) {
			return false
		}
		if _, ok := clockText(v.Text); k.Class() == RegionKey && k.Name() == ClockOffset && !ok {
			return false
		}
		if class, slot := m.pl.slots[k]; slot && (v.Text == "" || class == fw.None && k.Slot() == Pending) {
			return false
		}
		if id, hold := m.pl.holding[k]; hold && !m.graph.Takes(id, v.Text) {
			return false
		}
		if id, offset := m.pl.offsets[k]; offset && !m.graph.Shifts(id, v.Text, vals[Input(id)].Text) {
			return false
		}
		if k.Class() == InputKey && !m.graph.Takes(k.Name(), v.Text) {
			return false
		}
		if k.Class() == FaultKey && k.Name() == FaultAbsent && v.Text != "" && !m.carriedBy(k.Owner(), v.Text) {
			return false
		}
		owner, isPower := m.pl.owner[k]
		if !isPower {
			continue
		}
		if !m.powerText(owner, v.Text, ends[owner]) {
			return false
		}
	}
	for _, k := range m.pl.regions {
		if _, ok := vals[k]; !ok {
			return false
		}
	}
	for id := range m.pl.links {
		get := func(k Key) (Value, bool) { v, ok := vals[k]; return v, ok }
		if v, ok := vals[Region(id, LinkWidth)]; !ok || v.Text != m.shown(get, id) {
			return false
		}
	}
	switch vals[UnitPower].Text {
	case ACOff:
		for k, owner := range m.pl.owner {
			if owner != Unit && vals[k].Text != PowerOff || len(ends) > 0 {
				return false
			}
		}
	case Standby:
		for c := range m.hw.Computers {
			if _, busy := ends[c]; busy || vals[Region(c, PowerRegion)].Text != PowerOff {
				return false
			}
		}
	}
	for c, ev := range ends {
		p := vals[Region(c, PowerRegion)].Text
		switch ev {
		case "power-on":
			if p != PoweringOn {
				return false
			}
		case "power-off":
			if p != PoweringOff {
				return false
			}
		case string(HostReset):
			if p != PowerOn {
				return false
			}
		default:
			if p != PowerOff {
				return false
			}
		}
	}
	return true
}

// flashing says whether the parts holding an applying slot are exactly those flashes names, which are the parts whose
// apply the schedule ends, and that none of them holds the image pending as well, is dark, or is without AC; and whether
// the marks a flash leaves read as a flash leaves them.
func (m *Core) flashing(vals map[Key]Value, flashes map[string]bool) bool {
	for id, c := range m.hw.Components {
		dark, isDark := vals[Faulted(id, FaultDark)]
		if mark, ok := vals[Faulted(id, FaultFallback)]; isDark && dark.Text != "" || ok && mark.Text != FaultFallback {
			return false
		}
		applying := false
		for _, f := range c.Firmware {
			if _, on := vals[Slot(id, f, Applying)]; !on {
				continue
			}
			applying = true
			if _, also := vals[Slot(id, f, Pending)]; also || isDark {
				return false
			}
		}
		if applying && vals[UnitPower].Text == ACOff || applying != flashes[id] {
			return false
		}
	}
	return true
}

// replaceable says whether each part a flash may leave dark has a serial held, which a replace needs to bring it back.
func (m *Core) replaceable(vals map[Key]Value) bool {
	for id, c := range m.hw.Components {
		_, bound := vals[Serial(id)]
		if !bound && slices.ContainsFunc(c.Firmware, func(f string) bool {
			return fw.Rule(m.hw, id, f).Outcome() == platform.Dark
		}) {
			return false
		}
	}
	return true
}

// powerText says whether text is a state of owner's power region, given the transition pending for it.
func (m *Core) powerText(owner, text, end string) bool {
	switch {
	case owner == Unit:
		return text == ACOff || text == Standby || text == Main
	case text == PowerOff || text == PowerOn:
		return true
	case text == PoweringOn:
		return end == "power-on"
	case text == PoweringOff:
		return end == "power-off"
	}
	return false
}

// steady says whether the host transitions sched holds fit vals and the power transitions ends: each of a
// computer with a host that is on and between power transitions; one POST step exactly while such a
// computer is short of boot complete, at a state of its POST; at most one graceful request, to a booted OS
// that does not ignore it; and at most one hold for a BIOS, of a host not yet started, which has no other.
func (m *Core) steady(vals map[Key]Value, ends map[string]string, sched []pending) bool {
	seen := map[pending]bool{}
	held := map[string]bool{}
	for _, p := range sched {
		if p.Event == evAsk {
			held[p.Target] = true
		}
	}
	for _, p := range sched {
		h, hosted := m.hosts[p.Target]
		_, busy := ends[p.Target]
		if !hosted || busy || vals[Region(p.Target, PowerRegion)].Text != PowerOn || held[p.Target] && p.Event != evAsk {
			return false
		}
		boot, hasBoot := vals[Region(p.Target, BootProgress)]
		class := pending{Target: p.Target, Event: evShutdown}
		r, _ := respond(h, vals[Region(p.Target, OSResponse)].Text)
		switch p.Event {
		case evAsk:
			class.Event = evAsk
			if hasBoot && boot.Text != BootNone {
				return false
			}
		case evProgress:
			class.Event = evProgress
			if !slices.ContainsFunc(h.Post, func(s Step) bool { return s.State == boot.Text }) {
				return false
			}
		default:
			if r == OSIgnores || len(h.Post) > 0 && boot.Text != h.Complete {
				return false
			}
		}
		if seen[class] {
			return false
		}
		seen[class] = true
	}
	for id, h := range m.hosts {
		_, busy := ends[id]
		boot := vals[Region(id, BootProgress)].Text
		hung, isHung := vals[Faulted(id, FaultPostHang)]
		walking := len(h.Post) > 0 && !busy && !held[id] && vals[Region(id, PowerRegion)].Text == PowerOn &&
			boot != h.Complete &&
			(!isHung || hung.Text != boot) && (h.NoBoot == "" || boot != h.NoBoot)
		if walking != seen[pending{Target: id, Event: evProgress}] {
			return false
		}
	}
	return true
}

// widthText says whether text is a width a link of width lanes can train at: a whole number of lanes, none to all.
func widthText(text string, width int) bool {
	n, err := strconv.Atoi(text)
	return err == nil && n >= 0 && n <= width && strconv.Itoa(n) == text
}
