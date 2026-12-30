// SPDX-License-Identifier: BSD-3-Clause

// Package belief is what a controller holds of its machine when it is out of step with it: the machine for one
// controller, with a hook beside it that drops or defers the effects the controller's rules name, lands a deferred one
// at its event, and shows the controller the value that was asked where a rule says so.
package belief

import (
	"errors"
	"maps"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/internal/arm"
	"github.com/sineferro/tyto/internal/draw"
	"github.com/sineferro/tyto/machine"
)

// The refusals of the wrapper, in fixed words.
var (
	ErrConfig = errors.New("belief: not rules the wrapper can run")
	ErrRule   = errors.New("belief: the controller's rules hold no such effect")
	ErrArm    = errors.New("belief: not an entry the wrapper can arm")
	ErrFull   = errors.New("belief: too many entries armed")
	ErrNoID   = errors.New("belief: no such armed entry")
	ErrState  = errors.New("belief: not a state the wrapper could have saved")
)

// Config is what a wrapper is built from.
type Config struct {
	ID       string // the controller's id, as the machine knows it
	Computer string // the computer the controller powers; "" for none
	Effects  []platform.DesyncEffect
	Seed     []byte // the node's seed, which every pattern draws from
	Clock    clock.Clock
	// Next gives the next id of an armed or deferred entry, unique across the node.
	Next func() int
}

// Arm is an entry the operator arms: Effect desyncs the next Count attempts, 0 for no limit, from After and for For
// on the node clock, 0 leaving the window open.
type Arm struct {
	Effect     string
	Count      int
	After, For time.Duration
}

// The bounds on what a wrapper holds: armed entries, effects deferred and not yet landed, landings refused that it
// keeps, and differences listed.
const (
	maxArmed    = 64
	maxDeferred = 16
	maxRefused  = 16
	maxDiffers  = 256
)

// Machine is the machine as one controller believes it, and the hook that keeps that belief beside the machine. It
// holds nothing of the machine's own: a restart of the controller built over it loses none of what it holds.
type Machine struct {
	m        machine.Machine
	id       string
	computer string
	rules    map[string]platform.DesyncEffect
	seed     []byte
	clk      clock.Clock
	next     func() int

	mu sync.Mutex
	held
	// cleared counts the clears of the history, so that a command asked of before one adds nothing to it after.
	cleared int
	// shown is what readers see of held: the machine's writer changes held in the middle of a step, and shows it once
	// readers see the machine as the step left it. dirty says held has changed since.
	shown shown
	dirty bool
	// told counts the controller's commands Took was told of, apart from the landings.
	told int
	// landing is the id of the deferred effect the machine is landing, 0 for none; only the machine's writer reads it.
	landing int
}

// shown is what a report and the controller's view read of what a wrapper holds; nothing in it changes once shown.
type shown struct {
	deferred []*pending
	overlay  map[statekey.Key]row
	dropped  int
	overflow int
	refused  []Refusal
}

// held is everything a wrapper holds apart from the machine, which a snapshot keeps.
type held struct {
	armed    []*entry
	deferred []*pending
	overlay  map[statekey.Key]*row
	attempts map[string]int // by effect with a pattern, how many the controller has made
	dropped  int
	overflow int
	refused  []Refusal
}

// entry is one armed rule.
type entry struct {
	id     int
	effect string
	arm.Entry
}

// pending is an effect the controller accepted and has yet to do, and every key it sets. The machine did all that the
// controller asked before it once told has reached after: no act of the same command until then supersedes it or lands it.
type pending struct {
	id      int
	effect  string
	until   string
	at      time.Time
	act     machine.Act
	targets []statekey.Key
	after   int
}

// row is a value the controller believes of a key the machine holds otherwise; entry is the deferred effect that will
// make it true, 0 for none, and after is as a pending effect's.
type row struct {
	value machine.Value
	gone  bool
	cause Cause
	entry int
	after int
}

