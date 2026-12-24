// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/testing/stepclock"
)

var (
	armOn = cmd(armBMC, machine.Power{Computer: "arm", Op: machine.On})
	// The causes the scheduler gives the transitions that end a power request.
	hostOnEnds  = cmd(sched, machine.Power{Computer: "host", Op: machine.On})
	hostOffEnds = cmd(sched, machine.Power{Computer: "host", Op: machine.Off})
	armOnEnds   = cmd(sched, machine.Power{Computer: "arm", Op: machine.On})
)

func causes(b []machine.Batch) []machine.Command {
	out := make([]machine.Command, len(b))
	for i := range b {
		out[i] = b[i].Cause
	}
	return out
}

func TestQueue(t *testing.T) {
	t.Run("T-MODEL-214", func(t *testing.T) {
		t.Run("a transition due at a step applies before commands from two writers at that step, which keep their order",
			func(t *testing.T) {
				lag := &laggard{now: epoch}
				m := build(t, rigOpts{clk: lag, state: standby(),
					delays: map[string]machine.Delays{"host": {On: 3 * time.Second, Off: time.Second}}})
				mustDo(t, m, hostOn, machine.Applied)
				if lag.pending() == 0 {
					t.Fatal("a power-on with a delay armed no timer")
				}
				seq := m.View().Seq()
				lag.set(epoch.Add(3 * time.Second))
				applied(t, m, stageImage("gpu1", "a"), hostOff)
				b := since(t, m, seq)
				if len(b) != 3 {
					t.Fatalf("%d batches %+v, want the due transition and two commands", len(b), b)
				}
				at := epoch.Add(3 * time.Second)
				if !reflect.DeepEqual(b[0].Cause, hostOnEnds) || !b[0].At.Equal(at) {
					t.Errorf("first batch %+v at %v, want the due power-on at %v", b[0].Cause, b[0].At, at)
				}
				holds(t, b[0], set(hostPower, machine.PowerOn))
				wantBatches(t, b[1:], batch(stageImage("gpu1", "a"), at, set(gpuStaged, "a")),
					batch(hostOff, at, set(hostPower, machine.PoweringOff)))
				seq = m.View().Seq()
				lag.fire()
				nothingPublished(t, m, seq, "the late timer")
			})
		t.Run("before its step a transition has not applied, and the commands see the old state", func(t *testing.T) {
			lag := &laggard{now: epoch}
			m := build(t, rigOpts{clk: lag, state: standby(),
				delays: map[string]machine.Delays{"host": {On: 3 * time.Second, Off: time.Second}}})
			mustDo(t, m, hostOn, machine.Applied)
			seq := m.View().Seq()
			lag.set(epoch.Add(3*time.Second - time.Nanosecond))
			mustDo(t, m, stageImage("gpu1", "a"), machine.Applied)
			wantBatches(t, since(t, m, seq), batch(stageImage("gpu1", "a"), lag.Now(), set(gpuStaged, "a")))
			wantValue(t, m, hostPower, machine.PoweringOn, "a nanosecond early")
		})
		t.Run("transitions due in one step apply by due time, ties by id, whatever order they were asked in",
			func(t *testing.T) {
				m, clk := driven(t, rigOpts{hw: twinHardware(), state: twinOff(),
					delays: map[string]machine.Delays{"host": {On: 2 * time.Second}, "arm": {On: 2 * time.Second}}})
				applied(t, m, hostOn, armOn)
				seq := m.View().Seq()
				clk.Advance(2 * time.Second)
				if got := causes(since(t, m, seq)); !reflect.DeepEqual(got, []machine.Command{armOnEnds, hostOnEnds}) {
					t.Errorf("tied transitions applied as %+v, want arm then host", got)
				}

				clk = clock.NewDriven(epoch)
				m = build(t, rigOpts{clk: clk, hw: twinHardware(), state: twinOff(),
					delays: map[string]machine.Delays{"host": {On: time.Second}, "arm": {On: 3 * time.Second}}})
				applied(t, m, armOn, hostOn)
				seq = m.View().Seq()
				clk.Advance(3 * time.Second)
				b := since(t, m, seq)
				if got := causes(b); !reflect.DeepEqual(got, []machine.Command{hostOnEnds, armOnEnds}) {
					t.Fatalf("transitions applied as %+v, want host (due first) then arm", got)
				}
				if !b[0].At.Equal(epoch.Add(time.Second)) || !b[1].At.Equal(epoch.Add(3*time.Second)) {
					t.Errorf("transitions at %v and %v, want each at its own due time", b[0].At, b[1].At)
				}
			})
		t.Run("concurrent writers keep their own order, see their own writes, and every batch is whole", concurrentWriters)
		t.Run("a command racing Stop is applied with its batch or invalid with none", stopRace)
	})
}

