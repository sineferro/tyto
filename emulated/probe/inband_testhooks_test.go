// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package probe

import (
	"context"
	"net/http"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock/clocktest"
	"github.com/sineferro/libhootl/ipmi"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/emulated"
	"github.com/sineferro/tyto/internal/qemu/qemutest"
)

// channelPlay is what the firmware does with a request over one interface: how long it takes on the clock, and how it ends.
type channelPlay struct {
	takes time.Duration
	reply ipmi.Answer
	err   error
	hang  bool // it waits for the request's end
}

// playChannels has the probe's requests answered as plays says, keyed by the KCS channel and 0 for SSIF, and returns the
// channels asked, in order.
func playChannels(t *testing.T, b *bench, plays map[int]channelPlay) func() []int {
	t.Helper()
	var mu sync.Mutex
	var asked []int
	was := askOver
	t.Cleanup(func() { askOver = was })
	askOver = func(_ *emulated.Controller, ctx context.Context, kcs int, patience time.Duration,
		rq ipmi.Request) (ipmi.Answer, error) {
		mu.Lock()
		asked = append(asked, kcs)
		mu.Unlock()
		if rq.NetFn != 6 || rq.Command != 1 || patience != time.Minute {
			t.Errorf("asked %+v with patience %v", rq, patience)
		}
		p := plays[kcs]
		b.clk.Advance(p.takes)
		if p.hang {
			<-ctx.Done()
		}
		return p.reply, p.err
	}
	return func() []int {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(asked)
	}
}

// handedOver gives the controller the probe opens, once it has.
func handedOver(t *testing.T) <-chan *emulated.Controller {
	t.Helper()
	got := make(chan *emulated.Controller, 1)
	was := open
	t.Cleanup(func() { open = was })
	open = func(cfg emulated.Config) (*emulated.Controller, error) {
		c, err := was(cfg)
		got <- c
		return c, err
	}
	return got
}

// restarted has the firmware restart and returns once the controller has counted n restarts.
func (b *bench) restarted(c *emulated.Controller, n int) {
	b.t.Helper()
	b.proc.GuestReset()
	b.proc.Sync()
	counted(b.t, c, n)
}

// counted returns once the controller has counted n restarts, which it takes from the monitor apart from the test. It may
// be called off the test's goroutine.
func counted(t *testing.T, c *emulated.Controller, n int) {
	t.Helper()
	for deadline := time.Now().Add(qemutest.Failsafe); c.Restarts() != n; runtime.Gosched() {
		if time.Now().After(deadline) {
			t.Errorf("restarts %d, want %d", c.Restarts(), n)
			return
		}
	}
}

// answered runs the probe until its service has answered and its linger has passed.
func (b *bench) answered() *Report {
	b.t.Helper()
	b.status.Store(http.StatusOK)
	b.noPins()
	b.start()
	b.sweep()
	b.clk.AwaitArms(b.t, time.Second, 1)
	b.clk.Advance(2 * time.Second)
	b.clk.AwaitArms(b.t, linger, lingers)
	b.clk.Advance(linger)
	return b.wait()
}