// New is the controller cfg names over m. It runs beside m once m is given it as the controller's hook.
func New(m machine.Machine, cfg Config) (*Machine, error) {
	if m == nil || cfg.ID == "" || cfg.Clock == nil || cfg.Next == nil || len(cfg.Effects) == 0 || len(cfg.Seed) == 0 {
		return nil, ErrConfig
	}
	b := &Machine{m: m, id: cfg.ID, computer: cfg.Computer, rules: map[string]platform.DesyncEffect{}, clk: cfg.Clock,
		next: cfg.Next, seed: slices.Clone(cfg.Seed), held: empty(), shown: shown{overlay: map[statekey.Key]row{}}}
	for _, e := range cfg.Effects {
		if _, twice := b.rules[e.Effect]; twice {
			return nil, ErrConfig
		}
		b.rules[e.Effect] = e
	}
	return b, nil
}

func empty() held { return held{overlay: map[statekey.Key]*row{}, attempts: map[string]int{}} }

// effectOf is the word of an act that a rule may name; none for an act that is not one a controller can desync, such
// as its own reset or the lapse of a boot request.
func effectOf(a machine.Act) string {
	switch a := a.(type) {
	case machine.Power:
		switch a.Op {
		case machine.On:
			return "power-on"
		case machine.Off, machine.Shutdown:
			return "power-off"
		case machine.Restart:
			return "power-cycle"
		}
	case machine.Reset:
		if a.Class != machine.ControllerReset {
			return "power-cycle"
		}
	case machine.Boot:
		if !a.Lapses {
			return "boot-override"
		}
	case machine.BootOrder:
		return "boot-order"
	case machine.Stage:
		return "settings"
	case machine.Media:
		return "media"
	case machine.WriteSlot:
		return "firmware-write"
	case machine.Choose, machine.ChooseAll:
		return "choice"
	}
	return ""
}

func (b *Machine) source() machine.Source { return machine.Source{Kind: machine.Controller, ID: b.id} }

// Do is the machine's: what the controller asks is desynced beside the machine, as the machine takes it.
func (b *Machine) Do(c machine.Command) machine.Result { return b.m.Do(c) }

// desync is one act that a rule desyncs, as Take answers it: nothing of it is held until the machine takes the command.
type desync struct {
	rule    platform.DesyncEffect
	cause   Cause
	act     machine.Act
	changes []machine.Change
	targets []statekey.Key
	before  int // the acts of its command that the machine does ahead of it
}

// Take follows machine.Hook: an effect a live rule desyncs is answered as applied, and dropped, or kept until its event.
// Each act is judged as if those before it had been held already.
func (b *Machine) Take(asked []machine.Asked, at time.Time) (declined []int, commit func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []desync
	tried, spent := map[string]int{}, map[*entry]int{}
	deferred, dropped, overflow, cleared := 0, 0, 0, b.cleared
	for i, a := range asked {
		effect := effectOf(a.Act)
		rule, ruled := b.rules[effect]
		if !ruled {
			continue
		}
		n := b.attempts[effect] + tried[effect]
		if rule.Pattern != nil {
			tried[effect]++
		}
		cause := Cause{Effect: effect, Outcome: rule.Outcome, At: at}
		armed := b.live(effect, at, spent)
		switch {
		case armed != nil:
			cause.By, cause.ID = "act", armed.id
		case b.patterned(rule, n):
			cause.By = "pattern"
		default:
			continue
		}
		if rule.Outcome == platform.DesyncDeferred {
			if len(b.deferred)+deferred >= maxDeferred {
				overflow++
				continue
			}
			deferred++
		} else {
			dropped++
		}
		if armed != nil {
			spent[armed]++
		}
		out = append(out, desync{rule, cause, a.Act, a.Changes, slices.Clone(a.Targets), i - len(declined)})
		declined = append(declined, i)
	}
	return declined, func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.dirty = true
		if b.cleared == cleared {
			for effect, n := range tried {
				b.attempts[effect] += n
			}
			b.dropped += dropped
			b.overflow += overflow
		}
		for e, n := range spent {
			e.Applied += n
		}
		for _, d := range out {
			b.hold(d)
		}
	}
}

