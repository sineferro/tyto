// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
)

// asked is one command a hook was asked of.
type asked struct {
	c       machine.Command
	changes []machine.Change
	targets []statekey.Key
	at      time.Time
}

// told is one Took a hook was told.
type told struct {
	c       machine.Command
	at      time.Time
	targets []statekey.Key
	order   string // the boot order of the machine as the hook was told
}

// recorder is a hook that declines what decline says, and applies then where it is told of a command when matches.
type recorder struct {
	decline func(machine.Command) bool
	matches func(machine.Command) bool
	then    []machine.Command
	asked   []asked
	told    []told
	commits []int // of each answer that was committed, how many commands the hook had been told of
	results []machine.Result
}

func (r *recorder) Take(acts []machine.Asked, at time.Time) (declined []int, commit func()) {
	for i, a := range acts {
		r.asked = append(r.asked, asked{a.Command, a.Changes, slices.Clone(a.Targets), at})
		if r.decline != nil && r.decline(a.Command) {
			declined = append(declined, i)
		}
	}
	return declined, func() { r.commits = append(r.commits, len(r.told)) }
}

func (r *recorder) Took(c machine.Command, at time.Time, targets []statekey.Key, truth machine.Instant,
	apply func(machine.Command) machine.Result) {
	v, _ := truth.Value(statekey.Region("host", statekey.BootEntries))
	r.told = append(r.told, told{c, at, slices.Clone(targets), v.Text})
	if r.matches != nil && r.matches(c) {
		then := r.then
		r.then = nil
		for _, l := range then {
			r.results = append(r.results, apply(l))
		}
	}
}

func (*recorder) Shown() {}