// concurrentWriters runs writers of single-key commands beside a writer of whole cascades and a clock driver,
// while readers check that every view is a replay of the stream to a batch boundary.
func concurrentWriters(t *testing.T) {
	clk := clock.NewDriven(epoch)
	initial := powered()
	m := build(t, rigOpts{clk: clk, state: initial, delays: map[string]machine.Delays{"host": {Off: time.Second}}})
	const writers, each, readers = 8, 40, 4
	seen := make([][]uint64, writers)
	var clock atomic.Uint64
	stamps := make([][][2]uint64, writers) // when each write was invoked and when it returned
	errs := make(chan string, writers+readers+2)
	var wg, rg sync.WaitGroup
	for g := range writers {
		wg.Go(func() {
			for i := range each {
				in := clock.Add(1)
				r := m.Do(stageImage("gpu1", fmt.Sprintf("w%d-%d", g, i)))
				stamps[g] = append(stamps[g], [2]uint64{in, clock.Add(1)})
				if r.Outcome != machine.Applied {
					errs <- fmt.Sprintf("writer %d: %+v", g, r)
					return
				}
				seen[g] = append(seen[g], m.View().Seq())
			}
		})
	}
	wg.Go(func() {
		for range each {
			for _, c := range []machine.Command{feedOff, feedOn, hostOn, hostOff} {
				m.Do(c)
			}
		}
	})
	wg.Go(func() {
		for range each {
			clk.Advance(time.Second)
		}
	})
	stop := make(chan struct{})
	for range readers {
		rg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				if msg := whole(m, initial); msg != "" {
					errs <- msg
					return
				}
			}
		})
	}
	finished := make(chan struct{})
	go func() { wg.Wait(); close(stop); rg.Wait(); close(finished) }()
	select {
	case <-finished:
	case <-time.After(2 * time.Minute):
		t.Fatal("the writers never finished: a deadlock")
	}
	close(errs)
	for e := range errs {
		t.Error(e)
	}
	if t.Failed() {
		return
	}
	b := allBatches(t, m)
	if msg := whole(m, initial); msg != "" {
		t.Error(msg)
	}
	for g := range writers {
		var mine []int
		for i, x := range b {
			if s, ok := x.Cause.Act.(machine.WriteSlot); ok && strings.HasPrefix(s.Version, fmt.Sprintf("w%d-", g)) {
				if s.Version != fmt.Sprintf("w%d-%d", g, len(mine)) {
					t.Fatalf("writer %d's batches out of order: %s after %d of its own", g, s.Version, len(mine))
				}
				if lastSeq(x) > seen[g][len(mine)] {
					t.Fatalf("writer %d did not see its own write %s: batch ends at %d, its view at %d", g,
						s.Version, lastSeq(x), seen[g][len(mine)])
				}
				mine = append(mine, i)
			}
		}
		if len(mine) != each {
			t.Errorf("writer %d has %d batches, want %d", g, len(mine), each)
		}
	}
	at := map[string]int{}
	for i, x := range b {
		if s, ok := x.Cause.Act.(machine.WriteSlot); ok {
			at[s.Version] = i
		}
	}
	for g := range writers {
		for i, x := range stamps[g] {
			for h := range writers {
				for j, y := range stamps[h] {
					if x[1] < y[0] && at[fmt.Sprintf("w%d-%d", g, i)] > at[fmt.Sprintf("w%d-%d", h, j)] {
						t.Fatalf("w%d-%d returned before w%d-%d was issued, but its batch comes after", g, i, h, j)
					}
				}
			}
		}
	}
}

