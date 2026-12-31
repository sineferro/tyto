// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package emulated

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sineferro/libhootl/qemu/child"
	"github.com/sineferro/libhootl/testing/await"
	"github.com/sineferro/tyto/internal/qemu/qemutest"
)

const monitorBound = 10 * time.Second

// monitorArm is the timer that each command of the monitor arms: the client looks once more in the rest of monitorBound.
const monitorArm = monitorBound - 200*time.Millisecond

// greetBound is how long the monitor's greeting may take.
const greetBound = time.Minute

// settle gets a controller's start to the point where its poll of the service is armed.
func (r *rig) settle() { r.clk.AwaitArms(r.t, time.Second, 1) }

// atBound runs the clock to the poll's first ask, which it waits for to be done, then to just short of the bound, and then to
// the bound. Nothing may have been told before it. The first ask is a step of its own: a request's bound armed while one
// advance steps on falls due in that same advance where the bound is far, and cancels the request before the service sees it.
func (r *rig) atBound(within time.Duration, served bool) told {
	r.t.Helper()
	r.clk.Advance(pollEvery)
	if served {
		r.svc.hit(r.t)
	}
	r.clk.AwaitArms(r.t, pollEvery, 2)
	r.clk.Advance(within - pollEvery - time.Second)
	r.noWord()
	r.clk.Advance(time.Second)
	return r.word()
}

// awaitIdle returns once no timer of the clock is pending.
func (r *rig) awaitIdle() {
	r.t.Helper()
	deadline := time.Now().Add(failsafe)
	for r.clk.Waiters() != 0 {
		if time.Now().After(deadline) {
			r.t.Fatalf("%d timers are still pending", r.clk.Waiters())
		}
		runtime.Gosched()
	}
}

// tickUntilTold moves the clock on by a poll's period at a time, each once the poll has armed its next, until a word is told.
func (r *rig) tickUntilTold() told {
	r.t.Helper()
	for {
		have, sig := r.clk.Seen(pollEvery)
		r.clk.Advance(pollEvery)
		for armed := false; !armed; {
			select {
			case w := <-r.words:
				r.mu.Lock()
				r.taken++
				r.mu.Unlock()
				return told(w)
			case <-sig:
				var now int
				now, sig = r.clk.Seen(pollEvery)
				armed = now > have
			case <-time.After(failsafe):
				r.t.Fatal("no word was told, and no poll armed")
			}
		}
	}
}

// keptConsole requires that the controller kept text in its directory's console file, and that the log names the file and
// holds none of the console's text.
func (r *rig) keptConsole(text string) {
	r.t.Helper()
	if got := r.consoleFile(); !bytes.Contains(got, []byte(text)) {
		r.t.Errorf("the console's file holds %q, not %q", got, text)
	}
	if log := r.log.String(); !contains(log, filepath.Join(r.dir, "console.log")) || contains(log, text) {
		r.t.Errorf("the log %q does not name the console's file alone", log)
	}
}

// spinUntil returns once done, which no event of the rig tells of, holds.
func spinUntil(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(failsafe); !done(); runtime.Gosched() {
		if time.Now().After(deadline) {
			t.Fatalf("%s never came", what)
		}
	}
}

// awaitRestarts returns once c has counted n restarts of its run, by when the events before the last have been handled.
func awaitRestarts(t *testing.T, c *Controller, n int) {
	t.Helper()
	spinUntil(t, fmt.Sprintf("restart %d", n), func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.cur.restarts == n
	})
}