func TestInband(t *testing.T) {
	t.Run("each KCS channel is asked once the service answered, and the report says how each did", func(t *testing.T) {
		b := newBench(t)
		asked := playChannels(t, b, map[int]channelPlay{
			1: {takes: 5 * time.Second, reply: ipmi.Answer{Completion: emulated.CodeTimeout}, err: emulated.ErrUntaken},
			2: {takes: 3 * time.Second, reply: ipmi.Answer{Completion: 0, Data: []byte("SECRETBYTES")}},
			3: {takes: 65 * time.Second, reply: ipmi.Answer{Completion: emulated.CodeTimeout}, err: emulated.ErrStalled},
			4: {reply: ipmi.Answer{Completion: emulated.CodeUnavailable}, err: emulated.ErrNoKCS},
		})
		r := b.answered()
		out := text(r)
		want := "in-band interfaces, asked for the device id once the service answered:\n" +
			"  kcs 1: took no byte of the request, in 5.0s\n" +
			"  kcs 2: answered in 3.0s, completion code 0x00\n" +
			"  kcs 3: took the request, no answer within 65.0s\n" +
			"  kcs 4: not wired: the emulator has no such channel\n" +
			"  ssif: not wired: the emulation file names none\n"
		if !strings.HasSuffix(out, want) || strings.Contains(out, "SECRET") {
			t.Errorf("the report:\n%s", out)
		}
		if got := asked(); !slices.Equal(got, []int{1, 2, 3, 4}) {
			t.Errorf("asked %v", got)
		}
	})
	t.Run("the console's silence is told as of the end, after the asks", func(t *testing.T) {
		b := newBench(t)
		playChannels(t, b, map[int]channelPlay{2: {takes: 3 * time.Second}})
		played := askOver
		askOver = func(c *emulated.Controller, ctx context.Context, kcs int, patience time.Duration,
			rq ipmi.Request) (ipmi.Answer, error) {
			if kcs == 2 {
				b.write(banner)
			}
			return played(c, ctx, kcs, patience, rq)
		}
		r := b.answered()
		if r.end != StageLoader || !r.wrote || r.silent != 3*time.Second || strings.Contains(text(r), loaderStopped) {
			t.Errorf("at the end %v, wrote %t, silent %v:\n%s", r.end, r.wrote, r.silent, text(r))
		}
	})
	t.Run("the SSIF an emulation file names is asked after the channels, and a code that is not 0 is told", func(t *testing.T) {
		b := newBench(t)
		e, err := platform.ParseEmulation([]byte(withSSIF))
		if err != nil {
			t.Fatal(err)
		}
		b.cfg.Recipe = &e.Recipes[0]
		asked := playChannels(t, b, map[int]channelPlay{
			0: {takes: time.Second, reply: ipmi.Answer{Completion: 0xc1}},
			1: {reply: ipmi.Answer{Completion: emulated.CodeFailed}, err: emulated.ErrBadAnswer},
			2: {reply: ipmi.Answer{Completion: emulated.CodeUnavailable}, err: emulated.ErrRestarted},
			3: {reply: ipmi.Answer{Completion: emulated.CodeUnavailable}, err: emulated.ErrNotRunning},
			4: {reply: ipmi.Answer{Completion: emulated.CodeUnavailable}, err: emulated.ErrNoSSIF},
		})
		out := text(b.answered())
		for _, line := range []string{"  kcs 1: an answer that breaks the interface's rules\n",
			"  kcs 2: the firmware restarted before it answered\n", "  kcs 3: no firmware ran to take it\n",
			"  kcs 4: refused\n", "  ssif: answered in 1.0s, completion code 0xc1\n"} {
			if !strings.Contains(out, line) {
				t.Errorf("no %q in the report:\n%s", line, out)
			}
		}
		if got := asked(); !slices.Equal(got, []int{1, 2, 3, 4, 0}) {
			t.Errorf("asked %v", got)
		}
	})
	t.Run("the trace is turned off before the interfaces are asked, and a trace that stays on asks none", func(t *testing.T) {
		for _, refused := range []bool{false, true} {
			b := newBench(t)
			asked := playChannels(t, b, nil)
			played := askOver
			var saw []string
			askOver = func(c *emulated.Controller, ctx context.Context, kcs int, patience time.Duration,
				rq ipmi.Request) (ipmi.Answer, error) {
				if kcs == 1 {
					saw = b.proc.SyncFull()
				}
				return played(c, ctx, kcs, patience, rq)
			}
			conf := qemutest.Conf{Events: emulated.UnansweredEvent + "\n", RefusePin: "*", Refuse: "qom-set"}
			if refused {
				conf.Refuse = "trace-event-set-state"
			}
			b.prog.Configure(b.prog.Path, conf)
			b.status.Store(http.StatusOK)
			b.start()
			b.trace("")
			b.sweep()
			b.clk.AwaitArms(t, time.Second, 1)
			b.clk.Advance(2 * time.Second)
			b.clk.AwaitArms(t, linger, lingers)
			b.clk.Advance(linger)
			r := b.wait()
			off := `trace-event-set-state {"enable":false,"name":"` + emulated.UnansweredEvent + `"}`
			switch {
			case !refused && (!slices.Contains(saw, off) || r.traceCut || len(asked()) != kcsChannels):
				t.Errorf("asked %v, the trace turned off before %t, cut %t", asked(), slices.Contains(saw, off), r.traceCut)
			case refused && (len(asked()) != 0 ||
				!strings.HasSuffix(text(r), "in-band interfaces: not asked: the trace could not be turned off\n")):
				t.Errorf("asked %v:\n%s", asked(), text(r))
			}
		}
	})
	t.Run("the run's bound ends the asking, and what was left is not asked", func(t *testing.T) {
		b := newBench(t)
		asked := playChannels(t, b, map[int]channelPlay{
			1: {takes: within, hang: true, reply: ipmi.Answer{Completion: emulated.CodeTimeout}, err: emulated.ErrStalled},
		})
		out := text(b.answered())
		if !strings.Contains(out, "  kcs 1: not asked to its end: the bound passed\n  kcs 2: not asked: the bound passed\n") {
			t.Errorf("the report:\n%s", out)
		}
		if got := asked(); !slices.Equal(got, []int{1}) {
			t.Errorf("asked %v", got)
		}
	})
	t.Run("asks that follow a restart of a firmware that had answered say nothing about the channels", func(t *testing.T) {
		for name, tc := range map[string]struct{ before, during, after bool }{
			"a restart before the asks":   {after: true},
			"a restart during the asks":   {during: true},
			"a restart before the answer": {before: true},
			"no restart":                  {},
		} {
			t.Run(name, func(t *testing.T) {
				b := newBench(t)
				opened := handedOver(t)
				var ran *emulated.Controller
				playChannels(t, b, nil)
				played := askOver
				askOver = func(c *emulated.Controller, ctx context.Context, kcs int, patience time.Duration,
					rq ipmi.Request) (ipmi.Answer, error) {
					ran = c
					if tc.during && kcs == 2 {
						b.restarted(c, 1)
					}
					if tc.after && kcs == 1 {
						counted(t, c, 1)
					}
					return played(c, ctx, kcs, patience, rq)
				}
				b.noPins()
				b.start()
				if tc.before {
					b.restarted(<-opened, 1)
				}
				b.status.Store(http.StatusOK)
				b.sweep()
				b.clk.AwaitArms(t, time.Second, 1)
				b.clk.Advance(2 * time.Second)
				b.clk.AwaitArms(t, linger, lingers)
				if tc.after {
					b.proc.GuestReset()
					b.proc.Sync()
				}
				b.clk.Advance(linger)
				r := b.wait()
				if ran == nil {
					t.Fatal("nothing was asked")
				}
				out := text(r)
				if got, want := strings.Contains(out, inbandRestarted), tc.during || tc.after; got != want {
					t.Errorf("restarts %d, told %t, want %t:\n%s", r.restarts, got, want, out)
				}
				if !strings.Contains(out, "  kcs 1: ") {
					t.Errorf("what each channel did is gone:\n%s", out)
				}
			})
		}
	})
	t.Run("nothing is asked of a firmware whose service never answered", func(t *testing.T) {
		b := newBench(t)
		asked := playChannels(t, b, nil)
		opened := handedOver(t)
		b.cfg.Within = short
		b.start()
		b.restarted(<-opened, 1)
		r := b.expire()
		out := text(r)
		if !strings.HasSuffix(out, "in-band interfaces: not asked: the service did not answer\n") || r.inband.Restarted {
			t.Errorf("restarted %t, the report:\n%s", r.inband.Restarted, out)
		}
		if got := asked(); len(got) != 0 {
			t.Errorf("asked %v", got)
		}
	})
	t.Run("an interrupt after the service answered asks nothing", func(t *testing.T) {
		b := newBench(t)
		asked := playChannels(t, b, nil)
		b.status.Store(http.StatusOK)
		b.start()
		b.clk.AwaitArms(t, time.Second, 1)
		b.clk.Advance(time.Second)
		b.clk.AwaitArms(t, linger, lingers)
		out := text(b.finish())
		if !strings.HasSuffix(out, "in-band interfaces: not asked: the run was interrupted\n") {
			t.Errorf("the report:\n%s", out)
		}
		if got := asked(); len(got) != 0 {
			t.Errorf("asked %v", got)
		}
	})
}

