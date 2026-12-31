// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
)

// manyHardware is the signal rig with n more GPU signals, each defined by form from its index.
func manyHardware(n int, form func(i int) string) *platform.Hardware {
	hw := sigHardware()
	for i := range n {
		hw.Signals[fmt.Sprintf("gpu1.s%d", i)] = platform.Signal{From: form(i)}
	}
	return hw
}

func noised(i int) string { return fmt.Sprintf("noise(%d, 3)", 40+i%20) }

func constant(i int) string { return fmt.Sprintf("%d", 40+i%20) }

// BenchmarkAdvanceLong is an hour's advance over 2,000 signals: noise changes most signals at every tick, limited does too, and
// half of them have four limits that worsen a health and are not passed, and still changes only the few of the signal rig that
// draw.
func BenchmarkAdvanceLong(b *testing.B) {
	for _, name := range []string{"noise", "limited", "still"} {
		form := map[string]func(int) string{"noise": noised, "limited": noised, "still": constant}[name]
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			hw := manyHardware(2000-len(sigHardware().Signals), form)
			if name == "limited" {
				for i := range 1000 {
					id := fmt.Sprintf("gpu1.s%d", i)
					hw.Signals["gpu1.t"+id[6:]] = hw.Signals[id]
					delete(hw.Signals, id)
				}
				hw.Limits = map[string]platform.LimitRule{"hot": {Of: "gpu1.t{i}", From: platform.Invented,
					LowerCritical: limitOf("1"), LowerCaution: limitOf("2"),
					UpperCaution: limitOf("80"), UpperCritical: limitOf("90"), Hysteresis: limitOf("3")}}
				hw.Alarms = map[string]platform.Alarm{"hot-part": {
					When: platform.AlarmCause{Key: "l:gpu1.t{i}.upper-critical"}, Health: &platform.AlarmHealth{Of: "gpu1",
						Is: statekey.HealthCritical}}}
			}
			for range b.N {
				b.StopTimer()
				clk := clock.NewDriven(epoch)
				m := build(b, rigOpts{hw: hw, state: sigOn(), clk: clk})
				b.StartTimer()
				clk.Advance(time.Hour)
				b.StopTimer()
				m.Stop()
				b.StartTimer()
			}
		})
	}
}

// A long advance copies every value that a tick changes, for the state and for its event, so that a text more in each is half as
// much again: what few of them have is kept beside them.
func TestValueIsTwoTexts(t *testing.T) {
	if is, most := reflect.TypeFor[machine.Value]().Size(), 2*reflect.TypeFor[string]().Size(); is > most {
		t.Errorf("a value has %d bytes, want %d at most", is, most)
	}
}

// holding is every key a machine holds, read through a snapshot.
func holding(t testing.TB, m *machine.Core) map[statekey.Key]machine.Value {
	t.Helper()
	var s struct {
		State map[statekey.Key]struct{ Text, Validity string } `json:"state"`
	}
	if err := json.Unmarshal(saved(t, m), &s); err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	out := make(map[statekey.Key]machine.Value, len(s.State))
	for k, v := range s.State {
		out[k] = machine.Value{Text: v.Text, Validity: machine.Validity(v.Validity)}
	}
	return out
}

// fold applies the events of bs to state.
func fold(state map[statekey.Key]machine.Value, bs ...machine.Batch) {
	for _, b := range bs {
		for _, e := range b.Events {
			if e.Gone {
				delete(state, e.Key)
			} else {
				state[e.Key] = e.Value
			}
		}
	}
}

// stepHardware mixes still, noised and derived signals, so that a step changes some of them.
var stepHardware = manyHardware(40, func(i int) string {
	switch {
	case i%3 == 0:
		return constant(i)
	case i%5 == 0:
		return fmt.Sprintf("sum(gpu1.s%d, gpu1.temp)", i-1)
	}
	return noised(i)
})

