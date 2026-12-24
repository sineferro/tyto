// SPDX-License-Identifier: BSD-3-Clause

package https

import (
	"bufio"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/view/fault"
	"github.com/sineferro/tyto/view/life"
	"github.com/sineferro/tyto/view/life/lifetest"
)

const lifeRestart = 45 * time.Second

// observed is a surface that tells a test each request and connection the listener put to it, once it has answered, and
// each time the listener sets out to wait on a change of it, so that a test acts on a listener that has reached the point
// it means to meet.
type observed struct {
	*life.Surface
	requested chan life.State
	connected chan life.State
	opens     chan int // the connections each one taken or closed left open, as the listener told the surface
	waits     chan struct{}
	then      func()        // runs once a request is judged, before the listener acts on it; nil for nothing
	parked    atomic.Bool   // once set, a wait on a change blocks until the test ends, so that no sweep runs
	park      chan struct{} // closed as the test ends
}

func count(ch chan int, open int) {
	select {
	case ch <- open:
	default:
	}
}

func tell(ch chan life.State, st life.State) life.State {
	select {
	case ch <- st:
	default:
	}
	return st
}

func (w *observed) Changed() <-chan struct{} {
	if w.parked.Load() {
		<-w.park
	}
	ch := w.Surface.Changed()
	select {
	case w.waits <- struct{}{}:
	default:
	}
	return ch
}

func (w *observed) Request(restarts int) life.Status {
	st := w.Surface.Request(restarts)
	tell(w.requested, st.State)
	if w.then != nil {
		w.then()
	}
	return st
}
func (w *observed) Connected(open int) life.State {
	st := w.Surface.Connected(open)
	count(w.opens, open)
	return tell(w.connected, st)
}

func (w *observed) Closed(open int) {
	w.Surface.Closed(open)
	count(w.opens, open)
}

// lent is a controller that answers each request with the same answer, and counts what it was lent: each answer's Done
// is told on done. When enter is set it tells each request it is asked, and when proceed is set it holds each until
// proceed is sent.
type lent struct {
	*reachable
	enter, proceed chan struct{}
	done           chan struct{}
	calls          atomic.Int32
	dones          atomic.Int32
	lost           atomic.Int32 // the Lost of the request last asked
}

func (c *lent) Do(ctx context.Context, r *controller.Request) controller.Answer {
	a := c.reachable.Do(ctx, r)
	c.lost.Store(int32(r.Lost)) //nolint:gosec // a handful
	c.calls.Add(1)
	if c.enter != nil {
		c.enter <- struct{}{}
	}
	if c.proceed != nil {
		<-c.proceed
	}
	a.Done = func() {
		c.dones.Add(1)
		c.done <- struct{}{}
	}
	return a
}

// alive is a listener serving a controller whose surface a test drives.
type alive struct {
	addr string
	clk  *clock.Driven
	s    *observed
	c    *lent
	fs   *fault.Table
	stop func() error
}

// living serves a controller on a surface with the triggers, with the connection cap conns.
func living(t *testing.T, conns int, triggers ...lifetest.Trigger) *alive {
	t.Helper()
	return livingOn(t, conns, func(clk *clock.Driven) *life.Surface { return lifetest.New(clk, lifeRestart, triggers...) })
}

// livingOn serves a controller on the surface made on the test's clock, with the connection cap conns.
func livingOn(t *testing.T, conns int, made func(*clock.Driven) *life.Surface) *alive {
	t.Helper()
	clk := clock.NewDriven(epoch)
	fs, err := fault.New(clk, []byte("surface"))
	if err != nil {
		t.Fatal(err)
	}
	s := &observed{Surface: made(clk),
		requested: make(chan life.State, 64), connected: make(chan life.State, 64), opens: make(chan int, 256),
		waits: make(chan struct{}, 64), park: make(chan struct{})}
	c := &lent{reachable: &reachable{answer: okAnswer, failure: failForm}, done: make(chan struct{}, 64)}
	cert, err := Certificate(epoch)
	if err != nil {
		t.Fatal(err)
	}
	ln := listening(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- serve(ctx, ln, cert, c, clk, Limits{Conns: conns, Guard: time.Minute},
			func() { t.Error("an answer panicked") }, WithFaults(fs), WithSurface(s))
	}()
	var stopped atomic.Bool
	var served error
	stop := func() error {
		if stopped.CompareAndSwap(false, true) {
			cancel()
			select {
			case served = <-done:
			case <-time.After(failsafe):
				served = context.DeadlineExceeded
			}
		}
		return served
	}
	t.Cleanup(func() {
		if err := stop(); err != nil {
			t.Errorf("Serve returned %v after its context ended, want nil", err)
		}
	})
	t.Cleanup(func() { close(s.park) })
	return &alive{addr: ln.Addr().String(), clk: clk, s: s, c: c, fs: fs, stop: stop}
}