const withSSIF = `apiVersion: roost/v1
kind: Emulation
recipes:
  - machine: {type: ast2600-evb}
    storage:
      - {as: flash, size: 32KiB, pieces: [{at: 0}]}
    network:
      - {port: eth0, serves: true}
    ssif: {bus: aspeed.i2c.bus.11, address: 0x10}
`

// The asks end once the probe's bound has passed, whatever the clock is advanced by while the timer of that bound is armed.
func TestInbandBoundArmedAsTheClockMoves(t *testing.T) {
	was := askOver
	t.Cleanup(func() { askOver = was })
	for _, during := range []time.Duration{time.Minute, 20 * time.Second} {
		clk := clocktest.NewStepping(time.Unix(0, 0))
		askOver = func(_ *emulated.Controller, ctx context.Context, _ int, _ time.Duration,
			_ ipmi.Request) (ipmi.Answer, error) {
			if ctx.Err() == nil && during < time.Minute {
				clk.Advance(time.Minute - during)
			}
			select {
			case <-ctx.Done():
			case <-time.After(30 * time.Second):
				t.Errorf("advanced by %v as it was armed, and to 1m, the ask still goes on", during)
			}
			return ipmi.Answer{}, ctx.Err()
		}
		s := &sink{start: clk.Now()}
		s.p.seen[StageRedfish] = true
		clk.Next(during)
		in := askInband(t.Context(), Config{Within: time.Minute, Clock: clk}, nil, s, &platform.Recipe{}, false)
		if len(in.Channels) == 0 || !strings.HasSuffix(in.Channels[0].Said, "the bound passed") {
			t.Errorf("advanced by %v as it was armed: %+v", during, in)
		}
		in = askInband(t.Context(), Config{Within: time.Minute, Clock: clk}, nil, s, &platform.Recipe{}, false)
		if in.Not != "the bound passed" || len(in.Channels) != 0 {
			t.Errorf("once the bound has passed: %+v", in)
		}
	}
}