func TestHook(t *testing.T) {
	order := func(e ...string) machine.Command {
		return cmd(bmc, machine.BootOrder{Computer: "host", Entries: e})
	}
	entries := statekey.Region("host", statekey.BootEntries)
	t.Run("T-MODEL-385", func(t *testing.T) {
		t.Run("a command the hook declines is answered applied and commits nothing", func(t *testing.T) {
			m, h := build(t, rigOpts{}), &recorder{decline: func(machine.Command) bool { return true }}
			m.Hook("bmc", h)
			seq := m.View().Seq()
			if r := m.Do(order("b", "a")); r.Outcome != machine.Applied {
				t.Fatalf("Do = %+v, want applied", r)
			}
			if m.View().Seq() != seq || len(h.told) != 0 {
				t.Errorf("a declined command committed: seq %d to %d, told %+v", seq, m.View().Seq(), h.told)
			}
			if len(h.asked) != 1 || !reflect.DeepEqual(h.asked[0].changes, []machine.Change{set(entries, `["b","a"]`)}) ||
				!slices.Contains(h.asked[0].targets, entries) || !h.asked[0].at.Equal(epoch) {
				t.Errorf("asked %+v, want the change it would make and the key it sets", h.asked)
			}
			if !slices.Equal(h.commits, []int{0}) {
				t.Errorf("the answer was committed with %v commands told, want once", h.commits)
			}
		})
		t.Run("what the hook is asked is what the machine then commits", func(t *testing.T) {
			m, h := build(t, rigOpts{}), &recorder{}
			m.Hook("bmc", h)
			for _, c := range []machine.Command{order("b", "a"),
				cmd(bmc, machine.Stage{Computer: "host", Settings: map[string]string{statekey.BootMode: "UEFI"}}),
				cmd(bmc, machine.Power{Computer: "host", Op: machine.Off}),
				cmd(bmc, machine.WriteSlot{Component: "bios", Firmware: "fw", Slot: statekey.Pending, Version: "2"})} {
				seq := m.View().Seq()
				mustDo(t, m, c, machine.Applied)
				var committed []machine.Change
				for _, b := range since(t, m, seq) {
					committed = append(committed, changes(b)...)
				}
				if got := h.asked[len(h.asked)-1]; !reflect.DeepEqual(got.changes, committed) {
					t.Errorf("asked of %+v the changes %v, the machine committed %v", c.Act, got.changes, committed)
				}
			}
			if !slices.Equal(h.commits, []int{0, 1, 2, 3}) {
				t.Errorf("the answers were committed with %v commands told, want each before its own is", h.commits)
			}
		})
		t.Run("the hook is asked only of its controller's commands, and only of those the machine takes", func(t *testing.T) {
			m, h := build(t, rigOpts{hw: twinHardware(), state: twinOff()}), &recorder{}
			m.Hook("bmc", h)
			mustDo(t, m, cmd(armBMC, machine.Power{Computer: "arm", Op: machine.On}), machine.Applied)
			mustDo(t, m, cmd(operator, machine.Power{Computer: "host", Op: machine.On}), machine.Applied)
			mustDo(t, m, cmd(bmc, machine.Power{Computer: "arm", Op: machine.On}), machine.Unreachable)
			if len(h.asked) != 0 {
				t.Errorf("asked %+v, want nothing", h.asked)
			}
		})
		t.Run("the hook is told of every command and transition taken, one that changed nothing included", func(t *testing.T) {
			clk := clock.NewDriven(epoch)
			m, h := build(t, rigOpts{clk: clk, delays: map[string]machine.Delays{"host": {Off: time.Second}}}), &recorder{}
			m.Hook("bmc", h)
			mustDo(t, m, order("a"), machine.Applied)
			seq := m.View().Seq()
			mustDo(t, m, order("a"), machine.Applied)
			if m.View().Seq() != seq {
				t.Fatal("a write of the held order changed the machine")
			}
			off := cmd(operator, machine.Power{Computer: "host", Op: machine.Off})
			mustDo(t, m, off, machine.Applied)
			clk.Advance(time.Second)
			m.View()
			mustDo(t, m, cmd(operator, machine.Power{Computer: "nowhere", Op: machine.Off}), machine.Invalid)
			var causes []machine.Command
			for _, x := range h.told {
				causes = append(causes, x.c)
			}
			end := cmd(sched, machine.Power{Computer: "host", Op: machine.Off})
			if want := []machine.Command{order("a"), order("a"), off, end}; !reflect.DeepEqual(causes, want) {
				t.Fatalf("told %+v, want %+v", causes, want)
			}
			if h.told[0].order != `["a"]` {
				t.Errorf("the hook was told of the machine holding %s, want the order the write left", h.told[0].order)
			}
			if !slices.Contains(h.told[1].targets, entries) {
				t.Errorf("told of the write that changed nothing with targets %v, want the boot order", h.told[1].targets)
			}
			if !h.told[3].at.Equal(epoch.Add(time.Second)) {
				t.Errorf("the transition was told at %v, want its due instant", h.told[3].at)
			}
		})
		t.Run("what the hook applies at a transition lands at the transition's instant, though applied later",
			func(t *testing.T) {
				clk := clock.NewDriven(epoch)
				end := cmd(sched, machine.Power{Computer: "host", Op: machine.Off})
				h := &recorder{matches: func(c machine.Command) bool { return reflect.DeepEqual(c, end) },
					then: []machine.Command{order("b", "a")}}
				m := build(t, rigOpts{clk: clk, delays: map[string]machine.Delays{"host": {Off: time.Second}}})
				m.Hook("bmc", h)
				mustDo(t, m, cmd(operator, machine.Power{Computer: "host", Op: machine.Off}), machine.Applied)
				seq := m.View().Seq()
				clk.Advance(5 * time.Second)
				mustDo(t, m, cmd(operator, machine.Stage{Computer: "host", Settings: map[string]string{"n": "1"}}),
					machine.Applied)
				bs := since(t, m, seq)
				i := slices.IndexFunc(bs, func(b machine.Batch) bool { return reflect.DeepEqual(b.Cause, order("b", "a")) })
				if i < 1 || !reflect.DeepEqual(bs[i-1].Cause, end) || !bs[i].At.Equal(epoch.Add(time.Second)) {
					t.Errorf("batches %+v, want the landing right after the transition, at its instant", bs)
				}
			})
		t.Run("what the hook applies lands next, at the instant of what it was told of, and is told in turn", func(t *testing.T) {
			clk := clock.NewDriven(epoch)
			cycle := cmd(operator, machine.Reset{Target: "host", Class: machine.DCCycle})
			h := &recorder{matches: func(c machine.Command) bool { return reflect.DeepEqual(c, cycle) },
				then: []machine.Command{order("b", "a"), cmd(bmc, machine.Power{Computer: "nowhere", Op: machine.On})}}
			m := build(t, rigOpts{clk: clk})
			m.Hook("bmc", h)
			seq := m.View().Seq()
			clk.Advance(time.Second)
			mustDo(t, m, cycle, machine.Applied)
			bs := since(t, m, seq)
			if len(bs) < 2 || !reflect.DeepEqual(bs[0].Cause, cycle) || !reflect.DeepEqual(bs[1].Cause, order("b", "a")) ||
				!bs[1].At.Equal(bs[0].At) {
				t.Fatalf("batches %+v, want the cycle and then the landing at its instant", bs)
			}
			if v, _ := m.View().Value(entries); v.Text != `["b","a"]` {
				t.Errorf("the boot order is %q, want it landed", v.Text)
			}
			if len(h.results) != 2 || h.results[0].Outcome != machine.Applied || h.results[1].Outcome != machine.Invalid {
				t.Errorf("results %+v, want the landing applied and the second refused as the machine refuses it", h.results)
			}
			if i := slices.IndexFunc(h.told, func(x told) bool { return reflect.DeepEqual(x.c, order("b", "a")) }); i < 0 {
				t.Error("the hook was not told of what it applied")
			}
			if len(h.asked) != 0 {
				t.Errorf("asked %+v: what the hook applies is not asked again", h.asked)
			}
		})
	})
}