// stepper is a signal rig with timed transitions, and a step that issues one command or advance drawn from seed.
func stepper(t testing.TB, seed uint64) (*machine.Core, func()) {
	t.Helper()
	held := []string{"gpu1.temp", "gpu1.s1", "gpu1.s3", "psu1.out"}
	acts := []machine.Command{
		cmd(operator, machine.Power{Computer: "host", Op: machine.On}),
		cmd(operator, machine.Power{Computer: "host", Op: machine.Off}),
		cmd(bmc, machine.Power{Computer: "host", Op: machine.Shutdown}),
		cmd(operator, machine.Reset{Target: "host", Class: machine.HostReset}),
		cmd(operator, machine.Reset{Target: "host", Class: machine.DCCycle}),
		cmd(operator, machine.Feed{Feed: "feed-a"}),
		cmd(operator, machine.Feed{Feed: "feed-a", On: true}),
		gpuGone, gpuBack,
		cmd(operator, machine.Reseat{Component: "gpu1"}),
	}
	r := rand.New(rand.NewPCG(seed, seed>>1))
	clk := clock.NewDriven(epoch)
	m := build(t, rigOpts{clk: clk, hw: stepHardware, state: sigOn(), seed: seed,
		delays: map[string]machine.Delays{"host": {On: 1500 * time.Millisecond, Off: 2 * time.Second,
			Resets: map[machine.ResetClass]time.Duration{machine.HostReset: time.Second, machine.DCCycle: 3 * time.Second}}},
		hosts: none(machine.OSDelays)})
	return m, func() {
		switch n := r.IntN(len(acts) + 3); {
		case n < len(acts):
			m.Do(acts[n])
		case n == len(acts):
			text := ""
			if r.IntN(2) == 0 {
				text = fmt.Sprint(r.IntN(90))
			}
			m.Do(cmd(operator, machine.SetSignal{Quantity: held[r.IntN(len(held))], Text: text}))
		default:
			clk.Advance(time.Duration(r.Int64N(int64(20 * time.Second))))
		}
	}
}

// FuzzSteps drives a signal rig through commands and advances drawn from a seed. A plain map, to which each batch is
// applied as published, is the oracle: after every step the machine holds exactly what the map does, every event
// changes the key it names, and every view taken earlier still reads as the map did then.
func FuzzSteps(f *testing.F) {
	for _, seed := range []uint64{1, 2, 3, 42, 1 << 40} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, seed uint64) {
		m, step := stepper(t, seed)
		oracle := holding(t, m)
		type taken struct {
			view machine.Instant
			vals map[statekey.Key]machine.Value
		}
		var views []taken
		var after uint64
		for range 60 {
			step()
			for _, b := range since(t, m, after) {
				for _, e := range b.Events {
					if was, had := oracle[e.Key]; e.Gone && !had || !e.Gone && had && was == e.Value {
						t.Fatalf("seq %d changes nothing of %s", e.Seq, e.Key)
					}
					fold(oracle, machine.Batch{Events: []machine.Event{e}})
				}
				after = b.Last()
			}
			if got := holding(t, m); !maps.Equal(got, oracle) {
				t.Fatalf("after seq %d the machine holds %v, its batches say %v", after, got, oracle)
			}
			views = append(views, taken{m.View(), maps.Clone(oracle)})
		}
		for _, v := range views {
			for k, want := range v.vals {
				if got, ok := v.view.Value(k); !ok || got != want {
					t.Fatalf("a view of seq %d reads %s as %+v, %v; it read %+v", v.view.Seq(), k, got, ok, want)
				}
			}
			for k := range oracle {
				if _, had := v.vals[k]; !had {
					if got, ok := v.view.Value(k); ok {
						t.Fatalf("a view of seq %d holds %s = %+v, which it lacked", v.view.Seq(), k, got)
					}
				}
			}
		}
	})
}

