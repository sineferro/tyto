// SPDX-License-Identifier: BSD-3-Clause

package update

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

var armedAt = time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)

func TestLedgerExpect(t *testing.T) {
	d := func(i int) string { return fmt.Sprintf("%064x", i) }
	sets := map[string]string{"gpu.firmware": "v1"}
	t.Run("an expectation takes a digest and exactly one of sets and a refusal", func(t *testing.T) {
		l := NewLedger()
		for name, e := range map[string]Expectation{
			"no digest":          {Sets: sets},
			"a short digest":     {SHA256: "ab", Sets: sets},
			"an upper-case one":  {SHA256: strings.ToUpper(d(0xab)), Sets: sets},
			"one of 65 digits":   {SHA256: d(1) + "0", Sets: sets},
			"one with a prefix":  {SHA256: "x" + d(1), Sets: sets},
			"neither":            {SHA256: d(1)},
			"both":               {SHA256: d(1), Sets: sets, Refuse: "x"},
			"an empty version":   {SHA256: d(1), Sets: map[string]string{"gpu.firmware": ""}},
			"a refusal no name":  {SHA256: d(1), Refuse: "no name"},
			"too many sets keys": {SHA256: d(1), Sets: manyKeys(65)},
			"a version too long": {SHA256: d(1), Sets: map[string]string{"gpu.firmware": strings.Repeat("v", 257)}},
			"a key too long":     {SHA256: d(1), Sets: map[string]string{strings.Repeat("k", 257): "v"}},
		} {
			if _, err := l.Expect(e); !errors.Is(err, ErrExpectation) {
				t.Errorf("%s: Expect = %v, want ErrExpectation", name, err)
			}
		}
		if got := l.Report().Expected; len(got) != 0 {
			t.Errorf("refused expectations are held: %+v", got)
		}
	})
	t.Run("expectations are bounded, numbered once, and cleared by id or all", func(t *testing.T) {
		l := NewLedger()
		var ids []int
		for i := range 64 {
			id, err := l.Expect(Expectation{SHA256: d(i), Sets: sets})
			if err != nil {
				t.Fatal(err)
			}
			ids = append(ids, id)
		}
		if _, err := l.Expect(Expectation{SHA256: d(64), Sets: sets}); !errors.Is(err, ErrExpectFull) {
			t.Errorf("a 65th expectation = %v, want ErrExpectFull", err)
		}
		if _, err := l.Expect(Expectation{SHA256: d(3), Refuse: "x"}); !errors.Is(err, ErrExpectRepeat) {
			t.Errorf("a digest stated twice, with the ledger full = %v, want ErrExpectRepeat", err)
		}
		if err := l.ClearExpect(ids[5]); err != nil {
			t.Fatal(err)
		}
		if err := l.ClearExpect(ids[5]); !errors.Is(err, ErrNoExpect) {
			t.Errorf("clearing an id twice = %v, want ErrNoExpect", err)
		}
		if _, err := l.Expect(Expectation{SHA256: d(3), Refuse: "x"}); !errors.Is(err, ErrExpectRepeat) {
			t.Errorf("a digest stated twice = %v, want ErrExpectRepeat", err)
		}
		id, err := l.Expect(Expectation{SHA256: d(5), Sets: sets})
		if err != nil || slices.Contains(ids, id) {
			t.Errorf("a new expectation got id %d, %v, want an id never used", id, err)
		}
		l.ClearExpects()
		if got := l.Report().Expected; len(got) != 0 {
			t.Errorf("after clearing all %+v are held", got)
		}
	})
}

func manyKeys(n int) map[string]string {
	m := map[string]string{}
	for i := range n {
		m["k"+strconv.Itoa(i)+".firmware"] = "v"
	}
	return m
}