// hold drops or defers what d is of, and has the controller believe it where its rule reports what was asked.
func (b *Machine) hold(d desync) {
	id, after := 0, b.told+d.before
	if d.rule.Outcome == platform.DesyncDeferred {
		id = b.next()
		b.deferred = append(b.deferred, &pending{id: id, effect: d.rule.Effect, until: d.rule.Until, at: d.cause.At, act: d.act,
			targets: d.targets, after: after})
	}
	if d.rule.Reports == platform.ReportsAsked {
		for _, ch := range d.changes {
			b.overlay[ch.Key] = &row{value: ch.Value, gone: ch.Gone, cause: d.cause, entry: id, after: after}
		}
	}
}

// Took follows machine.Hook. A write of the controller's that the machine took supersedes every deferred effect asked
// for before it to a key it set, and what the controller believed of each such key; a belief the machine has come to hold
// is no longer one. Then each deferred effect whose event c is lands, in the order the controller accepted them.
func (b *Machine) Took(c machine.Command, at time.Time, targets []statekey.Key, truth machine.Instant,
	apply func(machine.Command) machine.Result) {
	b.mu.Lock()
	b.dirty = true
	own := c.From == b.source()
	asked := own && b.landing == 0
	if own {
		b.deferred = slices.DeleteFunc(b.deferred, func(d *pending) bool {
			return d.after <= b.told && (b.landing == 0 || d.id < b.landing) && overlaps(d.targets, targets)
		})
	}
	for _, k := range targets {
		r, ok := b.overlay[k]
		if !ok || r.after > b.told || b.pending(r.entry) {
			continue
		}
		if v, has := truth.Value(k); own || r.gone != has && (r.gone || v == r.value) {
			delete(b.overlay, k)
		}
	}
	var due []*pending
	b.deferred = slices.DeleteFunc(b.deferred, func(d *pending) bool {
		if d.after <= b.told && b.hits(d.until, c, targets) {
			due = append(due, d)
			return true
		}
		return false
	})
	b.mu.Unlock()
	for _, d := range due {
		b.landing = d.id
		r := apply(machine.Command{From: b.source(), Act: d.act})
		b.landing = 0
		if r.Outcome != machine.Applied {
			b.mu.Lock()
			b.refused = append(b.refused, Refusal{ID: d.id, Effect: d.effect, Outcome: string(r.Outcome), At: at})
			b.refused = b.refused[max(0, len(b.refused)-maxRefused):]
			b.mu.Unlock()
		}
	}
	if asked {
		b.mu.Lock()
		b.told++
		b.mu.Unlock()
	}
}

// Shown follows machine.Hook.
func (b *Machine) Shown() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.dirty {
		return
	}
	b.dirty = false
	b.shown = b.asShown()
}

// asShown is a copy of what h holds, as readers see it.
func (h *held) asShown() shown {
	overlay := make(map[statekey.Key]row, len(h.overlay))
	for k, r := range h.overlay {
		overlay[k] = *r
	}
	return shown{slices.Clone(h.deferred), overlay, h.dropped, h.overflow, slices.Clone(h.refused)}
}

// showHistory shows the history held, apart from the rest of what is held: a clear shows it at once, in the middle of
// a step as well, where the rest waits for the step.
func (b *Machine) showHistory() {
	b.shown.dropped, b.shown.overflow, b.shown.refused = b.dropped, b.overflow, slices.Clone(b.refused)
}

// pending says whether id is a deferred effect still to land.
func (b *Machine) pending(id int) bool {
	return id != 0 && slices.ContainsFunc(b.deferred, func(d *pending) bool { return d.id == id })
}

func overlaps(a, b []statekey.Key) bool {
	return slices.ContainsFunc(a, func(k statekey.Key) bool { return slices.Contains(b, k) })
}

// live is the first armed entry for effect that applies at now and has attempts left, less those spent.
func (b *Machine) live(effect string, now time.Time, spent map[*entry]int) *entry {
	for _, e := range b.armed {
		left := e.Entry
		left.Applied += spent[e]
		if e.effect == effect && left.Live(now) {
			return e
		}
	}
	return nil
}

