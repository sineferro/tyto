// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"bytes"
	"errors"
	"maps"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/testing/await"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
)

var (
	epoch = time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)

	operator = machine.Source{Kind: machine.Operator}
	bmc      = machine.Source{Kind: machine.Controller, ID: "bmc"}
	armBMC   = machine.Source{Kind: machine.Controller, ID: "armbmc"}
	sched    = machine.Source{Kind: machine.Scheduler}

	nodePower  = statekey.Region(statekey.Unit, statekey.PowerRegion)
	hostPower  = statekey.Region("host", statekey.PowerRegion)
	hostBoot   = statekey.Region("host", statekey.BootProgress)
	hostSince  = statekey.Region("host", statekey.BootProgressSince)
	hostResets = statekey.Region("host", statekey.Resets)
	armPower   = statekey.Region("arm", statekey.PowerRegion)
	gpuActive  = statekey.Slot("gpu1", "fw", statekey.Active)
	gpuStaged  = statekey.Slot("gpu1", "fw", statekey.Pending)
	bioActive  = statekey.Slot("bios", "fw", statekey.Active)
	bioStaged  = statekey.Slot("bios", "fw", statekey.Pending)

	// The parts of the rig below the node with a power region, in the order a cascade visits them.
	rigParts = []string{"fan1", "host", "gpu1", "nic1", "nicport", "pex1", "pexport", "sbcard", "psu1"}
)

func pw(part string) statekey.Key { return statekey.Region(part, statekey.PowerRegion) }

func valid(text string) machine.Value { return machine.Value{Text: text, Validity: machine.Valid} }

func chart(parent string, regions []string, events, guards map[string]string) platform.Chart {
	return platform.Chart{Parent: parent, Regions: regions, ParentEvents: events, Guards: guards}
}

// rigHardware is one computer, host, with parts that propagate, transform and ignore its events, and a fan
// and a PSU on the node's standby rail. The host powers on, and takes a DC cycle, only while the PSU is on.
//
//   - gpu1 takes power from the host, sees a DC cycle as PERST, and holds firmware an AC cycle realises.
//   - bios has no power of its own and holds firmware a host reset realises.
//   - nic1 powers on with AC only while the host is on; its port follows it.
//   - pex1 is switched off by a DC cycle; its port follows it.
//   - sbcard sits on the standby rail: it ignores the host's power-off.
func rigHardware() *platform.Hardware {
	const p = "propagate"
	power := []string{statekey.PowerRegion}
	return &platform.Hardware{
		SKU:       "rig",
		Computers: map[string]platform.Computer{"host": {}},
		Components: map[string]platform.Component{
			"gpu1":    {Kind: "gpu", Firmware: []string{"fw"}},
			"nic1":    {Kind: "nic"},
			"pex1":    {Kind: "pcie-switch"},
			"nicport": {Kind: "port"},
			"pexport": {Kind: "port"},
			"sbcard":  {Kind: "card"},
			"fan1":    {Kind: "fan"},
			"psu1":    {Kind: "psu"},
			"bios":    {Kind: "bios", Firmware: []string{"fw"}},
		},
		Power:  platform.Power{Sources: map[string]platform.PowerSource{"feed-a": {External: true}}},
		Wiring: map[string]platform.Wiring{"bmc": {Power: "host", Flash: []string{"gpu1", "bios"}}},
		FirmwareRules: map[string]platform.FirmwareRule{"gpu.fw": {RealisedBy: "ac-cycle"},
			"bios.fw": {RealisedBy: "host-reset"}},
		Statechart: map[string]platform.Chart{
			"host": chart("", []string{statekey.PowerRegion, statekey.BootProgress},
				map[string]string{"ac-loss": p, "ac-restore": p, "host-reset": p, "dc-cycle": p, "ac-cycle": p},
				map[string]string{"power-on": "mirror(psu1.power) == on", "dc-cycle": "mirror(psu1.power) == on"}),
			"gpu1": chart("host", []string{statekey.PowerRegion, "firmware-activation"}, map[string]string{"ac-loss": p,
				"ac-restore": p, "power-on": p, "power-off": p, "dc-cycle": "perst", "ac-cycle": p}, nil),
			"bios": chart("host", []string{"firmware-activation"},
				map[string]string{"ac-restore": p, "host-reset": p, "dc-cycle": p, "ac-cycle": p}, nil),
			"nic1": chart("host", power,
				map[string]string{"ac-loss": p, "ac-restore": "power-on", "power-on": p, "power-off": p},
				map[string]string{"power-on": "mirror(host.power) == on"}),
			"pex1": chart("host", power,
				map[string]string{"ac-loss": p, "power-on": p, "power-off": p, "dc-cycle": "power-off"}, nil),
			"nicport": chart("nic1", power, map[string]string{"ac-loss": p, "power-on": p, "power-off": p}, nil),
			"pexport": chart("pex1", power, map[string]string{"ac-loss": p, "power-on": p, "power-off": p}, nil),
			"sbcard":  chart("host", power, map[string]string{"ac-loss": p, "ac-restore": "power-on"}, nil),
			"fan1":    chart("", power, map[string]string{"ac-loss": p, "ac-restore": "power-on"}, nil),
			"psu1":    chart("", power, map[string]string{"ac-loss": p, "ac-restore": "power-on"}, nil),
		},
	}
}