// whole reports how a view fails to be the stream replayed to a batch boundary, or "" when it is that.
func whole(m machine.Machine, initial map[machine.Key]machine.Value) string {
	s := m.View()
	b, _, ok := m.Events(0)
	if !ok {
		return "history was dropped"
	}
	i := slices.IndexFunc(b, func(x machine.Batch) bool { return lastSeq(x) > s.Seq() })
	if i < 0 {
		i = len(b)
	}
	if s.Seq() != 0 && (i == 0 || lastSeq(b[i-1]) != s.Seq()) {
		return fmt.Sprintf("view at %d is not at a batch boundary", s.Seq())
	}
	want := replay(initial, b[:i])
	for _, k := range keysOf(initial, b) {
		got, ok := s.Value(k)
		w, wok := want[k]
		if ok != wok || got != w {
			return fmt.Sprintf("view at %d holds %s = %+v %v, the stream %+v %v", s.Seq(), k, got, ok, w, wok)
		}
	}
	return ""
}

// stopRace stops the writer while commands and clock steps race it, many times over.
func stopRace(t *testing.T) {
	for range 200 {
		hung := time.AfterFunc(time.Minute, func() { panic("a command or clock step racing Stop never returned") })
		stopOnce(t)
		hung.Stop()
		if t.Failed() {
			return
		}
	}
}

func stopOnce(t *testing.T) {
	m, clk := driven(t, rigOpts{delays: map[string]machine.Delays{"host": {Off: time.Second}}, history: 1 << 22})
	mustDo(t, m, hostOff, machine.Applied)
	type sent struct {
		c   machine.Command
		out machine.Outcome
	}
	const writers = 4
	logs := make([][]sent, writers)
	var wg sync.WaitGroup
	for g := range writers {
		wg.Go(func() {
			for i := 0; i < 1<<20; i++ {
				c := stageImage("gpu1", fmt.Sprintf("s%d-%d", g, i))
				r := m.Do(c)
				logs[g] = append(logs[g], sent{c, r.Outcome})
				if r.Outcome == machine.Invalid {
					return
				}
			}
		})
	}
	for {
		b, more, _ := m.Events(0)
		if len(b) >= 5 {
			break
		}
		waitMore(t, more)
	}
	_, held, _ := m.Events(m.View().Seq())
	wg.Go(func() {
		for range 50 {
			clk.Advance(time.Millisecond)
		}
	})
	m.Stop()
	wg.Wait()
	if held != nil {
		select {
		case <-held:
		default:
			t.Error("a channel handed out before Stop is still open")
		}
	}
	applied := map[string]bool{}
	for _, b := range allBatches(t, m) {
		if s, ok := b.Cause.Act.(machine.WriteSlot); ok {
			applied[s.Version] = true
		}
	}
	for g, log := range logs {
		if len(log) == 0 || log[len(log)-1].out != machine.Invalid {
			t.Errorf("writer %d never saw the writer stop", g)
		}
		for _, s := range log {
			v := s.c.Act.(machine.WriteSlot).Version
			if (s.out == machine.Applied) != applied[v] || s.out != machine.Applied && s.out != machine.Invalid {
				t.Errorf("%s answered %s, batch published %v", v, s.out, applied[v])
			}
		}
	}
	seq := m.View().Seq()
	clk.Advance(time.Second)
	nothingPublished(t, m, seq, "a transition after the writer stopped")
	if r := m.Do(feedOff); r.Outcome != machine.Invalid {
		t.Errorf("Do after Stop = %+v, want invalid", r)
	}
	if _, more, _ := m.Events(seq); more != nil {
		t.Error("Events after Stop offers a channel for batches that will never come")
	}
}