// next is the state of the next request or connection the surface was put, which the listener must have reached.
func next(t *testing.T, ch chan life.State) life.State {
	t.Helper()
	select {
	case st := <-ch:
		return st
	case <-time.After(failsafe):
		t.Fatal("the listener put nothing to its surface")
		return ""
	}
}

func (a *alive) set(t *testing.T, state life.State, end time.Duration) {
	t.Helper()
	if err := a.s.Set(state, end); err != nil {
		t.Fatal(err)
	}
}

// open is a connection made and one request sent on it; the reader reads its answer, within the failsafe.
func (a *alive) open(t *testing.T) (*tls.Conn, *bufio.Reader) {
	t.Helper()
	c := tlsDial(t, a.addr)
	return c, a.request(t, c)
}

const get = "GET /redfish/v1 HTTP/1.1\r\nHost: a\r\n\r\n"

// request sends one request on c.
func (a *alive) request(t *testing.T, c *tls.Conn) *bufio.Reader {
	t.Helper()
	send(t, c, get)
	if err := c.SetReadDeadline(time.Now().Add(failsafe)); err != nil {
		t.Fatal(err)
	}
	return bufio.NewReader(c)
}

// within waits for ch, within the failsafe.
func within(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(failsafe):
		t.Fatalf("%s never came", what)
	}
}

// resetUnanswered fails unless r reads nothing and then a reset, as the death of the process that held the connection
// sends: not an orderly close, and not a wait that ran out.
func resetUnanswered(t *testing.T, r io.Reader, what string) {
	t.Helper()
	b, err := io.ReadAll(r)
	if len(b) != 0 || !errors.Is(err, syscall.ECONNRESET) {
		t.Errorf("%s: read %q, %v; want nothing, then a reset", what, b, err)
	}
}

// admitted dials the listener until a connection is put to the surface, which it can be only once the listener holds
// fewer than its cap: each one closed at the cap is dialled again.
func (a *alive) admitted(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(failsafe)
	for time.Now().Before(deadline) {
		raw, err := net.Dial("tcp", a.addr)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { raw.Close() })
		closed := make(chan struct{})
		go func() {
			_, _ = io.Copy(io.Discard, raw)
			close(closed)
		}()
		select {
		case <-a.s.connected:
			return
		case <-closed:
		case <-time.After(failsafe):
		}
	}
	t.Fatal("no connection was taken")
}

// handshaking starts a TLS handshake on a new connection, and gives what it ends with.
func (a *alive) handshaking(t *testing.T) <-chan error {
	t.Helper()
	out := make(chan error, 1)
	raw, err := net.Dial("tcp", a.addr)
	if err != nil {
		// A listener that resets at once can have its client's connect report it.
		out <- err
		return out
	}
	t.Cleanup(func() { raw.Close() })
	_ = raw.SetDeadline(time.Now().Add(failsafe))
	go func() { out <- tls.Client(raw, &tls.Config{InsecureSkipVerify: true}).Handshake() }()
	return out
}