// powered is the rig with AC on, the host booted and every part on.
func powered() map[statekey.Key]machine.Value {
	s := map[statekey.Key]machine.Value{
		nodePower: valid(statekey.Main),
		hostBoot:  valid("SystemHardwareInitializationComplete"),
		gpuActive: valid("1.0"),
		bioActive: valid("1.0"),
	}
	for _, p := range rigParts {
		s[pw(p)] = valid(statekey.PowerOn)
	}
	return s
}

// dark is the rig with no AC.
func dark() map[statekey.Key]machine.Value {
	s := map[statekey.Key]machine.Value{
		nodePower: valid(statekey.ACOff),
		hostBoot:  valid(statekey.BootNone),
		gpuActive: valid("1.0"),
		bioActive: valid("1.0"),
	}
	for _, p := range rigParts {
		s[pw(p)] = valid(statekey.PowerOff)
	}
	return s
}

// standby is the rig with AC on and the host off: only the standby rail's parts are on.
func standby() map[statekey.Key]machine.Value {
	s := dark()
	s[nodePower] = valid(statekey.Standby)
	s[pw("fan1")] = valid(statekey.PowerOn)
	s[pw("sbcard")] = valid(statekey.PowerOn)
	s[pw("psu1")] = valid(statekey.PowerOn)
	return s
}

// twinHardware is two computers and nothing else, each with its own controller.
func twinHardware() *platform.Hardware {
	c := chart("", []string{statekey.PowerRegion}, map[string]string{"ac-loss": "propagate"}, nil)
	return &platform.Hardware{
		SKU:        "twin",
		Computers:  map[string]platform.Computer{"host": {}, "arm": {}},
		Power:      platform.Power{Sources: map[string]platform.PowerSource{"feed-a": {External: true}}},
		Wiring:     map[string]platform.Wiring{"bmc": {Power: "host"}, "armbmc": {Power: "arm"}},
		Statechart: map[string]platform.Chart{"host": c, "arm": c},
	}
}

func twinOff() map[statekey.Key]machine.Value {
	return map[statekey.Key]machine.Value{nodePower: valid(statekey.Standby), hostPower: valid(statekey.PowerOff),
		armPower: valid(statekey.PowerOff)}
}

type rigOpts struct {
	hw      *platform.Hardware
	state   map[statekey.Key]machine.Value
	clk     clock.Clock
	delays  map[string]machine.Delays
	hosts   map[string]machine.Host
	history int
	seed    uint64
	pci     []*machine.PCITree

	supplied []string
	kept     func(path string) string
}

