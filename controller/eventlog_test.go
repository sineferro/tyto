// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/clock/clocktest"
	"github.com/sineferro/libhootl/testing/await"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/null"
)

// history is a machine whose events are fixed, and which may have dropped those before them.
type history struct {
	machine.Machine
	batches []machine.Batch
	whole   bool
	at      uint64
}

func (h *history) Events(uint64) ([]machine.Batch, <-chan struct{}, bool) {
	return h.batches, nil, h.whole
}
func (h *history) View() machine.Instant { return seqAt(h.at) }

type seqAt uint64

func (seqAt) Alarms() []machine.Alarm  { return nil }
func (seqAt) Standing() []statekey.Key { return nil }

func (s seqAt) Now() time.Time                           { return time.Time{} }
func (s seqAt) Seq() uint64                              { return uint64(s) }
func (s seqAt) Value(statekey.Key) (machine.Value, bool) { return machine.Value{}, false }

// A log takes each machine event once, from those after the last it took; where the machine has dropped some of those,
// it takes none of what is left and goes on from the machine's present.
func TestSyncTakesEachEventOnce(t *testing.T) {
	out := func(seq uint64) machine.Event {
		return machine.Event{Seq: seq, Change: stood("out", "f:p.absent", "")}
	}
	model := platform.LogModel{Capacity: 8, Full: "wrap", Entries: map[string]platform.LogEntry{
		"out": {}}}
	for _, c := range []struct {
		name          string
		whole         bool
		seq           uint64
		events        []machine.Event
		want, wantSeq uint64
	}{
		{"events after the last taken are taken", true, 1, []machine.Event{out(2), out(3)}, 2, 3},
		{"an event taken before is not taken again", true, 2, []machine.Event{out(2), out(3)}, 1, 3},
		{"a history the machine dropped part of is skipped to the present", false, 1, []machine.Event{out(5)}, 0, 9},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := &grown{EventLog: EventLog{Name: "sel", Model: model}, next: 1}
			b := &logbook{m: &history{batches: []machine.Batch{{Events: c.events}}, whole: c.whole, at: 9},
				clk: clock.NewDriven(time.Unix(0, 0)), seq: c.seq, logs: []*grown{g},
				seen: seenIn("sel", model)}
			b.sync()
			if uint64(len(g.added)) != c.want || b.seq != c.wantSeq {
				t.Errorf("took %d entries and is at %d, want %d at %d", len(g.added), b.seq, c.want, c.wantSeq)
			}
		})
	}
}

// A controller whose boot ended in what the machine dropped tells again of the alarms that stand now, and of none that stood
// before.
func TestSkipTellsOfNoAlarmThatIsOver(t *testing.T) {
	model := platform.LogModel{Capacity: 8, Full: "wrap", Entries: map[string]platform.LogEntry{"hot": {}}}
	told := toldIn("sel", model)
	told.Own["hot"].Log[0].Standing = true
	clk := clock.NewDriven(time.Unix(100, 0))
	g := &grown{EventLog: EventLog{Name: "sel", Model: model}, next: 1}
	over, now := stood("hot", "f:a.absent", ""), stood("hot", "f:b.absent", "")
	b := &logbook{m: &skipped{holds: now}, clk: clk, logs: []*grown{g}, booting: true, until: time.Unix(50, 0),
		seen: alarms{Alarms: told, has: told.Own, stand: map[statekey.Key]string{over.Key: ""}}}
	b.sync()
	if len(g.added) != 1 || g.added[0].Of.Key != "f:b.absent" {
		t.Errorf("the log has %+v, want one entry of b", g.added)
	}
}

// skipped is a machine that dropped what it did, and holds one key.
type skipped struct {
	history
	holds machine.Change
}

func (s *skipped) View() machine.Instant { return holding{seqAt(9), s.holds} }

type holding struct {
	seqAt
	is machine.Change
}

func (h holding) Standing() []statekey.Key { return []statekey.Key{h.is.Key} }

func (h holding) Value(k statekey.Key) (machine.Value, bool) { return h.is.Value, k == h.is.Key }