func TestSurfaceStuck(t *testing.T) {
	t.Run("T-MODEL-417", func(t *testing.T) {
		t.Run("a connection made while stuck is not handshaken until the surface is up again", func(t *testing.T) {
			a := living(t, defaults.Conns)
			within(t, a.s.waits, "the listener's watch of its surface") // the first wait of the sweep, and then it is parked
			a.set(t, life.Stuck, 0)
			within(t, a.s.waits, "the sweep's wait on the change") // from here the only waiter is a connection
			hs := a.handshaking(t)
			if st := next(t, a.s.connected); st != life.Stuck {
				t.Fatalf("the connection met %s, want stuck", st)
			}
			select {
			case err := <-hs:
				t.Fatalf("the handshake ended with %v while stuck", err)
			case <-a.s.waits: // the connection is held, with the handshake not begun
			}
			if n := len(a.c.seen()); n != 0 {
				t.Errorf("the controller was asked %d times of a connection that was never read", n)
			}
			a.set(t, life.Up, 0)
			if err := <-hs; err != nil {
				t.Errorf("the handshake of a connection held while stuck failed once the surface was up again: %v", err)
			}
			_, br := a.open(t)
			if head, _ := readAnswer(t, br); statusLine(head) != "HTTP/1.1 200 OK" {
				t.Errorf("a connection made once the surface was up read %v, want 200", head)
			}
		})
		t.Run("a request on an open connection is not asked while stuck, and is asked once up again", func(t *testing.T) {
			a := living(t, defaults.Conns)
			c, br := a.open(t)
			if head, _ := readAnswer(t, br); statusLine(head) != "HTTP/1.1 200 OK" {
				t.Fatalf("the first request read %v, want 200", head)
			}
			a.set(t, life.Stuck, 0)
			send(t, c, get)
			if st := next(t, a.s.requested); st != life.Up {
				t.Fatalf("the first request met %s, want up", st)
			}
			if st := next(t, a.s.requested); st != life.Stuck {
				t.Fatalf("the next request met %s, want stuck", st)
			}
			if n := len(a.c.seen()); n != 1 {
				t.Errorf("the controller was asked %d times while stuck, want only the request before the hold", n)
			}
			a.set(t, life.Up, 0)
			if head, _ := readAnswer(t, br); statusLine(head) != "HTTP/1.1 200 OK" {
				t.Errorf("the held request read %v once the surface was up, want 200", head)
			}
			if n := len(a.c.seen()); n != 2 {
				t.Errorf("the controller was asked %d times, want the held request asked once it was up", n)
			}
		})
		t.Run("a hold ends when the listener closes, with no state change", func(t *testing.T) {
			a := living(t, defaults.Conns)
			c, br := a.open(t)
			readAnswer(t, br)
			a.set(t, life.Stuck, 0)
			send(t, c, get)
			next(t, a.s.requested)
			next(t, a.s.requested)
			if err := a.stop(); err != nil {
				t.Errorf("Serve returned %v, want nil with a request held", err)
			}
		})
	})
}

func TestSurfaceHeldAfterAnswer(t *testing.T) {
	t.Run("T-MODEL-419", func(t *testing.T) {
		t.Run("a request taken as the surface stuck is never answered, and its door let go once", func(t *testing.T) {
			a := living(t, defaults.Conns)
			a.c.enter, a.c.proceed = make(chan struct{}, 1), make(chan struct{})
			_, br := a.open(t)
			within(t, a.c.enter, "the request")
			a.set(t, life.Stuck, 0)
			close(a.c.proceed)
			within(t, a.c.done, "the answer's end")
			a.set(t, life.Up, 0)
			resetUnanswered(t, br, "the request taken as the surface stuck")
			if got := a.c.dones.Load(); got != 1 {
				t.Errorf("the answer was done %d times, want once", got)
			}
			if n := len(a.c.seen()); n != 1 {
				t.Errorf("the controller took %d requests, want the one it was asked", n)
			}
		})
		t.Run("a request the controller took as the surface crashed is reset, unanswered, and done once", func(t *testing.T) {
			a := living(t, defaults.Conns)
			a.c.enter, a.c.proceed = make(chan struct{}, 1), make(chan struct{})
			_, br := a.open(t)
			within(t, a.c.enter, "the request")
			a.set(t, life.Crashed, 0)
			close(a.c.proceed)
			within(t, a.c.done, "the answer's end")
			resetUnanswered(t, br, "the request taken as the surface crashed")
			if got := a.c.dones.Load(); got != 1 {
				t.Errorf("the answer was done %d times, want once", got)
			}
		})
		t.Run("a request the controller answers while the surface is stale is written", func(t *testing.T) {
			a := living(t, defaults.Conns)
			a.c.enter, a.c.proceed = make(chan struct{}, 1), make(chan struct{})
			_, br := a.open(t)
			within(t, a.c.enter, "the request")
			a.set(t, life.Stale, 0)
			close(a.c.proceed)
			if head, _ := readAnswer(t, br); statusLine(head) != "HTTP/1.1 200 OK" {
				t.Errorf("a stale surface answered %v, want 200", head)
			}
		})
	})
}