func build(t testing.TB, o rigOpts) *machine.Core {
	t.Helper()
	if o.hw == nil {
		o.hw = rigHardware()
	}
	if o.state == nil {
		o.state = powered()
	}
	if o.clk == nil {
		o.clk = clock.NewDriven(epoch)
	}
	if o.history == 0 {
		o.history = 1 << 16
	}
	m, err := machine.New(machine.Config{SKU: "rig", Hardware: o.hw, State: o.state, Clock: o.clk,
		Seed: o.seed, Delays: o.delays, Hosts: o.hosts, History: o.history, Supplied: o.supplied, PCI: o.pci,
		Kept: o.kept, ThresholdsOf: "bmc"})
	if err != nil || m == nil {
		t.Fatalf("New = %v, %v", m, err)
	}
	t.Cleanup(m.Stop)
	return m
}

func cmd(from machine.Source, a machine.Act) machine.Command {
	return machine.Command{From: from, Act: a}
}

// mustDo issues c and requires the outcome want.
func mustDo(t testing.TB, m machine.Machine, c machine.Command, want machine.Outcome) {
	t.Helper()
	if got := m.Do(c); got.Outcome != want {
		t.Fatalf("Do(%+v) = %+v, want %s", c, got, want)
	}
}

// read reads keys from one view; an absent key reads as the zero Value.
func read(s machine.Instant, keys ...statekey.Key) map[statekey.Key]machine.Value {
	out := map[statekey.Key]machine.Value{}
	for _, k := range keys {
		if v, ok := s.Value(k); ok {
			out[k] = v
		}
	}
	return out
}

// allBatches is every batch the stream holds; it fails when history was dropped.
func allBatches(t testing.TB, m machine.Machine) []machine.Batch {
	t.Helper()
	b, _, ok := m.Events(0)
	if !ok {
		t.Fatal("Events(0) reports dropped history")
	}
	return b
}

func since(t testing.TB, m machine.Machine, after uint64) []machine.Batch {
	t.Helper()
	b, _, _ := m.Events(after)
	return b
}

func changes(b machine.Batch) []machine.Change {
	out := make([]machine.Change, len(b.Events))
	for i, e := range b.Events {
		out[i] = e.Change
	}
	return out
}

func set(key statekey.Key, text string) machine.Change {
	return machine.Change{Key: key, Value: valid(text)}
}

// stampAt is an instant as the machine stamps a boot progress change.
func stampAt(at time.Time) string { return at.UTC().Format(time.RFC3339Nano) }

// wantBatches requires got to be exactly the batches want, by cause, instant and changes, in order.
func wantBatches(t testing.TB, got []machine.Batch, want ...machine.Batch) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%d batches %+v, want %d %+v", len(got), got, len(want), want)
	}
	for i := range want {
		g := got[i]
		if !reflect.DeepEqual(g.Cause, want[i].Cause) || !g.At.Equal(want[i].At) ||
			!reflect.DeepEqual(changes(g), changes(want[i])) {
			t.Errorf("batch %d = %+v at %v %+v\nwant %+v at %v %+v", i, g.Cause, g.At, changes(g), want[i].Cause,
				want[i].At, changes(want[i]))
		}
	}
}

func batch(cause machine.Command, at time.Time, ch ...machine.Change) machine.Batch {
	b := machine.Batch{Cause: cause, At: at}
	for _, c := range ch {
		b.Events = append(b.Events, machine.Event{Change: c})
	}
	return b
}

// replay applies the events of batches to initial.
func replay(initial map[statekey.Key]machine.Value, batches []machine.Batch) map[statekey.Key]machine.Value {
	out := maps.Clone(initial)
	for _, b := range batches {
		for _, e := range b.Events {
			if e.Gone {
				delete(out, e.Key)
			} else {
				out[e.Key] = e.Value
			}
		}
	}
	return out
}

// keysOf is every key initial holds or any batch touches, sorted.
func keysOf(initial map[statekey.Key]machine.Value, batches []machine.Batch) []statekey.Key {
	k := slices.Collect(maps.Keys(initial))
	for _, b := range batches {
		for _, e := range b.Events {
			k = append(k, e.Key)
		}
	}
	slices.Sort(k)
	return slices.Compact(k)
}

