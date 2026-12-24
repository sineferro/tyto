// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package emulated

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/emulated/emutest"
	"github.com/sineferro/tyto/emulated/gdbport"
	"github.com/sineferro/tyto/internal/qemu/qemutest"
)

const rtcAt = 0x1e781000

func clocked(within time.Duration) *platform.Recipe {
	r := recipe(within)
	r.Clock = &platform.RecipeClock{RTC: "two-counter", At: rtcAt}
	return r
}

// rtcWords are the two counters as the registers hold t.
func rtcWords(t time.Time) (uint32, uint32) {
	return uint32(t.Day()<<24 | t.Hour()<<16 | t.Minute()<<8 | t.Second()),
		uint32(t.Year()/100<<16 | t.Year()%100<<8 | int(t.Month()))
}

// xp is what the monitor answers for the counters holding t.
func xp(t time.Time) string {
	a, b := rtcWords(t)
	return fmt.Sprintf("000000001e781000: 0x%08x 0x%08x\r\n", a, b)
}

// wrote is the writes that set the counters to t: unlocked, the two counters, running.
func wrote(t time.Time) []gdbport.Word {
	a, b := rtcWords(t)
	return []gdbport.Word{{At: rtcAt + 16, Value: 2}, {At: rtcAt, Value: a}, {At: rtcAt + 4, Value: b},
		{At: rtcAt + 16, Value: 1}}
}

// dated is a controller whose machine clock is the test's, on an emulator with a debug port.
type dated struct {
	*rig
	c      *Controller
	port   *emutest.Port
	sets   chan time.Time
	resets chan struct{} // sent to once a reset has been taken off the monitor
	ticks  int           // the periodic timers seen armed
	due    time.Time     // when the last of them fires
}

func newDated(t *testing.T, rec *platform.Recipe, change ...func(*Config)) *dated {
	t.Helper()
	d := &dated{rig: newRig(t), sets: make(chan time.Time, 16), resets: make(chan struct{}, 64)}
	d.svc.status.Store(200)
	cfg := d.config(rec)
	cfg.Time, cfg.TimeSet = d.clk.Now, func(at time.Time) { d.sets <- at }
	cfg.onReset = func() { d.resets <- struct{}{} }
	for _, f := range change {
		f(&cfg)
	}
	d.c = d.openWith(cfg)
	return d
}

// ready starts the controller with its port listening, and has the service answer, so that no poll is armed after it.
func (d *dated) ready() *qemutest.Proc {
	d.t.Helper()
	d.port = emutest.NewPort(d.t, filepath.Join(d.dir, "gdb.sock"))
	f := d.start(d.c)
	d.settle()
	d.clk.AwaitArms(d.t, dateEvery, 1) // before the clock moves, so that when it fires is known
	d.due = d.clk.Now().Add(dateEvery)
	d.clk.Advance(pollEvery)
	if w := d.word(); w.Kind != Ready {
		d.t.Fatalf("told %+v", w.Word)
	}
	d.written()
	return f
}

// written is the next set of writes the port took.
func (d *dated) written() []gdbport.Word {
	d.t.Helper()
	select {
	case w := <-d.port.Writes:
		return w
	case <-time.After(failsafe):
		d.t.Fatal("nothing was written")
		return nil
	}
}

// idle returns once the periodic read has been armed again, which is once what woke the keeper is done with.
func (d *dated) idle() {
	d.t.Helper()
	d.ticks++
	d.clk.AwaitArms(d.t, dateEvery, d.ticks)
	if d.ticks > 1 {
		d.due = d.clk.Now().Add(dateEvery)
	}
}

// poll has the registers hold what read says of the time of the next periodic read, and runs the clock to it.
func (d *dated) poll(f *qemutest.Proc, read func(now time.Time) string) {
	d.t.Helper()
	f.Sync()
	f.Monitor(read(d.due))
	d.clk.Advance(d.due.Sub(d.clk.Now()))
	f.Await("human-monitor-command")
}

// confirm has the registers hold what read says of the time of the second read, and runs the clock to it.
func (d *dated) confirm(f *qemutest.Proc, armed int, read func(now time.Time) string) {
	d.t.Helper()
	d.clk.AwaitArms(d.t, dateConfirm, armed)
	f.Sync()
	f.Monitor(read(d.clk.Now().Add(dateConfirm)))
	d.clk.Advance(dateConfirm)
	f.Await("human-monitor-command")
}

func (d *dated) set() time.Time {
	d.t.Helper()
	select {
	case at := <-d.sets:
		return at
	case <-time.After(failsafe):
		d.t.Fatal("no set was taken")
		return time.Time{}
	}
}

func (d *dated) noSet() {
	d.t.Helper()
	if len(d.sets) > 0 {
		d.t.Fatalf("a set to %v was taken", <-d.sets)
	}
}