func TestSurfaceCrashed(t *testing.T) {
	t.Run("T-MODEL-420", func(t *testing.T) {
		t.Run("a connection made while crashed or restarting is reset unanswered, and served once up", func(t *testing.T) {
			for _, st := range []life.State{life.Crashed, life.Restarting} {
				a := living(t, defaults.Conns)
				a.set(t, st, 0)
				hs := a.handshaking(t)
				if got := next(t, a.s.connected); got != st {
					t.Fatalf("the connection met %s, want %s", got, st)
				}
				if err := <-hs; err == nil {
					t.Errorf("a connection made while %s was handshaken", st)
				}
				if st == life.Restarting {
					a.clk.Advance(lifeRestart)
				} else {
					a.set(t, life.Up, 0)
				}
				_, br := a.open(t)
				if head, _ := readAnswer(t, br); statusLine(head) != "HTTP/1.1 200 OK" {
					t.Errorf("after %s the surface answered %v, want 200", st, head)
				}
				if n := len(a.c.seen()); n != 1 {
					t.Errorf("after %s the controller was asked %d times, want the one request of the connection served", st, n)
				}
			}
		})
		t.Run("a request tells the controller how often the surface had lost its sessions as it was asked", func(t *testing.T) {
			a := living(t, defaults.Conns)
			asked := func(what string, want int) {
				t.Helper()
				_, br := a.open(t)
				readAnswer(t, br)
				if got := int(a.c.lost.Load()); got != want {
					t.Errorf("%s the controller was told of %d losses, want %d", what, got, want)
				}
			}
			a.set(t, life.Crashed, 0)
			a.set(t, life.Up, 0)
			asked("after a crash", 1)
			a.set(t, life.Restarting, 0)
			a.set(t, life.Up, 0)
			asked("after a restart too", 1)
		})
		t.Run("a request held by a process that a reset kills tells of the losses before that one", func(t *testing.T) {
			a := living(t, defaults.Conns)
			c, br := a.open(t)
			readAnswer(t, br)
			next(t, a.s.requested)
			a.set(t, life.Stuck, 0)
			br = a.request(t, c)
			if st := next(t, a.s.requested); st != life.Stuck {
				t.Fatalf("the request met a surface that is %s, want stuck", st)
			}
			a.s.Rebooted(life.Recovered)
			readAnswer(t, br)
			if lost, now := int(a.c.lost.Load()), a.s.Status().Lost; lost != 0 || now != 1 {
				t.Errorf("the controller was told of %d losses with %d counted, want 0 and 1", lost, now)
			}
		})
		t.Run("a request whose process crashes once it is read is not asked of the one up after it", func(t *testing.T) {
			a := living(t, defaults.Conns)
			a.s.then = func() {
				a.set(t, life.Crashed, 0)
				a.set(t, life.Up, 0)
			}
			_, br := a.open(t)
			resetUnanswered(t, br, "a request of a process that crashed")
			if n := a.c.calls.Load(); n != 0 {
				t.Errorf("the controller was asked %d times, want none", n)
			}
		})
		t.Run("connections open when the surface crashes are reset at once, idle ones too", func(t *testing.T) {
			a := living(t, defaults.Conns)
			_, br := a.open(t)
			readAnswer(t, br)
			a.set(t, life.Crashed, 0)
			resetUnanswered(t, br, "an idle connection of a crashed surface")
		})
		t.Run("an idle connection is reset by a stuck end and its restart crossed in one advance", func(t *testing.T) {
			a := living(t, defaults.Conns)
			c, br := a.open(t)
			readAnswer(t, br)
			a.set(t, life.Stuck, time.Minute)
			a.clk.Advance(time.Minute + lifeRestart)
			if st := a.s.Status().State; st != life.Up {
				t.Fatalf("the surface is %s after its restart, want up", st)
			}
			if _, err := io.WriteString(c, get); err == nil {
				resetUnanswered(t, br, "an idle connection of a surface that restarted")
			}
		})
		t.Run("a request held while stuck is reset by a crash and an up set at once after it", func(t *testing.T) {
			a := living(t, defaults.Conns)
			c, br := a.open(t)
			readAnswer(t, br)
			a.set(t, life.Stuck, 0)
			send(t, c, get)
			next(t, a.s.requested)
			next(t, a.s.requested)
			a.set(t, life.Crashed, 0)
			a.set(t, life.Up, 0)
			resetUnanswered(t, br, "a request held through a crash")
		})
		t.Run("a connection held while stuck is reset when the surface goes on to restart", func(t *testing.T) {
			a := living(t, defaults.Conns)
			c, br := a.open(t)
			readAnswer(t, br)
			a.set(t, life.Stuck, time.Minute)
			send(t, c, get)
			next(t, a.s.requested)
			next(t, a.s.requested)
			a.clk.Advance(time.Minute)
			resetUnanswered(t, br, "a held request of a surface that restarted")
		})
		t.Run("a write held while stuck is never asked of the controller once a restart has passed in one advance",
			func(t *testing.T) {
				a := living(t, 1)
				a.c.enter = make(chan struct{})
				c, br := a.open(t)
				next(t, a.s.connected)
				within(t, a.c.enter, "the first request")
				readAnswer(t, br)
				a.set(t, life.Stuck, time.Minute)
				send(t, c, get)
				next(t, a.s.requested)
				next(t, a.s.requested)
				a.clk.Advance(time.Minute + lifeRestart)
				admitted := make(chan struct{})
				go func() {
					a.admitted(t)
					close(admitted)
				}()
				select {
				case <-a.c.enter:
					t.Error("a request held through a restart was asked of the controller")
				case <-admitted:
				}
			})
	})
}