func TestPowerRequests(t *testing.T) {
	t.Run("with no delay a power-on applies whole in its own batch", func(t *testing.T) {
		m := build(t, rigOpts{state: standby()})
		mustDo(t, m, hostOn, machine.Applied)
		wantBatches(t, allBatches(t, m), batch(hostOn, epoch, set(nodePower, machine.Main), set(hostPower, machine.PowerOn),
			set(pw("gpu1"), machine.PowerOn), set(pw("nic1"), machine.PowerOn), set(pw("nicport"), machine.PowerOn),
			set(pw("pex1"), machine.PowerOn), set(pw("pexport"), machine.PowerOn)))
	})
	t.Run("a power request that cannot change the power state is applied with nothing published", func(t *testing.T) {
		for _, c := range []struct {
			state map[machine.Key]machine.Value
			c     machine.Command
		}{{powered(), hostOn}, {standby(), hostOff}} {
			m := build(t, rigOpts{state: c.state})
			applied(t, m, stageImage("gpu1", "x"), c.c)
			if b := allBatches(t, m); len(b) != 1 {
				t.Errorf("%+v published %+v", c.c.Act, b[1:])
			}
		}
	})
	t.Run("the scheduler issues no commands", func(t *testing.T) {
		m := build(t, rigOpts{state: standby()})
		mustDo(t, m, cmd(bmc, hostOn.Act), machine.Applied)
		mustDo(t, m, cmd(sched, hostOff.Act), machine.Invalid)
		if b := allBatches(t, m); len(b) != 1 {
			t.Errorf("batches %+v, want only the controller's", b)
		}
	})
	t.Run("a controller reaches only the computer it is wired to", func(t *testing.T) {
		m := build(t, rigOpts{hw: twinHardware(), state: twinOff()})
		mustDo(t, m, armOn, machine.Applied)
		mustDo(t, m, cmd(bmc, machine.Power{Computer: "arm", Op: machine.Off}), machine.Unreachable)
		wantValue(t, m, armPower, machine.PowerOn, "its own controller reaches it")
	})
}

func TestVirtualClock(t *testing.T) {
	t.Run("T-MODEL-072", func(t *testing.T) {
		m, clk := driven(t, rigOpts{hw: twinHardware(), state: twinOff(),
			delays: map[string]machine.Delays{"host": {On: 5 * time.Second}, "arm": {On: 6 * time.Second}}})
		applied(t, m, hostOn, armOn)
		seq := m.View().Seq()
		if seq == 0 {
			t.Fatal("the power requests published nothing")
		}
		step := func(d time.Duration, want ...machine.Command) {
			t.Helper()
			clk.Advance(d)
			b := since(t, m, seq)
			if got := causes(b); !reflect.DeepEqual(got, want) && (len(got) != 0 || len(want) != 0) {
				t.Fatalf("after a step to %v: %+v, want %+v", clk.Now(), got, want)
			}
			for _, x := range b {
				if !x.At.Equal(clk.Now()) {
					t.Errorf("a transition at %v, want the step's own instant %v", x.At, clk.Now())
				}
			}
			seq = m.View().Seq()
		}
		step(4 * time.Second)
		if v := read(m.View(), hostPower, armPower); v[hostPower] != valid(machine.PoweringOn) ||
			v[armPower] != valid(machine.PoweringOn) {
			t.Errorf("after 4s %+v, want both powering on", v)
		}
		step(time.Second, hostOnEnds)
		if v := read(m.View(), hostPower, armPower); v[hostPower] != valid(machine.PowerOn) ||
			v[armPower] != valid(machine.PoweringOn) {
			t.Errorf("after 5s %+v, want the host on and the arm still powering on", v)
		}
		step(time.Second, armOnEnds)
	})
}