// waitMore waits for ch to close, failing at a deadline; a nil channel fails at once.
func waitMore(t testing.TB, ch <-chan struct{}) {
	t.Helper()
	if ch == nil {
		t.Fatal("Events gave no channel to wait on")
	}
	await.Within(t, ch, "a batch")
}

func saved(t testing.TB, m *machine.Core) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := m.Save(&b, nil); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if b.Len() == 0 {
		t.Fatal("Save wrote nothing")
	}
	return b.Bytes()
}

// laggard is a clock whose time has moved but whose due callbacks have not run yet: a command can reach the
// machine between the two, as it can on a wall clock. Its timers can be stopped, so a test can count those left
// armed.
type laggard struct {
	mu    sync.Mutex
	now   time.Time
	armed []*lagged
}

type lagged struct {
	l   *laggard
	due time.Time
	f   func()
}

func (l *laggard) Now() time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.now
}

func (l *laggard) set(t time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.now = t
}

func (l *laggard) After(time.Duration) <-chan time.Time { return nil }

func (l *laggard) NewTimer(time.Duration) clock.Timer { return idle{} }

func (l *laggard) AfterFunc(d time.Duration, f func()) clock.Timer {
	l.mu.Lock()
	defer l.mu.Unlock()
	t := &lagged{l: l, due: l.now.Add(d), f: f}
	l.armed = append(l.armed, t)
	return t
}

func (l *laggard) NewTimerAt(time.Time) clock.Timer { return idle{} }

func (l *laggard) AfterFuncAt(at time.Time, f func()) clock.Timer {
	l.mu.Lock()
	defer l.mu.Unlock()
	t := &lagged{l: l, due: at, f: f}
	l.armed = append(l.armed, t)
	return t
}

func (l *laggard) pending() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.armed)
}

// fire runs, late, every callback due by now.
func (l *laggard) fire() { l.run(func(t *lagged) bool { return !t.due.After(l.now) }) }

// wake runs every callback, due or not, as a timer that fires early would.
func (l *laggard) wake() { l.run(func(*lagged) bool { return true }) }

func (l *laggard) run(now func(*lagged) bool) {
	l.mu.Lock()
	var due []func()
	l.armed = slices.DeleteFunc(l.armed, func(t *lagged) bool {
		if !now(t) {
			return false
		}
		due = append(due, t.f)
		return true
	})
	l.mu.Unlock()
	for _, f := range due {
		f()
	}
}

func (t *lagged) C() <-chan time.Time { return nil }

func (t *lagged) Stop() bool {
	t.l.mu.Lock()
	defer t.l.mu.Unlock()
	n := len(t.l.armed)
	t.l.armed = slices.DeleteFunc(t.l.armed, func(o *lagged) bool { return o == t })
	return len(t.l.armed) < n
}

type idle struct{}

func (idle) C() <-chan time.Time { return nil }
func (idle) Stop() bool          { return true }

// wantValue requires key to read text, valid, in m's latest view; why says when.
func wantValue(t testing.TB, m machine.Machine, key statekey.Key, text, why string) {
	t.Helper()
	if v := read(m.View(), key); v[key] != valid(text) {
		t.Errorf("%s: %s reads %+v, want %s", why, key, v, text)
	}
}

// restoresInto requires a save of m to restore into a new machine built with o; what names the save.
func restoresInto(t testing.TB, m *machine.Core, o rigOpts, what string) {
	t.Helper()
	to := build(t, o)
	if err := to.Restore(bytes.NewReader(saved(t, m))); err != nil {
		t.Errorf("%s: %v", what, err)
		return
	}
	for k, v := range everything(m) { // which a restore works out anew
		if k.Class() == statekey.RegionKey && k.Name() == statekey.LinkWidth {
			wantValue(t, to, k, v.Text, what+", restored")
		}
	}
}