func TestSurfaceTriggers(t *testing.T) {
	t.Run("T-MODEL-428", func(t *testing.T) {
		t.Run("the connection that makes more than the trigger's count open meets its state", func(t *testing.T) {
			a := living(t, defaults.Conns, lifetest.Connections(2, "stuck"))
			for range 2 {
				_, br := a.open(t)
				readAnswer(t, br)
				if st := next(t, a.s.connected); st != life.Up {
					t.Fatalf("a connection within the count met %s, want up", st)
				}
			}
			hs := a.handshaking(t)
			if st := next(t, a.s.connected); st != life.Stuck {
				t.Fatalf("the third open connection met %s, want stuck", st)
			}
			want := life.Cause{By: life.ByTrigger}
			if got := a.s.Status(); got.State != life.Stuck || got.Cause != want {
				t.Errorf("status %+v, want stuck by trigger 0", got)
			}
			a.set(t, life.Up, 0)
			if err := <-hs; err != nil {
				t.Errorf("the connection held by the trigger was not handshaken once the surface was up: %v", err)
			}
		})
		t.Run("the request that makes more than the trigger's count meets its state, and is the one held", func(t *testing.T) {
			a := living(t, defaults.Conns, lifetest.Requests(2, 10*time.Second, "stuck"))
			c, br := a.open(t)
			readAnswer(t, br)
			send(t, c, get)
			readAnswer(t, br)
			send(t, c, get)
			if st := next(t, a.s.requested); st != life.Up {
				t.Fatalf("request 1 met %s", st)
			}
			if st := next(t, a.s.requested); st != life.Up {
				t.Fatalf("request 2 met %s", st)
			}
			if st := next(t, a.s.requested); st != life.Stuck {
				t.Fatalf("request 3 met %s, want stuck", st)
			}
			if n := len(a.c.seen()); n != 2 {
				t.Errorf("the controller was asked %d times, want the two before the trigger", n)
			}
			a.set(t, life.Up, 0)
			if head, _ := readAnswer(t, br); statusLine(head) != "HTTP/1.1 200 OK" {
				t.Errorf("the request that fired the trigger read %v once the surface was up, want 200", head)
			}
		})
		t.Run("a connection whose process has died since is not counted open, before any sweep", func(t *testing.T) {
			a := living(t, defaults.Conns)
			for range 2 {
				_, br := a.open(t)
				readAnswer(t, br)
			}
			a.s.parked.Store(true)
			a.set(t, life.Crashed, 0)
			a.set(t, life.Up, 0)
			for len(a.s.opens) > 0 {
				<-a.s.opens
			}
			c, br := a.open(t)
			readAnswer(t, br)
			if n := <-a.s.opens; n != 1 {
				t.Errorf("a connection of the process up was told %d open, want itself alone", n)
			}
			c.Close()
			select {
			case n := <-a.s.opens:
				if n != 0 {
					t.Errorf("its close was told %d open, want none of the process up", n)
				}
			case <-time.After(failsafe):
				t.Fatal("the close was never told")
			}
		})
		t.Run("a request on a connection whose process has died since counts toward no trigger, before any sweep",
			func(t *testing.T) {
				a := living(t, defaults.Conns, lifetest.Requests(1, time.Hour, "stuck"))
				c, br := a.open(t)
				readAnswer(t, br)
				next(t, a.s.requested)
				a.s.parked.Store(true)
				a.set(t, life.Crashed, 0)
				a.set(t, life.Up, 0)
				send(t, c, get)
				resetUnanswered(t, br, "a request on a connection of a process that died")
				select {
				case <-a.s.requested: // put to the surface before its connection was reset
				default:
				}
				_, fresh := a.open(t)
				if st := next(t, a.s.requested); st != life.Up {
					t.Fatalf("the first request of the process up met %s, want up: the one of the process that died was counted",
						st)
				}
				if head, _ := readAnswer(t, fresh); statusLine(head) != "HTTP/1.1 200 OK" {
					t.Errorf("the first request of the process up read %v, want 200", head)
				}
			})
	})
}