// On the wall clock a transition applies once its delay has passed, and not before.
func TestWallClock(t *testing.T) {
	t.Run("a transition completes on its own", func(t *testing.T) {
		m := build(t, rigOpts{clk: clock.Real(), state: standby(),
			delays: map[string]machine.Delays{"host": {On: time.Millisecond}}})
		start := time.Now()
		seq := m.View().Seq() // before the command: the transition can publish within a millisecond of it
		mustDo(t, m, hostOn, machine.Applied)
		for {
			b, more, _ := m.Events(seq)
			if i := slices.IndexFunc(b, func(x machine.Batch) bool { return reflect.DeepEqual(x.Cause, hostOnEnds) }); i >= 0 {
				if b[i].At.Before(start.Add(time.Millisecond)) {
					t.Errorf("the transition applied at %v, before its delay from %v", b[i].At, start)
				}
				break
			}
			waitMore(t, more)
		}
		wantValue(t, m, hostPower, machine.PowerOn, "after the transition's delay")
	})
}

// script is a run of acts, actuations and timed transitions, with commands that change nothing between them.
func script(t *testing.T, m *machine.Core, clk *clock.Driven) {
	t.Helper()
	mustDo(t, m, hostOff, machine.Applied)
	mustDo(t, m, cmd(machine.Source{Kind: machine.Controller, ID: "satellite"}, hostOn.Act), machine.Unreachable)
	clk.Advance(time.Second)
	mustDo(t, m, stageImage("gpu1", "2.0"), machine.Applied)
	mustDo(t, m, cmd(bmc, machine.Power{Computer: "nohost", Op: machine.On}), machine.Invalid)
	mustDo(t, m, hostOn, machine.Applied)
	clk.Advance(2 * time.Second)
	applied(t, m, feedOn, feedOff)
	mustDo(t, m, cmd(operator, machine.Feed{Feed: "feed-z", On: false}), machine.Invalid)
	mustDo(t, m, feedOn, machine.Applied)
}

var scriptDelays = map[string]machine.Delays{"host": {On: 2 * time.Second, Off: time.Second}}

func TestEventStream(t *testing.T) {
	t.Run("T-MODEL-215", func(t *testing.T) {
		m, clk := driven(t, rigOpts{delays: scriptDelays})
		script(t, m, clk)
		b := allBatches(t, m)
		t.Run("each change has one event, with its cause and instant", func(t *testing.T) {
			s1, s3 := epoch.Add(time.Second), epoch.Add(3*time.Second)
			want := []machine.Command{hostOff, hostOffEnds, stageImage("gpu1", "2.0"), hostOn, hostOnEnds, feedOff, feedOn}
			if got := causes(b); !reflect.DeepEqual(got, want) {
				t.Fatalf("causes %+v\nwant %+v", got, want)
			}
			for i, at := range []time.Time{epoch, s1, s1, s1, s3, s3, s3} {
				if !b[i].At.Equal(at) {
					t.Errorf("batch %d at %v, want %v", i, b[i].At, at)
				}
			}
			cur := powered()
			for _, x := range b {
				keys := map[string]bool{}
				for _, e := range x.Events {
					was, ok := cur[e.Key]
					if keys[e.Key.String()] || e.Gone && !ok || !e.Gone && ok && was == e.Value {
						t.Errorf("batch %+v: event %+v is a repeat or changes nothing", x.Cause, e)
					}
					keys[e.Key.String()] = true
				}
				cur = replay(cur, []machine.Batch{x})
			}
		})
		t.Run("sequence numbers are gap-free and increasing", func(t *testing.T) {
			var n uint64
			for _, x := range b {
				for _, e := range x.Events {
					if n++; e.Seq != n {
						t.Fatalf("event %d has sequence number %d", n, e.Seq)
					}
				}
			}
			if n == 0 || m.View().Seq() != n {
				t.Errorf("view at %d after %d events", m.View().Seq(), n)
			}
		})
		t.Run("replaying the stream reproduces the state", func(t *testing.T) {
			if len(b) == 0 {
				t.Fatal("no stream to replay")
			}
			if msg := whole(m, powered()); msg != "" {
				t.Error(msg)
			}
			if got := replay(powered(), b); maps.Equal(got, powered()) {
				t.Error("the script left the state where it began, so the replay proves nothing")
			}
		})
	})
}

