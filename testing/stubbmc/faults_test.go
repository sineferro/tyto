// SPDX-License-Identifier: BSD-3-Clause

package stubbmc_test

import (
	"bufio"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/testing/stubbmc"
)

func TestTiming(t *testing.T) {
	t.Parallel()
	t.Run("T-STUB-003", func(t *testing.T) {
		s, d := start(t, timingScript())

		c := dial(t, s.Addr())
		send(t, c, get("/redfish/v1/Delayed"))
		edge(t, d, c, 30*time.Second, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok")

		c = dial(t, s.Addr())
		send(t, c, get("/redfish/v1/Trickled"))
		want := "HTTP/1.1 200 OK\r\nContent-Length: 10\r\n\r\nabcd"
		if got := readN(t, c, len(want)); got != want {
			t.Fatalf("head and first piece: %q, want %q", got, want)
		}
		edge(t, d, c, time.Second, "efgh")
		edge(t, d, c, time.Second, "ij")

		c = dial(t, s.Addr())
		send(t, c, get("/redfish/v1/SlowStart"))
		edge(t, d, c, 2*time.Second, "HTTP/1.1 200 OK\r\nContent-Length: 6\r\n\r\nabc")
		edge(t, d, c, time.Second, "def") // the delay is not paid again before later pieces

		c = dial(t, s.Addr())
		send(t, c, get("/redfish/v1/Stalled"))
		waitLog(t, s, 4)
		d.Advance(time.Hour)
		quiet(t, c, "a stall, a driven hour later")
	})
}

func TestFaults(t *testing.T) {
	t.Parallel()
	t.Run("T-STUB-004", func(t *testing.T) {
		t.Run("refusal windows", func(t *testing.T) {
			s, d := start(t, refuseScript())
			addr := s.Addr() // the windows must reopen this port, not another
			if got := d.Waiters(); got != 3 {
				t.Fatalf("%d timers pending after Start, want 3: the 0s window's end and both edges of the other", got)
			}
			var held *tls.Conn
			for _, c := range []struct {
				at      time.Duration
				refused bool
			}{
				{0, true}, {5*time.Second - time.Nanosecond, true}, {5 * time.Second, false},
				{10*time.Second - time.Nanosecond, false}, {10 * time.Second, true},
				{40*time.Second - time.Nanosecond, true}, {40 * time.Second, false},
			} {
				d.Advance(c.at - d.Now().Sub(epoch))
				err := dialErr(addr, failsafe)
				if refused := errors.Is(err, syscall.ECONNREFUSED); refused != c.refused || (!refused && err != nil) {
					t.Fatalf("at %v: dial error %v, want refused = %v", c.at, err, c.refused)
				}
				switch c.at {
				case 10*time.Second - time.Nanosecond:
					held = dial(t, addr)
				case 10 * time.Second:
					send(t, held, get("/redfish/v1"))
					if _, err := http.ReadResponse(bufio.NewReader(held), nil); err != nil {
						t.Fatalf("a connection opened before the window was not served inside it: %v", err)
					}
				}
			}
		})

		t.Run("the port stays the stub's inside a window and out, and Close frees it", func(t *testing.T) {
			s, d := start(t, refuseScript())
			addr := s.Addr()
			taken := func(when string) {
				t.Helper()
				if ln, err := net.Listen("tcp", addr); err == nil {
					ln.Close()
					t.Fatalf("%s: another listener took the stub's port", when)
				}
			}
			taken("inside a window")
			if !refused(addr) {
				t.Fatal("inside a window, a dial was not refused")
			}
			d.Advance(5 * time.Second)
			taken("between windows")
			d.Advance(5 * time.Second)
			taken("inside a later window")
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			ln, err := net.Listen("tcp", addr)
			if err != nil {
				t.Fatalf("after Close inside a window, the port is still held: %v", err)
			}
			ln.Close()
		})

		t.Run("connection faults, by accept order", func(t *testing.T) {
			s, _ := start(t, faultsConnectionsScript())
			if err := dialErr(s.Addr(), failsafe); !errors.Is(err, syscall.ECONNRESET) {
				t.Errorf("reset after accept: %v, want a reset", err)
			}
			var rh tls.RecordHeaderError
			if err := dialErr(s.Addr(), failsafe); !errors.As(err, &rh) {
				t.Errorf("TLS failure: %v, want a handshake that is not TLS", err)
			}
			if err := dialErr(s.Addr(), quietFor); !isTimeout(err) {
				t.Errorf("silent accept: %v, want a timeout", err)
			}
			if err := dialErr(s.Addr(), failsafe); err != nil {
				t.Errorf("fourth connection: %v, want it served", err)
			}
		})

		t.Run("rule faults", func(t *testing.T) {
			s, d := start(t, faultsRulesScript())
			c := dial(t, s.Addr())
			send(t, c, get("/redfish/v1/Reset"))
			if n, err := c.Read(make([]byte, 1)); n != 0 || !errors.Is(err, syscall.ECONNRESET) {
				t.Errorf("reset before the status line: %d bytes, %v", n, err)
			}
			for _, f := range []struct {
				path, body string
				err        error
			}{
				{"/redfish/v1/MidBody", "abcd", syscall.ECONNRESET},
				{"/redfish/v1/Truncated", "", io.ErrUnexpectedEOF},
			} {
				c := dial(t, s.Addr())
				send(t, c, get(f.path))
				resp, err := http.ReadResponse(bufio.NewReader(c), nil)
				if err != nil {
					t.Fatalf("%s: the head should arrive whole: %v", f.path, err)
				}
				body, err := io.ReadAll(resp.Body)
				if !errors.Is(err, f.err) || string(body) != f.body {
					t.Errorf("%s: body %q, %v; want %q then %v", f.path, body, err, f.body, f.err)
				}
			}

			c = dial(t, s.Addr())
			send(t, c, get("/redfish/v1/CutHead"))
			if got, err := io.ReadAll(c); err != nil || string(got) != "HTTP/1.1 200 OK\r\nContent-Length: 8\r\n" {
				t.Errorf("a head cut before its blank line: %q, %v", got, err)
			}

			const stalledHead = "HTTP/1.1 200 OK\r\nContent-Length: 8\r\n"
			c = dial(t, s.Addr())
			send(t, c, get("/redfish/v1/StalledHead"))
			if got := readN(t, c, len(stalledHead)); got != stalledHead {
				t.Errorf("a head stalled before its blank line: %q", got)
			}
			quiet(t, c, "a head stalled before its blank line")
			c.Close()
			if err := s.WaitEvents(func(events []stubbmc.ConnEvent) bool {
				last := events[len(events)-1]
				return last.Kind == stubbmc.EventClose && last.By == stubbmc.SideClient
			}, failsafe); err != nil {
				t.Errorf("a stalled head the client hung up on: %v; want the close the client's", err)
			}

			c = dial(t, s.Addr())
			send(t, c, get("/redfish/v1/LateMidBody"))
			edge(t, d, c, 2*time.Second, "HTTP/1.1 200 OK\r\nContent-Length: 9\r\n\r\nabcd") // the delay comes before the cut
			if n, err := c.Read(make([]byte, 1)); n != 0 || !errors.Is(err, syscall.ECONNRESET) {
				t.Errorf("after the delayed half: %d bytes, %v; want a reset", n, err)
			}
		})
	})
}

func TestCloseEndsWaits(t *testing.T) {
	sc := timingScript()
	d := clock.NewDriven(epoch)
	s := stubbmc.New(sc, d)
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	c := dial(t, s.Addr())
	send(t, c, get("/redfish/v1/Delayed"))
	armed(t, d, 1)
	done := make(chan error, 1)
	go func() { done <- s.Close() }()
	select {
	case <-done:
	case <-time.After(failsafe):
		t.Fatal("Close did not end a pending delay")
	}
	if _, err := c.Read(make([]byte, 1)); err == nil || isTimeout(err) {
		t.Fatalf("the delayed connection was not closed (read: %v)", err)
	}
	if n := d.Waiters(); n != 0 {
		t.Fatalf("%d timers still pending after Close", n)
	}
}

func refused(addr string) bool { return errors.Is(dialErr(addr, failsafe), syscall.ECONNREFUSED) }

func TestRefusalWindowEdges(t *testing.T) {
	t.Run("overlapping windows refuse until the last ends", func(t *testing.T) {
		d := clock.NewDriven(epoch)
		s := startScript(t,
			&stubbmc.Script{Refuse: []stubbmc.Window{{From: 10 * time.Second, For: 20 * time.Second},
				{From: 20 * time.Second, For: 20 * time.Second}}}, d)
		for _, c := range []struct {
			at      time.Duration
			refused bool
		}{{9 * time.Second, false}, {10 * time.Second, true}, {30 * time.Second, true}, {40*time.Second - time.Nanosecond, true},
			{40 * time.Second, false}} {
			d.Advance(c.at - d.Now().Sub(epoch))
			if got := refused(s.Addr()); got != c.refused {
				t.Fatalf("at %v: refused = %v, want %v", c.at, got, c.refused)
			}
		}
	})
	t.Run("on the real clock, a window from 0s refuses from Start", func(t *testing.T) {
		s := startScript(t, &stubbmc.Script{Refuse: []stubbmc.Window{{From: 0, For: time.Hour}}}, clock.Real())
		if !refused(s.Addr()) {
			t.Fatal("a dial right after Start was accepted")
		}
	})
	t.Run("on the real clock, a zero-length window leaves the stub listening", func(t *testing.T) {
		// Its two edges fire together on other goroutines, in either order; repeat to meet both.
		for i := range 20 {
			clk := &countedFires{Clock: clock.Real(), ran: make(chan struct{}, 2)}
			s := startScript(t, &stubbmc.Script{Refuse: []stubbmc.Window{{From: time.Millisecond, For: 0}}}, clk)
			for range 2 {
				select {
				case <-clk.ran:
				case <-time.After(failsafe):
					t.Fatalf("run %d: the window's edges did not both fire", i)
				}
			}
			if refused(s.Addr()) {
				t.Fatalf("run %d: still refused after both edges fired", i)
			}
		}
	})
	// On TCP the stub holds its port through a window; an in-memory network has no such hold.
	t.Run("Close reports a port lost during a window", func(t *testing.T) {
		d := clock.NewDriven(epoch)
		var p stubbmc.Pipes
		s := stubbmc.New(&stubbmc.Script{Refuse: []stubbmc.Window{{From: time.Second, For: time.Second}}}, d)
		if err := s.StartOn(&p); err != nil {
			t.Fatal(err)
		}
		d.Advance(time.Second)
		thief, err := p.Listen(s.Addr())
		if err != nil {
			t.Fatalf("taking the port inside the window: %v", err)
		}
		defer thief.Close()
		d.Advance(time.Second)
		if err := s.Close(); err == nil {
			t.Fatal("Close = nil after the stub could not take its port back")
		}
	})
	t.Run("Close leaves no window timer", func(t *testing.T) {
		d := clock.NewDriven(epoch)
		s := stubbmc.New(&stubbmc.Script{Refuse: []stubbmc.Window{{From: time.Second, For: time.Second}}}, d)
		if err := s.Start(); err != nil {
			t.Fatal(err)
		}
		s.Close()
		if n := d.Waiters(); n != 0 {
			t.Fatalf("%d timers pending after Close", n)
		}
	})
}

func TestAbandonedWait(t *testing.T) {
	s, d := start(t, timingScript())
	c := dial(t, s.Addr())
	send(t, c, get("/redfish/v1/Delayed"))
	armed(t, d, 1)
	c.Close()
	// The stub logs the close once the connection's handler has returned, and with it the delay it held.
	if err := s.WaitEvents(func(es []stubbmc.ConnEvent) bool {
		return slices.ContainsFunc(es, func(e stubbmc.ConnEvent) bool {
			return e.Kind == stubbmc.EventClose && e.By == stubbmc.SideClient
		})
	}, failsafe); err != nil {
		t.Fatal(err)
	}
	if n := d.Waiters(); n != 0 {
		t.Fatalf("%d timers pending after the client hung up, want the delay's stopped", n)
	}
}

func TestTreeDelay(t *testing.T) {
	t.Parallel()
	t.Run("T-STUB-217", func(t *testing.T) {
		const chassis = "/redfish/v1/Chassis/1U"
		t.Run("the schedule loads", func(t *testing.T) {
			sc := treeDelayScript()
			want := []stubbmc.DelayFrom{{From: 0, Delay: 0}, {From: 10 * time.Second, Delay: 2 * time.Second},
				{From: time.Minute, Delay: 0}}
			if !reflect.DeepEqual(sc.TreeDelay, want) {
				t.Fatalf("treeDelay = %+v, want %+v", sc.TreeDelay, want)
			}
		})

		t.Run("only tree answers inside the window are held, each until it is due", func(t *testing.T) {
			s, d := start(t, treeDelayScript())
			head := treeHead("application/json", mockupFile(t, chassis))
			to := func(at time.Duration) { d.Advance(at - d.Now().Sub(epoch)) }
			undelayed := func(when string) {
				t.Helper()
				c := dial(t, s.Addr())
				send(t, c, get(chassis))
				if got := readN(t, c, len(head)); got != head {
					t.Fatalf("%s: %q, want %q at once", when, got, head)
				}
			}

			undelayed("at 0s")
			to(10*time.Second - time.Nanosecond)
			undelayed("a nanosecond before 10s")
			to(10 * time.Second)
			c := dial(t, s.Addr())
			send(t, c, get(chassis))
			edge(t, d, c, 2*time.Second, head)

			ruled := dial(t, s.Addr())
			send(t, ruled, get("/redfish/v1/Ruled"))
			const ruledAnswer = "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok"
			if got := readN(t, ruled, len(ruledAnswer)); got != ruledAnswer {
				t.Fatalf("a rule's answer inside the window: %q, want %q at once", got, ruledAnswer)
			}
			login(t, s.Addr())
			for _, tc := range []struct{ what, req, status string }{
				{"the tree's 404", get("/redfish/v1/Nope"), "HTTP/1.1 404"},
				{"the tree's 405", request("POST", chassis, auth), "HTTP/1.1 405"},
				{"a HEAD", request("HEAD", chassis, auth), "HTTP/1.1 200"},
				{"the version object", get("/redfish"), "HTTP/1.1 200"},
			} {
				c := dial(t, s.Addr())
				send(t, c, tc.req)
				edge(t, d, c, 2*time.Second, tc.status)
			}
			refused := dial(t, s.Addr())
			send(t, refused, request("GET", chassis, ""))
			if got := readN(t, refused, len("HTTP/1.1 401")); got != "HTTP/1.1 401" {
				t.Fatalf("the stub's own 401 inside the window: %q, want it at once", got)
			}

			to(time.Minute - time.Nanosecond)
			late := dial(t, s.Addr())
			send(t, late, get(chassis))
			armed(t, d, 1)
			to(time.Minute)
			undelayed("at 60s")
			d.Advance(2*time.Second - 2*time.Nanosecond)
			quiet(t, late, "a nanosecond early")
			d.Advance(time.Nanosecond)
			if got := readN(t, late, len(head)); got != head {
				t.Fatalf("read a nanosecond before 60s, at its due time: %q, want %q", got, head)
			}
		})

		t.Run("the hold is the one due when the head is read, not when the body ends", func(t *testing.T) {
			s, d := start(t, treeDelayScript())
			d.Advance(10*time.Second - time.Nanosecond)
			c := dial(t, s.Addr())
			send(t, c, "POST "+chassis+" HTTP/1.1\r\nHost: stub\r\n"+auth+"\r\nContent-Length: 2\r\nConnection: close\r\n\r\na")
			waitLog(t, s, 1)
			d.Advance(time.Nanosecond)
			send(t, c, "b")
			if got := readN(t, c, len("HTTP/1.1 405")); got != "HTTP/1.1 405" {
				t.Fatalf("a body ending inside the window: %q, want the 405 at once", got)
			}
		})

		t.Run("a client that leaves while held gets no answer, is logged as closing, and leaves no timer", func(t *testing.T) {
			s, d := start(t, treeDelayScript())
			d.Advance(10 * time.Second)
			c := dial(t, s.Addr())
			send(t, c, get(chassis))
			armed(t, d, 1)
			// Leaving by its writing side alone, the client could still read an answer sent after all.
			if err := c.CloseWrite(); err != nil {
				t.Fatal(err)
			}
			if got, err := io.ReadAll(c); len(got) != 0 || err != nil {
				t.Errorf("read %d bytes (%v) after leaving, want none", len(got), err)
			}
			if got := closed(t, s, 1); got[len(got)-1].By != stubbmc.SideClient || !got[len(got)-1].At.Equal(d.Now()) {
				t.Errorf("connection events %+v; want a close by the client at %v", got, d.Now())
			}
			if n := d.Waiters(); n != 0 {
				t.Errorf("%d timers pending once the client left", n)
			}
		})

		t.Run("nothing is held before the first step, which counts from Start", func(t *testing.T) {
			sc := &stubbmc.Script{Tree: tree, TreeDelay: []stubbmc.DelayFrom{{From: 5 * time.Second, Delay: 2 * time.Second}}}
			head := treeHead("application/json", mockupFile(t, "/redfish/v1/Chassis/1U"))
			d := clock.NewDriven(epoch)
			c := dial(t, startScript(t, sc, d).Addr())
			send(t, c, get("/redfish/v1/Chassis/1U"))
			if got := readN(t, c, len(head)); got != head {
				t.Fatalf("before the first step: %q, want %q at once", got, head)
			}
			d = clock.NewDriven(epoch)
			s := startScript(t, sc, d)
			d.Advance(6 * time.Second)
			c = dial(t, s.Addr())
			send(t, c, get("/redfish/v1/Chassis/1U"))
			edge(t, d, c, 2*time.Second, head)
		})

		for name, c := range map[string]struct {
			delay  []stubbmc.DelayFrom
			reason string
		}{
			"a negative delay":        {[]stubbmc.DelayFrom{{Delay: -time.Second}}, `duration "-1s"`},
			"a negative from":         {[]stubbmc.DelayFrom{{From: -time.Second}}, `duration "-1s"`},
			"from values that repeat": {[]stubbmc.DelayFrom{{}, {}}, "do not rise"},
			"from values that fall":   {[]stubbmc.DelayFrom{{From: 10 * time.Second}, {From: 5 * time.Second}}, "do not rise"},
			"a later fall": {[]stubbmc.DelayFrom{{}, {From: 10 * time.Second}, {From: 5 * time.Second}},
				"do not rise"},
		} {
			t.Run("refuses "+name, func(t *testing.T) {
				s := stubbmc.New(&stubbmc.Script{TreeDelay: c.delay}, clock.NewDriven(epoch))
				err := s.Start()
				if err == nil {
					s.Close()
					t.Fatal("Start = nil, want a refusal")
				}
				for _, say := range []string{"treeDelay", c.reason} {
					if !strings.Contains(err.Error(), say) {
						t.Fatalf("Start = %v, want it to say %q", err, say)
					}
				}
			})
		}
	})
}

func TestRawAnswers(t *testing.T) {
	t.Parallel()
	t.Run("an alert or a clean close answers the hello, by accept order", func(t *testing.T) {
		s := startScript(t, &stubbmc.Script{Connections: []stubbmc.ConnRule{{Ordinal: 1, Fault: stubbmc.ConnTLSAlert},
			{Ordinal: 2, Fault: stubbmc.ConnCloseInHandshake}}}, clock.NewDriven(epoch))
		var op *net.OpError
		if err := dialErr(s.Addr(), failsafe); !errors.As(err, &op) || op.Op != "remote error" ||
			!strings.Contains(err.Error(), "handshake failure") {
			t.Errorf("first connection: %v, want a handshake_failure alert", err)
		}
		if err := dialErr(s.Addr(), failsafe); !errors.Is(err, io.EOF) {
			t.Errorf("second connection: %v, want the stream to end in the handshake", err)
		}
		if err := dialErr(s.Addr(), failsafe); err != nil {
			t.Errorf("third connection: %v, want it served", err)
		}
	})

	t.Run("the bytes go out as given, and the connection ends as scripted", func(t *testing.T) {
		const answer = "HTTP/1.1 200 \xff\r\nContent-Length: 2\r\n\r\nok"
		ends := []stubbmc.RawEnd{stubbmc.RawKeep, stubbmc.RawClose, stubbmc.RawReset, stubbmc.RawHang, stubbmc.RawEndless}
		var rules []stubbmc.Rule
		for _, end := range ends {
			rules = append(rules, stubbmc.Rule{Match: stubbmc.Match{Path: "/" + string(end)},
				Raw: &stubbmc.Raw{Bytes: []byte(answer), End: end}})
		}
		s := startScript(t, &stubbmc.Script{Rules: rules}, clock.NewDriven(epoch))
		// No Connection: close, so whatever ends a connection is the raw answer's end.
		ask := func(end stubbmc.RawEnd) string { return "GET /" + string(end) + " HTTP/1.1\r\nHost: stub\r\n\r\n" }

		c := dial(t, s.Addr())
		send(t, c, ask(stubbmc.RawKeep)+ask(stubbmc.RawKeep))
		if got := readN(t, c, 2*len(answer)); got != answer+answer {
			t.Errorf("keep: %q, want the answer twice on one connection", got)
		}
		quiet(t, c, "keep, after both answers")

		c = dial(t, s.Addr())
		send(t, c, ask(stubbmc.RawClose)+ask(stubbmc.RawKeep))
		if got, err := io.ReadAll(c); err != nil || string(got) != answer {
			t.Errorf("close: %q, %v; want the answer once, then the end of the stream", got, err)
		}

		c = dial(t, s.Addr())
		send(t, c, ask(stubbmc.RawReset))
		if got, err := io.ReadAll(c); !errors.Is(err, syscall.ECONNRESET) || string(got) != answer {
			t.Errorf("reset: %q, %v; want the answer, then a reset", got, err)
		}

		c = dial(t, s.Addr())
		send(t, c, ask(stubbmc.RawHang))
		if got := readN(t, c, len(answer)); got != answer {
			t.Errorf("hang: %q, want the answer", got)
		}
		quiet(t, c, "hang, after the answer")

		c = dial(t, s.Addr())
		send(t, c, ask(stubbmc.RawEndless))
		if got := readN(t, c, 3*len(answer)); got != strings.Repeat(answer, 3) {
			t.Errorf("endless: %q, want the answer again and again", got)
		}
		c.Close()
		if err := s.WaitEvents(func(events []stubbmc.ConnEvent) bool {
			last := events[len(events)-1]
			return last.Kind == stubbmc.EventClose && last.By == stubbmc.SideClient
		}, failsafe); err != nil {
			t.Errorf("endless, the client gone: %v; want the stub to stop and log the client's close", err)
		}
	})
}

// countedFires is the real clock that reports each AfterFunc it has run, so a test waits for them to.
type countedFires struct {
	clock.Clock
	ran chan struct{}
}

func (c *countedFires) AfterFunc(d time.Duration, f func()) clock.Timer {
	return c.Clock.AfterFunc(d, func() {
		f()
		c.ran <- struct{}{}
	})
}
