// SPDX-License-Identifier: BSD-3-Clause

package machine

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/physics"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine/signal"
)

// Errors New and Restore return. Each error wraps one of these and never quotes what it read.
var (
	ErrConfig   = errors.New("machine: the configuration is not one the machine can run")
	ErrFormat   = errors.New("machine: the snapshot has an unknown format version")
	ErrTooLarge = errors.New("machine: the snapshot is over a size limit")
	ErrSnapshot = errors.New("machine: the snapshot is not valid machine state")
	ErrPlatform = errors.New("machine: the snapshot is of another sku")
	ErrStopped  = errors.New("machine: the writer has stopped")
)

// The limits on what Restore reads: bytes in all, state entries and scheduled transitions together, and bytes
// in one key or text. A node holds no more quantities than maxQuantities, so no more entries than its regions,
// slots and computers and those.
var maxSnapshot, maxEntries, maxText, maxQuantities = MaxSnapshot, 1 << 20, statekey.MaxText, 1 << 14

// MaxSnapshot is the most bytes a machine's snapshot may hold.
const MaxSnapshot = 64 << 20

// The most settings a computer holds, applied and staged together, and the most bytes of their names and values.
var maxSettings, maxSettingBytes = 1 << 12, 1 << 20

// The most virtual media slots a computer has an image attached to.
var maxMedia = 16

// The most network cables a computer has pulled out.
var maxCables = 64

// The most network ports of a computer whose link is down.
var maxLinksDown = 64

// The most the event stream keeps, whatever the history Config asks for: events, and bytes of keys and texts.
var maxHistEvents, maxHistBytes = 1 << 18, 16 << 20

// Config is what a machine is built from. State holds the statechart's regions, and any firmware slot or quantity; no
// region starts in a transitional power state, and a region it lacks starts at its chart's default; a signal it lacks is
// sampled as the machine starts, a count at zero. Delays are each computer's power and reset times, zero when the profile
// gives none. Hosts are the computers run by timers and canned progress; any other has no POST and no OS. History is how
// many batches the event stream keeps. Supplied are the components whose own power coming back is counted, at their
// Supplies region. PCI are the trees of the computers that have a layout of their PCI functions. Physics is what the parts
// draw and how they warm, nil for a machine whose hardware does not say: its signals then read what they are defined as.
type Config struct {
	SKU      string
	Hardware *platform.Hardware
	State    map[statekey.Key]Value
	Clock    clock.Clock
	Seed     uint64
	Delays   map[string]Delays
	Hosts    map[string]Host
	History  int
	Supplied []string
	PCI      []*PCITree
	Physics  *physics.Device
	// AlarmsOff starts the machine with every alarm of the hardware turned off.
	AlarmsOff bool
	// Kept is the path that a capture has a resource under, for one that it answers with a slash at its end and without; nil
	// where each is its own. The alarms that the machine takes name their places by it.
	Kept func(path string) string
	// Ranges are what the sensors of a signal can tell, by its id. A threshold beyond that is refused.
	Ranges map[string]Range
	// Derived are, by a signal's id, the limits of a signal that has none in the hardware.
	Derived map[string]*Derived
	// ThresholdsOf is the controller that tells by the thresholds, "" for none: they are its to forget, whatever another powers.
	ThresholdsOf string
}

// Delays are one computer's power-on and power-off transition times, and how long each reset class takes.
type Delays struct {
	On, Off time.Duration
	Resets  map[ResetClass]time.Duration
}

// Host is a computer with no OS image: timers and canned progress. Every power-on walks its boot progress through
// Post, each state held for its time, to Complete, its last state: boot complete, where a one-time boot request is
// consumed and a join waiting on the host opens. OS is how it answers a graceful shutdown or restart once booted:
// after Shutdown when it honours one, after Delay when it delays one. NoBoot is the state a POST that finds nothing to
// boot ends at, in place of Complete; "" where the host states none. SettingsFirmware of SettingsPart holds the host's
// settings, "" for none: a change of its active image empties those staged, unless KeepSettings. Failures are the ids
// of the messages a failed apply of the settings may show, none where an apply never fails; one that does empties
// the staged settings where FailureEmpties, and otherwise keeps them.
type Host struct {
	Post             []Step
	Complete         string
	NoBoot           string
	OS               Response
	Shutdown, Delay  time.Duration
	SettingsPart     string
	SettingsFirmware string
	KeepSettings     bool
	Failures         []string
	FailureEmpties   bool
}

// BootComplete says whether computer is on at its boot complete state in s: the state a join waiting on it opens at.
func BootComplete(s Instant, computer, complete string) bool {
	power, _ := s.Value(statekey.Region(computer, statekey.PowerRegion))
	boot, _ := s.Value(statekey.Region(computer, statekey.BootProgress))
	return power.Text == statekey.PowerOn && boot.Text == complete
}