func TestSurfaceLoad(t *testing.T) {
	t.Run("a request whose client leaves while a slow surface delays it is not answered", func(t *testing.T) {
		a := livingOn(t, defaults.Conns, func(clk *clock.Driven) *life.Surface {
			return lifetest.Slowed(clk, lifeRestart, time.Second)
		})
		c, _ := a.open(t)
		if err := a.clk.BlockUntil(1, failsafe); err != nil {
			t.Fatal(err)
		}
		for len(a.s.opens) > 0 {
			<-a.s.opens
		}
		c.Close()
		select {
		case <-a.s.opens:
		case <-time.After(failsafe):
			t.Fatal("the client's leaving was never told")
		}
		a.clk.Advance(time.Second)
		if n := a.c.calls.Load(); n != 0 {
			t.Errorf("the controller was asked %d times, want none for a client that left", n)
		}
	})
	t.Run("a streamed request in a slow surface's wait", func(t *testing.T) {
		body := strings.Repeat("0123456789abcdef", 3<<16)
		t.Run("is read whole once the wait is over", func(t *testing.T) {
			addr, clk, _, _, _, got := slowStreaming(t)
			c := tlsDial(t, addr)
			go func() { _, _ = c.Write([]byte(postHead(int64(len(body))) + body)) }()
			if err := clk.BlockUntil(1, failsafe); err != nil {
				t.Fatal(err)
			}
			clk.Advance(time.Second)
			if head, b := readAnswer(t, bufio.NewReader(c)); statusLine(head) != "HTTP/1.1 200 OK" || b != "taken" {
				t.Fatalf("answered %q %q, want 200 taken", head, b)
			}
			if want := fmt.Sprintf("%x", sha256.Sum256([]byte(body))); <-got != want {
				t.Error("the controller hashed other bytes than the client sent")
			}
		})
		for _, c := range []struct {
			name string
			end  func(c *tls.Conn, sf *life.Surface) error
		}{
			{"is let go when its client leaves", func(c *tls.Conn, _ *life.Surface) error { return c.Close() }},
			{"is let go when its process dies", func(_ *tls.Conn, sf *life.Surface) error { return sf.Set(life.Crashed, 0) }},
		} {
			t.Run(c.name, func(t *testing.T) {
				addr, clk, sf, s, opens, _ := slowStreaming(t)
				conn := tlsDial(t, addr)
				send(t, conn, postHead(int64(len(body)))+body[:1000])
				if err := clk.BlockUntil(1, failsafe); err != nil {
					t.Fatal(err)
				}
				for len(opens) > 0 {
					<-opens
				}
				if err := c.end(conn, sf); err != nil {
					t.Fatal(err)
				}
				select {
				case <-opens:
				case <-time.After(failsafe):
					t.Fatal("the connection still holds its slot, its request waiting on the clock")
				}
				if n := len(s.requests()); n != 0 {
					t.Errorf("the controller was asked %d times, want none", n)
				}
			})
		}
	})
}