func TestDeterminism(t *testing.T) {
	t.Run("T-MODEL-042", func(t *testing.T) {
		run := func() ([]machine.Batch, []byte) {
			m, clk := driven(t, rigOpts{delays: scriptDelays, seed: 42})
			script(t, m, clk)
			return allBatches(t, m), saved(t, m)
		}
		b1, s1 := run()
		b2, s2 := run()
		if len(b1) != 7 {
			t.Fatalf("%d batches, want the script's 7", len(b1))
		}
		if !reflect.DeepEqual(b1, b2) || string(s1) != string(s2) {
			t.Errorf("two runs from one seed differ:\n%+v\n%s\n%+v\n%s", b1, s1, b2, s2)
		}
	})
}

// quantified is a view of the powered rig holding n quantities, each with the text given.
func quantified(t testing.TB, n int, text string) []byte {
	t.Helper()
	return mutate(t, calmBlob(t), func(v map[string]any) {
		for i := range n {
			stateOf(v)[fmt.Sprintf("q:%d", i)] = map[string]any{"text": text, "validity": "valid"}
		}
	})
}

// retained is how many events, and bytes of keys and texts, the stream holds.
func retained(m machine.Machine) (events, size int, ok bool) {
	b, _, ok := m.Events(0)
	for _, x := range b {
		for _, e := range x.Events {
			events, size = events+1, size+len(e.Key)+len(e.Value.Text)
		}
	}
	return events, size, ok
}

func TestHistoryLimits(t *testing.T) {
	restores := func(t *testing.T, m *machine.Core, a, b []byte) {
		t.Helper()
		for i := range 6 {
			blob := a
			if i%2 == 1 {
				blob = b
			}
			if err := m.Restore(bytes.NewReader(blob)); err != nil {
				t.Fatalf("Restore %d: %v", i, err)
			}
		}
	}
	a, b := quantified(t, 100, "a"), quantified(t, 100, "b")
	t.Run("the stream keeps no more events than its limit", func(t *testing.T) {
		defer machine.SetHistory(250, 1<<30)()
		m := build(t, rigOpts{})
		restores(t, m, a, b)
		if n, _, ok := retained(m); n > 250 || n < 100 || ok {
			t.Errorf("the stream holds %d events (whole %v), want at most 250 and history dropped", n, ok)
		}
	})
	t.Run("the stream keeps no more bytes than its limit", func(t *testing.T) {
		long := strings.Repeat("x", 1000)
		a, b := quantified(t, 10, long+"a"), quantified(t, 10, long+"b")
		defer machine.SetHistory(1<<30, 25000)()
		m := build(t, rigOpts{})
		restores(t, m, a, b)
		if _, n, ok := retained(m); n > 25000 || n < 10000 || ok {
			t.Errorf("the stream holds %d bytes (whole %v), want at most 25000 and history dropped", n, ok)
		}
	})
	t.Run("within its limits the stream drops nothing", func(t *testing.T) {
		defer machine.SetHistory(1000, 1<<30)()
		m := build(t, rigOpts{})
		restores(t, m, a, b)
		if n, _, ok := retained(m); n != 600 || !ok {
			t.Errorf("the stream holds %d events (whole %v), want all 600", n, ok)
		}
	})
	t.Run("a batch over the limits alone is kept", func(t *testing.T) {
		defer machine.SetHistory(10, 10)()
		m := build(t, rigOpts{})
		restores(t, m, a, b)
		if bs, _, ok := m.Events(0); len(bs) != 1 || len(bs[0].Events) != 100 || ok {
			t.Errorf("the stream holds %d batches (whole %v), want the last restore's alone", len(bs), ok)
		}
	})
}