// Step is one state of a POST sequence and how long it is held.
type Step struct {
	State string
	For   time.Duration
}

// Response is how a computer's OS answers an ACPI request.
type Response string

const (
	OSHonours Response = "honours"
	OSIgnores Response = "ignores"
	OSDelays  Response = "delays"
)

// Responses are every way an OS answers, in a fixed order.
func Responses() []Response { return []Response{OSHonours, OSIgnores, OSDelays} }

var _ Machine = (*Core)(nil)

// Core is the machine of one node: one writer goroutine applies each command and each due transition whole.
//
// A snapshot Save writes, and Restore reads, is one JSON object:
//
//	{"format": 3, "sku": "<id>", "seed": <uint64>, "now": "<RFC 3339>",
//	 "state": {"<key>": {"text": "<text>", "validity": "<validity>"}},
//	 "scheduled": [{"due": "<RFC 3339>", "target": "<computer or component>", "event": "<what the transition ends>"}],
//	 "lostFeeds": ["<feed>"], "setup": true, "baseline": {"<key>": "<text>"},
//	 "physics": {"parts": {"<part>": <C>}, "supplies": {"<part>": <C>}, "told": {"<signal>": "<text>"},
//	             "stands": <bool>, "outOfRange": <seconds>}}
//
// The lost feeds are there only while some external feeds are lost and others are not: without AC all of them are lost. The
// setup is there only while no computer has booted since the machine started, and the baseline only where the numbers that
// the hardware counts as having started with are others than those that the machine starts with. Format 2 has neither, and
// Restore reads it as of a machine that has booted. The physics are there for a machine that has them: the temperature that the
// metal of each part has, what each signal is told, and whether the readings that the machine started with still stand. Without
// them the metal starts anew, from what the signals read.
//
// A transition ends a power request ("power-on", "power-off") or a reset ("host-reset", "dc-cycle", "ac-cycle"),
// moves a POST to its next state ("boot-progress"), or is an OS acting on a graceful request ("shutdown",
// "restart"); its target is the computer. One more ends a firmware apply ("apply-done"), and its target is the
// component, which then holds an applying slot, and no other does but those of an install. An install ends by "install", of the
// computer, which is halted by that word meanwhile. A power-on that ends a restart of the computer's OS
// has "as": "host-reset" beside these, the reset that it is to the choices of the parts. Restore refuses
// a transition not due after the snapshot's instant: a save never holds one.
type Core struct {
	// What the machine is built from, which nothing changes once it is built.
	clk       clock.Clock
	id        string
	hw        *platform.Hardware
	pl        plan
	delays    map[string]Delays
	hosts     map[string]Host
	maxHist   int
	seed      uint64
	alarmsOff bool
	formOf    func(string) string // Config's Kept
	ranges    map[string]Range
	derived   map[string]*Derived
	keeper    string              // the controller of Config's ThresholdsOf
	rated     []string            // what the platform's alarms may worsen the health of
	unarmed   *alarmTable         // the alarms of a machine whose alarms no operator changed
	healthy   map[string]struct{} // the parts and the computers

	start *view // the state that the machine started in
	parts Parts // the parts' identities in it

	w   writerLoop // writer.go
	pub published  // writer.go: all that readers see but what computers holds

	// The writer's step (writer.go): the state as of the last batch, which the next step builds on, the batches that readers
	// see once it ends, and the scratch of a committed txn, for the next to take: a tick may set every signal.
	head    *view
	unshown []unshownBatch
	spare   scratch
	samples samples // tick.go

	lostFeeds []string  // the external feeds lost while another gives the machine AC, sorted; all are where it has none
	first     *baseline // baseline.go

	sched schedule // writer.go
	hooks hookSet  // writer.go
	sig   signals  // tick.go
	hl    healths  // health.go
	metal *metal   // physics.go; nil for a machine without physics

	computers map[string]*computer // every one of the hardware's
	given     []hostOrder          // the orders of this step, which the backends get once readers see it
	again     []string             // the computers a restart powers on, once the commit that ended their power-off is done
	toTell    []askOf              // the waits of this step, which the BIOS get once readers see it
}

// computer is what the machine keeps of one computer beside its state.
type computer struct {
	att     *attachment // its backend, where one runs its host in place of the timers
	ordered bool        // whether its boot order was written since its last boot was given one
	bios    BIOS        // what its host's start waits for, if it waits
	asks    uint64      // how many such waits it has had
	open    uint64      // the number of the wait that is open, 0 for none
	typed   []byte      // what was typed to its console that its host has not read

	// What readers are shown of it, guarded by published.mu.
	out *output
	run *hostRun
}

// New returns a machine running cfg.
func New(cfg Config) (*Core, error) {
	m, err := newCore(cfg)
	if err != nil {
		return nil, err
	}
	go m.loop()
	if m.ticking() {
		m.submit(m.armTick)
	}
	return m, nil
}