// slowStreaming serves a streamer, hashing what it reads into got, on a surface slow by a second from its first
// connection; opens tells what each connection taken or closed left open.
func slowStreaming(t *testing.T) (addr string, clk *clock.Driven, sf *life.Surface, s *streamer, opens chan int,
	got chan string) {
	t.Helper()
	clk = clock.NewDriven(epoch)
	sf = lifetest.Slowed(clk, lifeRestart, time.Second)
	w := &observed{Surface: sf, requested: make(chan life.State, 64), connected: make(chan life.State, 64),
		opens: make(chan int, 64), waits: make(chan struct{}, 64), park: make(chan struct{})}
	got = make(chan string, 4)
	s = &streamer{limit: 4 << 20, read: hashing(got)}
	cert, err := Certificate(epoch)
	if err != nil {
		t.Fatal(err)
	}
	ln := listening(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- serve(ctx, ln, cert, s, clk, Limits{Conns: 4, Guard: time.Minute},
			func() { t.Error("an answer panicked") }, WithSurface(w))
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(failsafe):
			t.Error("the listener never ended")
		}
		close(w.park)
	})
	return ln.Addr().String(), clk, sf, s, w.opens, got
}

func TestSurfaceFaults(t *testing.T) {
	t.Run("T-MODEL-431", func(t *testing.T) {
		t.Run("a fault uses none of its count while the surface is stuck, and applies once it is up", func(t *testing.T) {
			a := living(t, defaults.Conns)
			c, held := a.open(t)
			readAnswer(t, held)
			if _, err := a.fs.Add(Fault{Kind: Status, Code: 503, Rule: fault.Rule{Probability: 1, Count: 1},
				Body: ErrorBody}); err != nil {
				t.Fatal(err)
			}
			a.set(t, life.Stuck, 0)
			send(t, c, get)
			next(t, a.s.requested)
			next(t, a.s.requested)
			if got := a.fs.List()[0].Applied; got != 0 {
				t.Errorf("the fault applied %d times to a request held while stuck, want none", got)
			}
			a.set(t, life.Up, 0)
			if head, _ := readAnswer(t, held); statusLine(head) != "HTTP/1.1 503 Service Unavailable" {
				t.Errorf("the held request read %v once up, want the fault's 503", head)
			}
			if got := a.fs.List()[0].Applied; got != 1 {
				t.Errorf("the fault applied %d times once the surface was up, want once", got)
			}
		})
		t.Run("a fault uses none of its count on a connection a crashed surface reset", func(t *testing.T) {
			a := living(t, defaults.Conns)
			_, held := a.open(t)
			readAnswer(t, held)
			if _, err := a.fs.Add(Fault{Kind: Status, Code: 503, Rule: fault.Rule{Probability: 1, Count: 1},
				Body: ErrorBody}); err != nil {
				t.Fatal(err)
			}
			a.set(t, life.Crashed, 0)
			resetUnanswered(t, held, "a request met while crashed")
			a.set(t, life.Up, 0)
			if got := a.fs.List()[0].Applied; got != 0 {
				t.Errorf("the fault applied %d times while crashed, want none", got)
			}
			_, br := a.open(t)
			if head, _ := readAnswer(t, br); statusLine(head) != "HTTP/1.1 503 Service Unavailable" {
				t.Errorf("a request once up read %v, want the fault's 503", head)
			}
		})
		t.Run("a fault applies while the surface is stale", func(t *testing.T) {
			a := living(t, defaults.Conns)
			if _, err := a.fs.Add(Fault{Kind: Status, Code: 503, Rule: fault.Rule{Probability: 1}, Body: ErrorBody}); err != nil {
				t.Fatal(err)
			}
			a.set(t, life.Stale, 0)
			_, br := a.open(t)
			if head, _ := readAnswer(t, br); statusLine(head) != "HTTP/1.1 503 Service Unavailable" {
				t.Errorf("a stale surface read %v, want the fault's 503", head)
			}
		})
	})
}