// What an armed refusal and an armed stall are held as: well formed, up to a bound, by ids that are never given twice.
func TestLedgerArms(t *testing.T) {
	for _, c := range []struct {
		name      string
		arm       func(l *Ledger, form, controller string, count int, after, span time.Duration) (int, error)
		form      string
		malformed []string // the forms it takes none of
		refused   error
		clear     func(l *Ledger, id int) error
		none      error
		clearAll  func(l *Ledger)
		listed    func(r Report) []int
	}{
		{"refusals", func(l *Ledger, form, controller string, count int, after, span time.Duration) (int, error) {
			return l.Refuse(Arming{Form: form, Controller: controller, Count: count, After: after, For: span}, armedAt)
		}, "bad-image", []string{"", "bad name"}, ErrArming, (*Ledger).ClearRefuse, errNoArm, (*Ledger).ClearRefuses,
			func(r Report) []int {
				ids := []int{}
				for _, a := range r.Armed {
					ids = append(ids, a.ID)
				}
				return ids
			}},
		{"stalls", func(l *Ledger, form, controller string, count int, after, span time.Duration) (int, error) {
			return l.Stall(Stalling{Phase: form, Controller: controller, Count: count, After: after, For: span}, armedAt)
		}, PhaseVerify, []string{"", PhaseDone}, errStalling, (*Ledger).ClearStall, errNoStall, (*Ledger).ClearStalls,
			func(r Report) []int {
				ids := []int{}
				for _, a := range r.Stalls {
					ids = append(ids, a.ID)
				}
				return ids
			}},
	} {
		t.Run(c.name, func(t *testing.T) {
			l := NewLedger()
			refuses := func(what, form, controller string, count int, after, span time.Duration) {
				t.Helper()
				if _, err := c.arm(l, form, controller, count, after, span); !errors.Is(err, c.refused) {
					t.Errorf("%s: %v, want %v", what, err, c.refused)
				}
			}
			for _, form := range c.malformed {
				refuses("the form "+strconv.Quote(form), form, "", 0, 0, 0)
			}
			refuses("a controller too long", c.form, strings.Repeat("c", 129), 0, 0, 0)
			refuses("a negative count", c.form, "", -1, 0, 0)
			refuses("a window before now", c.form, "", 0, -1, 0)
			refuses("a window of less than nothing", c.form, "", 0, 0, -time.Second)
			var ids []int
			for range 64 {
				id, err := c.arm(l, c.form, strings.Repeat("c", 128), 1, time.Minute, time.Hour)
				if err != nil {
					t.Fatalf("one within the bound: %v", err)
				}
				ids = append(ids, id)
			}
			if _, err := c.arm(l, c.form, "", 0, 0, 0); !errors.Is(err, ErrArmFull) {
				t.Errorf("a 65th: %v, want ErrArmFull", err)
			}
			if err := c.clear(l, ids[3]); err != nil {
				t.Errorf("clearing one: %v", err)
			}
			if err := c.clear(l, ids[3]); !errors.Is(err, c.none) {
				t.Errorf("clearing it again: %v, want %v", err, c.none)
			}
			if got := c.listed(l.Report()); !slices.Equal(got, slices.Delete(slices.Clone(ids), 3, 4)) {
				t.Errorf("the ledger lists %v, want all but %d", got, ids[3])
			}
			c.clearAll(l)
			if got := c.listed(l.Report()); len(got) != 0 {
				t.Errorf("after clearing all it lists %v", got)
			}
			if id, err := c.arm(l, c.form, "", 0, 0, 0); err != nil || slices.Contains(ids, id) {
				t.Errorf("one after the clear got id %d (%v), want one never given", id, err)
			}
		})
	}
}

// Which updates an armed entry applies to: both kinds match as one does.
func TestLedgerApplies(t *testing.T) {
	sets := []string{"gpu1", "board1"}
	for _, c := range []struct {
		name                  string
		controller, component string
		count                 int
		after, span, at       time.Duration
		want                  bool
	}{
		{name: "no scope", want: true},
		{name: "the controller", controller: "bmc", want: true},
		{name: "another controller", controller: "other"},
		{name: "a component it sets", component: "board1", want: true},
		{name: "a component it does not set", component: "nic1"},
		{name: "both, the component not matching", controller: "bmc", component: "nic1"},
		{name: "both, the controller not matching", controller: "other", component: "gpu1"},
		{name: "before the window", after: time.Hour, at: time.Hour - 1},
		{name: "in the window", after: time.Hour, span: time.Minute, at: time.Hour, want: true},
		{name: "past the window", span: time.Minute, at: time.Minute},
	} {
		t.Run(c.name, func(t *testing.T) {
			l, now := NewLedger(), armedAt.Add(c.at)
			_, err := l.Refuse(Arming{"x", c.controller, c.component, c.count, c.after, c.span}, armedAt)
			_, stallErr := l.Stall(Stalling{PhaseApply, c.controller, c.component, c.count, c.after, c.span}, armedAt)
			if err := errors.Join(err, stallErr); err != nil {
				t.Fatal(err)
			}
			if got := l.armedForm("bmc", sets, func(string) bool { return true }, now) == "x"; got != c.want {
				t.Errorf("the refusal applies: %v, want %v", got, c.want)
			}
			if _, phase := l.stalled("bmc", sets, now); (phase == PhaseApply) != c.want {
				t.Errorf("the stall is of phase %q, want it to apply: %v", phase, c.want)
			}
		})
	}
}

