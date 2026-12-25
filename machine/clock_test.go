// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/machinetest"
)

var hostClock = statekey.Region("host", statekey.ClockOffset)

func setClock(start uint64, by time.Duration) machine.Command {
	return cmd(guest, machine.GuestClock{Computer: "host", Start: start, Offset: by})
}

// clocked is a machine whose host a backend runs, and is on.
func clocked(t testing.TB) (*machine.Core, *machinetest.Backend) {
	t.Helper()
	m, _, b := backed(t, nil)
	applied(t, m, hostOn)
	return m, b
}

// backedAt is clocked on a node clock that reads at.
func backedAt(t testing.TB, at time.Time) (*machine.Core, *clock.Driven) {
	t.Helper()
	clk := clock.NewDriven(at)
	m := build(t, rigOpts{state: standby(), hosts: none(machine.OSHonours), clk: clk})
	if err := m.Attach("host", machinetest.NewBackend()); err != nil {
		t.Fatal(err)
	}
	return m, clk
}

func TestClockOffset(t *testing.T) {
	const year = 365 * 24 * time.Hour
	t.Run("the guest sets the RTC through a fake backend", func(t *testing.T) {
		m, _ := clocked(t)
		applied(t, m, setClock(1, 10*year))
		wantValue(t, m, hostClock, "315360000", "after the guest set its RTC ten years ahead")
		applied(t, m, setClock(1, 10*year+time.Second))
		wantValue(t, m, hostClock, "315360000", "a second off what it holds")
		seq := m.View().Seq()
		applied(t, m, setClock(1, 10*year-time.Second), setClock(1, 10*year))
		nothingPublished(t, m, seq, "a change of under two seconds")
		applied(t, m, setClock(1, 10*year+2*time.Second))
		wantValue(t, m, hostClock, "315360002", "two seconds off")
		applied(t, m, setClock(1, -time.Hour))
		wantValue(t, m, hostClock, "-3600", "set behind")
		applied(t, m, setClock(1, 0))
		if _, held := m.View().Value(hostClock); held {
			t.Error("an RTC that agrees with the node's clock again leaves an offset held")
		}
	})
	t.Run("a set told after a reset counts, since the reset leaves the RTC as it is", func(t *testing.T) {
		m, _ := clocked(t)
		applied(t, m, hostCycle(operator, machine.HostReset), setClock(1, year))
		wantValue(t, m, hostClock, "31536000", "a set from before the reset")
	})
	t.Run("a start that does not run, and a word from no guest of the computer's, change nothing", func(t *testing.T) {
		m, _ := clocked(t)
		seq := m.View().Seq()
		mustDo(t, m, setClock(2, year), machine.Refused)
		mustDo(t, m, setClock(0, year), machine.Refused)
		others := []machine.Source{operator, bmc, armBMC, sched, {Kind: machine.Computer}, {Kind: machine.Computer, ID: "arm"}}
		for _, from := range others {
			set := machine.GuestClock{Computer: "host", Start: 1, Offset: year}
			if got := m.Do(cmd(from, set)); got.Outcome == machine.Applied {
				t.Errorf("a clock set from %+v = %+v, want it refused", from, got)
			}
		}
		nothingPublished(t, m, seq, "words that are not the running guest's")
		timers := build(t, rigOpts{state: standby(), hosts: none(machine.OSHonours)})
		applied(t, timers, hostOn)
		mustDo(t, timers, setClock(1, year), machine.Unreachable)
		mustDo(t, m, cmd(guest, machine.GuestClock{Computer: "gone", Offset: year}), machine.Invalid)
	})
	t.Run("an offset the machine cannot hold is invalid, whatever the guest says", func(t *testing.T) {
		m, _ := clocked(t)
		seq := m.View().Seq()
		for name, by := range map[string]time.Duration{
			"past the bound":   machine.MaxClockOffset + time.Second,
			"before the bound": -machine.MaxClockOffset - time.Second,
			"not whole":        year + time.Millisecond,
			"before 1970":      -60 * year,
		} {
			if got := m.Do(setClock(1, by)); got.Outcome != machine.Invalid {
				t.Errorf("%s: %v = %+v, want invalid", name, by, got)
			}
		}
		nothingPublished(t, m, seq, "an offset out of bounds")
		late, _ := backedAt(t, time.Date(9900, 1, 1, 0, 0, 0, 0, time.UTC))
		applied(t, late, hostOn)
		mustDo(t, late, setClock(1, 99*year), machine.Applied)
		mustDo(t, late, setClock(1, 101*year), machine.Invalid)
	})
	t.Run("a region that is not a canonical offset in bounds is no state", func(t *testing.T) {
		m, _ := clocked(t)
		applied(t, m, setClock(1, year))
		blob := saved(t, m)
		if err := build(t, rigOpts{state: standby(), hosts: none(machine.OSHonours)}).Restore(bytes.NewReader(blob)); err != nil {
			t.Fatalf("a snapshot with an offset: %v", err)
		}
		for _, bad := range []string{"0", "007", "+5", "1.5", "x", "", "-0", "9999999999999"} {
			spoiled := bytes.Replace(blob, []byte(`"31536000"`), []byte(`"`+bad+`"`), 1)
			if bytes.Equal(spoiled, blob) {
				t.Fatal("the snapshot does not hold the offset in the form the test edits")
			}
			node := build(t, rigOpts{state: standby(), hosts: none(machine.OSHonours)})
			if err := node.Restore(bytes.NewReader(spoiled)); err == nil {
				t.Errorf("a snapshot holding %q was restored", bad)
			}
		}
	})
}