// A transition applied late still takes its due instant, while a view reads the clock.
func TestLateInstant(t *testing.T) {
	lag := &laggard{now: epoch}
	m := build(t, rigOpts{clk: lag, state: standby(), delays: map[string]machine.Delays{"host": {On: 2 * time.Second}}})
	mustDo(t, m, hostOn, machine.Applied)
	lag.set(epoch.Add(5 * time.Second))
	mustDo(t, m, cmd(operator, machine.Feed{Feed: "feed-a", On: true}), machine.Applied)
	due := epoch.Add(2 * time.Second)
	if b := since(t, m, 2); len(b) != 1 || !b[0].At.Equal(due) {
		t.Fatalf("batches %+v, want the late power-on at its due instant", b)
	}
	if now, at := m.View().Now(), epoch.Add(5*time.Second); !now.Equal(at) {
		t.Errorf("Now = %v, want the clock's %v", now, at)
	}
}

func TestStopQuiet(t *testing.T) {
	t.Run("Stop closes the channel a quiet machine handed out, and hands out none after", func(t *testing.T) {
		m := build(t, rigOpts{})
		_, more, _ := m.Events(0)
		m.Stop()
		select {
		case <-more:
		default:
			t.Error("the channel handed out before Stop is still open")
		}
		if _, more, _ := m.Events(0); more != nil {
			t.Error("Events after Stop offers a channel")
		}
	})
	t.Run("Stop leaves no timer armed", func(t *testing.T) {
		m, clk := driven(t, rigOpts{delays: map[string]machine.Delays{"host": {Off: time.Second}}})
		mustDo(t, m, hostOff, machine.Applied)
		if clk.Waiters() == 0 {
			t.Fatal("a pending transition armed no timer")
		}
		m.Stop()
		if n := clk.Waiters(); n != 0 {
			t.Errorf("%d timers armed after Stop", n)
		}
	})
}

type short struct{}

func (short) Write(p []byte) (int, error) { return len(p) - 1, nil }

func TestSaveShortWrite(t *testing.T) {
	m := build(t, rigOpts{})
	if err := m.Save(short{}, nil); !errors.Is(err, io.ErrShortWrite) {
		t.Errorf("Save to a writer that took less = %v, want a short write", err)
	}
}

func TestRestoreDeterminism(t *testing.T) {
	_, _, blob := restoreRig(t)
	run := func() []machine.Batch {
		m, clk := driven(t, rigOpts{delays: scriptDelays, seed: 42})
		script(t, m, clk)
		mustRestore(t, m, blob)
		return allBatches(t, m)
	}
	b1, b2 := run(), run()
	last := b1[len(b1)-1]
	keys := make([]string, len(last.Events))
	for i, e := range last.Events {
		keys[i] = e.Key.String()
	}
	if len(keys) < 3 || !slices.IsSorted(keys) {
		t.Errorf("the restore's events are %q, want several in key order", keys)
	}
	if fmt.Sprint(b1) != fmt.Sprint(b2) {
		t.Errorf("two runs differ:\n%+v\n%+v", b1, b2)
	}
}

// slipping is a clock that moves on a millisecond whenever a timer is stopped, as time passes while a machine
// re-arms, and records each timer by the instant it is due.
type slipping struct {
	mu  sync.Mutex
	now time.Time
	due []time.Time
}

func (s *slipping) Now() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.now
}

func (s *slipping) After(time.Duration) <-chan time.Time { return nil }
func (s *slipping) NewTimer(time.Duration) clock.Timer   { return idle{} }

func (s *slipping) AfterFunc(d time.Duration, _ func()) clock.Timer {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.due = append(s.due, s.now.Add(d))
	return slipped{s}
}

