// SPDX-License-Identifier: BSD-3-Clause

package machine

import (
	"errors"
	"maps"
	"path"
	"slices"
	"strconv"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine/fw"
)

type plan struct {
	kids    map[string][]string                  // a part's children by id; the node's are under ""
	guards  map[string]map[string]platform.Guard // a part's guards, by the event they gate
	known   map[statekey.Key]struct{}            // every region and slot key
	slots   map[statekey.Key]string              // every slot key, to the class that realises its firmware
	flashes map[string][]string                  // by controller, the parts with firmware or choices its wiring flashes, sorted
	bodies  map[string]string                    // by controller, the part that it is, where the hardware has it as one
	owner   map[statekey.Key]string              // the part each power region belongs to
	regions []statekey.Key                       // every region key, sorted, then the node's
	start   map[statekey.Key]Value               // each region's default
	runs    map[string]platform.Guard            // by computer, what must hold for it to run, where the hardware says
	boots   map[statekey.Key]struct{}
	parts   []string                // every component, sorted
	under   map[string][]string     // by computer, the components with no chart that its controllers flash, sorted
	rules   []rule                  // the power constraints, by id
	holding map[statekey.Key]string // the key of each signal's hold, whose text is the value it is held at, to its signal
	offsets map[statekey.Key]string // the key of each signal's offset to its signal
	links   map[string]link         // each part with a link, by id
	carries map[string][]string     // the parts each part carries, sorted
	trees   []*PCITree              // the PCI functions of the computers that have a layout; none where no layout can cut a part
}

// link is what a part's link trains at: its width seated well, and seated badly.
type link struct{ width, misseated int }

// rule is a power constraint: the request ev needs what it asks.
type rule struct {
	id, ev string
	platform.Requirement
}

