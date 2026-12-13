// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"os"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/format/trace"
	"github.com/sineferro/tyto/record"
	"github.com/sineferro/tyto/testing/hooks"
	"github.com/sineferro/tyto/testing/stubbmc"
)

// holdTraceEnv, set in a command's child, holds every write to its trace after the header for ever.
const holdTraceEnv = "RECORD_TEST_HOLD_TRACE"

func init() {
	commandSetup = append(commandSetup, func() {
		if os.Getenv(holdTraceEnv) == "" {
			return
		}
		var writes atomic.Int64
		hooks.OnTraceWrite(func(file string, n int) (int, error) {
			if file == trace.File && writes.Add(1) > 1 {
				select {}
			}
			return n, nil
		})
	})
}

// heldGet is a GET the stub answers an hour after it comes.
func heldGet() stubbmc.Rule {
	held := answer("GET", "/redfish/v1/Held", 200, `{}`)
	held.Respond.Delay = time.Hour
	return held
}

// stalledAtStop starts a run whose second line's write the disk holds, with a GET held in flight when cut is
// set; it returns once the write is held, the run told to stop and its drain armed.
func stalledAtStop(t *testing.T, inFlight bool, edit func(*record.Proxy)) (*rig, <-chan time.Duration) {
	t.Helper()
	hold := onHoldWrites(t, trace.File)
	flushed := onFlush(t)
	r := setup(t, script(heldGet()))
	timers := watchTimers(r)
	r.proxy.Drain = time.Minute
	if edit != nil {
		edit(r.proxy)
	}
	r.start()
	answered(t, r, get("/redfish/v1/", r.run.Addr()), 200)
	flushed.next(t)
	hold.arm()
	answered(t, r, get("/redfish/v1/Systems", r.run.Addr()), 200)
	await(t, hold.held, "the second line's write held")
	if inFlight {
		send(t, r.dial(), get("/redfish/v1/Held", r.run.Addr()))
		r.bmc.held(t, time.Hour)
	}
	r.cancel()
	armed(t, timers, time.Minute)
	return r, timers
}

// graceEnds waits for the run to give the writer its grace, and lets the grace pass.
func graceEnds(t *testing.T, r *rig, timers <-chan time.Duration) {
	t.Helper()
	armed(t, timers, record.WriterGrace)
	r.clk.Advance(record.WriterGrace)
}

// endedHeld checks a run that ended with a write held: its trace whole up to the line before it, with no stop
// line, and its exit code.
func endedHeld(t *testing.T, r *rig, code int) {
	t.Helper()
	e, ok := r.wait()
	if !ok {
		t.Fatal("the run waited on the held write")
	}
	atRest(t, r.out)
	tr := readTrace(t, r.out)
	if len(tr.Lines) != 1 || string(tr.Lines[0].RawPath) != "/redfish/v1/" || tr.Stop != nil {
		t.Errorf("%d lines, stop %+v; want the first line alone and no stop line", len(tr.Lines), tr.Stop)
	}
	if e.code != code {
		t.Errorf("the run ended %d (%v), want %d", e.code, e.err, code)
	}
}

func TestStopWithWriteHeld(t *testing.T) {
	t.Run("at the drain's deadline a line's write held: the run ends at the writer's grace without it, the trace "+
		"whole to its last line, no stop line, exit 10", func(t *testing.T) {
		r, timers := stalledAtStop(t, false, nil)
		r.clk.Advance(time.Minute)
		graceEnds(t, r, timers)
		endedHeld(t, r, 10)
	})
	t.Run("the same with a request cut at the deadline: exit 13", func(t *testing.T) {
		r, timers := stalledAtStop(t, true, nil)
		r.clk.Advance(time.Minute)
		graceEnds(t, r, timers)
		endedHeld(t, r, 13)
	})
	t.Run("a second signal ends it the same way at the grace's end", func(t *testing.T) {
		cut := make(chan struct{})
		r, timers := stalledAtStop(t, true, func(p *record.Proxy) { p.Cut = cut })
		close(cut)
		graceEnds(t, r, timers)
		endedHeld(t, r, 13)
	})
	t.Run("a writer idle at the stop whose stop line the disk then holds: one signal ends the run at the deadline "+
		"and the grace, exit 10", func(t *testing.T) {
		hold := onHoldWrites(t, trace.File)
		flushed := onFlush(t)
		r := setup(t, script())
		timers := watchTimers(r)
		r.proxy.Drain = time.Minute
		r.start()
		answered(t, r, get("/redfish/v1/", r.run.Addr()), 200)
		flushed.next(t)
		hold.arm()
		r.cancel()
		armed(t, timers, time.Minute)
		await(t, hold.held, "the stop line's write held")
		r.clk.Advance(time.Minute)
		graceEnds(t, r, timers)
		endedHeld(t, r, 10)
	})
	t.Run("a quick second signal with a writer slow but sound: every line and the stop line written, exit 0",
		func(t *testing.T) {
			entered, release := stallWriter(t)
			cut := make(chan struct{})
			// Answers with no body: nothing is stored that the cut, should it come first, would abandon.
			r := setup(t, script(answer("GET", "/redfish/v1/Empty", 204, "")))
			timers := watchTimers(r)
			r.proxy.Drain, r.proxy.Cut = time.Hour, cut
			r.start()
			for range 5 {
				answered(t, r, get("/redfish/v1/Empty", r.run.Addr()), 204)
			}
			await(t, entered, "the writer slow on the first line")
			r.cancel()
			armed(t, timers, time.Hour)
			close(cut)
			armed(t, timers, record.WriterGrace)
			release()
			if tr, e := r.runEnded(); len(tr.Lines) != 5 || tr.Stop == nil || e.code != 0 {
				t.Errorf("%d lines, stop %+v, exit %d; want 5, a stop line and 0", len(tr.Lines), tr.Stop, e.code)
			}
		})
	t.Run("a third signal ends at once the grace given a write the disk holds after the cut",
		func(t *testing.T) {
			hold := onHoldWrites(t, trace.File)
			cut, abort := make(chan struct{}), make(chan struct{})
			r := setup(t, script(heldGet()))
			timers := watchTimers(r)
			r.proxy.Drain, r.proxy.Cut, r.proxy.Abort = time.Hour, cut, abort
			r.start()
			send(t, r.dial(), get("/redfish/v1/Held", r.run.Addr()))
			r.bmc.held(t, time.Hour)
			r.cancel()
			armed(t, timers, time.Hour)
			hold.arm()
			close(cut)
			await(t, hold.held, "the cut line's write held")
			done := make(chan int, 1)
			go func() {
				code, _ := r.run.Wait()
				done <- code
			}()
			select {
			case code := <-done:
				t.Fatalf("the run ended %d while the cut line's write was held, before a third signal", code)
			default:
			}
			close(abort)
			if code := await(t, done, "the run's end at the third signal"); code != 13 {
				t.Errorf("the run ended %d, want 13", code)
			}
			r.waited = true
			if tr := readTrace(t, r.out); len(tr.Lines) != 0 || tr.Stop != nil {
				t.Errorf("%d lines, stop %+v; want neither", len(tr.Lines), tr.Stop)
			}
		})
}

