// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/internal/format/trace"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/record"
	"github.com/sineferro/tyto/testing/hooks"
	"github.com/sineferro/tyto/testing/stubbmc"
	"github.com/sineferro/tyto/testing/testkit"
)

// refusedAtStart checks the rig's proxy, set up but not started, is refused at start with exit 2, sending nothing.
func refusedAtStart(t *testing.T, r *rig) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	run, err := r.proxy.Start(ctx)
	if err == nil {
		cancel()
		run.Wait()
		t.Fatal("Start took it")
	}
	if code := exit.Code(err); code != int(exit.Usage) {
		t.Errorf("the refusal exits %d (%v), want %d", code, err, exit.Usage)
	}
	if n := len(r.bmc.Events()); n != 0 {
		t.Errorf("the refused start opened %d upstream connections", n)
	}
}

// diskWrites reports each write to the trace's files, and fails each with ENOSPC while full is set. With half
// set, the next write to the trace itself takes half its bytes before the disk fills; with stall set, the first
// write to a request's sidecar blocks until the test ends.
type diskWrites struct {
	full, half, stall atomic.Bool
	ch                chan string
	stalled, halved   chan struct{}
	release           chan struct{}
	traceFull         atomic.Int64 // writes to the trace refused
}

func onDiskWrites(t *testing.T) *diskWrites {
	t.Helper()
	d := &diskWrites{ch: make(chan string, 4096), stalled: make(chan struct{}, 1), halved: make(chan struct{}, 1),
		release: make(chan struct{})}
	hooks.OnTraceWrite(func(file string, n int) (int, error) {
		full := d.full.Load()
		select {
		case d.ch <- fmt.Sprint(full, " ", file):
		default:
		}
		switch {
		case file == trace.File && d.half.CompareAndSwap(true, false):
			d.halved <- struct{}{}
			return n / 2, syscall.ENOSPC
		case full:
			if file == trace.File {
				d.traceFull.Add(1)
			}
			return 0, syscall.ENOSPC
		case strings.HasSuffix(file, ".req") && d.stall.CompareAndSwap(true, false):
			d.stalled <- struct{}{}
			<-d.release
		}
		return n, nil
	})
	t.Cleanup(func() {
		close(d.release)
		hooks.OnTraceWrite(nil)
	})
	return d
}

// counted is a body whose every 4 bytes differ, so a sidecar that skips and resumes cannot pass for a prefix.
func counted(n int) []byte {
	b := make([]byte, n)
	for i := 0; i+4 <= n; i += 4 {
		binary.BigEndian.PutUint32(b[i:], uint32(i/4))
	}
	return b
}

// recordsOf reads the run's trace in stream order, by kind.
func recordsOf(t *testing.T, dir string) []string {
	t.Helper()
	f, err := os.Open(filepath.Join(dir, trace.File))
	testkit.Must(t, err)
	defer f.Close()
	rd, err := trace.NewReader(f, trace.DefaultLimits)
	testkit.Must(t, err)
	var out []string
	for {
		rec, err := rd.Record()
		switch {
		case errors.Is(err, io.EOF):
			return out
		case err != nil:
			t.Fatalf("reading the trace after %q: %v", out, err)
		case rec.Line != nil:
			out = append(out, string(rec.Line.Method)+" "+string(rec.Line.RawPath))
		case rec.Gap != nil:
			out = append(out, fmt.Sprintf("gap %d %v..%v", rec.Gap.Lost, rec.Gap.From, rec.Gap.To))
		case rec.Stop != nil:
			out = append(out, "stop")
		default:
			out = append(out, "role")
		}
	}
}

// await waits for a write to a file whose name ends with suffix, made while the disk was full or not.
func (d *diskWrites) await(t *testing.T, full bool, suffix string) {
	t.Helper()
	deadline := time.After(failsafe)
	for {
		select {
		case w := <-d.ch:
			state, file, _ := strings.Cut(w, " ")
			if state == fmt.Sprint(full) && strings.HasSuffix(file, suffix) {
				return
			}
		case <-deadline:
			t.Fatalf("no write to a %s file with the disk full %v", suffix, full)
		}
	}
}