// The logs take one entry of a reset that a client asks for, of the answer to it alone: ahead of what it does, and not of the
// same reset by another before or after it.
func TestAskedReset(t *testing.T) {
	entry := func(event string) platform.LogEntry {
		return platform.LogEntry{On: []platform.LogTrigger{{Event: event}}}
	}
	model := platform.LogModel{Capacity: 8, Full: "wrap", Entries: map[string]platform.LogEntry{
		"cycled": entry("dc-cycle"), "skipped": entry(platform.LogCycleSkipped),
		"off": {}}}
	cycle := machine.Command{From: machine.Source{Kind: machine.Controller, ID: "bmc"},
		Act: machine.Reset{Target: "host", Class: machine.DCCycle}}
	done := func(seq uint64) machine.Batch {
		return machine.Batch{Cause: cycle, Events: []machine.Event{{Seq: seq, Change: stood("off", "host.power", "")}}}
	}
	applied := func(constraint string) machine.Result {
		return machine.Result{Outcome: machine.Applied, Constraint: constraint}
	}
	for _, c := range []struct {
		name                  string
		before, during, after []machine.Batch
		answer                machine.Result
		down                  bool
		want                  []string
	}{
		{"one that begins", nil, []machine.Batch{done(1)}, nil, applied(""), false, []string{"cycled", "off"}},
		{"one that begins after another's", []machine.Batch{done(1)}, []machine.Batch{done(2)}, nil, applied(""), false,
			[]string{"off", "cycled", "off"}},
		{"one skipped after another's", []machine.Batch{done(1)}, nil, nil, applied(machine.Skipped), false,
			[]string{"off", "skipped"}},
		{"one under way, before another's", nil, nil, []machine.Batch{done(1)}, applied(machine.InTransition), false,
			[]string{"off"}},
		{"one out of reach", nil, nil, nil, machine.Result{Outcome: machine.Unreachable}, false, nil},
		{"one skipped by a controller that has gone down", nil, nil, nil, applied(machine.Skipped), true, nil},
		{"one that begins as the controller goes down", nil, []machine.Batch{done(1)}, nil, applied(""), true, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := &grown{EventLog: EventLog{Name: "sel", Model: model}, next: 1}
			h := &history{batches: c.before, whole: true}
			b := &logbook{m: h, clk: clock.NewDriven(time.Unix(0, 0)), logs: []*grown{g}, crashed: c.down,
				seen: seenIn("sel", model)}
			b.asks(cycle, "dc-cycle")
			h.batches = slices.Concat(h.batches, c.during)
			b.answered(c.answer)
			h.batches = slices.Concat(h.batches, c.after)
			b.sync()
			var got []string
			for _, a := range g.added {
				got = append(got, a.Entry)
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("the log took %q, want %q", got, c.want)
			}
		})
	}
}

// A hold puts off what the logs take until its release: what the machine did before it is the controller's, and what it
// does meanwhile is taken on release, unless the release boots the controller, which lost its power with those events.
func TestHoldPutsOffTheLogs(t *testing.T) {
	at := time.Unix(0, 0)
	out := machine.Batch{At: at, Events: []machine.Event{{Seq: 1, Change: stood("out", "f:p.absent", "")}}}
	model := platform.LogModel{Capacity: 8, Full: "wrap", Entries: map[string]platform.LogEntry{
		"out": {}}}
	for _, c := range []struct {
		name           string
		before, during []machine.Batch
		reboot         bool
		want           int
	}{
		{"what happens while held is taken on release", nil, []machine.Batch{out}, false, 1},
		{"what happened before a hold is kept through a reboot", []machine.Batch{out}, nil, true, 1},
		{"what happens while held is lost to a reboot", nil, []machine.Batch{out}, true, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := &grown{EventLog: EventLog{Name: "sel", Model: model}, next: 1}
			h := &history{batches: c.before, whole: true}
			b := &logbook{m: h, clk: clock.NewDriven(at), logs: []*grown{g}, seen: seenIn("sel", model)}
			b.hold()
			h.batches = slices.Concat(c.before, c.during)
			if c.reboot {
				b.rebooted(at.Add(time.Minute))
			}
			b.release()
			if len(g.added) != c.want {
				t.Errorf("the log took %d entries, want %d", len(g.added), c.want)
			}
		})
	}
}

// A restore takes a log's state only where it names each log once, of a count of captured entries, an id it appends next
// and entries dated, each id above the one before and below the next.
func TestCheckLogs(t *testing.T) {
	at := time.Unix(1, 0)
	ok := SavedLog{Name: "sel", Captured: 0, Next: 3, Entries: []AppendedEntry{{ID: 1, At: at}, {ID: 2, At: at}}}
	if err := (&logbook{}).check([]SavedLog{ok}); err != nil {
		t.Errorf("check of a well formed log = %v, want nil", err)
	}
	unsaid := &AlarmEntry{Alarm: "a", LogEntry: platform.LogEntry{EntryType: "Event", Message: "m"}}
	for name, ks := range map[string][]SavedLog{
		"a log named twice":         {ok, ok},
		"a negative count captured": {{Name: "sel", Captured: -1, Next: 1}},
		"no id next":                {{Name: "sel", Next: 0}},
		"entries out of order":      {{Name: "sel", Next: 3, Entries: []AppendedEntry{{ID: 2, At: at}, {ID: 1, At: at}}}},
		"an entry at the next id":   {{Name: "sel", Next: 2, Entries: []AppendedEntry{{ID: 2, At: at}}}},
		"an alarm's of no severity": {{Name: "sel", Next: 2, Entries: []AppendedEntry{{ID: 1, At: at, Of: unsaid}}}},
		"an entry of no date":       {{Name: "sel", Next: 2, Entries: []AppendedEntry{{ID: 1}}}},
	} {
		if err := (&logbook{}).check(ks); err == nil {
			t.Errorf("check of %s = nil, want refused", name)
		}
	}
}

