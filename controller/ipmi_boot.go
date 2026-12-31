// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"cmp"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/ipmi"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/controller/ipmitable"
	"github.com/sineferro/tyto/machine"
)

// BootStore is how IPMI's boot flags stand to the boot override that Redfish shows. The zero one is that override.
type BootStore struct {
	// Split says that each surface has a store of its own. A boot takes one of them, Redfish's where Redfish is set. That one
	// is the machine's, and the controller holds the other.
	Split, Redfish bool
	// Unserved has a bit for each parameter of the boot options that the controller does not support.
	Unserved uint8
	// Lasting says that the controller never clears the valid bit of flags that no Chassis Control follows.
	Lasting bool
}

// ErrBootStore is a split BootStore of a controller that writes no boot override.
var ErrBootStore = errors.New("controller: /ipmi/boot states two stores, where the controller writes no boot override")

// bootWait is how long boot flags stay valid where no boot begins.
const bootWait = time.Minute

// The places of a system's boot override.
const (
	overrideEnabled = "/Boot/BootSourceOverrideEnabled"
	overrideTarget  = "/Boot/BootSourceOverrideTarget"
	overrideMode    = "/Boot/BootSourceOverrideMode"
	overrideNext    = "/Boot/BootNext"
)

// bootDevices are the device selectors of boot flags that DMTF has a word for, with that word. A selector of two words is
// set as the first that the controller takes. Those left out, as the disk in safe mode (3) and the media that the controller
// redirects (7, 8, 9 and 11), leave the target as it was, which valid flags of one then arm. A target that is none of these
// reads as no device, with the valid bit as the override has it.
var bootDevices = []struct {
	selector uint8
	target   string
}{{0, overrideNone}, {1, "Pxe"}, {2, "Hdd"}, {4, "Diags"}, {5, "Cd"}, {6, "BiosSetup"}, {15, "Usb"}, {15, "Floppy"}}

// The words of an override's enablement and mode, and that of no target. Flags that are not valid are Disabled, those that
// persist Continuous and others Once; and those with the EFI bit are of UEFI.
const (
	overrideDisabled = "Disabled"
	overrideOnce     = "Once"
	overrideAlways   = "Continuous"
	modeUEFI         = "UEFI"
	modeLegacy       = "Legacy"
	overrideNone     = "None"
)

// BootAsked is the boot request that flags ask of computer, as a host's BIOS takes it: none where the flags are not valid, or
// name a device that DMTF has no word for.
func BootAsked(computer string, f ipmitable.BootFlags) machine.Boot {
	if !f.Valid {
		return machine.Boot{Computer: computer}
	}
	mode := modeLegacy
	if f.EFI {
		mode = modeUEFI
	}
	for _, d := range bootDevices {
		if d.selector == f.Device {
			return machine.Boot{Computer: computer, Target: d.target, Mode: mode, Continuous: f.Persistent}
		}
	}
	return machine.Boot{Computer: computer}
}

// bootOptions is what the controller holds for IPMI of the boot options, guarded by Sim.wmu.
type bootOptions struct {
	system string // the system whose override the flags are, "" where the controller writes none
	// held is the working state of the options but for Flags, and resets the computer's as it was set.
	held   ipmitable.BootOptions
	resets string
	more   []bootMore
	aside  *AsideBoot // the store that no boot takes, nil for an empty one
	// count is of the flags while they are the ones that IPMI set, else nil, and timer ends its countdown. It is replaced, never
	// changed in place, so that a timer that fires late finds another.
	count *BootCount
	timer clock.Timer
}

// bootMore is what else a Set of the flags asked for, which holds while the override is of the words that it asked for. A
// desync may lose or put off the write of those, so that of the override as it was is held beside it.
type bootMore struct {
	ipmitable.BootMore
	of AsideBoot
}

// BootCount is the countdown of flags that IPMI set, which ends with them no longer valid unless the computer begins a boot
// meanwhile.
type BootCount struct {
	Until time.Time // zero where nothing counts down to the end of the flags
	// Off and Resets are whether the computer was off as the flags were set, and its resets then.
	Off    bool
	Resets string
}

// AsideBoot is the boot store that no boot takes, its values in the machine's words.
type AsideBoot struct{ Enabled, Target, Mode, Next string }