// Readers during a long advance see each step whole: a view stands at the end of a batch and reads what the batches up
// to it say, and Events hands out whole batches, each following the last. The advance goes in chunks, and each waits
// until every reader has seen where the last left the machine, so that readers see many steps however few CPUs run.
func TestReadersSeeWholeSteps(t *testing.T) {
	clk := clock.NewDriven(epoch)
	hw := manyHardware(100, noised)
	m := build(t, rigOpts{clk: clk, hw: hw, state: sigOn()})
	start := holding(t, m)
	keys := make([]statekey.Key, 0, len(hw.Signals))
	for id := range hw.Signals {
		keys = append(keys, statekey.Quantity(id))
	}
	type seen struct {
		seq  uint64
		vals []machine.Value
	}
	stop := make(chan struct{})
	var wg sync.WaitGroup
	views := make([][]seen, 3)
	latest := make([]atomic.Uint64, len(views))
	moved := make(chan struct{}, len(views))
	for i := range views {
		wg.Go(func() {
			for {
				v := m.View()
				s := seen{seq: v.Seq(), vals: make([]machine.Value, len(keys))}
				for j, k := range keys {
					s.vals[j], _ = v.Value(k)
				}
				views[i] = append(views[i], s)
				latest[i].Store(s.seq)
				select {
				case moved <- struct{}{}:
				default:
				}
				bs, more, _ := m.Events(s.seq)
				if len(bs) > 0 {
					continue
				}
				select {
				case <-stop:
					return
				case <-more:
				}
			}
		})
	}
	var torn []string
	wg.Go(func() {
		var after uint64
		for {
			bs, more, ok := m.Events(after)
			for _, b := range bs {
				for j, e := range b.Events {
					if e.Seq != b.Events[0].Seq+uint64(j) || j == 0 && ok && e.Seq > after+1 {
						torn = append(torn, fmt.Sprintf("the batch at %v is not whole", b.At))
					}
				}
				after = b.Last()
			}
			select {
			case <-stop:
				return
			case <-more:
			}
		}
	})
	for range 120 {
		clk.Advance(10 * time.Second)
		head := m.View().Seq()
		for i := range latest {
			for latest[i].Load() < head {
				<-moved
			}
		}
	}
	close(stop)
	wg.Wait()
	if len(torn) > 0 {
		t.Fatal(torn[0])
	}
	at := map[uint64]map[statekey.Key]machine.Value{0: start}
	state := maps.Clone(start)
	for _, b := range allBatches(t, m) {
		fold(state, b)
		at[b.Last()] = maps.Clone(state)
	}
	steps := map[uint64]struct{}{}
	for _, vs := range views {
		for _, s := range vs {
			want, ok := at[s.seq]
			if !ok {
				t.Fatalf("a view stands at seq %d, inside a batch", s.seq)
			}
			for j, k := range keys {
				if s.vals[j] != want[k] {
					t.Fatalf("the view of seq %d reads %s as %+v, its batches say %+v", s.seq, k, s.vals[j], want[k])
				}
			}
			if s.seq > 0 {
				steps[s.seq] = struct{}{}
			}
		}
	}
	if len(steps) < 100 || len(at) < 1000 {
		t.Fatalf("views of %d steps of %d: the readers saw no long advance", len(steps), len(at))
	}
}

// decliner is a controller's hook that declines one in four of its commands and, told of a step not of its own
// landing, lands one or two commands at once: nested commits inside the writer's step.
type decliner struct {
	r     *rand.Rand
	depth int
}

func (h *decliner) Take(asked []machine.Asked, _ time.Time) (declined []int, _ func()) {
	for i := range asked {
		if h.r.IntN(4) == 0 {
			declined = append(declined, i)
		}
	}
	return declined, nil
}

func (h *decliner) Took(_ machine.Command, _ time.Time, _ []statekey.Key, _ machine.Instant,
	apply func(machine.Command) machine.Result) {
	if h.depth > 0 || h.r.IntN(3) != 0 {
		return
	}
	h.depth++
	defer func() { h.depth-- }()
	acts := []machine.Command{
		cmd(bmc, machine.Power{Computer: "host", Op: machine.Off}),
		cmd(bmc, machine.Power{Computer: "host", Op: machine.On}),
		cmd(bmc, machine.Reset{Target: "host", Class: machine.HostReset}),
		cmd(operator, machine.SetSignal{Quantity: "gpu1.temp", Text: fmt.Sprint(h.r.IntN(90))}),
		cmd(operator, machine.SetSignal{Quantity: "gpu1.temp"}),
		cmd(operator, machine.SetSignal{Quantity: "fan1.rpm", Text: "1234"}),
		cmd(operator, machine.SetSignal{Quantity: "fan1.rpm"}),
	}
	for range 1 + h.r.IntN(2) {
		apply(acts[h.r.IntN(len(acts))])
	}
}