func (s *slipping) NewTimerAt(time.Time) clock.Timer { return idle{} }

func (s *slipping) AfterFuncAt(at time.Time, _ func()) clock.Timer {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.due = append(s.due, at)
	return slipped{s}
}

type slipped struct{ s *slipping }

func (slipped) C() <-chan time.Time { return nil }

func (t slipped) Stop() bool {
	t.s.mu.Lock()
	defer t.s.mu.Unlock()
	t.s.now = t.s.now.Add(time.Millisecond)
	return true
}

func TestArmFromNow(t *testing.T) {
	clk := &slipping{now: epoch}
	m := build(t, rigOpts{clk: clk, hw: twinHardware(), state: twinOff(),
		delays: map[string]machine.Delays{"host": {On: 2 * time.Second}, "arm": {On: 3 * time.Second}}})
	applied(t, m, hostOn, armOn)
	clk.mu.Lock()
	defer clk.mu.Unlock()
	want := []time.Time{epoch.Add(2 * time.Second), epoch.Add(2 * time.Second), epoch.Add(3 * time.Second)}
	if !slices.EqualFunc(clk.due, want, time.Time.Equal) {
		t.Errorf("timers due at %v, want each at its transition's due %v", clk.due, want)
	}
}

// A transition is made at its due time, whatever the clock is advanced by while its timer is armed: all of the delay, or
// some. The clock runs a due function inside an advance, so one run inside the arming would wait on the writer from it.
func TestTransitionArmedAsTheClockMoves(t *testing.T) {
	for _, during := range []time.Duration{2 * time.Second, time.Second} {
		clk := stepclock.New(epoch)
		m := build(t, rigOpts{clk: clk, hw: twinHardware(), state: twinOff(),
			delays: map[string]machine.Delays{"host": {On: 2 * time.Second}}})
		seq := m.View().Seq()
		clk.Next(during)
		applied(t, m, hostOn)
		clk.Advance(2*time.Second - during)
		b, more, _ := m.Events(seq)
		if len(b) < 2 && during == 2*time.Second { // the request's own batch, and the transition's on the clock's goroutine
			waitMore(t, more)
			b = since(t, m, seq)
		}
		if len(b) != 2 || !reflect.DeepEqual(b[1].Cause, hostOnEnds) || !b[1].At.Equal(epoch.Add(2*time.Second)) {
			t.Errorf("advanced by %v as it was armed, and to 2s: %+v, want the host on at 2s", during, b)
		}
	}
}

// Transitions due together apply inside the advance that reaches them, and the drain that applies them arms no timer for
// those still to come in it, which would fire off the advance and leave the clock with none for a moment.
func TestTiedTransitionsApplyInTheAdvance(t *testing.T) {
	clk := &reachedArms{Driven: clock.NewDriven(epoch)}
	m := build(t, rigOpts{clk: clk, hw: twinHardware(), state: twinOff(),
		delays: map[string]machine.Delays{"host": {On: 2 * time.Second}, "arm": {On: 2 * time.Second}}})
	applied(t, m, hostOn, armOn)
	clk.Advance(2 * time.Second)
	got := read(m.View(), hostPower, armPower)
	want := map[machine.Key]machine.Value{hostPower: valid(machine.PowerOn), armPower: valid(machine.PowerOn)}
	if !maps.Equal(got, want) {
		t.Errorf("as the advance to 2s returns %+v, want both on", got)
	}
	if n := clk.reached.Load(); n != 0 {
		t.Errorf("%d timers armed at an instant already reached, want none", n)
	}
}

// reachedArms is a driven clock that counts the functions armed at an instant it has already reached.
type reachedArms struct {
	*clock.Driven
	reached atomic.Int64
}

func (c *reachedArms) AfterFuncAt(at time.Time, f func()) clock.Timer {
	if !at.After(c.Now()) {
		c.reached.Add(1)
	}
	return c.Driven.AfterFuncAt(at, f)
}