// tryNew requires New to take cfg when ok, and otherwise to refuse it as a configuration it cannot run; what names
// cfg. A missing clock or history is the rig's.
func tryNew(t testing.TB, what string, cfg machine.Config, ok bool) {
	t.Helper()
	if cfg.Clock == nil {
		cfg.Clock = clock.NewDriven(epoch)
	}
	if cfg.History == 0 {
		cfg.History = 8
	}
	m, err := machine.New(cfg)
	if m != nil {
		m.Stop()
	}
	if ok && (err != nil || m == nil) || !ok && (!errors.Is(err, machine.ErrConfig) || m != nil) {
		t.Errorf("%s: New = %v, %v; want taken %v, or refused with ErrConfig", what, m, err, ok)
	}
}

// oneBatch requires m to have published exactly one batch after seq, carrying each of want among its changes.
func oneBatch(t testing.TB, m machine.Machine, seq uint64, want ...machine.Change) {
	t.Helper()
	b := since(t, m, seq)
	if len(b) != 1 {
		t.Fatalf("batches %+v after %d, want one", b, seq)
	}
	holds(t, b[0], want...)
}

// mustRestore restores blob into m, failing the test at once when it is refused.
func mustRestore(t testing.TB, m *machine.Core, blob []byte) {
	t.Helper()
	if err := m.Restore(bytes.NewReader(blob)); err != nil {
		t.Fatalf("Restore: %v", err)
	}
}

// driven is a machine built with o on a driven clock at epoch, and the clock.
func driven(t testing.TB, o rigOpts) (*machine.Core, *clock.Driven) {
	t.Helper()
	clk := clock.NewDriven(epoch)
	o.clk = clk
	return build(t, o), clk
}

// applied issues each command in turn and requires each to be applied.
func applied(t testing.TB, m machine.Machine, cs ...machine.Command) {
	t.Helper()
	for _, c := range cs {
		mustDo(t, m, c, machine.Applied)
	}
}

var press = cmd(operator, machine.Power{Computer: "host", Op: machine.Button})

// nothingPublished requires the machine to have published nothing after seq.
func nothingPublished(t testing.TB, m machine.Machine, seq uint64, what string) {
	t.Helper()
	if b := since(t, m, seq); len(b) != 0 {
		t.Errorf("%s published %+v", what, b)
	}
}

func refusedBy(t testing.TB, m machine.Machine, c machine.Command, constraint string) {
	t.Helper()
	if got := m.Do(c); got.Outcome != machine.Refused || got.Constraint != constraint {
		t.Errorf("Do(%+v) = %+v, want refused by %q", c.Act, got, constraint)
	}
}

// refusedAt is refusedBy for the number of the GPU's or the bay's limits that is at fault.
func refusedAt(t testing.TB, m machine.Machine, c machine.Command, constraint, word string) {
	t.Helper()
	want := machine.Result{Outcome: machine.Refused, Constraint: constraint,
		At: statekey.LimitNumber(c.Act.(machine.SetThresholds).Signal, word)}
	if got := m.Do(c); got != want {
		t.Errorf("Do(%+v) = %+v, want %+v", c.Act, got, want)
	}
}

func with(s map[statekey.Key]machine.Value, key statekey.Key, text string) map[statekey.Key]machine.Value {
	s[key] = valid(text)
	return s
}

var (
	gpuSerial = statekey.Serial("gpu1")
	gpuHold   = statekey.Held("gpu1.temp")
	gpu1Gone  = cmd(operator, machine.Fault{Target: "gpu1", Name: statekey.FaultAbsent})
)

// refusedAll requires each command to answer want and publish nothing.
func refusedAll(t *testing.T, m *machine.Core, want machine.Outcome, cs ...machine.Command) {
	t.Helper()
	seq := m.View().Seq()
	for _, c := range cs {
		if got := m.Do(c); got.Outcome != want {
			t.Errorf("Do(%+v) = %+v, want %s", c, got, want)
		}
	}
	nothingPublished(t, m, seq, "a refused act")
}
