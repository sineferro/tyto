// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/backend"
)

func clockSet(start uint64, to time.Duration) machine.Act {
	return machine.GuestClock{Computer: "host", Start: start, Offset: to}
}

// reading is what a test's machine clock says: the node's time and the RTC's offset from it, as each launch finds them.
type reading struct {
	mu     sync.Mutex
	at     time.Time
	offset time.Duration
}

func (c *reading) set(at time.Time, offset time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at, c.offset = at, offset
}

func (c *reading) read() (time.Time, time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at, c.offset
}

func (r *rig) clocked(c *reading) *VM {
	r.t.Helper()
	cfg := r.config()
	cfg.RTC = c.read
	return r.openWith(cfg)
}

// base is the date the process was told its RTC begins at, and whether it was told one.
func base(f *fake) (string, bool) {
	i := slices.Index(f.Args, "-rtc")
	if i < 0 || i+1 >= len(f.Args) {
		return "", false
	}
	return f.Args[i+1], true
}

// waitQueued returns once n words wait for the machine, which is so once the VM has taken every event before the nth.
func waitQueued(v *VM, n int) {
	v.mu.Lock()
	defer v.mu.Unlock()
	for len(v.queue) < n {
		v.cond.Wait()
	}
}

func TestClockStart(t *testing.T) {
	t.Run("a process starts its RTC at the machine clock as it is when it launches, by any order", func(t *testing.T) {
		r := newRig(t)
		c := &reading{at: epoch.Add(500 * time.Millisecond), offset: 36 * time.Hour}
		v := r.clocked(c)
		c.set(epoch.Add(time.Hour+999*time.Millisecond), -90*time.Minute)
		f := r.start(v, 1)
		if got, _ := base(f); got != "base=2026-12-19T08:30:00,clock=host" {
			t.Errorf("the first process was given %q", got)
		}
		f.GuestShutdown()
		r.wantTold(v, off(1))
		c.set(epoch.Add(2*time.Hour), 36*time.Hour)
		v.Do(order(backend.Reset, 1))
		g := r.next()
		if got, _ := base(g); got != "base=2026-12-20T23:00:00,clock=host" {
			t.Errorf("the process a reset launched was given %q", got)
		}
		g.Sync()
		c.set(epoch.Add(3*time.Hour), 0)
		v.Do(order(backend.Start, 2))
		h := r.next()
		if got, _ := base(h); got != "base=2026-12-19T12:00:00,clock=host" {
			t.Errorf("the process a start launched was given %q", got)
		}
	})
	t.Run("a VM that is given no clock leaves the program its own", func(t *testing.T) {
		r := newRig(t)
		v := r.open()
		f := r.start(v, 1)
		if got, ok := base(f); ok {
			t.Errorf("the process was given %q", got)
		}
		f.Event("RTC_CHANGE", `{"offset": 7200}`)
		f.GuestReset()
		f.Sync()
		r.wantTold(v, guestReset(1))
	})
}