func TestClockOffsetKept(t *testing.T) {
	const ahead = 24 * time.Hour
	held := func(t *testing.T, m machine.Machine, why string) {
		t.Helper()
		wantValue(t, m, hostClock, "86400", why)
	}
	t.Run("T-HOST-023", func(t *testing.T) {
		m, clk, _ := backed(t, nil)
		applied(t, m, hostOn)
		clk.Advance(time.Hour)
		applied(t, m, setClock(1, ahead))
		applied(t, m, cmd(operator, machine.Power{Computer: "host", Op: machine.Off}))
		clk.Advance(time.Hour)
		held(t, m, "after the host was powered off")
		applied(t, m, cmd(operator, machine.Feed{Feed: "feed-a", On: false}))
		held(t, m, "after AC loss")
		applied(t, m, cmd(operator, machine.Feed{Feed: "feed-a", On: true}))
		clk.Advance(time.Hour)
		held(t, m, "after AC came back")
		applied(t, m, hostOn)
		clk.Advance(time.Hour)
		applied(t, m, cmd(operator, machine.Power{Computer: "host", Op: machine.Off}))
		clk.Advance(time.Hour)
		blob := saved(t, m)
		other := build(t, rigOpts{state: standby(), hosts: none(machine.OSHonours)})
		mustRestore(t, other, blob)
		held(t, other, "after a snapshot was restored")
		held(t, successor(t, m, rigOpts{state: standby(), hosts: none(machine.OSHonours)}), "on the machine that replaces it")
	})
	t.Run("a snapshot that holds none restores to none, and a machine that holds one is clear again", func(t *testing.T) {
		before, _ := clocked(t)
		blob := saved(t, before)
		m, _ := clocked(t)
		applied(t, m, setClock(1, ahead))
		mustRestore(t, m, blob)
		if _, held := m.View().Value(hostClock); held {
			t.Error("a restore of a snapshot with no offset left one held")
		}
	})
	t.Run("it is in the batch that changes it", func(t *testing.T) {
		m, _ := clocked(t)
		seq := m.View().Seq()
		applied(t, m, setClock(1, ahead))
		oneBatch(t, m, seq, set(hostClock, "86400"))
		if !strings.Contains(string(saved(t, m)), "86400") {
			t.Error("the snapshot does not hold the offset")
		}
	})
}

// A computer's dates say what its RTC was ahead by as they were made, and nothing of it while it agrees with the node's clock.
func TestClockStamps(t *testing.T) {
	m, clk := driven(t, rigOpts{state: standby(), hosts: none(machine.OSHonours)})
	if err := m.Attach("host", machinetest.NewBackend()); err != nil {
		t.Fatal(err)
	}
	applied(t, m, hostOn)
	applied(t, m, setClock(1, -time.Hour), hostOff)
	wantValue(t, m, hostSince, stampAt(epoch)+" host=-3600", "off after the guest set its RTC")
	clk.Advance(time.Second)
	applied(t, m, hostOn, setClock(2, 0), hostOff)
	wantValue(t, m, hostSince, stampAt(epoch.Add(time.Second)), "off after the guest set it right")
}