func TestAbortMidCut(t *testing.T) {
	t.Run("a third signal while a cut request has yet to end counts it cut: exit 13", func(t *testing.T) {
		entered, release := make(chan struct{}, 1), make(chan struct{})
		hooks.OnRecordOverhead(func(int) {
			entered <- struct{}{}
			<-release
		})
		t.Cleanup(func() {
			close(release)
			hooks.OnRecordOverhead(nil)
		})
		cut, abort := make(chan struct{}), make(chan struct{})
		r := setup(t, script())
		timers := watchTimers(r)
		r.proxy.Drain, r.proxy.Cut, r.proxy.Abort = time.Hour, cut, abort
		r.start()
		send(t, r.dial(), get("/redfish/v1/", r.run.Addr()))
		await(t, entered, "the request held on its way upstream")
		r.cancel()
		armed(t, timers, time.Hour)
		close(cut)
		close(abort)
		if e, ok := r.wait(); !ok || e.code != 13 {
			t.Errorf("the run ended %d (%v), want 13", e.code, ok)
		}
	})
}

func TestReadAtStop(t *testing.T) {
	t.Run("a request read as the stop lets its idle connection go is never sent", func(t *testing.T) {
		entered, release := make(chan struct{}, 1), make(chan struct{})
		hooks.OnRecordRead(func() {
			select {
			case entered <- struct{}{}:
			default:
			}
			<-release
		})
		t.Cleanup(func() { hooks.OnRecordRead(nil) })
		r := newRig(t, script(), nil)
		c := r.sent(get("/redfish/v1/Systems", r.run.Addr()))
		await(t, entered, "the request read")
		r.cancel()
		closedOn(t, c, "the stop")
		close(release)
		e, ok := r.wait()
		if !ok {
			t.Fatal("the run did not end")
		}
		if n := len(r.bmc.Log()); n != 0 {
			t.Errorf("%d requests reached the stub after the stop let their connection go", n)
		}
		if tr := readTrace(t, r.out); len(tr.Lines) != 0 || e.code != 0 {
			t.Errorf("%d lines, exit %d; want none and 0", len(tr.Lines), e.code)
		}
	})
}

func TestCommandThirdSignal(t *testing.T) {
	t.Run("tyto record: a cut whose line the disk holds keeps the run until a third TERM, which ends it: exit 13",
		func(t *testing.T) {
			held := answer("DELETE", heldSession, 204, "")
			held.Respond.Delay = time.Hour
			b, out := serveStub(t, script(held), newDriven()), outPath(t)
			t.Setenv(holdTraceEnv, "1")
			c := startCommand(t, recordArgs(b.Addr(), out, "--intent", "write", "--drain", "1h")...)
			conn := dialAny(t, c.addr)
			send(t, conn, request("DELETE", heldSession, c.addr, ""))
			b.waitLog(t, "the held DELETE", func(log []stubbmc.Entry) bool { return len(log) == 1 })
			c.signal(t, syscall.SIGTERM)
			refusesNew(t, c.addr)
			c.signal(t, syscall.SIGTERM)
			// The cut resets the DELETE: the second signal is taken, and a third is not merged with it.
			if _, err := talk(t, conn, ""); !isReset(err) {
				t.Fatalf("the DELETE: %v, want a reset", err)
			}
			c.signal(t, syscall.SIGTERM)
			if code := c.exited(t); code != 13 {
				t.Errorf("exit %d, want 13; stderr %q", code, c.stderr.String())
			}
		})
}