// patterned says whether the rule's pattern desyncs the controller's n-th attempt, counting from 0.
func (b *Machine) patterned(r platform.DesyncEffect, n int) bool {
	p := r.Pattern
	switch {
	case p == nil:
		return false
	case p.Every > 0:
		return n%p.Every == p.Offset
	}
	return draw.Unit(b.seed, "desync", b.id, r.Effect, strconv.Itoa(n)) < p.Probability
}

// hits says whether c is the event named until: of the controller's own computer, of the node's mains, or for
// controller-reset, of the controller. targets are the keys that c set: a feed that comes back sets the unit's power, but where
// another gives AC already.
func (b *Machine) hits(until string, c machine.Command, targets []statekey.Key) bool {
	switch a := c.Act.(type) {
	case machine.Reset:
		switch until {
		case "host-reset":
			return a.Class == machine.HostReset && a.Target == b.computer
		case "dc-cycle":
			return a.Class == machine.DCCycle && a.Target == b.computer
		case "ac-cycle":
			return a.Class == machine.ACCycle
		case "controller-reset":
			return a.Class == machine.ControllerReset && a.Target == b.id
		}
	case machine.Install: // which resets the computer as it begins
		return until == "host-reset" && a.Computer == b.computer
	case machine.Feed:
		return until == "ac-cycle" && a.On && slices.Contains(targets, statekey.UnitPower)
	case machine.Power:
		return until == "power-on" && a.Op == machine.On && a.Computer == b.computer
	}
	return false
}

// View is the machine as the controller believes it: its own, but for the values it believes otherwise. The beliefs are
// read before the truth, so a view never holds a belief the truth beneath it has not caught up with.
func (b *Machine) View() machine.Instant { return b.Beliefs().Over(b.m.View()) }

// Beliefs are the values a controller believes otherwise than the machine, as they stood when they were read.
type Beliefs struct{ overlay map[statekey.Key]row }

// Beliefs are the controller's beliefs now, to lay over a truth read after them.
func (b *Machine) Beliefs() Beliefs {
	b.mu.Lock()
	defer b.mu.Unlock()
	return Beliefs{b.shown.overlay}
}

// Over is truth as a controller holding the beliefs sees it. truth must be read after the beliefs, or a view could hold
// a belief the truth beneath it has not caught up with.
func (h Beliefs) Over(truth machine.Instant) machine.Instant {
	if len(h.overlay) == 0 {
		return truth
	}
	return believed{Instant: truth, held: h.overlay}
}

// Truth is snap without any controller's beliefs over it.
func Truth(snap machine.Instant) machine.Instant {
	if v, ok := snap.(believed); ok {
		return v.Instant
	}
	return snap
}

// believed is an instant with the controller's own beliefs over it.
type believed struct {
	machine.Instant
	held map[statekey.Key]row
}

func (v believed) Value(k statekey.Key) (machine.Value, bool) {
	if r, ok := v.held[k]; ok {
		return r.value, !r.gone
	}
	return v.Instant.Value(k)
}

// Events is the machine's events, which are the truth.
func (b *Machine) Events(after uint64) ([]machine.Batch, <-chan struct{}, bool) {
	return b.m.Events(after)
}

// ClockAt is the machine's, which no belief is of.
func (b *Machine) ClockAt(computer string, at time.Time) time.Duration {
	return b.m.ClockAt(computer, at)
}

// LastChange is the machine's, as Events is.
func (b *Machine) LastChange(key statekey.Key) uint64 { return b.m.LastChange(key) }

// Arm arms an entry and returns its id.
func (b *Machine) Arm(a Arm) (int, error) {
	if _, ok := b.rules[a.Effect]; !ok {
		return 0, ErrRule
	}
	shape := arm.Entry{Count: a.Count, After: a.After, For: a.For, Added: b.clk.Now()}
	if !shape.Valid() {
		return 0, ErrArm
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.armed) >= maxArmed {
		return 0, ErrFull
	}
	e := &entry{id: b.next(), effect: a.Effect, Entry: shape}
	b.armed = append(b.armed, e)
	return e.id, nil
}

// Clear removes the armed entry id.
func (b *Machine) Clear(id int) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.held.Clear(id)
}

// ClearAll removes every armed entry, and the history: the attempts counted, the dropped and overflow counts and the
// refused landings.
func (b *Machine) ClearAll() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.held.ClearAll()
	b.cleared++
	b.showHistory()
}