// newBootOptions finds the system whose override the flags are, after the chassis and the writes are set.
func (s *Sim) newBootOptions() error {
	if s.writeRules != nil && s.writeRules.Behaviour != nil && s.ipmi.chassis.Computer != "" {
		for _, system := range slices.Sorted(maps.Keys(s.writeRules.Systems)) {
			if s.writeRules.Systems[system] == s.ipmi.chassis.Computer &&
				s.writeRules.Properties[Place{system, overrideEnabled}].Class == WriteBound {
				s.ipmi.boot.system = system
				break
			}
		}
	}
	if s.ipmi.chassis.Boot.Split && s.ipmi.boot.system == "" {
		return ErrBootStore
	}
	return nil
}

// bootServed has a bit for each boot option that the controller supports.
func (s *Sim) bootServed() uint8 {
	if s.ipmi.boot.system == "" {
		return 0
	}
	const all = 1<<ipmi.BootProgress | 1<<ipmi.BootClearing | 1<<ipmi.BootAcknowledge | 1<<ipmi.BootFlagsOption
	return all &^ s.ipmi.chassis.Boot.Unserved
}

// BootFlags says whether the controller has boot flags for IPMI.
func (s *Sim) BootFlags() bool { return s.ipmi.boot.system != "" }

// overBoot is a machine whose boot request is the store held aside.
type overBoot struct {
	machine.Instant
	computer string
	aside    AsideBoot
}

func (o overBoot) Value(k statekey.Key) (machine.Value, bool) {
	for item, text := range map[string]string{statekey.BootEnabled: o.aside.Enabled, statekey.BootTarget: o.aside.Target,
		statekey.BootMode: o.aside.Mode, statekey.BootNext: o.aside.Next, statekey.BootConsumed: ""} {
		if k == statekey.Region(o.computer, item) {
			return machine.Value{Text: text, Validity: machine.Valid}, text != ""
		}
	}
	return o.Instant.Value(k)
}

// storeOf is view as the surface has the override of the system at path: with the store held aside, where that is its own.
func (s *Sim) storeOf(path string, view View, overIPMI bool) machine.Instant {
	if !s.asideOf(path, overIPMI) {
		return view.Machine
	}
	return overBoot{view.Machine, s.ipmi.chassis.Computer, s.marksAt(view).boot.asideNow()}
}

// asideOf says whether the surface's store of the override at path, a system or its settings resource, is the one that no boot
// takes.
func (s *Sim) asideOf(path string, overIPMI bool) bool {
	b := s.ipmi.chassis.Boot
	if s.writeRules != nil {
		path = cmp.Or(s.writeRules.BootSettings[path], path)
	}
	return b.Split && path == s.ipmi.boot.system && b.Redfish == overIPMI
}

// asideNow is the store that no boot takes, as it is.
func (b bootOptions) asideNow() AsideBoot { return *cmp.Or(b.aside, &AsideBoot{}) }

// flagWords are the words of the override that the flags are, as view has them.
func (s *Sim) flagWords(view View) AsideBoot {
	return s.wordsIn(s.storeOf(s.ipmi.boot.system, view, true))
}

// wordsIn are the words of the override in a store, none of which are there once a boot took it.
func (s *Sim) wordsIn(store machine.Instant) AsideBoot {
	text := func(item string) string {
		v, _ := store.Value(statekey.Region(s.ipmi.chassis.Computer, item))
		return v.Text
	}
	return AsideBoot{text(statekey.BootEnabled), text(statekey.BootTarget), text(statekey.BootMode), text(statekey.BootNext)}
}

// asked holds more as what a write of b to the override of the flags asks for too.
func (s *Sim) asked(b machine.Boot, more ipmitable.BootMore) {
	now, want := s.flagWords(Live(s.m.View())), *asideOfBoot(b)
	s.wmu.Lock()
	defer s.wmu.Unlock()
	s.ipmi.boot.more = append(slices.DeleteFunc(s.ipmi.boot.more, func(m bootMore) bool { return m.of == want || m.of != now }),
		bootMore{more, want})
}

// moreOf is what else was asked for with an override of the words given.
func (b *bootOptions) moreOf(words AsideBoot) ipmitable.BootMore {
	if i := slices.IndexFunc(b.more, func(m bootMore) bool { return m.of == words }); i >= 0 {
		return b.more[i].BootMore
	}
	return ipmitable.BootMore{}
}