// running is a driven clock that reads a second later each time it is read.
type running struct {
	*clock.Driven
	looks time.Duration
}

func (c *running) Now() time.Time {
	c.looks++
	return c.Driven.Now().Add((c.looks - 1) * time.Second)
}

// A controller comes up once its boot ends, whichever of its own looks at the clock the end falls between.
func TestRebootEndsBetweenLooks(t *testing.T) {
	at := time.Unix(0, 0)
	for boot := range 6 {
		clk := &running{Driven: clock.NewDriven(at)}
		b := &logbook{m: &history{whole: true}, clk: clk}
		b.rebooted(at.Add(time.Duration(boot) * time.Second))
		clk.Advance(time.Minute)
		if b.booting {
			t.Errorf("a boot of %d s never ended", boot)
		}
	}
}

// ran is a clock that tells of each function armed at an instant, or after a time, once it has run.
type ran struct {
	*clocktest.Stepping
	done chan struct{}
}

func (c ran) tells(f func()) func() {
	return func() {
		f()
		c.done <- struct{}{}
	}
}

func (c ran) AfterFunc(d time.Duration, f func()) clock.Timer {
	return c.Stepping.AfterFunc(d, c.tells(f))
}

func (c ran) AfterFuncAt(at time.Time, f func()) clock.Timer {
	return c.Stepping.AfterFuncAt(at, c.tells(f))
}

// woke waits for the function of the timer armed as during went by, having advanced the clock the rest of the way to after.
func (c ran) woke(t *testing.T, after, during time.Duration) {
	t.Helper()
	if left := c.Left(); left != 0 {
		t.Fatalf("no timer was armed to advance %v in", during)
	}
	c.Advance(after - during)
	await.Within(t, c.done, fmt.Sprintf("what the timer runs, advanced by %v as it was armed, and to %v", during, after))
}

// The logs look at the machine at the instant a boot ends, whatever the clock is advanced by while the timer of it is armed.
func TestLogsWakeArmedAsTheClockMoves(t *testing.T) {
	for _, during := range []time.Duration{time.Minute, 20 * time.Second} {
		clk := ran{clocktest.NewStepping(time.Unix(0, 0)), make(chan struct{}, 1)}
		b := &logbook{m: &history{whole: true}, clk: clk, booting: true, until: time.Unix(60, 0)}
		clk.Next(during)
		b.mu.Lock()
		b.wakeAt(b.until)
		b.mu.Unlock()
		clk.woke(t, time.Minute, during)
	}
}

// A log that is no system event log holds its newest captured entries, and wraps the oldest away, however the capture
// lists them; once it changes it lists them oldest first.
func TestCapturedLogNewestFirst(t *testing.T) {
	t.Parallel()
	clk := clock.NewDriven(time.Unix(2000, 0))
	model := platform.LogModel{Capacity: 2, Full: "wrap", Entries: map[string]platform.LogEntry{"noted": {EntryType: "Oem"}}}
	s, err := New(logCapture([][2]string{entryAt("3", 30), entryAt("2", 20), entryAt("1", 10)}), testErrs, null.New(clk),
		clk, WithWrites(Writes{Forms: writeForms(), Logs: []EventLog{{"log", "/log", "/log/Entries", model}}}),
		WithBootTime("bmc", 0))
	testkit.Must(t, err)
	holds := func(id string) bool { _, held, _ := resourceOf(s.book.logs, "/log/Entries/"+id); return held }
	if !holds("3") || !holds("2") || holds("1") {
		t.Errorf("of 3, 2, 1 as captured the log holds 3 %t, 2 %t, 1 %t, want the newest two", holds("3"), holds("2"),
			holds("1"))
	}
	s.book.mu.Lock()
	s.book.append(s.book.logs[0], AppendedEntry{Entry: "noted"}, clk.Now())
	s.book.mu.Unlock()
	got, _, _ := resourceOf(s.book.logs, "/log/Entries")
	var ids []string
	for _, m := range memberItems(got.Body) {
		ids = append(ids, lastSegment(memberID(m)))
	}
	if want := []string{"3", "4"}; !slices.Equal(ids, want) || holds("2") {
		t.Errorf("after one entry wraps the log lists %q and holds 2 %t, want %q", ids, holds("2"), want)
	}
}