func (d *dated) taken(n int) {
	d.t.Helper()
	for range n {
		select {
		case <-d.resets:
		case <-time.After(failsafe):
			d.t.Fatal("a reset was not taken off the monitor")
		}
	}
}

func shifted(by time.Duration) func(time.Time) string {
	return func(now time.Time) string { return xp(now.Add(by)) }
}

func fixed(s string) func(time.Time) string { return func(time.Time) string { return s } }

// countLines is how many lines of the log hold text.
func countLines(log, text string) int { return strings.Count(log, text) }

const dateLine = "the date of the firmware's clock could not be set"

func TestDateWritten(t *testing.T) {
	t.Run("T-EMUC-034", func(t *testing.T) {
		t.Run("the date is written through the debug port before the firmware runs", func(t *testing.T) {
			d := newDated(t, clocked(time.Minute))
			d.port = emutest.NewPort(t, filepath.Join(d.dir, "gdb.sock"))
			held, release := d.port.Hold()
			d.c.Start()
			f := d.prog.Next()
			select {
			case <-held:
			case <-time.After(failsafe):
				t.Fatal("the port was not written to")
			}
			if saw := f.Sync(); slices.Contains(saw, "cont") {
				t.Errorf("the firmware was run before its date was written: %q", saw)
			}
			release()
			f.Await("cont")
			if got := d.written(); !slices.Equal(got, wrote(epoch)) {
				t.Errorf("wrote %x, want %x", got, wrote(epoch))
			}
			pair(t, f.Args, "-gdb", "unix:"+filepath.Join(d.dir, "gdb.sock")+",server=on,wait=off")
		})
		t.Run("and again at each reset, as the clock then reads", func(t *testing.T) {
			d := newDated(t, clocked(time.Minute))
			f := d.ready()
			d.idle()
			d.clk.Advance(2 * time.Second)
			f.FirmwareReset()
			if got := d.written(); !slices.Equal(got, wrote(epoch.Add(3*time.Second))) {
				t.Errorf("at the firmware's own reset wrote %x", got)
			}
			d.clk.Advance(time.Second)
			d.c.Reset()
			if got := d.written(); !slices.Equal(got, wrote(epoch.Add(4*time.Second))) {
				t.Errorf("at the operator's reset wrote %x", got)
			}
		})
		t.Run("a reset during a write has it written once more", func(t *testing.T) {
			d := newDated(t, clocked(time.Minute))
			f := d.ready()
			held, release := d.port.Hold()
			f.FirmwareReset()
			d.taken(1)
			<-held
			f.FirmwareReset()
			f.FirmwareReset()
			d.taken(2)
			release()
			d.written()
			d.written()
			d.c.Close()
			if len(d.port.Writes) > 0 {
				t.Error("two resets during one write had it written twice more")
			}
		})
		for _, c := range []struct {
			name, cause string
			mute        bool
		}{
			{"a port that is not there", "could not be reached", false},
			{"a port that does not answer", "did not answer in time", true},
		} {
			t.Run(c.name+" leaves the firmware without its date, said once, and the run goes on", func(t *testing.T) {
				d := newDated(t, clocked(time.Minute))
				var port *emutest.Port
				if c.mute {
					port = emutest.NewPort(t, filepath.Join(d.dir, "gdb.sock"))
					port.Mute()
				}
				wait := func(n int) {
					t.Helper()
					d.clk.AwaitArms(t, portBound, n)
					if port != nil {
						<-port.Muted
					}
					d.clk.Advance(portBound)
				}
				d.c.Start()
				f := d.prog.Next()
				wait(1)
				f.Await("cont")
				f.Sync()
				f.Monitor(xp(epoch.AddDate(3, 0, 0))) // nothing is read of a clock that was not set
				f.FirmwareReset()
				wait(2)
				f.Await("cont") // the port that was attached to may have left it stopped
				d.clk.AwaitArms(t, dateEvery, 1)
				armed := d.clk.Armed(dateEvery)
				d.clk.Advance(dateEvery)
				d.clk.AwaitArms(t, dateEvery, armed+1)
				if saw := f.Sync(); slices.Contains(saw, "human-monitor-command") {
					t.Errorf("the registers were read: %q", saw)
				}
				d.c.Close()
				d.noSet()
				log := d.log.String()
				if countLines(log, dateLine) != 1 || countLines(log, c.cause) != 1 {
					t.Errorf("the log %q does not say once that the port %s", log, c.cause)
				}
			})
		}
		for state, cont := range map[string]bool{"debug": true, "paused": true, "running": false} {
			t.Run("a machine "+state+" after a failed write is continued at the next read where it stopped", func(t *testing.T) {
				d := newDated(t, clocked(time.Minute))
				port := emutest.NewPort(t, filepath.Join(d.dir, "gdb.sock"))
				port.Mute()
				d.c.Start()
				f := d.prog.Next()
				d.clk.AwaitArms(t, portBound, 1)
				<-port.Muted
				d.clk.Advance(portBound)
				f.Await("cont")
				f.Status(state)
				f.Sync()
				d.clk.AwaitArms(t, dateEvery, 1)
				d.clk.Advance(dateEvery)
				f.Await("query-status")
				d.clk.AwaitArms(t, dateEvery, 2)
				if saw := f.Sync(); slices.Contains(saw, "cont") != cont {
					t.Errorf("after the run state was asked, asked %q", saw)
				}
			})
		}
		t.Run("the date written is UTC's, whatever zone the time is told in", func(t *testing.T) {
			d := newDated(t, clocked(time.Minute), func(c *Config) {
				now := c.Time
				c.Time = func() time.Time { return now().In(time.FixedZone("", 3600)) }
			})
			d.port = emutest.NewPort(t, filepath.Join(d.dir, "gdb.sock"))
			d.c.Start()
			if got := d.written(); !slices.Equal(got, wrote(epoch)) {
				t.Errorf("wrote %x, want %x", got, wrote(epoch))
			}
		})
		t.Run("a port that listens only after a moment is written, and the connection closed", func(t *testing.T) {
			d := newDated(t, clocked(time.Minute))
			d.c.Start()
			f := d.prog.Next()
			d.clk.AwaitArms(t, redialEvery, 1)
			d.port = emutest.NewPort(t, filepath.Join(d.dir, "gdb.sock"))
			d.clk.Advance(redialEvery)
			if got := d.written(); !slices.Equal(got, wrote(epoch)) {
				t.Errorf("wrote %x, want %x", got, wrote(epoch))
			}
			f.Await("cont")
			select {
			case <-d.port.Closed:
			case <-time.After(failsafe):
				t.Error("the connection to the port was left open")
			}
		})
		t.Run("a run ended during a write does not wait for the port, and says nothing of it", func(t *testing.T) {
			d := newDated(t, clocked(time.Minute))
			port := emutest.NewPort(t, filepath.Join(d.dir, "gdb.sock"))
			port.Mute()
			d.c.Start()
			d.prog.Next()
			<-port.Muted
			closed := make(chan struct{})
			go func() {
				defer close(closed)
				d.c.Stop()
				d.c.Close()
			}()
			select {
			case <-closed:
			case <-time.After(failsafe):
				t.Fatal("the controller waits on the port")
			}
			if log := d.log.String(); strings.Contains(log, dateLine) {
				t.Errorf("the log %q tells of a date not set", log)
			}
		})
		t.Run("a write that took has the machine neither continued nor asked its state", func(t *testing.T) {
			d := newDated(t, clocked(time.Minute))
			f := d.ready()
			d.idle()
			f.FirmwareReset()
			d.written()
			f.FirmwareReset()
			d.written()
			if saw := f.Sync(); slices.Contains(saw, "cont") {
				t.Errorf("after a write that took, asked %q", saw)
			}
			for range 3 { // each write is over: the clock run to the next read would end one that is not
				<-d.port.Closed
			}
			d.poll(f, shifted(0))
			d.idle()
			if saw := f.Sync(); slices.Contains(saw, "query-status") {
				t.Errorf("at the next read, asked %q", saw)
			}
		})
		t.Run("a recipe with a clock and no environment has its date written at each reset", func(t *testing.T) {
			rec := clocked(time.Minute)
			rec.Environment = nil
			d := newDated(t, rec)
			f := d.ready()
			f.FirmwareReset()
			if got := d.written(); !slices.Equal(got, wrote(d.clk.Now())) {
				t.Errorf("wrote %x", got)
			}
		})
		t.Run("a controller with no time to tell writes none, and still starts over", func(t *testing.T) {
			d := newDated(t, clocked(time.Minute), func(c *Config) { c.Time = nil })
			d.port = emutest.NewPort(t, filepath.Join(d.dir, "gdb.sock"))
			f := d.start(d.c)
			f.FirmwareReset()
			d.taken(1)
			f.Sync()
			d.overwrite(16*kib, erased)
			f.FirmwareReset()
			select {
			case <-f.Gone:
			case <-time.After(failsafe):
				t.Fatal("the process was not ended")
			}
			d.prog.Next().Await("cont")
			if len(d.port.Writes) > 0 {
				t.Error("a date was written")
			}
		})
		t.Run("a recipe without a clock has no port and no date", func(t *testing.T) {
			d := newDated(t, recipe(time.Minute))
			f := d.start(d.c)
			if slices.Contains(f.Args, "-gdb") {
				t.Errorf("a debug port is given: %q", f.Args)
			}
		})
	})
}