func TestReadiness(t *testing.T) {
	const within = 10 * time.Second
	t.Run("T-EMUC-011", func(t *testing.T) {
		t.Run("a service that never answers is told as not ready at the bound and not before", func(t *testing.T) {
			r := newRig(t)
			c := r.open(recipe(within))
			f := r.start(c)
			f.Write("Starting kernel ...\nbmc login: ")
			r.awaitConsole("bmc login: ")
			r.settle()
			w := r.atBound(within, true)
			if w.Kind != NotReady || w.Restarts != 0 || !w.at.Equal(epoch.Add(within)) {
				t.Errorf("told %+v at %v", w.Word, w.at.Sub(epoch))
			}
			r.keptConsole("bmc login: ")
		})
		t.Run("a firmware that stops at its boot loader, and a service not there, are told as not ready", func(t *testing.T) {
			r := newRig(t)
			r.mute = true
			c := r.open(recipe(within))
			f := r.start(c)
			f.Write("U-Boot 2019.04\nast# ")
			r.awaitConsole("ast# ")
			r.settle()
			w := r.atBound(within, false)
			if w.Kind != NotReady || w.Restarts != 0 || !w.at.Equal(epoch.Add(within)) {
				t.Errorf("told %+v at %v", w.Word, w.at.Sub(epoch))
			}
			r.keptConsole("ast# ")
		})
		t.Run("a firmware that restarts for ever is told as not ready with its restarts counted", func(t *testing.T) {
			r := newRig(t)
			c := r.open(recipe(within))
			f := r.start(c)
			for range 3 {
				f.GuestReset()
			}
			awaitRestarts(t, c, 3)
			r.settle()
			w := r.atBound(within, true)
			if w.Kind != NotReady || w.Restarts != 3 {
				t.Errorf("told %+v", w.Word)
			}
		})
		t.Run("a reset that was asked for is no restart, and one of the firmware's own after it is", func(t *testing.T) {
			r := newRig(t)
			c := r.open(recipe(within))
			f := r.start(c)
			c.Reset()
			spinUntil(t, "the asked reset's event", func() bool {
				c.mu.Lock()
				defer c.mu.Unlock()
				return c.cur.client.Seen(resetName) == 1
			})
			f.GuestReset()
			awaitRestarts(t, c, 1)
			r.settle()
			w := r.atBound(within, true)
			if w.Kind != NotReady || w.Restarts != 1 {
				t.Errorf("told %+v", w.Word)
			}
		})
		t.Run("an emulator that exits at once fails Open with ErrStart, and its message is in the log only", func(t *testing.T) {
			r := newRig(t)
			r.prog.Configure(r.prog.Path, qemutest.Conf{Die: "qemu: no such machine type\n"})
			_, err := Open(r.config(recipe(within)))
			if !errors.Is(err, ErrStart) {
				t.Fatalf("Open: %v", err)
			}
			if contains(err.Error(), "no such machine") {
				t.Errorf("the error carries the emulator's words: %v", err)
			}
			if !contains(r.log.String(), "qemu: no such machine type") {
				t.Errorf("the log holds %q", r.log.String())
			}
		})
		t.Run("a program that cannot be run is ErrNoQEMU", func(t *testing.T) {
			r := newRig(t)
			cfg := r.config(recipe(within))
			cfg.QEMU = r.dir + "-nothing"
			if _, err := Open(cfg); !errors.Is(err, ErrNoQEMU) {
				t.Errorf("Open: %v", err)
			}
		})
		t.Run("an emulator that cannot be started at all is ErrNoQEMU", func(t *testing.T) {
			r := newRig(t)
			cfg := r.config(recipe(within))
			cfg.QEMU = filepath.Join(t.TempDir(), "qemu")
			if err := os.WriteFile(cfg.QEMU, []byte("#!/nonexistent/interpreter\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			if _, err := Open(cfg); !errors.Is(err, ErrNoQEMU) {
				t.Errorf("Open: %v", err)
			}
		})
		t.Run("a service that answers is told as ready, once", func(t *testing.T) {
			r := newRig(t)
			r.svc.status.Store(200)
			c := r.open(recipe(within))
			r.start(c)
			r.settle()
			r.clk.Advance(time.Second)
			if w := r.word(); w.Kind != Ready {
				t.Fatalf("told %+v", w.Word)
			}
			r.awaitIdle() // the poll has ended: it asks no more, and its bound is no more
			r.clk.Advance(within)
			r.noWord()
		})
		t.Run("each run's words carry the number its start gave, and the next start's is another", func(t *testing.T) {
			r := newRig(t)
			r.svc.status.Store(200)
			c := r.open(recipe(within))
			first := c.Start()
			f := r.prog.Next()
			f.Await("cont")
			r.settle()
			r.clk.Advance(time.Second)
			if w := r.word(); w.Kind != Ready || w.Run != first {
				t.Fatalf("told %+v, want the answer of run %d", w.Word, first)
			}
			c.Stop()
			<-f.Gone
			second := c.Start()
			r.prog.Next().Await("cont")
			r.clk.AwaitArms(t, time.Second, 2)
			r.clk.Advance(time.Second)
			if w := r.word(); w.Kind != Ready || w.Run != second || second == first {
				t.Errorf("told %+v of the start numbered %d, after %d", w.Word, second, first)
			}
		})
		t.Run("a service that answers after it was told as not ready is then told as ready", func(t *testing.T) {
			r := newRig(t)
			c := r.open(recipe(within))
			r.start(c)
			r.settle()
			if w := r.atBound(within, true); w.Kind != NotReady {
				t.Fatalf("told %+v", w.Word)
			}
			r.svc.status.Store(200)
			if w := r.tickUntilTold(); w.Kind != Ready {
				t.Errorf("told %+v", w.Word)
			}
			r.awaitIdle()
		})
		t.Run("a service that never answers a request is given up on at its bound, and asked again", func(t *testing.T) {
			r := newRig(t)
			r.mute = true
			c := r.open(recipe(30 * time.Minute))
			ln, err := net.Listen("unix", c.Addr().String()) // which takes connections and never accepts one
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { ln.Close() })
			r.start(c)
			r.settle()
			asked := r.clk.Armed(tryBound)
			r.clk.Advance(pollEvery)
			r.clk.AwaitArms(t, tryBound, asked+1)
			r.clk.Advance(tryBound)
			r.clk.AwaitArms(t, pollEvery, 2)
			r.clk.Advance(pollEvery)
			r.clk.AwaitArms(t, tryBound, asked+2)
			r.noWord()
		})
		t.Run("a service that sends the poll elsewhere is not ready, and where it sends it is never asked", func(t *testing.T) {
			r := newRig(t)
			var asked atomic.Int32
			elsewhere := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				asked.Add(1)
			}))
			t.Cleanup(elsewhere.Close)
			to := elsewhere.URL + "/redfish/v1/"
			r.svc.location.Store(&to)
			r.svc.status.Store(http.StatusFound)
			c := r.open(recipe(within))
			r.start(c)
			r.settle()
			if w := r.atBound(within, true); w.Kind != NotReady {
				t.Errorf("told %+v", w.Word)
			}
			if n := asked.Load(); n != 0 {
				t.Errorf("the place the service named was asked %d times", n)
			}
		})
	})
}

func TestConsoleRing(t *testing.T) {
	t.Run("T-EMUC-012", func(t *testing.T) {
		const within = 10 * time.Second
		r := newRig(t)
		c := r.open(recipe(within))
		f := r.start(c)
		var text strings.Builder
		for i := 0; text.Len() < 200*kib; i++ {
			fmt.Fprintf(&text, "line %06d\n", i)
		}
		text.WriteString("END-MARKER\n")
		f.Write(text.String())
		got := r.awaitConsole("END-MARKER\n")
		if len(got) != 64*kib {
			t.Errorf("the ring holds %d bytes", len(got))
		}
		if !strings.HasSuffix(text.String(), string(got)) {
			t.Error("the ring is not the newest text, ending at the marker")
		}
		r.settle()
		if w := r.atBound(within, true); w.Kind != NotReady {
			t.Fatalf("told %+v", w.Word)
		}
		if kept := r.consoleFile(); !bytes.Equal(kept, got) {
			t.Errorf("the console's file holds %d bytes, not the ring's newest %d", len(kept), len(got))
		}
	})
}