// Renew has the controller hold nothing apart from the machine and nothing armed, as one that was just put in: what the one
// before it deferred never lands.
func (b *Machine) Renew() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.held = empty()
	b.cleared++
	b.dirty, b.shown = false, b.asShown()
}

// Report is what the controller holds apart from the machine, and where it differs.
type Report struct {
	Controller string     `json:"controller"`
	Armed      []Armed    `json:"armed"`
	Deferred   []Deferred `json:"deferred"`
	Differs    []Differ   `json:"differs"`
	Refused    []Refusal  `json:"refused"`
	Dropped    int        `json:"dropped"`
	Overflow   int        `json:"overflow"`
	Unlisted   int        `json:"unlisted,omitempty"` // the differences past the most listed
}

// Armed is an armed entry.
type Armed struct {
	ID      int     `json:"id"`
	Effect  string  `json:"effect"`
	Count   int     `json:"count,omitempty"`
	Window  *Window `json:"window,omitempty"`
	Applied int     `json:"applied"`
}

// Window is an armed entry's window as Go durations from when it was armed.
type Window = arm.Window

// Deferred is an effect the controller accepted that has not landed yet.
type Deferred struct {
	ID     int       `json:"id"`
	Effect string    `json:"effect"`
	Until  string    `json:"until"`
	At     time.Time `json:"at"`
}

// Refusal is a deferred effect the machine refused when its event came: the machine's outcome, and when.
type Refusal struct {
	ID      int       `json:"id"`
	Effect  string    `json:"effect"`
	Outcome string    `json:"outcome"`
	At      time.Time `json:"at"`
}

// Differ is one key where the controller's belief is not the machine's truth; a nil text is no value, as the truth of
// a key the machine has not held yet is.
type Differ struct {
	Key     string  `json:"key"`
	Truth   *string `json:"truth"`
	Belief  *string `json:"belief"`
	Surface string  `json:"surface"`
	Cause   Cause   `json:"cause"`
}

// Cause is the effect that left the controller out of step, and how it came to apply.
type Cause struct {
	ID      int       `json:"id,omitempty"`
	Effect  string    `json:"effect,omitempty"`
	Outcome string    `json:"outcome,omitempty"`
	By      string    `json:"by"`
	At      time.Time `json:"at"`
}

// Report is the controller's report: what is armed and deferred, the landings refused, and each value it believes
// otherwise than the machine holds it. It changes nothing.
func (b *Machine) Report() Report {
	b.mu.Lock()
	defer b.mu.Unlock()
	return report(b.id, b.armed, b.shown, b.m.View())
}

// differ is the row of k, at which the surface shows text, where it shows any, and not what truth holds.
func differ(k statekey.Key, text string, shown bool, truth machine.Instant, cause Cause) Differ {
	d := Differ{Key: k.String(), Surface: "redfish", Cause: cause}
	if v, ok := truth.Value(k); ok {
		d.Truth = &v.Text
	}
	if shown {
		d.Belief = &text
	}
	return d
}

// report is controller's report of the entries armed and of s, against the machine's truth.
func report(controller string, armed []*entry, s shown, truth machine.Instant) Report {
	r := Report{Controller: controller, Armed: []Armed{}, Deferred: []Deferred{}, Differs: []Differ{},
		Refused: append([]Refusal{}, s.refused...), Dropped: s.dropped, Overflow: s.overflow}
	for _, e := range armed {
		r.Armed = append(r.Armed, Armed{ID: e.id, Effect: e.effect, Count: e.Count, Window: e.Window(), Applied: e.Applied})
	}
	for _, d := range s.deferred {
		r.Deferred = append(r.Deferred, Deferred{ID: d.id, Effect: d.effect, Until: d.until, At: d.at})
	}
	keys := slices.Sorted(maps.Keys(s.overlay))
	for _, k := range keys[:min(len(keys), maxDiffers)] {
		held := s.overlay[k]
		r.Differs = append(r.Differs, differ(k, held.value.Text, !held.gone, truth, held.cause))
	}
	return r
}