func (*decliner) Shown() {}

// hooked is a stepper with a decliner on the controller, and steps of the controller's own and restores of earlier
// snapshots between the stepper's. fan1.rpm, the signal evaluated first, is held and released among them.
func hooked(t testing.TB, seed uint64) (*machine.Core, func()) {
	m, step := stepper(t, seed)
	m.Hook("bmc", &decliner{r: rand.New(rand.NewPCG(seed, 99))})
	r := rand.New(rand.NewPCG(seed, 7))
	var snaps [][]byte
	return m, func() {
		switch r.IntN(10) {
		case 0:
			snaps = append(snaps, saved(t, m))
		case 1:
			if len(snaps) > 0 {
				mustRestore(t, m, snaps[r.IntN(len(snaps))])
			}
		case 2:
			m.Do(cmd(bmc, machine.Power{Computer: "host", Op: machine.Off}))
		case 3:
			text := ""
			if r.IntN(2) == 0 {
				text = fmt.Sprint(r.IntN(50))
			}
			m.Do(cmd(operator, machine.SetSignal{Quantity: []string{"fan1.rpm", "gpu1.s1"}[r.IntN(2)], Text: text}))
		default:
			step()
		}
	}
}

// Seeded runs publish what they published before a tick sampled signals by place and views shared structure: the digest
// of their batches and final snapshots, as that code gave it but for the fraction of a second that a boot progress is now
// stamped with, and for the signals being read from the start on and as their part gets its power back, pins every sample
// and every change. That a machine has not booted yet, which that code did not tell, is left out, and that its first boot settles
// its baseline, which it did not tell either, is in; and that a computer that is off already counts no reset, which that code had
// it do. The hooked runs nest commits inside steps, decline some, and restore.
func TestSeededRuns(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name         string
		run          func(testing.TB, uint64) (*machine.Core, func())
		seeds, steps int
		want         string
	}{
		{"plain", stepper, 20, 100, "1cbdee475f01b62cd1445e48015a924ffaff0430e9a1aece51babc496d20c705"},
		{"hooked", hooked, 30, 150, "1103c7403e345e23336345683025365622137741391c37be1833fce3c2650107"},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := sha256.New()
			enc := json.NewEncoder(h)
			for seed := range uint64(c.seeds) {
				m, step := c.run(t, seed)
				for range c.steps {
					step()
				}
				blob := strings.Replace(string(saved(t, m)), `,"setup":true`, "", 1)
				if err := enc.Encode([]any{allBatches(t, m), blob}); err != nil {
					t.Fatal(err)
				}
				m.Stop()
			}
			if got := hex.EncodeToString(h.Sum(nil)); got != c.want {
				t.Errorf("seeded runs digest to %s, want %s", got, c.want)
			}
		})
	}
}