// newCore is the machine of cfg, with no writer goroutine started.
func newCore(cfg Config) (*Core, error) {
	if cfg.Hardware == nil || cfg.Clock == nil || cfg.History <= 0 {
		return nil, ErrConfig
	}
	rules, err := cfg.Hardware.Rules()
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrConfig, err)
	}
	delays := make(map[string]Delays, len(cfg.Delays))
	for id, d := range cfg.Delays {
		d.Resets = maps.Clone(d.Resets)
		delays[id] = d
	}
	hosts := make(map[string]Host, len(cfg.Hosts))
	for id, h := range cfg.Hosts {
		h.Post = slices.Clone(h.Post)
		hosts[id] = h
	}
	m := &Core{clk: cfg.Clock, id: cfg.SKU, formOf: cfg.Kept, ranges: cfg.Ranges, keeper: cfg.ThresholdsOf, derived: cfg.Derived,
		delays:  delays,
		hosts:   hosts,
		maxHist: cfg.History, seed: cfg.Seed, alarmsOff: cfg.AlarmsOff,
		w:         writerLoop{jobs: make(chan *job), quit: make(chan struct{}), done: make(chan struct{})},
		pub:       published{changed: map[statekey.Key]uint64{}, more: make(chan struct{}), restMore: make(chan struct{})},
		computers: map[string]*computer{}}
	m.hw = m.allInForm(cfg.Hardware)
	if !m.build(rules) || !savable(cfg.SKU) {
		return nil, ErrConfig
	}
	for _, t := range cfg.PCI {
		if !t.known(m.hw) {
			return nil, ErrConfig
		}
	}
	if slices.ContainsFunc(cfg.PCI, (*PCITree).cuts) {
		m.pl.trees = cfg.PCI
	}
	for id := range m.hw.Computers {
		m.computers[id] = &computer{out: &output{more: make(chan struct{})}}
	}
	for _, id := range cfg.Supplied {
		if _, known := m.hw.Components[id]; !known {
			return nil, ErrConfig
		}
		m.pl.known[statekey.Region(id, statekey.Supplies)] = struct{}{}
	}
	for k := range m.pl.known {
		if !savable(string(k)) {
			return nil, ErrConfig
		}
	}
	_, sampled := m.hw.Signals[settledKey.Name()]
	if _, held := cfg.State[settledKey]; held || sampled { // the machine alone writes it
		return nil, ErrConfig
	}
	vals := maps.Clone(cfg.State)
	if vals == nil {
		vals = map[statekey.Key]Value{}
	}
	for _, k := range m.pl.regions {
		if _, ok := vals[k]; !ok && k != statekey.UnitPower {
			vals[k] = m.pl.start[k]
		}
	}
	m.startChoices(vals)
	m.startLinks(vals)
	dev, err := deviceOf(cfg.Physics)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrConfig, err)
	}
	var told []string
	if dev != nil {
		told = dev.Tells()
	}
	m.rated = m.hw.Rated()
	m.unarmed, _ = m.table(nil, &alarmTable{})
	if err := m.signals(signal.Of(rules.Signals, told...), dev, vals); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrConfig, err)
	}
	m.counters()
	m.planHealth()
	m.startAlarms(vals, false)
	m.startHealth(vals)
	m.startAlarms(vals, true)
	if err := m.clearings(vals); err != nil {
		return nil, err
	}
	quantities := 0
	for k, v := range vals {
		p := k.Parts()
		if p.Class == 0 || !savable(string(k)) || !savable(v.Text) ||
			p.Class == statekey.FaultKey && (p.Name == statekey.FaultDark || p.Name == statekey.FaultFallback) {
			return nil, ErrConfig
		}
		if p.Class == statekey.QuantityKey {
			quantities++
			m.pl.known[k] = struct{}{}
		}
	}
	if quantities > maxQuantities || len(vals)+len(m.hw.Computers) > maxEntries || !m.check(vals, nil, nil) ||
		!m.steady(vals, nil, nil) || !m.flashing(vals, nil, nil, nil) {
		return nil, ErrConfig
	}
	if !m.replaceable(vals) {
		return nil, fmt.Errorf("%w: %w", ErrConfig, ErrUnreplaceable)
	}
	m.parts = PartsOf(m.hw, vals)
	m.head = m.sig.lay.view(0, vals)
	m.head.alarms = m.unarmed
	if m.metal != nil {
		m.head.crosses = m.crossing(m.head.slot, m.metal.told)
	}
	m.start, m.first = m.head, &baseline{parts: m.parts, seed: cfg.Seed}
	m.pub.cur.Store(m.head)
	m.pub.first.Store(m.first)
	m.pub.rest = m.atRest()
	for id, c := range m.computers {
		c.run = &hostRun{m.running(id), make(chan struct{})}
	}
	return m, nil
}