// stallWriter holds the run's writer on the first line it takes until release, or the test's end.
func stallWriter(t *testing.T) (entered <-chan struct{}, release func()) {
	t.Helper()
	in, gate := make(chan struct{}, 1), make(chan struct{})
	var once sync.Once
	release = func() { once.Do(func() { close(gate) }) }
	var first atomic.Bool
	hooks.OnRecordWrite(func(int) {
		if first.CompareAndSwap(false, true) {
			in <- struct{}{}
			<-gate
		}
	})
	t.Cleanup(func() {
		release()
		hooks.OnRecordWrite(nil)
	})
	return in, release
}

// walkTargets are requests a client walking the mockup makes, one a second.
var walkTargets = []string{"/redfish/v1/", "/redfish/v1/Systems", system, "/redfish/v1/Chassis", "/redfish/v1/Managers",
	"/redfish/v1/SessionService", "/redfish/v1/AccountService", "/redfish/v1/UpdateService"}

// walked is what a walk left: the answers the client got, when each request reached the stub, and how the run
// ended.
type walked struct {
	answers  [][]byte
	arrivals []time.Duration
	tr       *trace.Trace
	end      ended
}

// walk runs the walk through a proxy with queue; a stalled walk holds the writer on its first line, once it
// has taken it, until the walk is done.
func walk(t *testing.T, queue int, stalled bool) walked {
	t.Helper()
	entered, release := make(<-chan struct{}), func() {}
	if stalled {
		entered, release = stallWriter(t)
	}
	r := newRig(t, script(), func(p *record.Proxy) { p.Queue = queue })
	var w walked
	for i, target := range walkTargets {
		if i > 0 {
			r.clk.Advance(time.Second)
		}
		w.answers = append(w.answers, okExchange(t, r, get(target, r.run.Addr())))
		if i == 0 && stalled {
			await(t, entered, "the writer stalled on the first line")
		}
	}
	release()
	w.tr, w.end = r.stop()
	for _, e := range r.bmc.Log() {
		w.arrivals = append(w.arrivals, e.Arrived.Sub(epoch))
	}
	return w
}