// watcher is a hook that takes every command and runs took and shown as it is told.
type watcher struct {
	took  func(c machine.Command, truth machine.Instant)
	shown func()
}

func (watcher) Take([]machine.Asked, time.Time) ([]int, func()) { return nil, nil }

func (w watcher) Took(c machine.Command, _ time.Time, _ []statekey.Key, truth machine.Instant,
	_ func(machine.Command) machine.Result) {
	if w.took != nil {
		w.took(c, truth)
	}
}

func (w watcher) Shown() {
	if w.shown != nil {
		w.shown()
	}
}

// What a reader beside the machine's writer sees: a commit and all that lands at it together, never one without the
// other, and no more held back from it than one commit and its landings.
func TestHookStep(t *testing.T) {
	entries := statekey.Region("host", statekey.BootEntries)
	t.Run("a reader sees no batch of a commit until what lands at it has landed", func(t *testing.T) {
		cycle := cmd(operator, machine.Reset{Target: "host", Class: machine.DCCycle})
		h := &recorder{matches: func(c machine.Command) bool { return reflect.DeepEqual(c, cycle) },
			then: []machine.Command{cmd(bmc, machine.BootOrder{Computer: "host", Entries: []string{"b", "a"}})}}
		m := build(t, rigOpts{})
		m.Hook("bmc", h)
		seq := m.View().Seq()
		var seen []uint64
		m.Hook("peer", watcher{took: func(machine.Command, machine.Instant) { seen = append(seen, m.View().Seq()) }})
		mustDo(t, m, cycle, machine.Applied)
		if len(seen) != 2 || seen[0] != seq || seen[1] != seq {
			t.Errorf("a reader saw seqs %v while the cycle and its landing were told, want %d throughout", seen, seq)
		}
		if v, _ := m.View().Value(entries); v.Text != `["b","a"]` {
			t.Errorf("after the cycle a reader sees %q, want the landing", v.Text)
		}
	})
	t.Run("a long advance holds back from readers no more than one commit", func(t *testing.T) {
		clk := clock.NewDriven(epoch)
		m := build(t, rigOpts{hw: sigHardware(), state: sigOn(), clk: clk, history: 1 << 12})
		var most uint64
		m.Hook("bmc", watcher{took: func(_ machine.Command, truth machine.Instant) {
			most = max(most, truth.Seq()-m.View().Seq())
		}})
		m.View()
		clk.Advance(time.Hour)
		if seq := m.View().Seq(); most == 0 || most > uint64(len(sigKeys)) || seq < 3600 {
			t.Errorf("readers were held back by up to %d events over %d, want at most one tick's %d", most, seq, len(sigKeys))
		}
	})
	t.Run("a hook is shown each step once readers see it, a step that committed nothing included", func(t *testing.T) {
		m, h := build(t, rigOpts{}), &recorder{decline: func(machine.Command) bool { return true }}
		m.Hook("bmc", h)
		var shown []uint64
		var last uint64
		m.Hook("peer", watcher{took: func(_ machine.Command, truth machine.Instant) { last = truth.Seq() },
			shown: func() {
				if got := m.View().Seq(); got < last {
					t.Errorf("shown with readers at %d, before the commit at %d", got, last)
				}
				shown = append(shown, m.View().Seq())
			}})
		mustDo(t, m, cmd(operator, machine.BootOrder{Computer: "host", Entries: []string{"b", "a"}}), machine.Applied)
		n := len(shown)
		if n == 0 || shown[n-1] != m.View().Seq() {
			t.Fatalf("shown at %v, want at the seq readers see, %d", shown, m.View().Seq())
		}
		mustDo(t, m, cmd(bmc, machine.BootOrder{Computer: "host", Entries: []string{"c"}}), machine.Applied)
		if len(shown) == n {
			t.Error("a step whose command the hook declined was not shown")
		}
	})
}