// Refusals meet updates in the order they were armed, each until its count is spent, and one of a form that the controller does
// not state is passed over with its count kept.
func TestLedgerRefusalsInOrder(t *testing.T) {
	l := NewLedger()
	for _, a := range []Arming{{Form: "unstated", Count: 1}, {Form: "first", Count: 1}, {Form: "second", Count: 2},
		{Form: "last"}} {
		if _, err := l.Refuse(a, armedAt); err != nil {
			t.Fatal(err)
		}
	}
	var got []string
	for range 5 {
		got = append(got, l.armedForm("bmc", nil, func(form string) bool { return form != "unstated" }, armedAt))
	}
	if want := []string{"first", "second", "second", "last", "last"}; !slices.Equal(got, want) {
		t.Errorf("the updates are refused by %v, want %v", got, want)
	}
	var applied []int
	for _, a := range l.Report().Armed {
		applied = append(applied, a.Applied)
	}
	if want := []int{0, 1, 2, 2}; !slices.Equal(applied, want) {
		t.Errorf("the entries applied %v times, want %v", applied, want)
	}
}

// A stall counts the updates that it holds, not those that it was chosen for, and its window ends no hold.
func TestLedgerHolds(t *testing.T) {
	l, woken := NewLedger(), []string{}
	wake := func(controller string) func() { return func() { woken = append(woken, controller) } }
	arms := func(s Stalling) int {
		t.Helper()
		id, err := l.Stall(s, armedAt)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	once := arms(Stalling{Phase: PhaseVerify, Count: 1, For: time.Minute})
	next := arms(Stalling{Phase: PhaseApply})
	for range 2 {
		if id, _ := l.stalled("bmc", nil, armedAt); id != once {
			t.Fatalf("an update is chosen for stall %d, want %d, whose count nothing it holds has spent", id, once)
		}
	}
	if !l.holding(once, "bmc", wake("bmc")) || l.holding(once, "bmc", wake("bmc")) {
		t.Error("a stall with a count of one holds the first of two updates chosen for it, and only that")
	}
	if id, _ := l.stalled("bmc", nil, armedAt); id != next {
		t.Errorf("once its count is spent an update is chosen for stall %d, want the next, %d", id, next)
	}
	for range 2 {
		if !l.holding(next, "psu", wake("psu")) {
			t.Error("a stall with no count did not hold an update")
		}
	}
	if err := l.ClearStall(next + 1); !errors.Is(err, errNoStall) || len(woken) != 0 {
		t.Errorf("clearing no stall: %v, and it woke %v", err, woken)
	}
	if err := l.ClearStall(once); err != nil || l.armedStall(once) || !l.armedStall(next) {
		t.Errorf("clearing one of two stalls: %v, armed %v and %v", err, l.armedStall(once), l.armedStall(next))
	}
	if slices.Sort(woken); !slices.Equal(woken, []string{"bmc", "psu"}) {
		t.Errorf("the clear woke %v, want each controller that held an update, once", woken)
	}
	if l.holding(once, "bmc", wake("bmc")) {
		t.Error("a stall that is cleared held an update")
	}
}

// What the ledger keeps of the runs: every one under way, the last 64 finished, and a count of each that ended in each way.
func TestLedgerRuns(t *testing.T) {
	l := NewLedger()
	begins := func() int { return l.begin("bmc", "push", armedAt) }
	ends := func(id int, state string, unmapped bool) {
		l.end(id, armedAt.Add(time.Minute), func(r *Run) { r.State, r.Unmapped = state, unmapped })
	}
	running := begins()
	l.move(running, func(r *Run) { r.Phase = PhaseVerify })
	first := begins()
	ends(first, RunRefused, true)
	if r := l.Report().Runs[1]; r.ID != first || r.Ended == nil || !r.Ended.Equal(armedAt.Add(time.Minute)) {
		t.Errorf("the run that ended is %+v, want run %d ended a minute after it began", r, first)
	}
	for _, state := range []string{RunInterrupted, RunAbandoned, RunCompleted} {
		ends(begins(), state, state == RunCompleted)
	}
	for range 60 {
		ends(begins(), RunCompleted, false)
	}
	if r := l.Report(); len(r.Runs) != 65 || r.Dropped != 0 {
		t.Fatalf("with 64 finished it holds %d runs and dropped %d, want 65 and none", len(r.Runs), r.Dropped)
	}
	for range 2 {
		ends(begins(), RunCompleted, false)
	}
	r := l.Report()
	if len(r.Runs) != 65 || r.Dropped != 2 || r.Runs[1].ID != first+2 || r.Runs[64].ID != first+65 {
		t.Errorf("with 66 finished it holds %d runs, from %d to %d past the first, and dropped %d; want 65, from %d to %d, and 2",
			len(r.Runs), r.Runs[1].ID, r.Runs[64].ID, r.Dropped, first+2, first+65)
	}
	if got := r.Runs[0]; got.ID != running || got.State != RunRunning || got.Phase != PhaseVerify || got.Ended != nil {
		t.Errorf("the run under way is %+v, want it kept in its verify", got)
	}
	if got, want := l.Counts(), (Counts{Running: 1, Refused: 1, Interrupted: 1, Unmapped: 1}); got != want {
		t.Errorf("the runs are counted %+v, want %+v with the dropped among them", got, want)
	}
}

// An empty ledger reports lists, and one is a copy.
func TestLedgerReport(t *testing.T) {
	l := NewLedger()
	if r := l.Report(); r.Expected == nil || r.Armed == nil || r.Stalls == nil || r.Runs == nil {
		t.Errorf("an empty ledger reports %+v, want empty lists", r)
	}
	id := l.begin("bmc", "push", armedAt)
	l.Report().Runs[0].State = RunRefused
	if r := l.Report().Runs[0]; r.ID != id || r.State != RunRunning {
		t.Errorf("a change of a report changed the run to %+v", r)
	}
	if a, b, other := l.task("bmc"), l.task("bmc"), l.task("psu"); a != 1 || b != 2 || other != 1 {
		t.Errorf("the Tasks are numbered %d and %d, and %d for another controller; want 1, 2 and 1", a, b, other)
	}
}

// FuzzRefuse holds that the ledger takes an armed refusal only if it is well formed, and then lists it as it was armed.
func FuzzRefuse(f *testing.F) {
	f.Add("bad-image", "bmc", "gpu1", 1, int64(0), int64(0))
	f.Add("x", "", "", 0, int64(time.Minute), int64(time.Hour))
	f.Add("bad name", "", "", 0, int64(0), int64(0))
	f.Add("x", "", "", -1, int64(0), int64(0))
	f.Add("x", "", "", 0, int64(-1), int64(0))
	f.Add("", "", "", 0, int64(0), int64(-1))
	f.Add("x", string(make([]byte, 129)), "", 0, int64(0), int64(0))
	f.Fuzz(func(t *testing.T, form, ctl, component string, count int, after, span int64) {
		l := NewLedger()
		a := Arming{Form: form, Controller: ctl, Component: component, Count: count, After: time.Duration(after),
			For: time.Duration(span)}
		id, err := l.Refuse(a, armedAt)
		got := l.Report().Armed
		if err != nil {
			if len(got) != 0 {
				t.Fatalf("Refuse(%+v) = %v and left %+v armed", a, err, got)
			}
			return
		}
		if len(got) != 1 || got[0].ID != id || got[0].Form != form || got[0].Controller != ctl || got[0].Component != component ||
			count < 0 || after < 0 || span < 0 {
			t.Fatalf("Refuse(%+v) = %d and listed %+v", a, id, got)
		}
		if err := l.ClearRefuse(id); err != nil || len(l.Report().Armed) != 0 {
			t.Fatalf("clearing %d: %v", id, err)
		}
	})
}