func TestContainment(t *testing.T) {
	t.Run("T-REC-023", func(t *testing.T) {
		timed := answer("GET", "/redfish/v1/Timed", 200, strings.Repeat("x", 20))
		timed.Respond.Delay = 2 * time.Second
		timed.Respond.Trickle = &stubbmc.Trickle{Bytes: 10, Every: 3 * time.Second}
		// line runs one timed exchange, the proxy's own time raised by overhead, and returns its line.
		line := func(t *testing.T, overhead time.Duration) trace.Line {
			t.Helper()
			stamps := onStamp(t)
			r := newRig(t, script(timed), nil)
			if overhead > 0 {
				hooks.OnRecordOverhead(func(int) { r.clk.Advance(overhead) })
				t.Cleanup(func() { hooks.OnRecordOverhead(nil) })
			}
			c := r.sent(get("/redfish/v1/Timed", r.run.Addr()))
			seen := reading(c)
			r.bmc.held(t, timed.Respond.Delay)
			stamps.await(t, "sent")
			r.clk.Advance(timed.Respond.Delay)
			stamps.await(t, "first")
			r.bmc.held(t, timed.Respond.Trickle.Every)
			r.clk.Advance(timed.Respond.Trickle.Every)
			var want bytes.Buffer
			if err := wire.WriteResponse(&want, &wire.Response{Status: 200, Reason: "OK", Headers: timed.Respond.Headers,
				Body: timed.Respond.Body}); err != nil {
				t.Fatal(err)
			}
			seen.until(t, want.Len())
			if !bytes.Equal(seen.bytes(), want.Bytes()) {
				t.Errorf("the client got %q", seen.bytes())
			}
			return lineFor(t, r.finish(), "GET", "/redfish/v1/Timed")
		}
		t.Run("time the proxy adds shows in proxy_ms alone; ttfb_ms and dur_ms are the stub's", func(t *testing.T) {
			if l := line(t, 750*time.Millisecond); l.TTFBMs != 2000 || l.DurMs != 5000 || l.ProxyMs != 750 {
				t.Errorf("ttfb_ms %v dur_ms %v proxy_ms %v, want 2000, 5000 and 750", l.TTFBMs, l.DurMs, l.ProxyMs)
			}
		})
	})
	t.Run("T-REC-220", func(t *testing.T) {
		t.Run("a full disk mid-upload: bytes relayed whole, the body flagged truncated, a gap once space returns, exit 10",
			func(t *testing.T) {
				const target = "/redfish/v1/Managers/BMC/Upload"
				done := answer("POST", target, 200, `{"ok":1}`)
				disk := onDiskWrites(t)
				r := newRig(t, script(done), nil)
				body := counted(512 << 10)
				half := len(body) / 2
				c := r.dial()
				head := fmt.Sprintf("POST %s HTTP/1.1\r\nHost: %s\r\nContent-Type: application/octet-stream\r\n"+
					"Content-Length: %d\r\nConnection: close\r\n\r\n", target, r.run.Addr(), len(body))
				send(t, c, head+string(body[:half]))
				disk.await(t, false, ".req")
				disk.full.Store(true)
				if _, err := c.Write(body[half : len(body)-1]); err != nil {
					t.Fatal(err)
				}
				disk.await(t, true, ".req")
				r.clk.Advance(3 * time.Second)
				answered(t, r, get("/redfish/v1/", r.run.Addr()), 200)
				disk.await(t, true, trace.File)
				disk.full.Store(false)
				got, err := talk(t, c, string(body[len(body)-1:]))
				var want bytes.Buffer
				if werr := wire.WriteResponse(&want, &wire.Response{Status: 200, Reason: "OK", Headers: done.Respond.Headers,
					Body: done.Respond.Body}); werr != nil {
					t.Fatal(werr)
				}
				if err != nil || !bytes.Equal(got, want.Bytes()) {
					t.Errorf("the upload's answer: %q (%v), want the stub's", got, err)
				}
				tr, e := r.stop()
				for _, en := range r.bmc.Log() {
					if en.Method == "POST" && en.BodySHA256 != sum(body) {
						t.Errorf("the upload reached the stub as %d bytes, hash %s", en.BodyLen, en.BodySHA256)
					}
				}
				b := lineFor(t, tr, "POST", target).ReqBody
				if b == nil || !b.Truncated || b.Len != int64(len(body)) || b.SHA256 != sum(body) || b.Stored <= 0 ||
					b.Stored >= b.Len {
					t.Fatalf("reqBody %+v, want the whole length and hash, part stored, truncated", b)
				}
				if got := sidecar(t, r.out, b); !bytes.Equal(got, body[:b.Stored]) {
					t.Errorf("the sidecar holds %d bytes that are not the body's first %d: it resumed", len(got), b.Stored)
				}
				if want := []trace.Gap{{Lost: 1, From: 3, To: 3}}; !reflect.DeepEqual(tr.Gaps, want) {
					t.Errorf("gaps %+v, want %+v: the read's line", tr.Gaps, want)
				}
				wantExit(t, e, 10)
			})
		t.Run("a disk that fills mid-line: the trace cut back to its last whole line, the gap written before the next line",
			func(t *testing.T) {
				disk := onDiskWrites(t)
				flushed := onFlush(t)
				r := newRig(t, script(), nil)
				answered(t, r, get("/redfish/v1/", r.run.Addr()), 200)
				flushed.next(t)
				r.clk.Advance(3 * time.Second)
				disk.half.Store(true)
				answered(t, r, get("/redfish/v1/Systems", r.run.Addr()), 200)
				await(t, disk.halved, "the line cut mid-write")
				r.clk.Advance(2 * time.Second)
				answered(t, r, get("/redfish/v1/Chassis", r.run.Addr()), 200)
				_, e := r.stop()
				want := []string{"GET /redfish/v1/", "gap 1 3..3", "GET /redfish/v1/Chassis", "stop"}
				if got := recordsOf(t, r.out); !slices.Equal(got, want) {
					t.Errorf("records %q, want %q", got, want)
				}
				wantExit(t, e, 10)
			})
		t.Run("a disk full through the stop: the run ends, exit 10, no write retried, the trace whole to its last line",
			func(t *testing.T) {
				disk := onDiskWrites(t)
				flushed := onFlush(t)
				r := newRig(t, script(), nil)
				answered(t, r, get("/redfish/v1/", r.run.Addr()), 200)
				flushed.next(t)
				disk.full.Store(true)
				answered(t, r, get("/redfish/v1/Systems", r.run.Addr()), 200)
				disk.await(t, true, trace.File)
				before := disk.traceFull.Load()
				tr, e := r.stop()
				if got := disk.traceFull.Load() - before; got > 3 {
					t.Errorf("%d writes to the full trace after the stop, want at most the gap's and the stop's", got)
				}
				if len(tr.Lines) != 1 || tr.Stop != nil || e.code != 10 {
					t.Errorf("%d lines, stop %+v, exit %d; want the first line alone, no stop and 10", len(tr.Lines), tr.Stop,
						e.code)
				}
			})
		t.Run("a body's sidecar alone failing: the body cut, no gap line, exit 10", func(t *testing.T) {
			hooks.OnTraceWrite(func(file string, n int) (int, error) {
				if strings.HasPrefix(file, "bodies/") {
					return 0, syscall.ENOSPC
				}
				return n, nil
			})
			t.Cleanup(func() { hooks.OnTraceWrite(nil) })
			r := newRig(t, script(), nil)
			okExchange(t, r, get("/redfish/v1/", r.run.Addr()))
			tr, e := r.stop()
			b := lineFor(t, tr, "GET", "/redfish/v1/").RespBody
			if b == nil || !b.Truncated || b.Stored != 0 || len(tr.Gaps) != 0 || e.code != 10 {
				t.Errorf("respBody %+v, gaps %+v, exit %d; want the body cut, no gap, and 10", b, tr.Gaps, e.code)
			}
		})
		t.Run("a disk that never fills loses nothing: no gap, nothing truncated, exit 0", func(t *testing.T) {
			onDiskWrites(t)
			r := newRig(t, script(), nil)
			okExchange(t, r, request("POST", "/redfish/v1/Systems", r.run.Addr(), strings.Repeat("u", 64<<10)))
			tr := r.finish()
			if l := lineFor(t, tr, "POST", "/redfish/v1/Systems"); l.ReqBody == nil || l.ReqBody.Truncated ||
				len(tr.Gaps) != 0 {
				t.Errorf("reqBody %+v gaps %+v, want the body whole and no gap", l.ReqBody, tr.Gaps)
			}
		})
	})
	t.Run("T-REC-221", func(t *testing.T) {
		t.Run("a stalled writer and a short queue change nothing on the wire; a gap names the lost lines, exit 10",
			func(t *testing.T) {
				plain := walk(t, len(walkTargets), false)
				stalled := walk(t, 2, true)
				if !slices.EqualFunc(plain.answers, stalled.answers, bytes.Equal) {
					t.Error("the client's answers differ under the stall")
				}
				if !slices.Equal(plain.arrivals, stalled.arrivals) {
					t.Errorf("the stub's arrivals %v under the stall, %v without", stalled.arrivals, plain.arrivals)
				}
				kept := map[int]bool{}
				for _, l := range stalled.tr.Lines {
					kept[l.Seq] = true
				}
				var lost []float64
				for seq := 1; seq <= len(walkTargets); seq++ {
					if !kept[seq] {
						lost = append(lost, float64(seq-1))
					}
				}
				if len(stalled.tr.Lines) != 1+2 {
					t.Fatalf("%d lines kept, want the stalled one and the queue's 2", len(stalled.tr.Lines))
				}
				want := []trace.Gap{{Lost: len(lost), From: lost[0], To: lost[len(lost)-1]}}
				if !reflect.DeepEqual(stalled.tr.Gaps, want) {
					t.Errorf("gaps %+v, want %+v", stalled.tr.Gaps, want)
				}
				if stalled.end.code != 10 || plain.end.code != 0 {
					t.Errorf("the runs ended %d stalled and %d not, want 10 and 0", stalled.end.code, plain.end.code)
				}
			})
		t.Run("a request's sidecar stalled mid-upload: the upload relayed whole and answered, its body cut, exit 10",
			func(t *testing.T) {
				const target = "/redfish/v1/Managers/BMC/Upload"
				disk := onDiskWrites(t)
				disk.stall.Store(true)
				r := setup(t, script(answer("POST", target, 200, `{"ok":1}`)))
				timers := watchTimers(r)
				r.proxy.Drain = time.Minute
				r.start()
				body := counted(256 << 10)
				got := okExchange(t, r, request("POST", target, r.run.Addr(), string(body),
					"Content-Type: application/octet-stream"))
				if !bytes.HasPrefix(got, []byte("HTTP/1.1 200 ")) {
					t.Errorf("the upload's answer: %.40q", got)
				}
				await(t, disk.stalled, "the sidecar's stalled write")
				r.cancel()
				armed(t, timers, time.Minute)
				r.clk.Advance(time.Minute)
				tr, e := r.runEnded()
				for _, en := range r.bmc.Log() {
					if en.Method == "POST" && en.BodySHA256 != sum(body) {
						t.Errorf("the upload reached the stub as %d bytes, hash %s", en.BodyLen, en.BodySHA256)
					}
				}
				b := lineFor(t, tr, "POST", target).ReqBody
				if b == nil || !b.Truncated || b.Len != int64(len(body)) || b.SHA256 != sum(body) || b.Stored >= b.Len {
					t.Fatalf("reqBody %+v, want the whole length and hash, cut short", b)
				}
				if got := sidecar(t, r.out, b); !bytes.Equal(got, body[:b.Stored]) {
					t.Errorf("the sidecar holds %d bytes that are not the body's first %d", len(got), b.Stored)
				}
				if len(tr.Gaps) != 0 || e.code != 10 {
					t.Errorf("gaps %+v, exit %d; want none, a sidecar's loss alone, and 10", tr.Gaps, e.code)
				}
			})
		t.Run("the queue holds at most 64 MiB: lines of large heads past it are lost to a gap, small ones are not",
			func(t *testing.T) {
				const sends = 90
				// pads are header lines of 60 KiB each, under the head's per-line cap, n of them.
				pads := func(n int) []string {
					out := make([]string, n)
					for i := range out {
						out[i] = fmt.Sprintf("X-Pad-%d: %s", i, strings.Repeat("p", 60<<10))
					}
					return out
				}
				run := func(pad []string) (*trace.Trace, ended) {
					entered, release := stallWriter(t)
					r := newRig(t, script(), nil)
					for i := range sends {
						okExchange(t, r, get("/redfish/v1/", r.run.Addr(), pad...))
						if i == 0 {
							await(t, entered, "the writer stalled on the first line")
						}
					}
					release()
					return r.stop()
				}
				tr, e := run(pads(15))
				kept := len(tr.Lines)
				if kept < 30 || kept >= sends || len(tr.Gaps) != 1 || tr.Gaps[0].Lost != sends-kept || e.code != 10 {
					t.Errorf("large heads: %d lines kept, gaps %+v, exit %d; want 30 to %d kept, the rest in one gap, and 10",
						kept, tr.Gaps, e.code, sends-1)
				}
				tr, e = run(nil)
				if len(tr.Lines) != sends || len(tr.Gaps) != 0 || e.code != 0 {
					t.Errorf("small heads: %d lines, gaps %+v, exit %d; want %d, none and 0", len(tr.Lines), tr.Gaps, e.code,
						sends)
				}
			})
		t.Run("a line's write held on the trace: the next exchange's answer, with a body to store, arrives whole",
			heldLineNextAnswer)
		t.Run("body writes held: goroutines, descriptors and heap stay bounded by the queue over many exchanges",
			heldBodiesBounded)
		t.Run("a line that finds the queue full is lost to a gap written before the next line that gets a place",
			func(t *testing.T) {
				entered, release := stallWriter(t)
				flushed := onFlush(t)
				r := newRig(t, script(), func(p *record.Proxy) { p.Queue = 1 })
				answered(t, r, get("/redfish/v1/", r.run.Addr()), 200)
				await(t, entered, "the writer stalled on the first line")
				r.clk.Advance(time.Second)
				answered(t, r, get("/redfish/v1/Systems", r.run.Addr()), 200)
				r.clk.Advance(time.Second)
				answered(t, r, get("/redfish/v1/Chassis", r.run.Addr()), 200)
				release()
				flushed.next(t)
				flushed.next(t)
				r.clk.Advance(time.Second)
				answered(t, r, get("/redfish/v1/Managers", r.run.Addr()), 200)
				_, e := r.stop()
				want := []string{"GET /redfish/v1/", "GET /redfish/v1/Systems", "gap 1 2..2", "GET /redfish/v1/Managers", "stop"}
				if got := recordsOf(t, r.out); !slices.Equal(got, want) || e.code != 10 {
					t.Errorf("records %q, exit %d; want %q and 10", got, e.code, want)
				}
			})
		t.Run("a stall the queue can hold loses nothing: every line, no gap, exit 0", func(t *testing.T) {
			w := walk(t, len(walkTargets), true)
			if len(w.tr.Lines) != len(walkTargets) || len(w.tr.Gaps) != 0 || w.end.code != 0 {
				t.Errorf("%d lines, gaps %+v, exit %d; want %d, none and 0", len(w.tr.Lines), w.tr.Gaps, w.end.code,
					len(walkTargets))
			}
		})
	})
	t.Run("T-REC-222", func(t *testing.T) {
		t.Run("a path rule that does not compile is refused at start: exit 2, nothing written or sent", func(t *testing.T) {
			for _, rules := range [][]string{{"("}, {"^S[0-9]+$", "[a-"}, {"\xff"}, {`\p{Nope}`}} {
				r := setup(t, script())
				r.proxy.PathRules = rules
				refusedAtStart(t, r)
				if entries, err := os.ReadDir(r.out); err != nil || len(entries) != 0 {
					t.Errorf("rules %q: the refused start left %d entries (%v)", rules, len(entries), err)
				}
			}
		})
		t.Run("a rule that compiles is applied", func(t *testing.T) {
			r := newRig(t, script(), func(p *record.Proxy) { p.PathRules = []string{"^S[0-9]+$"} })
			okExchange(t, r, get("/redfish/v1/Systems/S123", r.run.Addr()))
			if l := lineFor(t, r.finish(), "GET", "/redfish/v1/Systems/S123"); strings.Contains(string(l.Path), "S123") {
				t.Errorf("path %q, want the segment templated", l.Path)
			}
		})
	})
	t.Run("T-REC-223", func(t *testing.T) {
		t.Run("an output the run cannot write at start: exit 2, nothing sent", func(t *testing.T) {
			if os.Geteuid() == 0 {
				t.Skip("root writes through any mode")
			}
			r := setup(t, script())
			testkit.Must(t, os.Chmod(r.out, 0o500))
			t.Cleanup(func() { _ = os.Chmod(r.out, 0o700) })
			refusedAtStart(t, r)
			if entries, err := os.ReadDir(r.out); err != nil || len(entries) != 0 {
				t.Errorf("the refused start left %d entries (%v)", len(entries), err)
			}
		})
		t.Run("an output whose disk is full at start: exit 2, nothing sent", func(t *testing.T) {
			disk := onDiskWrites(t)
			disk.full.Store(true)
			r := setup(t, script())
			refusedAtStart(t, r)
			disk.await(t, true, trace.File)
			if _, err := os.Stat(filepath.Join(r.out, trace.File)); err == nil {
				if data, _ := os.ReadFile(filepath.Join(r.out, trace.File)); len(data) != 0 {
					t.Errorf("the refused start wrote %d bytes of trace", len(data))
				}
			}
		})
	})
}