// enactProps has the machine carry out a write of the bound properties props at path, or the controller the part of it that
// is of the store held aside, and gives the answer to it. An override that Redfish wrote is no longer the flags that IPMI
// set, so that nothing counts down to its end, nor is there more that it asks for.
func (s *Sim) enactProps(path string, props []Property, snap machine.Instant, overIPMI bool) machine.Result {
	if s.writeRules.Behaviour == nil {
		return machine.Result{Outcome: machine.Refused}
	}
	return s.enact(path, s.writeRules.Behaviour.Act(path, props, s.storeOf(path, Live(snap), overIPMI)), overIPMI)
}

// enact is enactProps of the act that the write asks for, or of the acts done together, one of which may be a Boot.
func (s *Sim) enact(path string, act machine.Act, overIPMI bool) machine.Result {
	r := machine.Result{Outcome: machine.Applied}
	if act == nil {
		return machine.Result{Outcome: machine.Refused}
	}
	acts := []machine.Act{act}
	if all, ok := act.(machine.Together); ok {
		acts = all.Acts
	}
	var b machine.Boot
	at := slices.IndexFunc(acts, func(a machine.Act) (ok bool) { b, ok = a.(machine.Boot); return ok })
	boots := at >= 0
	aside := boots && s.asideOf(path, overIPMI)
	if aside {
		acts = slices.Delete(acts, at, at+1)
		if b.Order != nil {
			acts = append(acts, machine.BootOrder{Computer: b.Computer, Entries: b.Order})
		}
	}
	if len(acts) > 0 {
		if r = s.actFor(machine.All(acts...)); r.Outcome != machine.Applied {
			return r
		}
	}
	if aside {
		s.wmu.Lock()
		s.ipmi.boot.aside = asideOfBoot(b)
		s.wmu.Unlock()
	}
	if boots && !overIPMI && !s.ipmi.chassis.Boot.Split {
		s.wmu.Lock()
		s.ipmi.boot.stop()
		s.wmu.Unlock()
		s.asked(b, ipmitable.BootMore{})
	}
	return r
}

func asideOfBoot(b machine.Boot) *AsideBoot {
	enabled := statekey.Once
	switch {
	case b.Disabled:
		enabled = statekey.Disabled
	case b.Continuous:
		enabled = statekey.Continuous
	}
	return &AsideBoot{Enabled: enabled, Target: b.Target, Mode: b.Mode, Next: b.Next}
}

// flags are the boot flags as view has them.
func (s *Sim) flags(view View) ipmitable.BootFlags {
	system := s.ipmi.boot.system
	res, _ := s.src.Captured(system)
	held := capturedFor(res.Body, []Property{{Pointer: overrideEnabled}, {Pointer: overrideTarget}, {Pointer: overrideMode}})
	said := map[string]json.RawMessage{overrideEnabled: held[0].value, overrideTarget: held[1].value,
		overrideMode: held[2].value}
	for _, p := range s.writeRules.Behaviour.Shown(system, nil, s.storeOf(system, view, true)) {
		said[p.Pointer] = p.Value
	}
	text := func(pointer string) (out string) {
		_ = json.Unmarshal(said[pointer], &out)
		return out
	}
	enabled, target := text(overrideEnabled), text(overrideTarget)
	f := ipmitable.BootFlags{Valid: enabled == overrideOnce || enabled == overrideAlways, Persistent: enabled == overrideAlways,
		EFI: text(overrideMode) == modeUEFI}
	for _, d := range bootDevices {
		if d.target == target {
			f.Device = d.selector
		}
	}
	return f
}

// BootOptions are the boot options.
func (i IPMITable) BootOptions() ipmitable.BootOptions {
	s, view := i.s, i.view()
	served := s.bootServed()
	if served == 0 {
		return ipmitable.BootOptions{}
	}
	flags, words := s.flags(view), s.flagWords(view)
	held := s.marksAt(view)
	out := held.boot.working(held.chassis.resets(view.Machine))
	flags.More = held.boot.moreOf(words)
	out.Served, out.Flags = served, flags
	return out
}

// working is the working state of the options, where the computer's resets are as given: any since it was set has ended the
// setting of options.
func (b *bootOptions) working(resets string) ipmitable.BootOptions {
	out := b.held
	out.InProgress = out.InProgress && b.resets == resets
	return out
}