func TestClockSet(t *testing.T) {
	const hours = time.Hour
	t.Run("a set is told as the offset the process started with plus the program's, for its own start", func(t *testing.T) {
		r := newRig(t)
		c := &reading{at: epoch, offset: 5 * hours}
		v := r.clocked(c)
		f := r.start(v, 1)
		for _, c := range []struct {
			data string
			want time.Duration
		}{{`{"offset": 3600, "qom-path": "/machine/unattached/device[4]/rtc"}`, 6 * hours},
			{`{"offset": -2}`, 5*hours - 2*time.Second}, {`{"offset": 0}`, 5 * hours}} {
			f.Event("RTC_CHANGE", c.data)
			f.Sync()
			r.wantTold(v, clockSet(1, c.want))
		}
		c.set(epoch, 8*hours)
		f.GuestShutdown()
		r.wantTold(v, off(1))
		g := r.start(v, 2)
		g.Event("RTC_CHANGE", `{"offset": 60}`)
		g.Sync()
		r.wantTold(v, clockSet(2, 8*hours+time.Minute))
	})
	t.Run("an RTC written back at each boot, a second late each time, is never set", func(t *testing.T) {
		r := newRig(t)
		v := r.clocked(&reading{at: epoch, offset: 5 * hours})
		f := r.start(v, 1)
		for late := range int64(5) {
			f.Event("RTC_CHANGE", `{"offset": -`+itoa(late)+`}`)
			f.GuestReset()
			f.Sync()
			r.wantTold(v, guestReset(1))
		}
		f.Event("RTC_CHANGE", `{"offset": 3600}`)
		f.Sync()
		r.wantTold(v, clockSet(1, 6*hours))
	})
	t.Run("an offset that is not a whole number of seconds in bounds is not told", func(t *testing.T) {
		r := newRig(t)
		v := r.clocked(&reading{at: epoch})
		f := r.start(v, 1)
		over := int64(machine.MaxClockOffset/time.Second) + 1
		for _, data := range []string{`{"offset": 1.5}`, `{"offset": 1e3}`, `{"offset": "60"}`, `{"offset": null}`, `{}`, `[60]`,
			`"offset"`, `{"offset": 9223372036854775807}`, `{"offset": -9223372036854775808}`,
			`{"offset": ` + itoa(over) + `}`, `{"offset": -` + itoa(over) + `}`, `{"offset": 99999999999999999999}`, ``} {
			f.Event("RTC_CHANGE", orNull(data))
		}
		f.Event("RTC_CHANGE", `{"offset": `+itoa(over-1)+`}`)
		f.Sync()
		r.wantTold(v, clockSet(1, machine.MaxClockOffset))
	})
	t.Run("a guest that is off sets nothing", func(t *testing.T) {
		r := newRig(t)
		v := r.clocked(&reading{at: epoch})
		f := r.start(v, 1)
		f.GuestShutdown()
		r.wantTold(v, off(1))
		f.Event("RTC_CHANGE", `{"offset": 60}`)
		f.Die()
		v.settled(liveNone)
		r.wantTold(v)
	})
	t.Run("a machine that is slow to take a set is told the last of those that wait, and the rest in order", func(t *testing.T) {
		r := newRig(t)
		held := make(chan struct{})
		first := true
		r.verdict = func(a machine.Act) machine.Result {
			if _, set := a.(machine.GuestClock); set && first {
				first = false
				<-held
			}
			return machine.Result{Outcome: machine.Applied}
		}
		v := r.clocked(&reading{at: epoch})
		f := r.start(v, 1)
		f.Event("RTC_CHANGE", `{"offset": 100}`)
		<-r.told
		f.Event("RTC_CHANGE", `{"offset": 200}`)
		f.GuestReset()
		f.Event("RTC_CHANGE", `{"offset": 300}`)
		f.Event("RTC_CHANGE", `{"offset": 400}`)
		f.GuestReset()
		waitQueued(v, 3)
		close(held)
		r.wantTold(v, guestReset(1), clockSet(1, 400*time.Second), guestReset(1))
	})
	t.Run("a set by the next process takes no place of one by the last, which still waits", func(t *testing.T) {
		r := newRig(t)
		held := make(chan struct{})
		r.verdict = func(machine.Act) machine.Result { <-held; return machine.Result{Outcome: machine.Applied} }
		v := r.clocked(&reading{at: epoch})
		f := r.start(v, 1)
		f.GuestReset()
		<-r.told
		f.Event("RTC_CHANGE", `{"offset": 100}`)
		waitQueued(v, 1)
		g := r.start(v, 2)
		g.Event("RTC_CHANGE", `{"offset": 200}`)
		g.GuestReset()
		g.Sync()
		close(held)
		r.wantTold(v, clockSet(1, 100*time.Second), clockSet(2, 200*time.Second), guestReset(2))
	})
	t.Run("a process launched again by a reset goes on from a set that the machine has not heard", func(t *testing.T) {
		r := newRig(t)
		held := make(chan struct{})
		r.verdict = func(machine.Act) machine.Result { <-held; return machine.Result{Outcome: machine.Applied} }
		v := r.clocked(&reading{at: epoch})
		f := r.start(v, 1)
		f.GuestReset()
		<-r.told
		f.Event("RTC_CHANGE", `{"offset": 3600}`)
		f.GuestShutdown()
		waitQueued(v, 2)
		v.Do(backend.Order{Op: backend.Reset, Start: 1, Resets: 1})
		g := r.next()
		if got, _ := base(g); got != "base=2026-12-19T10:00:00,clock=host" {
			t.Errorf("the process launched again was given %q", got)
		}
		g.Event("RTC_CHANGE", `{"offset": 60}`)
		waitQueued(v, 3)
		if got, _ := base(r.start(v, 2)); got != "base=2026-12-19T09:00:00,clock=host" {
			t.Errorf("the process of the next start was given %q", got)
		}
		close(held)
		r.wantTold(v, clockSet(1, time.Hour), off(1), clockSet(1, time.Hour+time.Minute))
	})
	t.Run("the words that wait for the machine stay few however often the guest sets its clock", func(t *testing.T) {
		r := newRig(t)
		held := make(chan struct{})
		r.verdict = func(machine.Act) machine.Result { <-held; return machine.Result{Outcome: machine.Applied} }
		v := r.clocked(&reading{at: epoch})
		f := r.start(v, 1)
		f.Event("RTC_CHANGE", `{"offset": -60}`)
		<-r.told // the machine is held by the first, so that the last waits beside the reset
		for i := range 4 * maxTold {
			f.Event("RTC_CHANGE", `{"offset": `+itoa(int64(60*i))+`}`)
		}
		f.GuestReset()
		var n int
		// The reset, taken after every set, is queued; or, where the sets fill the queue, it would be dropped.
		within(t, "the reset", func() {
			v.mu.Lock()
			defer v.mu.Unlock()
			for !slices.ContainsFunc(v.queue, func(w told) bool { return w.act == guestReset(1) }) && v.words() < maxTold {
				v.cond.Wait()
			}
			n = len(v.queue)
		})
		close(held)
		if n > 2 {
			t.Errorf("%d words wait for the machine, want at most the last set and the reset", n)
		}
	})
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// orNull is data, or a null body where it is empty: the fake sends it as given.
func orNull(data string) string {
	if data == "" {
		return "null"
	}
	return data
}