func TestExitPrecedence(t *testing.T) {
	t.Run("T-REC-224", func(t *testing.T) {
		const relay = "CONNECT " + otherHost + ":443 HTTP/1.1\r\nHost: " + otherHost + ":443\r\n\r\n"
		for _, c := range []struct {
			causes []int
			want   int
		}{
			{nil, 0}, {[]int{13, 4}, 13}, {[]int{11, 12}, 12}, {[]int{4, 10}, 4},
		} {
			t.Run(fmt.Sprint(c.causes), func(t *testing.T) {
				disk := onDiskWrites(t)
				held := answer("GET", "/redfish/v1/Held", 200, `{}`)
				held.Respond.Delay = time.Hour
				held.NoAuth = true
				sc := authScript(held)
				if slices.Contains(c.causes, 12) {
					sc.TLS = &stubbmc.TLS{Swap: &stubbmc.Swap{Ordinal: 2}}
				}
				cut := make(chan struct{})
				r := newRig(t, sc, func(p *record.Proxy) { p.MaxAuthFailures, p.Drain, p.Cut = 1, time.Hour, cut })
				for _, cause := range c.causes {
					switch cause {
					case 4:
						refusedRelay(t, r, relay)
					case 10:
						disk.full.Store(true)
						answered(t, r, get("/redfish/v1/", r.run.Addr()), 200)
						disk.await(t, true, trace.File)
						disk.full.Store(false)
					case 11:
						answered(t, r, createRequest(r, sessionsPath, "wrong"), 401)
					case 12:
						if len(r.bmc.Log()) == 0 {
							answered(t, r, get("/redfish/v1/", r.run.Addr()), 200)
						}
						if _, err := r.exchange(get("/redfish/v1/", r.run.Addr())); !isReset(err) {
							t.Errorf("a request over the changed leaf: %v, want a reset", err)
						}
					case 13:
						send(t, r.dial(), get("/redfish/v1/Held", r.run.Addr()))
						r.bmc.held(t, time.Hour)
					}
				}
				var e ended
				if slices.Contains(c.causes, 13) {
					r.cancel()
					close(cut)
					var ok bool
					if e, ok = r.wait(); !ok {
						t.Fatal("the run did not end")
					}
				} else {
					_, e = r.stop()
				}
				if e.code != c.want {
					t.Errorf("the run ended %d (%v), want %d", e.code, e.err, c.want)
				}
			})
		}
		t.Run("[1] verify on a trace with a finding", func(t *testing.T) {
			if code, _ := vetted(t, quiet(t, "write", true, "")); code != 1 {
				t.Errorf("verify exited %d, want 1", code)
			}
		})
		t.Run("[2] a start without an intent", func(t *testing.T) {
			b, out := serveStub(t, script(), newDriven()), outPath(t)
			refusedRun(t, b, out, "--upstream", "https://"+b.Addr(), "--label", label, "--out", out, "--insecure-upstream",
				"--listen", testkit.Loopback())
		})
		t.Run("[3] an upstream never reached", func(t *testing.T) {
			closed := closedAddr(t)
			r := setup(t, script())
			r.proxy = r.newProxy("https://" + closed)
			r.start()
			if _, err := r.exchange(get("/redfish/v1/", r.run.Addr())); !isReset(err) {
				t.Errorf("a request to a refused upstream: %v, want a reset", err)
			}
			wantExit(t, r.exit(), 3)
		})
	})
}