func TestSurfaceHolds(t *testing.T) {
	t.Run("T-MODEL-432", func(t *testing.T) {
		t.Run("a client that goes while its request is held lets its connection go, the surface stuck still", func(t *testing.T) {
			a := living(t, 1)
			c, br := a.open(t)
			next(t, a.s.connected)
			readAnswer(t, br)
			a.set(t, life.Stuck, 0)
			send(t, c, get)
			next(t, a.s.requested)
			next(t, a.s.requested)
			testClose(t, c)
			a.admitted(t)
			if n := len(a.c.seen()); n != 1 {
				t.Errorf("the controller was asked %d times, want only the request before the hold", n)
			}
		})
		t.Run("connections held while stuck count against the cap, and the next is closed as at any cap", func(t *testing.T) {
			a := living(t, 2)
			a.set(t, life.Stuck, 0)
			held := []<-chan error{a.handshaking(t), a.handshaking(t)}
			next(t, a.s.connected)
			next(t, a.s.connected)
			if err := <-a.handshaking(t); err == nil {
				t.Error("a connection over the cap, with the cap held by stuck connections, was handshaken")
			}
			select {
			case st := <-a.s.connected:
				t.Errorf("the connection over the cap was put to the surface, meeting %s", st)
			default:
			}
			a.set(t, life.Up, 0)
			for _, h := range held {
				if err := <-h; err != nil {
					t.Errorf("a held connection was not handshaken once the surface was up: %v", err)
				}
			}
		})
	})
}

// testClose closes c as its client going does.
func testClose(t *testing.T, c net.Conn) {
	t.Helper()
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
}

// takenFor is a shared listener that took each connection for a surface, as it had counted restarts.
type takenFor struct {
	net.Listener
	of       Surface
	restarts int
}

func (takenFor) Return(net.Conn)        {}
func (l takenFor) Took() (Surface, int) { return l.of, l.restarts }

func TestSurfaceTook(t *testing.T) {
	cert, err := Certificate(epoch)
	if err != nil {
		t.Fatal(err)
	}
	clk := clock.NewDriven(epoch)
	ours, other := lifetest.New(clk, lifeRestart), lifetest.New(clk, lifeRestart)
	for _, tt := range []struct {
		name   string
		of     Surface
		served bool
	}{
		{"a connection taken for the surface at another count of restarts is not served", ours, false},
		{"one taken for another surface is, whatever that had counted", other, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ln := listening(t)
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() {
				done <- serve(ctx, takenFor{ln, tt.of, 1}, cert, &scripted{answer: okAnswer}, clk, defaults, func() {},
					WithSurface(ours))
			}()
			defer func() {
				cancel()
				<-done
			}()
			// The reset may reach the dial already.
			c, err := tls.DialWithDialer(&net.Dialer{Timeout: failsafe}, "tcp", ln.Addr().String(),
				&tls.Config{InsecureSkipVerify: true}) //nolint:gosec // a test's own certificate
			if err == nil {
				c.Close()
			}
			if reset := errors.Is(err, syscall.ECONNRESET); reset == tt.served || tt.served && err != nil {
				t.Errorf("the handshake ended with %v, want it served: %v", err, tt.served)
			}
		})
	}
}