func TestStampOf(t *testing.T) {
	for _, c := range []struct {
		text, computer string
		ahead          time.Duration
		ok             bool
	}{
		{"2026-01-01T00:00:00.5Z", "host", 0, true},
		{"2026-01-01T00:00:00.5Z arm=60 host=-3600", "host", -time.Hour, true},
		{"2026-01-01T00:00:00.5Z arm=60 host=-3600", "arm", time.Minute, true},
		{"2026-01-01T00:00:00.5Z arm=60 host=-3600", "", 0, true},
		{"2026-01-01T00:00:00.5Z host=99999999999", "host", 0, false},
		{"2026-01-01T00:00:00.5Z host", "host", 0, false},
		{"2026-01-01T00:00:00.5Z host=60 ", "host", 0, false},
		{"noon host=60", "host", 0, false},
	} {
		at, ahead, ok := machine.StampOf(c.text, c.computer)
		if ok != c.ok || ahead != c.ahead || ok && !at.Equal(time.Date(2026, 1, 1, 0, 0, 0, 5e8, time.UTC)) {
			t.Errorf("%s for %q = %v, %v, %v, want %v, %v", c.text, c.computer, at, ahead, ok, c.ahead, c.ok)
		}
	}
}

// What an RTC was ahead by at an instant is told however much of its history the machine dropped, to the last few hundred sets.
func TestClockAt(t *testing.T) {
	m, clk := driven(t, rigOpts{state: standby(), hosts: none(machine.OSHonours), history: 1})
	if err := m.Attach("host", machinetest.NewBackend()); err != nil {
		t.Fatal(err)
	}
	applied(t, m, hostOn)
	want := func(after time.Duration, ahead time.Duration) {
		t.Helper()
		if got := m.ClockAt("host", epoch.Add(after)); got != ahead {
			t.Errorf("at %v the RTC is %v ahead, want %v", after, got, ahead)
		}
	}
	want(0, 0)
	const sets = 300
	for i := 1; i <= sets; i++ {
		clk.Advance(time.Second)
		applied(t, m, setClock(1, time.Duration(i)*time.Minute))
		if i == 2 {
			want(0, 0)
			want(time.Second-1, 0)
			want(time.Second, time.Minute)
			want(time.Hour, 2*time.Minute)
			if got := m.ClockAt("arm", epoch.Add(time.Hour)); got != 0 {
				t.Errorf("another computer's RTC is %v ahead", got)
			}
		}
	}
	want(sets*time.Second, sets*time.Minute)
	want((sets-200)*time.Second, (sets-200)*time.Minute)
	const oldest = sets - 256
	want(0, oldest*time.Minute) // what the oldest set that is kept changed
	applied(t, m, setClock(1, time.Hour), setClock(1, 0))
	want(sets*time.Second, 0)
}

// twiceSet is a hook that sets the RTC again in the step of the set it is told of.
type twiceSet struct{ first, then machine.Command }

func (*twiceSet) Take(machine.Command, []machine.Change, []statekey.Key, time.Time) bool { return true }
func (*twiceSet) Shown()                                                                 {}

func (h *twiceSet) Took(c machine.Command, _ time.Time, _ []statekey.Key, _ machine.Instant,
	apply func(machine.Command) machine.Result) {
	if c == h.first {
		apply(h.then)
	}
}

// Two sets of an RTC that readers see in one step each keep what the RTC was before it: the second, the first's.
func TestClockSetsOfOneStep(t *testing.T) {
	m, clk := driven(t, rigOpts{state: standby(), hosts: none(machine.OSHonours)})
	if err := m.Attach("host", machinetest.NewBackend()); err != nil {
		t.Fatal(err)
	}
	applied(t, m, hostOn)
	m.Hook("bmc", &twiceSet{setClock(1, time.Minute), setClock(1, 2*time.Minute)})
	clk.Advance(time.Second)
	applied(t, m, setClock(1, time.Minute))
	// Once the first of the two is dropped, the RTC before the sets kept is what the second changed.
	for i := range 255 {
		clk.Advance(time.Second)
		applied(t, m, setClock(1, time.Duration(i+3)*time.Minute))
	}
	if got := m.ClockAt("host", epoch); got != time.Minute {
		t.Errorf("before the sets kept the RTC is %v ahead, want what the first set made it", got)
	}
}