// SetBootOption changes a boot option. The flags are a write of the override, which passes what a PATCH of it does, and is
// refused with ipmitable.ErrField where the override does not take them. Those that are not valid disable it, and leave the
// rest of it as it was where it does not take theirs.
func (i IPMITable) SetBootOption(c ipmitable.BootChange) error {
	return i.writeIdle(false, func() error {
		s := i.s
		snap := s.m.View()
		if c.Value != nil && c.Parameter == ipmi.BootFlagsOption {
			if err := s.setFlags(c.Value.Flags, snap); err != nil {
				return err
			}
		}
		s.wmu.Lock()
		defer s.wmu.Unlock()
		b := &s.ipmi.boot
		resets := s.ipmi.chassis.resets(snap)
		b.held, b.resets = b.working(resets), resets
		if v := c.Value; v != nil {
			switch c.Parameter {
			case ipmi.BootProgress:
				if b.held.InProgress && v.InProgress {
					return ipmitable.ErrInProgress
				}
				b.held.InProgress = v.InProgress
			case ipmi.BootClearing:
				b.held.Clearing = v.Clearing
				switch {
				case v.Clearing&ipmitable.KeepsUncontrolled != 0:
					b.halt()
				case b.count != nil && b.count.Until.IsZero():
					s.countFor(bootWait)
				}
			case ipmi.BootAcknowledge:
				b.held.Acknowledged = b.held.Acknowledged&^c.Mask | v.Acknowledged&c.Mask
			}
		}
		b.held.Invalid &^= 1 << c.Parameter
		if c.Invalid {
			b.held.Invalid |= 1 << c.Parameter
		}
		return nil
	})
}

// setFlags writes the flags as the override that they say, as of snap, and begins their countdown. It holds the writer turn.
func (s *Sim) setFlags(f ipmitable.BootFlags, snap machine.Instant) error {
	written := s.override(f, snap)
	if written == nil {
		if f.Valid {
			return ipmitable.ErrField
		}
		written = []Property{prop(overrideEnabled, overrideDisabled)}
	}
	system := s.ipmi.boot.system
	act := s.writeRules.Behaviour.Act(system, written, s.storeOf(system, Live(snap), true))
	if s.enact(system, act, true).Outcome != machine.Applied {
		return ipmitable.ErrState
	}
	if b, boots := act.(machine.Boot); boots {
		s.asked(b, f.More)
	}
	s.wmu.Lock()
	defer s.wmu.Unlock()
	b := &s.ipmi.boot
	b.stop()
	if f.Valid && !s.ipmi.chassis.Boot.Lasting {
		b.count = &BootCount{Off: s.ipmi.chassis.power(snap) == statekey.PowerOff, Resets: s.ipmi.chassis.resets(snap)}
		if b.held.Clearing&ipmitable.KeepsUncontrolled == 0 {
			s.countFor(bootWait)
		}
	}
	return nil
}

// override is the write that flags are, nil where the controller takes none that says them. Their EFI bit says nothing to
// an override that takes one mode alone. A device that DMTF has no word for leaves the target out of it.
func (s *Sim) override(f ipmitable.BootFlags, snap machine.Instant) []Property {
	enabled, modes := overrideOnce, []string{modeLegacy, modeUEFI}
	switch {
	case !f.Valid:
		enabled = overrideDisabled
	case f.Persistent:
		enabled = overrideAlways
	}
	if f.EFI {
		slices.Reverse(modes)
	}
	var targets [][]Property
	for _, d := range bootDevices {
		if d.selector == f.Device {
			targets = append(targets, []Property{prop(overrideTarget, d.target)})
		}
	}
	if targets == nil {
		targets = [][]Property{nil}
	}
	for _, mode := range modes {
		for _, target := range targets {
			props := append([]Property{prop(overrideEnabled, enabled), prop(overrideMode, mode)}, target...)
			if s.overrides(props, snap) {
				return props
			}
		}
	}
	return nil
}

// overrides says whether the override takes each of props, as a PATCH of them would.
func (s *Sim) overrides(props []Property, snap machine.Instant) bool {
	system := s.ipmi.boot.system
	res, _ := s.src.Captured(system)
	held := capturedFor(res.Body, props)
	for i, p := range props {
		if s.writeRefusal(Place{system, p.Pointer}, p, held[i], WriteBound, false, snap) != nil {
			return false
		}
	}
	return true
}

// prop is the write of a text at pointer.
func prop(pointer, text string) Property {
	b, _ := json.Marshal(text)
	return Property{Pointer: pointer, Value: b}
}