// lastWords is how long the end of a process waits for its console's.
const lastWords = 2 * time.Second

func TestConsoleFile(t *testing.T) {
	const within = 20 * time.Second // apart from a request's bound, which the clock's spy counts with it
	t.Run("each start keeps its own console's text, and none of the start before", func(t *testing.T) {
		r := newRig(t)
		c := r.open(recipe(within))
		f := r.start(c)
		f.Write("first run\n")
		r.awaitConsole("first run")
		r.settle()
		if w := r.atBound(within, true); w.Kind != NotReady {
			t.Fatalf("told %+v", w.Word)
		}
		r.keptConsole("first run")
		c.Stop()
		<-f.Gone
		bounds := r.clk.Armed(within)
		g := r.start(c)
		if kept := r.consoleFile(); kept != nil {
			t.Errorf("a start found the file of the start before, %q", kept)
		}
		g.Write("second run\n")
		r.awaitConsole("second run")
		r.clk.AwaitArms(t, within, bounds+1)
		r.clk.Advance(within)
		if w := r.word(); w.Kind != NotReady {
			t.Fatalf("told %+v", w.Word)
		}
		if kept := r.consoleFile(); !contains(string(kept), "second run") || contains(string(kept), "first run") {
			t.Errorf("the console's file of the second start holds %q", kept)
		}
	})
	t.Run("a process that is lost keeps all its console wrote, read to its end after the process has gone", func(t *testing.T) {
		r := newRig(t)
		cfg := r.config(recipe(30 * time.Minute))
		first, held := make(chan struct{}), make(chan struct{})
		hold := sync.OnceFunc(func() {
			close(first)
			<-held
		})
		cfg.onConsole = func(b []byte) {
			r.note(func() { r.console = b })
			hold()
		}
		release := sync.OnceFunc(func() { close(held) })
		c := r.openWith(cfg)
		t.Cleanup(release) // before the controller's Close, which waits for the reader it holds
		f := r.running(c)
		f.Write("first words\n")
		await.Within(t, first, "the first words")
		f.Write("last words\n")
		f.Sync()
		waits := r.clk.Armed(lastWords)
		f.Die()
		r.clk.AwaitArms(t, lastWords, waits+1)
		release()
		if w := r.word(); w.Kind != Lost {
			t.Fatalf("told %+v", w.Word)
		}
		r.keptConsole("last words")
	})
	t.Run("a process whose console a helper holds is told lost, with its words, once the wait for the last of them is over",
		func(t *testing.T) {
			r := newRig(t)
			c := r.open(recipe(30 * time.Minute))
			r.prog.Configure(r.prog.Path, qemutest.Conf{Stray: true, StrayHolds: child.ConsoleFD})
			f := r.running(c)
			r.prog.Configure(r.prog.Path, qemutest.Conf{})
			f.Write("last words\n")
			r.awaitConsole("last words")
			waits := r.clk.Armed(lastWords)
			f.Die()
			r.clk.AwaitArms(t, lastWords, waits+1)
			r.clk.Advance(lastWords)
			if w := r.word(); w.Kind != Lost {
				t.Fatalf("told %+v", w.Word)
			}
			r.keptConsole("last words")
			r.start(c)
			r.quiet(c)
		})
	t.Run("a console's file that cannot be removed is logged, and the start goes on", func(t *testing.T) {
		r := newRig(t)
		c := r.open(recipe(30 * time.Minute))
		if err := os.MkdirAll(filepath.Join(r.dir, "console.log", "x"), 0o700); err != nil {
			t.Fatal(err)
		}
		if f := r.start(c); !f.Alive() {
			t.Error("the start launched none")
		}
		if !contains(r.log.String(), "the console's file of the start before could not be removed\n") {
			t.Errorf("the log holds %q", r.log.String())
		}
		r.quiet(c)
	})
	t.Run("a stop keeps no console", func(t *testing.T) {
		r := newRig(t)
		c := r.open(recipe(30 * time.Minute))
		f := r.start(c)
		f.Write("text\n")
		r.awaitConsole("text")
		c.Stop()
		<-f.Gone
		r.quiet(c)
		if kept := r.consoleFile(); kept != nil {
			t.Errorf("a stop kept %q", kept)
		}
	})
	t.Run("a process that is stopped has its console read to its end", func(t *testing.T) {
		r := newRig(t)
		cfg := r.config(recipe(30 * time.Minute))
		first, held := make(chan struct{}), make(chan struct{})
		hold := sync.OnceFunc(func() {
			close(first)
			<-held
		})
		cfg.onConsole = func(b []byte) {
			r.note(func() { r.console = b })
			hold()
		}
		release := sync.OnceFunc(func() { close(held) })
		c := r.openWith(cfg)
		t.Cleanup(release)
		f := r.running(c)
		f.Write("first words\n")
		await.Within(t, first, "the first words")
		f.Write("last words\n")
		f.Sync()
		waits := r.clk.Armed(lastWords)
		c.Stop()
		<-f.Gone
		r.clk.AwaitArms(t, lastWords, waits+1)
		release()
		r.awaitConsole("last words")
		r.quiet(c)
	})
}

// lostAndHeld is a controller, set up further by with, whose run has been lost to a monitor that hangs, and whose loss is
// held before it has ended the process f until release.
func lostAndHeld(t *testing.T, with func(*Config)) (r *rig, c *Controller, f *qemutest.Proc, release func()) {
	t.Helper()
	r = newRig(t)
	cfg := r.config(recipe(30 * time.Minute))
	losing, held := make(chan struct{}), make(chan struct{})
	cfg.onLosing = sync.OnceFunc(func() {
		close(losing)
		<-held
	})
	if with != nil {
		with(&cfg)
	}
	release = sync.OnceFunc(func() { close(held) })
	c = r.openWith(cfg)
	t.Cleanup(release) // before the controller's Close, which waits for the loss it holds
	r.prog.Configure(r.prog.Path, qemutest.Conf{Hang: "system_reset"})
	f = r.start(c)
	r.prog.Configure(r.prog.Path, qemutest.Conf{})
	c.Reset()
	f.Await("system_reset")
	r.clk.Advance(monitorBound)
	await.Within(t, losing, "the loss of the hung monitor")
	return r, c, f, release
}