// build derives the plan from the hardware and what its expressions say, and says whether the machine can run the configuration.
func (m *Core) build(rules *platform.Rules) bool {
	hw := m.hw
	pl := plan{kids: map[string][]string{}, guards: rules.Guards, runs: rules.Starts,
		known: map[statekey.Key]struct{}{statekey.UnitPower: {}},
		owner: map[statekey.Key]string{statekey.UnitPower: statekey.Unit}, start: map[statekey.Key]Value{},
		boots: map[statekey.Key]struct{}{},
		slots: map[statekey.Key]string{}, flashes: map[string][]string{}, holding: map[statekey.Key]string{},
		offsets: map[statekey.Key]string{}, bodies: map[string]string{},
		links: map[string]link{}, carries: map[string][]string{}}
	for id, ch := range hw.Statechart {
		pl.kids[ch.Parent] = append(pl.kids[ch.Parent], id)
		for _, r := range ch.Regions {
			k := statekey.Region(id, r)
			switch r {
			case statekey.PowerRegion:
				pl.owner[k], pl.start[k] = id, Value{Text: statekey.PowerOff, Validity: Valid}
			case statekey.BootProgress:
				pl.boots[k], pl.start[k] = struct{}{}, Value{Text: statekey.BootNone, Validity: Valid}
				pl.known[statekey.Region(id, statekey.BootProgressSince)] = struct{}{}
			default:
				continue
			}
			pl.known[k] = struct{}{}
		}
	}
	for id, c := range hw.Components {
		for _, k := range []statekey.Key{statekey.Faulted(id, statekey.FaultAbsent), statekey.Faulted(id, statekey.FaultDark),
			statekey.Faulted(id, statekey.FaultFallback), statekey.Faulted(id, statekey.FaultMisseat),
			statekey.Region(id, statekey.HealthRegion),
			statekey.Region(id, statekey.KeptHealth), statekey.Region(id, statekey.Renewed)} {
			pl.known[k] = struct{}{}
		}
		if c.Board != "" {
			pl.carries[c.Board] = append(pl.carries[c.Board], id)
		}
		if l, ok := hw.Links[id]; ok {
			bad := l.Width / 2
			if l.Misseated != nil {
				bad = *l.Misseated
			}
			pl.links[id] = link{width: l.Width, misseated: bad}
			pl.known[statekey.Region(id, statekey.LinkSet)] = struct{}{}
			pl.known[statekey.Region(id, statekey.LinkWidth)] = struct{}{}
		}
		for _, f := range c.Firmware {
			class := fw.Class(hw, id, f)
			for _, s := range []statekey.Key{statekey.Slot(id, f, statekey.Active), statekey.Slot(id, f, statekey.Pending),
				statekey.Slot(id, f, statekey.Applying)} {
				pl.known[s], pl.slots[s] = struct{}{}, class
			}
		}
		for name, ch := range c.Choices {
			for _, slot := range []string{statekey.Active, statekey.Pending, statekey.Passed} {
				if ch.Holds(slot) {
					pl.known[statekey.Slot(id, name, slot)] = struct{}{}
				}
			}
		}
	}
	for ctl, w := range hw.Wiring {
		if part := fw.Part(hw, ctl); part != "" {
			pl.bodies[ctl] = part
		}
		for _, id := range slices.Sorted(maps.Keys(hw.Components)) {
			if c := hw.Components[id]; len(c.Firmware)+len(c.Choices) > 0 && flashes(w, id) {
				pl.flashes[ctl] = append(pl.flashes[ctl], id)
			}
		}
	}
	for id := range rules.Starts {
		pl.known[statekey.Region(id, statekey.Halted)] = struct{}{}
	}
	for id, h := range hw.Hosts {
		if h.Install != nil {
			pl.known[statekey.Region(id, statekey.Halted)] = struct{}{}
		}
	}
	for id := range hw.Computers {
		pl.known[statekey.Region(id, statekey.Resets)] = struct{}{}
		pl.known[statekey.Region(id, statekey.ClockOffset)] = struct{}{}
		for _, item := range []string{statekey.BootTarget, statekey.BootMode, statekey.BootNext, statekey.BootEnabled,
			statekey.BootEntries, statekey.BootConsumed,
			statekey.BootConsumedNext, statekey.BootIgnored, statekey.SettingsEmptied, statekey.ApplyFailed} {
			pl.known[statekey.Region(id, item)] = struct{}{}
		}
	}
	for id, h := range m.hosts {
		for _, f := range append(slices.Clone(HostFaults), statekey.FaultApplyFails) {
			if len(h.Post) > 0 && (f != statekey.FaultNoBoot || h.NoBoot != "") {
				pl.known[statekey.Faulted(id, f)] = struct{}{}
			}
		}
		pl.known[statekey.Region(id, statekey.OSResponse)] = struct{}{}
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
	pl.regions = slices.Sorted(maps.Keys(pl.start))
	pl.regions = append(pl.regions, statekey.UnitPower)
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
	for _, id := range slices.Sorted(maps.Keys(rules.Constraints)) {
		pl.rules = append(pl.rules, rule{id, hw.Power.Constraints[id].For, rules.Constraints[id]})
	}
	for id, h := range m.hosts {
		if !m.runs(id, h) {
			return false
		}
	}
	m.pl = pl
	return true
}

func (m *Core) runs(id string, h Host) bool {
	ch, ok := m.hw.Statechart[id]
	if _, computer := m.hw.Computers[id]; !computer || !ok ||
		!slices.Contains([]Response{OSHonours, OSIgnores, OSDelays}, h.OS) || h.Shutdown < 0 || h.Delay < 0 ||
		len(h.Post) > 0 && !slices.Contains(ch.Regions, statekey.BootProgress) ||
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
	if h.NoBoot != "" && (len(h.Post) == 0 || h.NoBoot == statekey.BootNone || !savable(h.NoBoot) ||
		slices.ContainsFunc(h.Post, func(s Step) bool { return s.State == h.NoBoot })) {
		return false
	}
	for i, s := range h.Post {
		if s.State == "" || s.State == statekey.BootNone || !savable(s.State) || s.For < 0 ||
			slices.ContainsFunc(h.Post[:i], func(o Step) bool { return o.State == s.State }) {
			return false
		}
	}
	return true
}

var resets = []ResetClass{HostReset, DCCycle, ACCycle}

// flasher is the computer a part with no chart sits under: the one the controller that flashes it is wired to, or "" for the
// node where there is none.
func flasher(hw *platform.Hardware, part string) string {
	for _, w := range hw.Wiring {
		if slices.ContainsFunc(w.Flash, func(p string) bool { ok, _ := path.Match(p, part); return ok }) {
			return w.Power
		}
	}
	return ""
}

// has says whether vals can hold k, whose class is class, as a region, slot or quantity.
func (p *plan) has(k statekey.Key, class statekey.KeyClass) bool {
	_, ok := p.known[k]
	return ok || class == statekey.QuantityKey
}

// MayHold says whether a state of the hardware can have a value at k, whatever the machine has there now: a quantity is one of a
// signal, or one that it started with.
func (m *Core) MayHold(k statekey.Key) bool {
	p := k.Parts()
	h := m.hosts[p.Owner]
	switch p.Class {
	case statekey.StagedKey, statekey.SettingKey, statekey.MediaKey, statekey.CableKey, statekey.LinkDownKey:
		_, computer := m.hw.Computers[p.Owner]
		return computer
	case statekey.SlotKey:
		if p.Slot == statekey.Pending && m.pl.slots[k] == fw.None {
			return false
		}
	case statekey.RegionKey:
		if p.Name == statekey.SettingsEmptied && (h.SettingsPart == "" || h.KeepSettings) || p.Name == statekey.ApplyFailed &&
			len(h.Failures) == 0 {
			return false
		}
	}
	_, held := m.pl.known[k]
	return held
}

// vocabulary says whether word is one the key's states allow.
func vocabulary(k statekey.Key, word string) bool {
	w := statekey.States(k)
	return w == nil || slices.Contains(w, word)
}

// unreadable says whether the key of p is an active image that was found not valid, the one state that is not a signal's
// and may be other than valid.
func unreadable(p statekey.Parts, v Validity) bool {
	return v == Failed && p.Class == statekey.SlotKey && p.Slot == statekey.Active
}

// mailboxText says whether text is one the mailbox can hold at k: a computer's boot order a list of entries, none
// empty, its hang a state of its POST short of boot complete, a failed apply armed or shown one its host states, the
// settings emptied by the part that holds them, and its other faults no text.
func (m *Core) mailboxText(k statekey.Key, p statekey.Parts, text string) bool {
	for c, h := range m.hosts {
		if k == statekey.Faulted(c, statekey.FaultPostHang) {
			return text != h.Complete && slices.ContainsFunc(h.Post, func(s Step) bool { return s.State == text })
		}
		if k == statekey.Faulted(c, statekey.FaultApplyFails) || k == statekey.Region(c, statekey.ApplyFailed) {
			return slices.Contains(h.Failures, text)
		}
		if k == statekey.Region(c, statekey.SettingsEmptied) {
			return h.SettingsPart != "" && text == h.SettingsPart
		}
		if p.Owner == c && p.Class == statekey.FaultKey && slices.Contains(HostFaults, p.Name) {
			return text == ""
		}
	}
	if _, computer := m.hw.Computers[p.Owner]; !computer {
		return true
	}
	switch {
	case p.Class == statekey.RegionKey && (p.Name == statekey.ApplyFailed || p.Name == statekey.SettingsEmptied):
		return false
	case p.Class == statekey.RegionKey && p.Name == statekey.BootEntries:
		return stagedText(statekey.BootEntries, text)
	case p.Class == statekey.StagedKey:
		return stagedText(p.Name, text)
	}
	return true
}

// check says whether vals is a state the machine can hold. ends names, per computer, the request or reset a pending
// transition ends, and installs the computers whose install one ends; nil allows none. Every region must be present, and only
// a quantity may be other than valid. Without AC every power region is off and nothing is pending; on standby every computer
// is off and idle.
func (m *Core) check(vals map[statekey.Key]Value, ends map[string]string, installs map[string]bool) bool {
	names, size, attached := map[string]map[string]struct{}{}, map[string]int{}, map[string]int{}
	pulled, down := map[string]int{}, map[string]int{}
	for k, v := range vals {
		p := k.Parts()
		if p.Class == statekey.AlarmSetKey || p.Class == statekey.AlarmKey { // alarmsIn reads them
			continue
		}
		_, computer := m.hw.Computers[p.Owner]
		isSetting := computer && (p.Class == statekey.StagedKey || p.Class == statekey.SettingKey)
		isMedia, isCable := computer && p.Class == statekey.MediaKey, computer && p.Class == statekey.CableKey
		isDown := computer && p.Class == statekey.LinkDownKey
		if !m.pl.has(k, p.Class) && !isSetting && !isMedia && !isCable && !isDown || !slices.Contains(Validities, v.Validity) ||
			v.Validity != Valid && p.Class != statekey.QuantityKey && !unreadable(p, v.Validity) || !m.mailboxText(k, p, v.Text) {
			return false
		}
		if isMedia {
			if attached[p.Owner]++; v.Text == "" || attached[p.Owner] > maxMedia {
				return false
			}
		}
		if isCable {
			if pulled[p.Owner]++; v.Text != "" || pulled[p.Owner] > maxCables {
				return false
			}
		}
		if isDown {
			if down[p.Owner]++; v.Text != "" || down[p.Owner] > maxLinksDown {
				return false
			}
		}
		if isSetting {
			c := p.Owner
			if names[c] == nil {
				names[c] = map[string]struct{}{}
			}
			names[c][p.Name] = struct{}{}
			if size[c] += len(p.Name) + len(v.Text); len(names[c]) > maxSettings || size[c] > maxSettingBytes {
				return false
			}
		}
		if l, link := m.pl.links[p.Owner]; link && p.Class == statekey.RegionKey && p.Name == statekey.LinkSet &&
			!widthText(v.Text, l.width) {
			return false
		}
		region := p.Class == statekey.RegionKey
		if region && (p.Name == statekey.BootEnabled || platform.IsHealth(k)) && !vocabulary(k, v.Text) ||
			region && p.Name == statekey.OSResponse && v.Text != osText(respond(Host{}, v.Text)) ||
			region && p.Name == statekey.Renewed && v.Text != "" ||
			region && (p.Name == statekey.Resets || p.Name == statekey.Supplies) && !countText(v.Text) {
			return false
		}
		if _, ok := clockText(v.Text); region && p.Name == statekey.ClockOffset && !ok {
			return false
		}
		if class, slot := m.pl.slots[k]; slot && (v.Text == "" || class == fw.None && p.Slot == statekey.Pending) {
			return false
		}
		if id, hold := m.pl.holding[k]; hold && !m.sig.graph.Takes(id, v.Text) {
			return false
		}
		if id, offset := m.pl.offsets[k]; offset && !m.sig.graph.Shifts(id, v.Text, vals[statekey.Input(id)].Text) {
			return false
		}
		if p.Class == statekey.InputKey && !m.sig.graph.Takes(p.Name, v.Text) {
			return false
		}
		if p.Class == statekey.FaultKey && p.Name == statekey.FaultAbsent && v.Text != "" && !m.carriedBy(p.Owner, v.Text) {
			return false
		}
		if owner, isPower := m.pl.owner[k]; isPower && !m.powerText(owner, v.Text, ends[owner]) {
			return false
		}
	}
	for _, k := range m.pl.regions {
		if _, ok := vals[k]; !ok {
			return false
		}
	}
	if !m.chosen(vals) || !m.haltedRight(vals, ends, installs) {
		return false
	}
	for id := range m.pl.links {
		get := func(k statekey.Key) (Value, bool) { v, ok := vals[k]; return v, ok }
		if v, ok := vals[statekey.Region(id, statekey.LinkWidth)]; !ok || v.Text != m.shown(get, id) {
			return false
		}
	}
	switch vals[statekey.UnitPower].Text {
	case statekey.ACOff:
		for k, owner := range m.pl.owner {
			if owner != statekey.Unit && vals[k].Text != statekey.PowerOff || len(ends) > 0 {
				return false
			}
		}
	case statekey.Standby:
		for c := range m.hw.Computers {
			if _, busy := ends[c]; busy || vals[statekey.Region(c, statekey.PowerRegion)].Text != statekey.PowerOff {
				return false
			}
		}
	}
	for c, ev := range ends {
		p := vals[statekey.Region(c, statekey.PowerRegion)].Text
		want := statekey.PowerOff
		switch ev {
		case "power-on":
			want = statekey.PoweringOn
		case "power-off":
			want = statekey.PoweringOff
		case string(HostReset):
			want = statekey.PowerOn
		}
		if p != want {
			return false
		}
	}
	return true
}

// flashing says whether the parts holding an applying slot are exactly those flashes names, which are the parts whose
// apply the schedule ends, and those that an install writes, of a computer that is on its way to one or in it, by ends and
// installs; and that none of them holds the image pending as well, is dark, or is without AC; and whether the marks a flash
// leaves read as a flash leaves them.
func (m *Core) flashing(vals map[statekey.Key]Value, flashes map[string]bool, ends map[string]string,
	installs map[string]bool) bool {
	awaits := map[string]bool{}
	for id, h := range m.hw.Hosts {
		if h.Install != nil && (installs[id] || ends[id] == "power-on" || ends[id] == string(HostReset)) {
			for _, p := range m.writtenFor(id) {
				awaits[p] = true
			}
		}
	}
	for id, c := range m.hw.Components {
		dark, isDark := vals[statekey.Faulted(id, statekey.FaultDark)]
		if mark, ok := vals[statekey.Faulted(id, statekey.FaultFallback)]; isDark && dark.Text != "" ||
			ok && mark.Text != statekey.FaultFallback {
			return false
		}
		applying := false
		for _, f := range c.Firmware {
			if _, on := vals[statekey.Slot(id, f, statekey.Applying)]; !on {
				continue
			}
			applying = true
			if _, also := vals[statekey.Slot(id, f, statekey.Pending)]; also || isDark {
				return false
			}
		}
		if applying && vals[statekey.UnitPower].Text == statekey.ACOff || applying != flashes[id] && (!applying || !awaits[id]) {
			return false
		}
	}
	return true
}

// ErrUnreplaceable is a part a flash may leave dark whose serial nothing binds: no replace could bring it back.
var ErrUnreplaceable = errors.New("a part a flash may leave dark whose serial nothing binds")

// replaceable says whether each part a flash may leave dark has a serial held, which a replace needs to bring it back.
func (m *Core) replaceable(vals map[statekey.Key]Value) bool {
	for id, c := range m.hw.Components {
		_, bound := vals[statekey.Serial(id)]
		if !bound && slices.ContainsFunc(c.Firmware, func(f string) bool {
			r, _ := m.hw.FirmwareRule(id, f)
			return r.Interrupted == platform.Dark
		}) {
			return false
		}
	}
	return true
}

// powerText says whether text is a state of owner's power region, given the transition pending for it.
func (m *Core) powerText(owner, text, end string) bool {
	switch {
	case owner == statekey.Unit:
		return text == statekey.ACOff || text == statekey.Standby || text == statekey.Main
	case text == statekey.PowerOff || text == statekey.PowerOn:
		return true
	case text == statekey.PoweringOn:
		return end == "power-on"
	case text == statekey.PoweringOff:
		return end == "power-off"
	}
	return false
}

// steady says whether the host transitions sched holds fit vals and the power transitions ends: each of a
// computer with a host that is on and between power transitions; one POST step exactly while such a
// computer is short of boot complete, at a state of its POST; at most one graceful request, to a booted OS,
// which acts on it whatever it was set to answer since; and at most one hold for a BIOS, of a host not yet started,
// which has no other. A computer that is halted has none.
func (m *Core) steady(vals map[statekey.Key]Value, ends map[string]string, sched []pending) bool {
	seen := map[pending]bool{}
	waits := map[string]bool{}
	for _, p := range sched {
		if p.Event == evAsk {
			waits[p.Target] = true
		}
	}
	halted := func(computer string) bool { _, ok := vals[statekey.Region(computer, statekey.Halted)]; return ok }
	for _, p := range sched {
		h, hosted := m.hosts[p.Target]
		_, busy := ends[p.Target]
		if !hosted || busy || vals[statekey.Region(p.Target, statekey.PowerRegion)].Text != statekey.PowerOn ||
			waits[p.Target] && p.Event != evAsk || halted(p.Target) {
			return false
		}
		boot, hasBoot := vals[statekey.Region(p.Target, statekey.BootProgress)]
		class := pending{Target: p.Target, Event: evShutdown}
		switch p.Event {
		case evAsk:
			class.Event = evAsk
			if hasBoot && boot.Text != statekey.BootNone {
				return false
			}
		case evProgress:
			class.Event = evProgress
			if !slices.ContainsFunc(h.Post, func(s Step) bool { return s.State == boot.Text }) {
				return false
			}
		default:
			if len(h.Post) > 0 && boot.Text != h.Complete {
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
		boot := vals[statekey.Region(id, statekey.BootProgress)].Text
		hung, isHung := vals[statekey.Faulted(id, statekey.FaultPostHang)]
		walking := len(h.Post) > 0 && !busy && !waits[id] && !halted(id) &&
			vals[statekey.Region(id, statekey.PowerRegion)].Text == statekey.PowerOn &&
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