// countFor has the countdown of the flags that IPMI set end once d has passed. It requires wmu held, and a d over zero.
func (s *Sim) countFor(d time.Duration) {
	b := &s.ipmi.boot
	b.halt()
	count := b.count
	count.Until = s.clk.Now().Add(d)
	b.timer = s.clk.AfterFuncAt(count.Until, func() { s.counted(count) })
}

// countAgain begins the countdown again, if one goes on, as each Chassis Control that the machine takes has it.
func (s *Sim) countAgain() {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	if c := s.ipmi.boot.count; c != nil && !c.Until.IsZero() {
		s.countFor(bootWait)
	}
}

// halt ends the countdown, if there is one, with the flags as they are. It requires wmu held.
func (b *bootOptions) halt() {
	if b.timer != nil {
		b.timer.Stop()
		b.timer = nil
	}
	if b.count != nil {
		b.count = &BootCount{Off: b.count.Off, Resets: b.count.Resets}
	}
}

// stop has the flags no longer be what IPMI set, so that a timer of theirs ends nothing. It requires wmu held.
func (b *bootOptions) stop() { b.count = nil }

// counting is the countdown now, as IPMI's flags have it.
func (s *Sim) counting() *BootCount {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	return s.ipmi.boot.count
}

// counted ends count as its time comes, in the turn of a write, unless a write that had the turn before it ended count. A
// controller whose image is dark ends it as it boots again.
func (s *Sim) counted(count *BootCount) {
	defer s.operate()()
	if s.counting() == count && !s.crashed.Load() && !s.Down() {
		s.invalidate(count)
	}
}

// invalidate ends count, and clears the valid bit of its flags unless the computer has begun a boot since they were set, which
// then takes them. It holds the writer turn.
func (s *Sim) invalidate(count *BootCount) {
	if count == nil {
		return
	}
	snap := s.m.View()
	if s.ipmi.chassis.power(snap) != statekey.PowerOff && (count.Off || count.Resets != s.ipmi.chassis.resets(snap)) {
		s.wmu.Lock()
		defer s.wmu.Unlock()
		s.ipmi.boot.halt()
		return
	}
	s.lapse(snap)
}

// lapse clears the valid bit of the flags that IPMI set, as the controller's own act. It holds the writer turn.
func (s *Sim) lapse(snap machine.Instant) {
	system := s.ipmi.boot.system
	b, _ := s.writeRules.Behaviour.Act(system, []Property{prop(overrideEnabled, overrideDisabled)},
		s.storeOf(system, Live(snap), true)).(machine.Boot)
	b.Lapses = true
	s.enact(system, b, true)
	s.wmu.Lock()
	defer s.wmu.Unlock()
	s.ipmi.boot.stop()
}

// disarm takes away the override of each system that the controller writes one of, as its factory default does, whoever set
// it. It leaves what a boot that takes one does: no target, but where the system keeps it, and the mode as it was. It holds the
// writer turn, and do has the machine carry out what it asks.
func (s *Sim) disarm(do func(machine.Act)) {
	if s.writeRules == nil || s.writeRules.Behaviour == nil {
		return
	}
	for _, system := range slices.Sorted(maps.Keys(s.writeRules.Systems)) {
		if s.writeRules.Properties[Place{system, overrideEnabled}].Class == WriteBound {
			computer, snap := s.writeRules.Systems[system], s.m.View()
			if _, stands := snap.Value(statekey.Region(computer, statekey.BootEnabled)); stands {
				mode, _ := snap.Value(statekey.Region(computer, statekey.BootMode))
				target := overrideNone
				if s.writeRules.BootTargetStays {
					held, _ := snap.Value(statekey.Region(computer, statekey.BootTarget))
					target = held.Text
				}
				do(machine.Boot{Computer: computer, Target: target, Mode: mode.Text, Disabled: true, Lapses: true})
			}
		}
	}
	s.wmu.Lock()
	defer s.wmu.Unlock()
	s.ipmi.boot.stop()
	s.ipmi.boot.more = nil // as flags that asked for more may have had the very words that are left
}

// LosePower ends the flags that IPMI set, whatever boot has begun, as the controller is about to lose its power, which takes
// them. It is for the holder of a Hold, before the act that cuts the power.
func (s *Sim) LosePower() {
	if s.counting() != nil {
		s.lapse(s.m.View())
	}
}