func TestEvents(t *testing.T) {
	t.Run("the stream keeps only the history it may, and says when it dropped some", func(t *testing.T) {
		m := build(t, rigOpts{history: 2})
		for _, v := range []string{"a", "b", "c", "d"} {
			mustDo(t, m, stageImage("gpu1", v), machine.Applied)
		}
		b, more, ok := m.Events(0)
		if ok || more == nil {
			t.Errorf("Events(0) ok %v, more %v: want dropped history reported and a channel", ok, more)
		}
		wantBatches(t, b, batch(stageImage("gpu1", "c"), epoch, set(gpuStaged, "c")),
			batch(stageImage("gpu1", "d"), epoch, set(gpuStaged, "d")))
		if b, _, ok := m.Events(2); !ok || len(b) != 2 {
			t.Errorf("Events(2) = %d batches, ok %v; want both kept and nothing dropped", len(b), ok)
		}
		if b, _, ok := m.Events(1); ok || len(b) != 2 {
			t.Errorf("Events(1) = %d batches, ok %v; want both kept and the one after 1 reported dropped", len(b), ok)
		}
		if b, more, ok := m.Events(100); !ok || len(b) != 0 || more == nil {
			t.Errorf("Events past the last = %d batches, ok %v, more %v; want none, nothing dropped, a channel", len(b), ok, more)
		}
	})
	t.Run("an after inside a batch returns the batch whole", func(t *testing.T) {
		m := build(t, rigOpts{})
		mustDo(t, m, feedOff, machine.Applied)
		whole := allBatches(t, m)
		if len(whole) != 1 || len(whole[0].Events) < 4 {
			t.Fatalf("the feed published %+v, want one cascade of several events", whole)
		}
		last := whole[0].Last()
		if b := since(t, m, 3); len(b) != 1 || len(b[0].Events) != len(whole[0].Events) || b[0].Events[0].Seq != 1 {
			t.Errorf("Events(3) = %+v, want the whole cascade from 1", b)
		}
		if b := since(t, m, last); len(b) != 0 {
			t.Errorf("Events after the last = %+v, want none", b)
		}
	})
	t.Run("the channel closes when the next batch is published, and not before", func(t *testing.T) {
		m := build(t, rigOpts{})
		_, more, ok := m.Events(0)
		if !ok {
			t.Fatal("a new machine reports dropped history")
		}
		if more == nil {
			t.Fatal("no channel to wait on")
		}
		select {
		case <-more:
			t.Fatal("the channel closed with nothing published")
		default:
		}
		mustDo(t, m, cmd(operator, machine.Feed{Feed: "feed-a", On: true}), machine.Applied)
		select {
		case <-more:
			t.Fatal("the channel closed for a command that published nothing")
		default:
		}
		mustDo(t, m, stageImage("gpu1", "x"), machine.Applied)
		waitMore(t, more)
	})
	t.Run("a batch read is the reader's own", func(t *testing.T) {
		m := build(t, rigOpts{})
		mustDo(t, m, feedOff, machine.Applied)
		b := allBatches(t, m)
		b[0].Events[0].Value = valid(canary)
		if again := allBatches(t, m); again[0].Events[0].Value == valid(canary) {
			t.Error("a reader's change to a batch reached the stream")
		}
	})
}

// The last change of each key held is what the whole history tells, however little of it the machine keeps.
func TestLastChange(t *testing.T) {
	run := func(history int) *machine.Core {
		clk := clock.NewDriven(epoch)
		m := build(t, rigOpts{hw: sigHardware(), state: sigOn(), clk: clk, history: history})
		clk.Advance(5 * time.Second)
		applied(t, m, cmd(machine.Source{Kind: machine.Operator}, machine.Feed{Feed: "feed-a"}))
		clk.Advance(5 * time.Second)
		applied(t, m, cmd(machine.Source{Kind: machine.Operator}, machine.Feed{Feed: "feed-a", On: true}))
		clk.Advance(time.Minute)
		return m
	}
	want := map[statekey.Key]uint64{}
	for _, b := range allBatches(t, run(1<<16)) {
		for _, e := range b.Events {
			want[e.Key] = e.Seq
		}
	}
	m := run(1)
	kept, _, whole := m.Events(0)
	if power := statekey.Region("host", statekey.PowerRegion); want[power] == 0 {
		t.Fatalf("the last changes %v tell of none of %s", want, power)
	}
	if whole || want[gpuTemp] == 0 || want[gpuTemp] > kept[0].Events[0].Seq || want[fanRPM] == want[gpuTemp] {
		t.Fatalf("the last changes %v are not both of a history dropped and of one kept", want)
	}
	for k := range holding(t, m) {
		if got := m.LastChange(k); got != want[k] {
			t.Errorf("the last change of %s is %d, want %d", k, got, want[k])
		}
	}
}

// The machine forgets the changes of a key that is gone, but for a quantity's, so that names that come and go add up to nothing.
func TestLastChangeGone(t *testing.T) {
	m := build(t, rigOpts{})
	k := statekey.Unplugged("host", "eth0")
	for _, out := range []bool{true, false} {
		applied(t, m, cmd(machine.Source{Kind: machine.Operator}, machine.Cable{Computer: "host", Port: "eth0", Out: out}))
		if got := m.LastChange(k); (got != 0) != out {
			t.Errorf("with the cable out %t its last change is %d", out, got)
		}
	}
}