func TestDateRead(t *testing.T) {
	t.Run("T-EMUC-033", func(t *testing.T) {
		at := func(by time.Duration) func(*testing.T) {
			return func(t *testing.T) {
				d := newDated(t, clocked(time.Minute))
				f := d.ready()
				d.idle()
				d.poll(f, shifted(by))
				d.confirm(f, 2, shifted(by))
				if got, want := d.set(), d.clk.Now().Add(by); !got.Equal(want) {
					t.Errorf("set to %v, want %v", got, want)
				}
			}
		}
		t.Run("2 s ahead on two reads is a set", at(2*time.Second))
		t.Run("2 s behind on two reads is a set", at(-2*time.Second))
		t.Run("years ahead on two reads is a set", at(4*365*24*time.Hour))
		for _, c := range []struct {
			name string
			read func(time.Time) string
		}{
			{"1 s ahead", shifted(time.Second)},
			{"1 s behind", shifted(-time.Second)},
			{"the time itself", shifted(0)},
			{"counters that were never set", fixed("000000001e781000: 0x00000000 0x00000000\r\n")},
			{"a month that is none", fixed("000000001e781000: 0x01000000 0x0014260d\r\n")},
			{"a day its month has not", fixed("000000001e781000: 0x1e000000 0x00142602\r\n")},
			{"text that is no registers", fixed("unknown command\r\n")},
			{"an answer of nothing", fixed("")},
		} {
			t.Run(c.name+" is no set, and is not read again", func(t *testing.T) {
				d := newDated(t, clocked(time.Minute))
				f := d.ready()
				d.idle()
				d.poll(f, c.read)
				d.idle()
				if n := d.clk.Armed(dateConfirm); n != 1 { // the poll's own
					t.Errorf("%d reads were to be confirmed", n-1)
				}
				d.noSet()
			})
		}
		for _, c := range []struct {
			name          string
			first, second func(time.Time) string
		}{
			{"a second read that differs from the first", shifted(time.Hour), shifted(3 * time.Hour)},
			{"a second read that is right again", shifted(time.Hour), shifted(0)},
			{"a second read 2 s from the first", shifted(time.Hour), shifted(time.Hour + 2*time.Second)},
			{"a second read within 2 s of the time, and of the first", shifted(2 * time.Second), shifted(time.Second)},
		} {
			t.Run(c.name+" is a read during a write, and no set; the next is taken", func(t *testing.T) {
				d := newDated(t, clocked(time.Minute))
				f := d.ready()
				d.idle()
				d.poll(f, c.first)
				d.confirm(f, 2, c.second)
				d.idle()
				d.noSet()
				d.poll(f, shifted(time.Hour))
				d.confirm(f, 3, shifted(time.Hour))
				if got, want := d.set(), d.clk.Now().Add(time.Hour); !got.Equal(want) {
					t.Errorf("set to %v, want %v", got, want)
				}
			})
		}
		t.Run("a reset between the two reads discards them", func(t *testing.T) {
			d := newDated(t, clocked(time.Minute))
			f := d.ready()
			d.idle()
			d.poll(f, shifted(time.Hour))
			d.clk.AwaitArms(t, dateConfirm, 2)
			f.FirmwareReset()
			d.taken(1)
			f.Sync()
			f.Monitor(xp(d.clk.Now().Add(dateConfirm + time.Hour)))
			d.clk.Advance(dateConfirm)
			f.Await("human-monitor-command")
			d.written()
			d.noSet()
		})
		t.Run("nothing is read at a reset: the emulator zeroed the registers before it told of it", func(t *testing.T) {
			d := newDated(t, clocked(time.Minute))
			f := d.ready()
			d.idle()
			f.Sync()
			f.Monitor("000000001e781000: 0x00000000 0x00000000\r\n")
			f.FirmwareReset()
			d.written()
			if saw := f.Sync(); slices.Contains(saw, "human-monitor-command") {
				t.Errorf("the registers were read at the reset: %q", saw)
			}
			d.noSet()
		})
		for name, by := range map[string]time.Duration{"at its asking": 0, "2 s after its asking": 2 * time.Second} {
			t.Run("a read of the time "+name+", answered 2.5 s later, is no set", func(t *testing.T) {
				d := newDated(t, clocked(time.Minute))
				f := d.ready()
				d.idle()
				f.HoldMonitor()
				d.poll(f, shifted(by)) // the registers as the query is asked, the answer once the clock has gone on
				d.clk.Advance(2500 * time.Millisecond)
				f.ReleaseMonitor()
				d.idle()
				if n := d.clk.Armed(dateConfirm); n != 1 { // the poll's own
					t.Errorf("%d reads were to be confirmed", n-1)
				}
				d.noSet()
			})
		}
	})
}