// BootKept is what a controller's durable state holds of the boot options.
type BootKept struct {
	// Aside is the store that no boot takes, nil for an empty one, and OfIPMI says that it is IPMI's.
	Aside  *AsideBoot
	OfIPMI bool
	Count  *BootCount
	// More is what else the flags ask for, and Held the options but for Served and Flags. A crash loses the verbosity and Held.
	More ipmitable.BootMore
	Held ipmitable.BootOptions
}

// kept is what a durable state keeps of the options, more and held of them as given, nil for nothing. It requires Sim.wmu held.
func (b *bootOptions) kept(store BootStore, more ipmitable.BootMore, held ipmitable.BootOptions) *BootKept {
	k := &BootKept{OfIPMI: b.aside != nil && store.Redfish, More: more, Held: held}
	if b.aside == nil && b.count == nil && *k == (BootKept{}) {
		return nil
	}
	if b.aside != nil {
		k.Aside = new(*b.aside)
	}
	if b.count != nil {
		k.Count = new(*b.count)
	}
	return k
}

// fit is k with only what a move to this controller leaves, neither the verbosity nor what is Held, and of that what it can
// take: the store of one surface is none of the other's, nor of an override that
// refuses a word of it, and flags that it never clears have no countdown.
func (s *Sim) fit(k *BootKept) *BootKept {
	if k == nil {
		return nil
	}
	out := *k
	out.Held, out.More = ipmitable.BootOptions{}, ipmitable.BootMore{ClearCMOS: k.More.ClearCMOS && s.BootFlags()}
	if !s.takesAside(k) {
		out.Aside, out.OfIPMI = nil, false
	}
	// The countdown and the clear are of the flags, which stay behind with a store that this controller does not have IPMI's in.
	if out.OfIPMI != k.OfIPMI || k.OfIPMI != s.asideOf(s.ipmi.boot.system, true) {
		out.Count, out.More = nil, ipmitable.BootMore{}
	}
	if !s.counts() {
		out.Count = nil
	}
	return &out
}

func (s *Sim) counts() bool { return s.ipmi.boot.system != "" && !s.ipmi.chassis.Boot.Lasting }

// keeps says whether the controller could have saved k, at saved.
func (s *Sim) keeps(k *BootKept, saved time.Time) bool {
	if k == nil {
		return true
	}
	if k.More != (ipmitable.BootMore{}) && !s.BootFlags() || k.More.Verbosity > 2 || !k.Held.Within(s.bootServed()) {
		return false
	}
	if c := k.Count; c != nil && (!s.counts() || c.Until.Sub(saved) > bootWait) {
		return false
	}
	return s.takesAside(k)
}

// takesAside says whether the store that k holds aside, if any, is one that a write through this controller makes.
func (s *Sim) takesAside(k *BootKept) bool {
	if k.Aside == nil {
		return !k.OfIPMI
	}
	enabled := statekey.Rendered(statekey.Region(s.ipmi.chassis.Computer, statekey.BootEnabled), k.Aside.Enabled)
	if !s.ipmi.chassis.Boot.Split || s.ipmi.chassis.Boot.Redfish != k.OfIPMI || enabled == k.Aside.Enabled {
		return false
	}
	props := []Property{prop(overrideEnabled, enabled)}
	for pointer, text := range map[string]string{overrideTarget: k.Aside.Target, overrideMode: k.Aside.Mode,
		overrideNext: k.Aside.Next} {
		if text != "" {
			props = append(props, prop(pointer, text))
		}
	}
	return s.overrides(props, s.m.View())
}

// restoreBoot puts back what k holds, the countdown with what it had left at saved. It requires Sim.wmu held.
func (s *Sim) restoreBoot(k *BootKept, left time.Duration) {
	b := &s.ipmi.boot
	b.stop()
	b.held, b.aside, b.more = ipmitable.BootOptions{}, nil, nil
	if k == nil {
		return
	}
	b.held, b.resets, b.aside = k.Held, s.ipmi.chassis.resets(s.m.View()), k.Aside
	if k.More != (ipmitable.BootMore{}) {
		store := s.m.View()
		if s.asideOf(b.system, true) {
			store = overBoot{store, s.ipmi.chassis.Computer, b.asideNow()}
		}
		b.more = []bootMore{{k.More, s.wordsIn(store)}}
	}
	if k.Count != nil {
		b.count = new(*k.Count)
		if !k.Count.Until.IsZero() {
			s.countFor(max(left, 1))
		}
	}
}