// awaitWaiting returns once a goroutine is parked waiting for a run's goroutines to end, called from the controller's method
// of that name, and fails if passed gives something first, which that wait holds back. It reads the goroutines' stacks, as a
// hook before the wait would not show that anything waits.
func awaitWaiting[T any](t *testing.T, method string, passed <-chan T) {
	t.Helper()
	stacks := make([]byte, 1<<20)
	for late := time.After(failsafe); ; runtime.Gosched() {
		select {
		case <-passed:
			t.Fatalf("%s went on while the run before it was being lost", method)
		case <-late:
			t.Fatalf("%s neither waited nor went on", method)
		default:
		}
		for g := range strings.SplitSeq(string(stacks[:runtime.Stack(stacks, true)]), "\n\n") {
			_, from, waits := strings.Cut(g, "\nsync.(*WaitGroup).Wait(")
			if lines := strings.SplitN(from, "\n", 4); waits && len(lines) > 2 &&
				strings.Contains(lines[2], "/emulated.(*Controller)."+method+"(") {
				return
			}
		}
	}
}

func TestLoss(t *testing.T) {
	t.Run("an emulator whose monitor goes silent is lost", func(t *testing.T) {
		t.Run("a monitor that hangs during a reset holds no caller, and is lost after its bound", func(t *testing.T) {
			r := newRig(t)
			c := r.open(recipe(30 * time.Minute))
			r.prog.Configure(r.prog.Path, qemutest.Conf{Hang: "system_reset"})
			f := r.start(c)
			returned := make(chan struct{})
			go func() { c.Reset(); close(returned) }()
			await.Within(t, returned, "Reset to return while the monitor hangs")
			f.Await("system_reset")
			r.noWord()
			r.clk.Advance(monitorBound)
			if w := r.word(); w.Kind != Lost {
				t.Fatalf("told %+v", w.Word)
			}
			await.Within(t, f.Gone, "the end of the process")
			if f.Alive() {
				t.Error("the process runs")
			}
			r.quiet(c)
		})
		t.Run("a start while a lost run is still being ended launches only once the run is gone and its loss told",
			func(t *testing.T) {
				r, c, f, release := lostAndHeld(t, nil)
				c.Start()
				awaitWaiting(t, "launch", r.prog.Procs) // a process launched is one that did not wait
				release()
				if w := r.word(); w.Kind != Lost {
					t.Fatalf("told %+v", w.Word)
				}
				g := r.prog.Next()
				g.Await("cont")
				if f.Alive() || !g.Alive() {
					t.Error("the start did not launch its process once the lost one was gone")
				}
				r.quiet(c)
			})
		t.Run("the controller is lost from then until a start or a stop is ordered", func(t *testing.T) {
			for name, order := range map[string]func(*Controller){"a start": func(c *Controller) { c.Start() },
				"a stop": (*Controller).Stop} {
				r, c, _, release := lostAndHeld(t, nil)
				if !c.Lost() {
					t.Error("the controller is not lost as its run ends")
				}
				order(c)
				if c.Lost() {
					t.Errorf("the controller is lost after %s", name)
				}
				release()
				r.word()
			}
		})
		t.Run("a reset to factory while a lost run is still being ended builds the storage again only once the run is gone",
			func(t *testing.T) {
				rebuilt := make(chan struct{}, 1)
				r, c, f, release := lostAndHeld(t, func(cfg *Config) { cfg.onRebuilt = func() { rebuilt <- struct{}{} } })
				flash := filepath.Join(r.dir, "flash1.img")
				if err := os.WriteFile(flash, []byte("the firmware's own"), 0o600); err != nil {
					t.Fatal(err)
				}
				c.Factory()
				awaitWaiting(t, "rebuild", rebuilt)
				release()
				if w := r.word(); w.Kind != Lost {
					t.Fatalf("told %+v", w.Word)
				}
				await.Within(t, rebuilt, "the storage built again")
				if f.Alive() || contains(string(readFile(t, flash)), "the firmware's own") {
					t.Error("the storage was not built again once the lost process was gone")
				}
				r.quiet(c)
			})
		t.Run("a process that exits by itself is lost, once, and the next start launches another", func(t *testing.T) {
			r := newRig(t)
			c := r.open(recipe(30 * time.Minute))
			f := r.start(c)
			f.Die()
			if w := r.word(); w.Kind != Lost {
				t.Fatalf("told %+v", w.Word)
			}
			r.start(c)
			r.quiet(c)
		})
		t.Run("a stop is no loss", func(t *testing.T) {
			r := newRig(t)
			c := r.open(recipe(30 * time.Minute))
			f := r.start(c)
			c.Stop()
			<-f.Gone
			r.start(c)
			r.quiet(c)
		})
		t.Run("a stop during a start is not held up by an emulator that does not greet", func(t *testing.T) {
			r := newRig(t)
			c := r.open(recipe(30 * time.Minute))
			r.prog.Configure(r.prog.Path, qemutest.Conf{Hang: "greeting"})
			until := func(i int, what string, is func(r *run, orders int) bool) {
				t.Helper()
				for end := time.Now().Add(failsafe); ; runtime.Gosched() {
					c.mu.Lock()
					ok := is(c.cur, len(c.orders))
					c.mu.Unlock()
					if ok {
						return
					}
					if time.Now().After(end) {
						t.Fatalf("start %d: %s does not come", i, what)
					}
				}
			}
			for i := range 30 {
				c.Start()
				until(i, "the run", func(r *run, _ int) bool { return r != nil })
				time.Sleep(time.Duration(i) * 50 * time.Microsecond) // each stop comes at another moment of the start
				c.Stop()
				until(i, "the end that was ordered", func(r *run, orders int) bool { return r == nil && orders == 0 })
			}
			r.quiet(c)
		})
		for _, way := range []struct {
			name string
			end  func(*Controller)
		}{{"a stop", (*Controller).Stop}, {"a close", (*Controller).Close}} {
			t.Run(way.name+" while the monitor hangs ends the process, with no clock to move", func(t *testing.T) {
				r := newRig(t)
				c := r.open(recipe(30 * time.Minute))
				r.prog.Configure(r.prog.Path, qemutest.Conf{Hang: "system_reset"})
				f := r.start(c)
				r.prog.Configure(r.prog.Path, qemutest.Conf{})
				c.Reset()
				f.Await("system_reset")
				ended := make(chan struct{})
				go func() { way.end(c); close(ended) }()
				await.Within(t, f.Gone, "the end of the process")
				if way.name == "a stop" {
					r.start(c)
				}
				<-ended
				r.quiet(c)
			})
		}
		for _, way := range []struct {
			name string
			conf qemutest.Conf
		}{{"exits at once", qemutest.Conf{Die: "qemu: gone\n"}}, {"never greets", qemutest.Conf{Hang: "greeting"}}} {
			t.Run("a later launch that "+way.name+" is lost, and the next start launches another", func(t *testing.T) {
				r := newRig(t)
				c := r.open(recipe(30 * time.Minute))
				c.Start()
				f := r.prog.Next()
				f.Await("cont")
				c.Stop()
				<-f.Gone
				r.prog.Configure(r.prog.Path, way.conf)
				asked := r.clk.Armed(greetBound)
				c.Start()
				if way.conf.Hang != "" {
					g := r.prog.Next()
					r.clk.AwaitArms(t, greetBound, asked+1)
					r.clk.Advance(greetBound)
					defer func() {
						<-g.Gone
						if g.Alive() {
							t.Error("the launch that never greeted still runs")
						}
					}()
				}
				if w := r.word(); w.Kind != Lost {
					t.Fatalf("told %+v", w.Word)
				}
				r.prog.Configure(r.prog.Path, qemutest.Conf{})
				r.start(c)
				r.quiet(c)
			})
		}
		for _, way := range []struct {
			name string
			conf qemutest.Conf
		}{{"hangs at", qemutest.Conf{Hang: "cont"}}, {"refuses", qemutest.Conf{Refuse: "cont"}}} {
			t.Run("a monitor that "+way.name+" the order to go is lost once, and the next start launches another",
				func(t *testing.T) {
					r := newRig(t)
					c := r.open(recipe(30 * time.Minute))
					r.prog.Configure(r.prog.Path, way.conf)
					asked := r.clk.Armed(monitorArm)
					c.Start()
					f := r.prog.Next()
					f.Await("cont")
					if way.conf.Hang != "" {
						r.clk.AwaitArms(t, monitorArm, asked+1)
						r.clk.Advance(monitorBound)
					}
					if w := r.word(); w.Kind != Lost {
						t.Fatalf("told %+v", w.Word)
					}
					<-f.Gone
					if f.Alive() {
						t.Error("the process that did not go still runs")
					}
					r.prog.Configure(r.prog.Path, qemutest.Conf{})
					r.start(c)
					r.quiet(c)
				})
		}
		t.Run("a firmware environment too full for the file's variables is no start, with a line of the log", func(t *testing.T) {
			r := newRig(t)
			c := r.open(recipe(30 * time.Minute))
			full := rawEnv(4*kib, "fw="+strings.Repeat("v", 4*kib-40))
			path := filepath.Join(r.dir, "flash0.img")
			f, err := os.OpenFile(path, os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			_, err = f.WriteAt(full, 16*kib)
			f.Close()
			if err != nil {
				t.Fatal(err)
			}
			c.Start()
			if w := r.word(); w.Kind != Unstarted || !c.Lost() {
				t.Fatalf("told %+v", w.Word)
			}
			if !contains(r.log.String(), "the boot environment could not be written\n") {
				t.Errorf("the log holds %q", r.log.String())
			}
			if got := readFile(t, path)[16*kib : 20*kib]; !bytes.Equal(got, full) {
				t.Error("the firmware's environment was changed")
			}
			if len(r.prog.Procs) != 0 {
				t.Error("an emulator was launched")
			}
		})
		t.Run("a close is no loss, and a second close is safe", func(t *testing.T) {
			r := newRig(t)
			c := r.open(recipe(30 * time.Minute))
			f := r.start(c)
			c.Close()
			c.Close()
			<-f.Gone
			if f.Alive() {
				t.Error("the process runs after Close")
			}
			r.noWord()
		})
		t.Run("Start while one runs launches none, and after a stop launches another", func(t *testing.T) {
			r := newRig(t)
			c := r.open(recipe(30 * time.Minute))
			f := r.start(c)
			c.Start()
			c.Stop()
			<-f.Gone
			c.Start()
			g := r.prog.Next()
			g.Await("cont")
			g.Sync()
			if !g.Alive() || g.PID == f.PID {
				t.Error("the start after a stop did not launch a process of its own")
			}
		})
	})
}

func TestEmulatorDirectory(t *testing.T) {
	t.Run("the proof and each start run in the controller's directory", func(t *testing.T) {
		r := newRig(t)
		c, err := Open(r.config(recipe(time.Minute)))
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		t.Cleanup(c.Close)
		want, err := filepath.EvalSymlinks(r.dir)
		if err != nil {
			t.Fatal(err)
		}
		if proof := r.prog.Next(); proof.Dir != want {
			t.Errorf("the proof runs in %q, not the controller's directory", proof.Dir)
		}
		if f := r.start(c); f.Dir != want {
			t.Errorf("the emulator runs in %q, not the controller's directory", f.Dir)
		}
	})
	t.Run("a program named by a relative path is found from where Open was called, not the controller's directory",
		func(t *testing.T) {
			r := newRig(t)
			t.Chdir(r.prog.Root)
			cfg := r.config(recipe(time.Minute))
			cfg.QEMU = "./" + filepath.Base(r.prog.Path)
			c := r.openWith(cfg)
			if f := r.start(c); !f.Alive() {
				t.Error("the start launched none")
			}
		})
}

// gated is a controller whose Tell holds at its first word until released, with that word told and two more waiting.
type gated struct {
	r        *rig
	c        *Controller
	calls    chan Word   // what Tell was given, in order
	returned atomic.Bool // the held Tell has returned
	gone     chan struct{}
	release  func()
}

// atAwait, where set, is called as Close waits for the teller.
func newGated(t *testing.T, atAwait func(*gated)) *gated {
	const within = 10 * time.Second
	r := newRig(t)
	gate, calls := make(chan struct{}), make(chan Word, 16)
	g := &gated{r: r, calls: calls, gone: make(chan struct{}), release: sync.OnceFunc(func() { close(gate) })}
	var n atomic.Int32
	cfg := r.config(recipe(within))
	cfg.Tell = func(w Word) {
		calls <- w
		if n.Add(1) == 1 {
			<-gate
			g.returned.Store(true)
		}
	}
	cfg.onTellerGone = func() { close(g.gone) }
	if atAwait != nil {
		cfg.onAwaitTeller = sync.OnceFunc(func() { atAwait(g) }) // the test's Close, and not its cleanup's
	}
	g.c = r.openWith(cfg)
	t.Cleanup(g.release)
	first := r.start(g.c)
	r.settle() // the start has had its monitor's answer, so that the loss comes after the poll is armed
	first.Die()
	if w := <-calls; w.Kind != Lost {
		t.Fatalf("told %+v", w)
	}
	armed := r.clk.Armed(pollEvery)
	second := r.start(g.c)
	r.clk.AwaitArms(t, pollEvery, armed+1)
	r.clk.Advance(within)
	r.awaitQueued(2)
	second.Die()
	r.awaitQueued(3)
	return g
}

func TestTeller(t *testing.T) {
	t.Run("words that wait while Tell is held are told in the order they came", func(t *testing.T) {
		g := newGated(t, nil)
		g.release()
		for i, want := range []Kind{NotReady, Lost} {
			select {
			case w := <-g.calls:
				if w.Kind != want {
					t.Errorf("word %d is %+v, want kind %d", i+2, w, want)
				}
			case <-time.After(failsafe):
				t.Fatalf("word %d was not told", i+2)
			}
		}
	})
	t.Run("Close waits for the word being told, and no word is told once it has returned", func(t *testing.T) {
		var awaited atomic.Bool
		g := newGated(t, func(g *gated) {
			select {
			case <-g.gone:
				t.Error("the teller had gone before Close waited for it")
			default:
			}
			awaited.Store(true)
			g.release()
		})
		closed := make(chan struct{})
		go func() {
			g.c.Close()
			close(closed)
		}()
		await.Within(t, closed, "Close to return")
		if !awaited.Load() {
			t.Fatal("Close returned without waiting for the teller")
		}
		if !g.returned.Load() {
			t.Error("Close returned while a word was being told")
		}
		select {
		case <-g.gone:
		default:
			t.Fatal("Close returned while the teller was there")
		}
		select {
		case w := <-g.calls:
			t.Errorf("told %+v after the word under way at Close", w)
		default:
		}
	})
}

func TestPacketForward(t *testing.T) {
	t.Run("a UDP forward is a loopback port of its own, given to the command line", func(t *testing.T) {
		r := newRig(t)
		cfg := r.config(recipe(time.Minute))
		cfg.PacketAddr = "127.0.0.1:0"
		c := r.openWith(cfg)
		udp, ok := c.PacketAddr().(*net.UDPAddr)
		if !ok || udp.Port == 0 {
			t.Fatalf("the UDP forward is %v", c.PacketAddr())
		}
		want := "hostfwd=udp:" + udp.String() + "-:623"
		if !slices.ContainsFunc(c.args, func(a string) bool { return strings.Contains(a, want) }) {
			t.Errorf("no argument holds %q: %q", want, c.args)
		}
	})
	t.Run("no UDP forward is none, and an IPv6 one is refused", func(t *testing.T) {
		r := newRig(t)
		c := r.open(recipe(time.Minute))
		udp := func(a string) bool { return strings.Contains(a, "hostfwd=udp") }
		if c.PacketAddr() != nil || slices.ContainsFunc(c.args, udp) {
			t.Error("a UDP forward is given where none was asked")
		}
		cfg := r.config(recipe(time.Minute))
		cfg.PacketAddr = "[::1]:8623"
		if _, err := Open(cfg); !errors.Is(err, ErrSettings) {
			t.Errorf("Open with an IPv6 UDP forward: %v", err)
		}
	})
}

// refusedRule is what the emulator writes when it cannot bind a forward's port.
const refusedRule = "qemu-system-arm: -netdev user,id=n0: Could not set up host forwarding rule 'udp:127.0.0.1:1-:623'\n"

// udpForward is the port of the UDP forward in args, or 0 for none.
func udpForward(t *testing.T, args []string) int {
	t.Helper()
	for _, a := range args {
		_, rest, ok := strings.Cut(a, "hostfwd=udp:")
		if !ok {
			continue
		}
		hostPort, _, _ := strings.Cut(rest, "-")
		_, port, err := net.SplitHostPort(hostPort)
		if err != nil {
			t.Fatal(err)
		}
		n, err := strconv.Atoi(port)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	return 0
}

// diedPorts are the UDP ports of the starts that died, in order.
func (r *rig) diedPorts() []int {
	var ports []int
	for _, args := range r.prog.Died(r.prog.Path) {
		ports = append(ports, udpForward(r.t, args))
	}
	return ports
}

func TestTakenPacketPort(t *testing.T) {
	withPackets := func(r *rig) Config {
		cfg := r.config(recipe(time.Minute))
		cfg.PacketAddr = "127.0.0.1:0"
		return cfg
	}
	t.Run("a launch whose UDP port was taken is made again on another, and that one serves", func(t *testing.T) {
		r := newRig(t)
		c := r.openWith(withPackets(r))
		r.prog.Configure(r.prog.Path, qemutest.Conf{Die: refusedRule, Dies: 1})
		before := c.PacketAddr().(*net.UDPAddr).Port
		f := r.start(c)
		after := c.PacketAddr().(*net.UDPAddr).Port
		if died := r.diedPorts(); !slices.Equal(died, []int{before}) || after == before || udpForward(t, f.Args) != after {
			t.Fatalf("the starts that died had %v, the one that runs %d, the forward is %d", died, udpForward(t, f.Args), after)
		}
		r.svc.status.Store(http.StatusOK)
		if w := r.tickUntilTold(); w.Kind != Ready {
			t.Errorf("told %+v", w.Word)
		}
		r.quiet(c)
	})
	t.Run("a launch made again keeps the trace it was asked to run with", func(t *testing.T) {
		r := newRig(t)
		cfg := withPackets(r)
		cfg.TraceI2C = true
		c := r.openWith(cfg)
		r.prog.Configure(r.prog.Path, qemutest.Conf{Die: refusedRule, Dies: 1})
		f := r.start(c)
		if !slices.Contains(f.Args, UnansweredEvent+",file="+TraceFile) {
			t.Errorf("args %q", f.Args)
		}
		r.quiet(c)
	})
	t.Run("a start refused on every port is lost after three launches, each on another port, and the next start serves on "+
		"a port none of them had", func(t *testing.T) {
		r := newRig(t)
		c := r.openWith(withPackets(r))
		r.prog.Configure(r.prog.Path, qemutest.Conf{Die: refusedRule})
		c.Start()
		if w := r.word(); w.Kind != Lost || !c.Lost() {
			t.Fatalf("told %+v", w.Word)
		}
		died := r.diedPorts()
		if len(died) != 3 || died[0] == died[1] || died[1] == died[2] || died[0] == died[2] {
			t.Errorf("the starts that died had %v", died)
		}
		if !strings.Contains(r.log.String(), "could not set up the forward of the UDP service") {
			t.Errorf("the log %q does not say why", r.log.String())
		}
		r.prog.Configure(r.prog.Path, qemutest.Conf{})
		f := r.start(c)
		if port := udpForward(t, f.Args); slices.Contains(died, port) || c.PacketAddr().(*net.UDPAddr).Port != port {
			t.Fatalf("the next start has %d, the forward is %v, the starts that died had %v", port, c.PacketAddr(), died)
		}
		r.svc.status.Store(http.StatusOK)
		if w := r.tickUntilTold(); w.Kind != Ready {
			t.Errorf("told %+v", w.Word)
		}
		r.quiet(c)
	})
	t.Run("an Open whose proof is refused on every port fails with ErrForward after three", func(t *testing.T) {
		r := newRig(t)
		r.prog.Configure(r.prog.Path, qemutest.Conf{Die: refusedRule})
		if _, err := Open(withPackets(r)); !errors.Is(err, ErrForward) {
			t.Errorf("Open: %v", err)
		}
		if died := r.diedPorts(); len(died) != 3 {
			t.Errorf("the starts that died had %v", died)
		}
	})
	t.Run("a launch that fails for another reason, or on a port the settings fixed, is not made again", func(t *testing.T) {
		r := newRig(t)
		r.prog.Configure(r.prog.Path, qemutest.Conf{Die: "qemu-system-arm: something else\n"})
		if _, err := Open(withPackets(r)); !errors.Is(err, ErrStart) {
			t.Errorf("Open on another failure: %v", err)
		}
		r.prog.Configure(r.prog.Path, qemutest.Conf{Die: refusedRule})
		cfg := withPackets(r)
		cfg.PacketAddr = "127.0.0.1:8623"
		if _, err := Open(cfg); !errors.Is(err, ErrForward) {
			t.Errorf("Open on a fixed port: %v", err)
		}
		if died := r.diedPorts(); len(died) != 2 || died[1] != 8623 {
			t.Errorf("the starts that died had %v", died)
		}
	})
	t.Run("the emulator's word is heard whole or split across writes, and no other text is taken for it", func(t *testing.T) {
		for text, want := range map[string]bool{refusedRule: true, "Could not set up host forwarding rule 'unix:/x-:443'": false,
			"Invalid host forwarding rule 'udp:127.0.0.1:1-:623' (Bad host port)\n": false} {
			for at := range len(text) {
				f := &refusal{}
				_, _ = f.Write([]byte(text[:at]))
				_, _ = f.Write([]byte(text[at:]))
				if f.said() != want {
					t.Fatalf("%q split at %d: said = %t", text, at, f.said())
				}
			}
		}
	})
}

func TestForwardSocket(t *testing.T) {
	t.Run("the HTTPS forward is a socket in the directory, given to the command line", func(t *testing.T) {
		r := newRig(t)
		c := r.open(recipe(time.Minute))
		want := filepath.Join(r.dir, "https.sock")
		if a, ok := c.Addr().(*net.UnixAddr); !ok || a.Name != want {
			t.Fatalf("the forward is %v", c.Addr())
		}
		if !slices.Contains(c.args, "user,id=n0,restrict=on,hostfwd=unix:"+want+"-:443") {
			t.Errorf("no argument forwards from %s: %q", want, c.args)
		}
	})
	t.Run("a directory too long for the socket is refused before anything is made", func(t *testing.T) {
		r := newRig(t)
		cfg := r.config(recipe(time.Minute))
		cfg.Directory = filepath.Join(r.prog.Root, strings.Repeat("d", maxSocket))
		if _, err := Open(cfg); !errors.Is(err, ErrSocketPath) {
			t.Errorf("Open: %v", err)
		}
		if _, err := os.Stat(cfg.Directory); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("the directory was made: %v", err)
		}
	})
}

// rebooted starts a firmware that answers, takes its Ready, and returns its process and the run's number.
func (r *rig) rebooted(c *Controller) (*qemutest.Proc, uint64) {
	r.t.Helper()
	r.svc.status.Store(200)
	f := r.start(c)
	r.settle()
	r.clk.Advance(pollEvery)
	w := r.word()
	if w.Kind != Ready {
		r.t.Fatalf("told %+v", w.Word)
	}
	for len(r.svc.hits) > 0 {
		<-r.svc.hits
	}
	return f, w.Run
}

// reboot has the firmware reset itself with its service down, and returns once the bound and the next ask are armed.
func (r *rig) reboot(f *qemutest.Proc, within time.Duration) {
	r.t.Helper()
	r.svc.status.Store(503)
	asks, bounds := r.clk.Armed(pollEvery), r.clk.Armed(within)
	f.GuestReset()
	r.clk.AwaitArms(r.t, within, bounds+1)
	r.clk.AwaitArms(r.t, pollEvery, asks+1)
}

// askOnce moves the clock to the next ask and returns once that one has been made and another armed.
func (r *rig) askOnce() {
	r.t.Helper()
	asks := r.clk.Armed(pollEvery)
	r.clk.Advance(pollEvery)
	r.svc.hit(r.t)
	r.clk.AwaitArms(r.t, pollEvery, asks+1)
}

func TestSilentAfterReboot(t *testing.T) {
	const within = 20 * time.Second // apart from a request's bound, which the clock's spy counts with it
	t.Run("T-EMUC-186", func(t *testing.T) {
		t.Run("a firmware that restarts and never answers again is told as silent at the bound, its console kept",
			func(t *testing.T) {
				r := newRig(t)
				c := r.open(recipe(within))
				f, run := r.rebooted(c)
				f.Write("Restarting system\n")
				r.awaitConsole("Restarting system")
				r.reboot(f, within)
				at := r.clk.Now()
				r.askOnce()
				f.GuestReset() // a firmware that restarts for ever does not put its bound off
				awaitRestarts(t, c, 2)
				r.clk.Advance(within - 2*pollEvery)
				r.noWord()
				r.clk.Advance(pollEvery)
				w := r.word()
				if w.Kind != Silent || w.Run != run || !w.at.Equal(at.Add(within)) {
					t.Errorf("told %+v after %v", w.Word, w.at.Sub(at))
				}
				r.keptConsole("Restarting system")
				r.svc.status.Store(200)
				if w := r.tickUntilTold(); w.Kind != Ready || w.Run != run {
					t.Errorf("an answer after that was told as %+v", w.Word)
				}
			})
		t.Run("a restart that is answered within the bound is told of nothing, and the next one has its whole bound",
			func(t *testing.T) {
				r := newRig(t)
				c := r.open(recipe(within))
				f, _ := r.rebooted(c)
				r.reboot(f, within)
				r.askOnce()
				r.svc.status.Store(200)
				r.clk.Advance(pollEvery)
				r.svc.hit(t)
				r.awaitIdle()
				r.clk.Advance(within)
				r.noWord()
				if kept := r.consoleFile(); kept != nil {
					t.Errorf("a console was kept: %q", kept)
				}
				r.reboot(f, within)
				at := r.clk.Now()
				r.askOnce()
				r.clk.Advance(within - pollEvery)
				if w := r.word(); w.Kind != Silent || !w.at.Equal(at.Add(within)) {
					t.Errorf("told %+v after %v", w.Word, w.at.Sub(at))
				}
			})
		t.Run("a reset the operator asked for, of a firmware that does not come back, is told too", func(t *testing.T) {
			r := newRig(t)
			c := r.open(recipe(within))
			r.rebooted(c)
			r.svc.status.Store(503)
			bounds := r.clk.Armed(within)
			c.Reset()
			r.clk.AwaitArms(t, within, bounds+1)
			r.clk.AwaitArms(t, pollEvery, 2)
			// The reset's own command of the monitor has its bound on the clock until it is answered.
			spinUntil(t, "the answer to the reset", func() bool { return r.clk.Waiters() == 2 })
			r.clk.Advance(within)
			if w := r.word(); w.Kind != Silent {
				t.Errorf("told %+v", w.Word)
			}
		})
		t.Run("a restart before the first answer is told as not ready alone", func(t *testing.T) {
			r := newRig(t)
			cfg := r.config(recipe(within))
			resets, left := make(chan struct{}, 1), -1
			var c *Controller
			cfg.onReset = func() { resets <- struct{}{} }
			queued := cfg.onQueued
			cfg.onQueued = func(w Word) {
				if w.Kind == Ready { // on the poll's goroutine, before it waits again
					c.mu.Lock()
					n := len(c.cur.rebooted)
					c.mu.Unlock()
					r.note(func() { left = n })
				}
				queued(w)
			}
			c = r.openWith(cfg)
			f := r.start(c)
			f.GuestReset()
			<-resets
			r.settle()
			if w := r.atBound(within, true); w.Kind != NotReady {
				t.Fatalf("told %+v", w.Word)
			}
			r.svc.status.Store(200)
			if w := r.tickUntilTold(); w.Kind != Ready || w.Restarts != 1 {
				t.Fatalf("told %+v", w.Word)
			}
			r.mu.Lock()
			defer r.mu.Unlock()
			if left != 0 {
				t.Errorf("the answer left %d resets to be watched for", left)
			}
		})
	})
}
