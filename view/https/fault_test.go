// SPDX-License-Identifier: BSD-3-Clause

package https

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"reflect"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/roost/wire"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/controllertest"
	"github.com/sineferro/tyto/view/fault"
)

// step is one thing a fault did through the controller, or the controller's own answer.
type step struct {
	what, path, fault string
	status            int
}

// reachable is a scripted controller that faults can reach: it records, in order, each request it answered with the
// fault it was marked with, each it was told a fault took, and each session it was told to end.
type reachable struct {
	controllertest.Idle
	mu      sync.Mutex
	answer  controller.Answer
	failure controller.Answer
	events  []step
	down    bool // answering nothing, as a controller with no AC
}

func (c *reachable) Do(_ context.Context, r *controller.Request) controller.Answer {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, step{"do", r.Path, r.Fault, 0})
	if c.down {
		return controller.Answer{Unanswered: true}
	}
	return c.answer
}

func (c *reachable) Down() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.down
}

func (c *reachable) Taken(r *controller.Request, status int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, step{"taken", r.Path, r.Fault, status})
}

func (c *reachable) Failure(path string, status int) controller.Answer {
	a := c.failure
	a.Status = status
	a.Header = slices.Clone(a.Header)
	return a
}

func (c *reachable) Expire(r *controller.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, step{"expire", r.Path, r.Fault, 0})
}

func (c *reachable) seen() []step {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.events)
}

var (
	okAnswer = controller.Answer{Status: 200, Header: []wire.Header{{Name: "ETag", Value: `"0a1b2c3d"`},
		{Name: "Content-Type", Value: "application/json"}}, Body: []byte(`{"Id":"1","Name":"x"}`)}
	failForm = controller.Answer{Header: []wire.Header{{Name: "OData-Version", Value: "4.0"},
		{Name: "Content-Type", Value: "application/json"}}, Body: []byte(`{"error":{"code":"Base.GeneralError"}}`)}
)

// rig is a listener serving c with a fault table on a driven clock, until the test ends.
type rig struct {
	addr string
	clk  *clock.Driven
	fs   *fault.Table
	c    *reachable
	stop func() error // ends the listener and returns what serve did
}

func rigged(t *testing.T, seed string, lim Limits) *rig {
	t.Helper()
	clk := clock.NewDriven(epoch)
	fs, err := fault.New(clk, []byte(seed))
	if err != nil {
		t.Fatal(err)
	}
	c := &reachable{answer: okAnswer, failure: failForm}
	cert, err := Certificate(epoch)
	if err != nil {
		t.Fatal(err)
	}
	ln := listening(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- serve(ctx, ln, cert, c, fs, nil, clk, lim, func() { t.Error("an answer panicked") })
	}()
	var once sync.Once
	var served error
	stop := func() error {
		once.Do(func() {
			cancel()
			select {
			case served = <-done:
			case <-time.After(failsafe):
				served = errors.New("serve did not return once its context ended")
			}
		})
		return served
	}
	t.Cleanup(func() {
		if err := stop(); err != nil {
			t.Error(err)
		}
	})
	return &rig{addr: ln.Addr().String(), clk: clk, fs: fs, c: c, stop: stop}
}

func (r *rig) add(t *testing.T, f Fault) fault.Listed {
	t.Helper()
	l, err := r.fs.Add(f)
	if err != nil {
		t.Fatalf("add %+v: %v", f, err)
	}
	return l
}

// ask sends one request on a new connection and returns the connection and its reader.
func (r *rig) ask(t *testing.T, method, target string, h ...string) (*tls.Conn, *bufio.Reader) {
	t.Helper()
	c := tlsDial(t, r.addr)
	req := method + " " + target + " HTTP/1.1\r\n"
	for i := 0; i+1 < len(h); i += 2 {
		req += h[i] + ": " + h[i+1] + "\r\n"
	}
	send(t, c, req+"\r\n")
	if err := c.SetReadDeadline(time.Now().Add(failsafe)); err != nil {
		t.Fatal(err)
	}
	return c, bufio.NewReader(c)
}

// answered sends one request and reads its whole answer.
func (r *rig) answered(t *testing.T, method, target string, h ...string) (head []string, body string) {
	t.Helper()
	_, br := r.ask(t, method, target, h...)
	return readAnswer(t, br)
}

func statusLine(head []string) string {
	if len(head) == 0 {
		return ""
	}
	return head[0]
}

func headerOf(head []string, name string) []string {
	var out []string
	for _, l := range head[1:] {
		if n, v, ok := strings.Cut(l, ":"); ok && strings.EqualFold(n, name) {
			out = append(out, strings.TrimSpace(v))
		}
	}
	return out
}

// readErr reads r to its end and returns the error that ended it, with what arrived.
func readErr(r io.Reader) ([]byte, error) {
	b, err := io.ReadAll(r)
	if err == nil {
		err = io.EOF
	}
	return b, err
}

func TestFaults(t *testing.T) {
	t.Run("T-REPLAY-150", func(t *testing.T) {
		faultDraws(t)
		faultKinds(t)
		faultAdd(t)
		t.Run("a fault applies to the method and path it matches, and only there", func(t *testing.T) {
			r := rigged(t, "seed", defaults)
			r.add(t, Fault{Kind: Status, Method: "GET", Path: "/redfish/v1/Systems/*", Rule: fault.Rule{Probability: 1},
				Code: 503, Body: ErrorBody})
			head, body := r.answered(t, "GET", "/redfish/v1/Systems/1")
			if statusLine(head) != "HTTP/1.1 503 Service Unavailable" || body != string(failForm.Body) {
				t.Errorf("the matched GET answered %q %q, want 503 in the failure form", head, body)
			}
			for _, miss := range [][2]string{{"POST", "/redfish/v1/Systems/1"}, {"GET", "/redfish/v1/Systems"},
				{"GET", "/redfish/v1/Chassis/1"}, {"GET", "/redfish/v1/Systems/1/Memory"}} {
				if head, _ := r.answered(t, miss[0], miss[1]); statusLine(head) != "HTTP/1.1 200 OK" {
					t.Errorf("%s %s answered %q, want the controller's 200", miss[0], miss[1], head)
				}
			}
			want := []step{{"taken", "/redfish/v1/Systems/1", "status", 503}, {"do", "/redfish/v1/Systems/1", "", 0},
				{"do", "/redfish/v1/Systems", "", 0}, {"do", "/redfish/v1/Chassis/1", "", 0},
				{"do", "/redfish/v1/Systems/1/Memory", "", 0}}
			if got := r.c.seen(); !reflect.DeepEqual(got, want) {
				t.Errorf("the controller saw %+v, want %+v", got, want)
			}
		})
		t.Run("a fault of GET meets a HEAD, and one of HEAD no GET", func(t *testing.T) {
			r := rigged(t, "seed", defaults)
			once := fault.Rule{Probability: 1, Count: 1}
			r.add(t, Fault{Kind: Status, Method: "GET", Path: "/read", Rule: once, Code: 503, Body: ErrorBody})
			r.add(t, Fault{Kind: Status, Method: "HEAD", Path: "/head", Rule: once, Code: 503, Body: ErrorBody})
			if head, _ := r.answered(t, "GET", "/head"); statusLine(head) != "HTTP/1.1 200 OK" {
				t.Errorf("GET met a fault of HEAD: %q", head)
			}
			for _, p := range []string{"/read", "/head"} {
				_, br := r.ask(t, "HEAD", p)
				if head := headOnly(t, br); statusLine(head) != "HTTP/1.1 503 Service Unavailable" {
					t.Errorf("HEAD %s answered %q, want the fault's 503", p, head)
				}
			}
		})
		t.Run("a path matches in either slash form", func(t *testing.T) {
			r := rigged(t, "seed", defaults)
			r.add(t, Fault{Kind: Status, Path: "/redfish/v1/Systems", Rule: fault.Rule{Probability: 1}, Code: 503,
				Body: EmptyBody})
			r.add(t, Fault{Kind: Status, Path: "/redfish/v1/Chassis/", Rule: fault.Rule{Probability: 1}, Code: 500,
				Body: EmptyBody})
			for p, want := range map[string]string{"/redfish/v1/Systems": "HTTP/1.1 503 Service Unavailable",
				"/redfish/v1/Systems/": "HTTP/1.1 503 Service Unavailable",
				"/redfish/v1/Chassis":  "HTTP/1.1 500 Internal Server Error",
				"/redfish/v1/Chassis/": "HTTP/1.1 500 Internal Server Error", "/redfish/v1/Systems//": "HTTP/1.1 200 OK",
				"/redfish/v1/System": "HTTP/1.1 200 OK"} {
				if head, _ := r.answered(t, "GET", p); statusLine(head) != want {
					t.Errorf("GET %s: %q, want %q", p, head, want)
				}
			}
		})
		t.Run("a fault with no method or path matches every request", func(t *testing.T) {
			r := rigged(t, "seed", defaults)
			r.add(t, Fault{Kind: Status, Rule: fault.Rule{Probability: 1}, Code: 500, Body: EmptyBody})
			for _, m := range []string{"GET", "DELETE", "PATCH"} {
				if head, _ := r.answered(t, m, "/any/where"); statusLine(head) != "HTTP/1.1 500 Internal Server Error" {
					t.Errorf("%s answered %q, want 500", m, head)
				}
			}
		})
		t.Run("a fault applies at most its count, then the controller answers", func(t *testing.T) {
			r := rigged(t, "seed", defaults)
			id := r.add(t, Fault{Kind: Status, Path: "/x", Rule: fault.Rule{Probability: 1, Count: 2}, Code: 503,
				Body: EmptyBody}).ID
			var got []string
			for range 4 {
				head, _ := r.answered(t, "GET", "/x")
				got = append(got, statusLine(head))
			}
			want := []string{"HTTP/1.1 503 Service Unavailable", "HTTP/1.1 503 Service Unavailable", "HTTP/1.1 200 OK",
				"HTTP/1.1 200 OK"}
			if !slices.Equal(got, want) {
				t.Errorf("answers %q, want %q", got, want)
			}
			if l := r.fs.List(); len(l) != 1 || l[0].ID != id || l[0].Applied != 2 {
				t.Errorf("listed %+v, want the fault applied twice", l)
			}
		})
		t.Run("a fault applies only within its window on the node clock, from when it was added", func(t *testing.T) {
			r := rigged(t, "seed", defaults)
			r.clk.Advance(time.Hour)
			l := r.add(t, Fault{Kind: Status, Path: "/x", Rule: fault.Rule{Probability: 1, After: 10 * time.Second,
				For: 20 * time.Second}, Code: 503, Body: EmptyBody})
			if !l.Added.Equal(epoch.Add(time.Hour)) {
				t.Errorf("added at %v, want the node clock's %v", l.Added, epoch.Add(time.Hour))
			}
			at := func(want string) {
				t.Helper()
				if head, _ := r.answered(t, "GET", "/x"); statusLine(head) != want {
					t.Errorf("at %v: %q, want %q", r.clk.Now().Sub(l.Added), head, want)
				}
			}
			at("HTTP/1.1 200 OK")
			r.clk.Advance(10*time.Second - time.Nanosecond)
			at("HTTP/1.1 200 OK")
			r.clk.Advance(time.Nanosecond)
			at("HTTP/1.1 503 Service Unavailable")
			r.clk.Advance(20*time.Second - time.Nanosecond)
			at("HTTP/1.1 503 Service Unavailable")
			r.clk.Advance(time.Nanosecond)
			at("HTTP/1.1 200 OK")
			if got := r.fs.List()[0].Applied; got != 2 {
				t.Errorf("applied %d times, want 2: matches outside the window are not counted", got)
			}
		})
		t.Run("a window with no end applies from its start on", func(t *testing.T) {
			r := rigged(t, "seed", defaults)
			r.add(t, Fault{Kind: Status, Path: "/x", Rule: fault.Rule{Probability: 1, After: time.Second}, Code: 503,
				Body: EmptyBody})
			r.clk.Advance(1000 * time.Hour)
			if head, _ := r.answered(t, "GET", "/x"); statusLine(head) != "HTTP/1.1 503 Service Unavailable" {
				t.Errorf("long after its start: %q, want 503", head)
			}
		})
		t.Run("the first fault added that applies is the one applied", func(t *testing.T) {
			r := rigged(t, "seed", defaults)
			r.add(t, Fault{Kind: Status, Path: "/x", Rule: fault.Rule{Probability: 1, Count: 1}, Code: 503, Body: EmptyBody})
			r.add(t, Fault{Kind: Status, Path: "/*", Rule: fault.Rule{Probability: 1}, Code: 429, Body: EmptyBody})
			var got []string
			for _, p := range []string{"/x", "/x", "/y"} {
				head, _ := r.answered(t, "GET", p)
				got = append(got, statusLine(head))
			}
			want := []string{"HTTP/1.1 503 Service Unavailable", "HTTP/1.1 429 Too Many Requests",
				"HTTP/1.1 429 Too Many Requests"}
			if !slices.Equal(got, want) {
				t.Errorf("answers %q, want %q", got, want)
			}
		})
		t.Run("a cleared fault stops at once; clearing all empties the table", func(t *testing.T) {
			r := rigged(t, "seed", defaults)
			a := r.add(t, Fault{Kind: Status, Path: "/a", Rule: fault.Rule{Probability: 1}, Code: 503, Body: EmptyBody})
			r.add(t, Fault{Kind: Status, Path: "/b", Rule: fault.Rule{Probability: 1}, Code: 503, Body: EmptyBody})
			if err := r.fs.Clear(a.ID); err != nil {
				t.Fatal(err)
			}
			if head, _ := r.answered(t, "GET", "/a"); statusLine(head) != "HTTP/1.1 200 OK" {
				t.Errorf("a cleared fault still applied: %q", head)
			}
			if head, _ := r.answered(t, "GET", "/b"); statusLine(head) != "HTTP/1.1 503 Service Unavailable" {
				t.Errorf("clearing one fault cleared another: %q", head)
			}
			if err := r.fs.Clear(a.ID); err == nil {
				t.Error("a fault cleared twice, want the second refused")
			}
			r.fs.ClearAll()
			if head, _ := r.answered(t, "GET", "/b"); statusLine(head) != "HTTP/1.1 200 OK" || len(r.fs.List()) != 0 {
				t.Errorf("after clearing all: %q with %d listed, want 200 and none", head, len(r.fs.List()))
			}
			if b := r.add(t, Fault{Kind: Status, Rule: fault.Rule{Probability: 1}, Code: 503, Body: EmptyBody}); b.ID <= a.ID+1 {
				t.Errorf("a fault added after clearing took id %d, want a new one past %d", b.ID, a.ID+1)
			}
		})
	})
}

// holding waits until the one fault fs lists holds n connections, failing the test past the failsafe.
func holding(t *testing.T, fs *fault.Table, n int) {
	t.Helper()
	eventually(t, func() bool { return fs.List()[0].Holding == n }, fmt.Sprintf("the fault never held %d connections", n))
}

// eventually polls cond until it holds, failing the test with why past the failsafe.
func eventually(t *testing.T, cond func() bool, why string) {
	t.Helper()
	for deadline := time.Now().Add(failsafe); !cond(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal(why)
		}
	}
}

// drawn is which of n matches of a GET at p the table applies, in order.
func drawn(fs *fault.Table, p string, n int) []bool {
	out := make([]bool, n)
	for i := range out {
		_, _, out[i] = fault.Match(fs, func(f Fault) bool { return f.matches("GET", p) })
	}
	return out
}

func tableOn(t *testing.T, seed string, fs ...Fault) *fault.Table {
	t.Helper()
	table, err := fault.New(clock.NewDriven(epoch), []byte(seed))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range fs {
		if _, err := table.Add(f); err != nil {
			t.Fatal(err)
		}
	}
	return table
}

func faultDraws(t *testing.T) {
	half := Fault{Kind: Status, Path: "/x", Rule: fault.Rule{Probability: 0.5}, Code: 503, Body: EmptyBody}
	t.Run("draws", func(t *testing.T) {
		t.Run("the same seed draws the same matches; another seed others", func(t *testing.T) {
			first := drawn(tableOn(t, "seed-a", half), "/x", 256)
			if again := drawn(tableOn(t, "seed-a", half), "/x", 256); !slices.Equal(first, again) {
				t.Error("one seed drew two sequences")
			}
			if other := drawn(tableOn(t, "seed-b", half), "/x", 256); slices.Equal(first, other) {
				t.Error("two seeds drew one sequence")
			}
		})
		t.Run("a probability applies about that share of matches", func(t *testing.T) {
			for _, p := range []float64{0.1, 0.5, 0.9} {
				f := half
				f.Probability = p
				hits := 0
				for _, ok := range drawn(tableOn(t, "seed-a", f), "/x", 2000) {
					if ok {
						hits++
					}
				}
				if share := float64(hits) / 2000; math.Abs(share-p) > 0.05 {
					t.Errorf("probability %v applied to %v of matches", p, share)
				}
			}
		})
		t.Run("a fault's draws are its own: requests another fault matches do not move them", func(t *testing.T) {
			alone := drawn(tableOn(t, "seed-a", half), "/x", 64)
			other := Fault{Kind: Status, Path: "/y", Rule: fault.Rule{Probability: 0.5}, Code: 503, Body: EmptyBody}
			mixed := tableOn(t, "seed-a", half, other)
			var got []bool
			for range 64 {
				drawn(mixed, "/y", 3)
				got = append(got, drawn(mixed, "/x", 1)[0])
			}
			if !slices.Equal(got, alone) {
				t.Error("matches of another fault moved this one's draws")
			}
		})
		t.Run("each fault draws its own sequence", func(t *testing.T) {
			other := half
			other.Path = "/y"
			fs := tableOn(t, "seed-a", half, other)
			if slices.Equal(drawn(fs, "/x", 64), drawn(fs, "/y", 64)) {
				t.Error("two faults of one probability drew one sequence")
			}
		})
		t.Run("a match the first fault's draw misses goes to the next", func(t *testing.T) {
			sure := half
			sure.Probability, sure.Code = 1, 500
			fs := tableOn(t, "seed-a", half, sure)
			alone := drawn(tableOn(t, "seed-a", half), "/x", 64)
			for i, hit := range alone {
				f, _, ok := fault.Match(fs, func(f Fault) bool { return f.matches("GET", "/x") })
				if want := map[bool]int{true: 503, false: 500}[hit]; !ok || f.Code != want {
					t.Fatalf("match %d: %d (applied %v), want %d", i, f.Code, ok, want)
				}
			}
		})
		t.Run("a missed draw does not use up the count", func(t *testing.T) {
			f := half
			f.Count = 5
			fs := tableOn(t, "seed-a", f)
			hits := 0
			for _, ok := range drawn(fs, "/x", 200) {
				if ok {
					hits++
				}
			}
			if hits != 5 || fs.List()[0].Applied != 5 {
				t.Errorf("applied %d times (listed %d), want the count of 5", hits, fs.List()[0].Applied)
			}
		})
		t.Run("a certain fault applies to every match", func(t *testing.T) {
			f := half
			f.Probability = 1
			if got := drawn(tableOn(t, "seed-a", f), "/x", 64); slices.Contains(got, false) {
				t.Error("a fault of probability 1 missed a match")
			}
		})
	})
}

func faultKinds(t *testing.T) {
	t.Run("kinds", func(t *testing.T) {
		t.Run("latency holds the request on the node clock before the controller is asked", func(t *testing.T) {
			r := rigged(t, "seed", defaults)
			r.add(t, Fault{Kind: Latency, Path: "/slow", Rule: fault.Rule{Probability: 1}, Delay: 5 * time.Second})
			_, br := r.ask(t, "GET", "/slow")
			if err := r.clk.BlockUntil(1, failsafe); err != nil {
				t.Fatal(err)
			}
			if got := r.c.seen(); len(got) != 0 {
				t.Errorf("while held the controller saw %+v, want nothing: the delay comes before it is asked", got)
			}
			r.clk.Advance(5*time.Second - time.Nanosecond)
			if r.clk.Waiters() != 1 {
				t.Error("the answer was let go before its delay")
			}
			r.clk.Advance(time.Nanosecond)
			if head, body := readAnswer(t, br); statusLine(head) != "HTTP/1.1 200 OK" || body != string(okAnswer.Body) {
				t.Errorf("after the delay: %q %q, want the controller's answer", head, body)
			}
			if got := r.c.seen(); !reflect.DeepEqual(got, []step{{"do", "/slow", "latency", 0}}) {
				t.Errorf("after the delay the controller saw %+v, want the request asked, marked latency", got)
			}
			if head, _ := r.answered(t, "GET", "/fast"); statusLine(head) != "HTTP/1.1 200 OK" || r.clk.Waiters() != 0 {
				t.Errorf("an unmatched path: %q with %d timers, want answered with none armed", head, r.clk.Waiters())
			}
		})
		t.Run("latency ends when its client goes, and frees its connection at once", func(t *testing.T) {
			r := rigged(t, "seed", Limits{Conns: 1, Guard: time.Hour})
			r.add(t, Fault{Kind: Latency, Path: "/slow", Rule: fault.Rule{Probability: 1, Count: 1}, Delay: time.Hour})
			held, _ := r.ask(t, "GET", "/slow")
			if err := r.clk.BlockUntil(1, failsafe); err != nil {
				t.Fatal(err)
			}
			held.Close()
			eventually(t, func() bool { return handshakes(r.addr) },
				"a delayed request whose client went still held the listener's one connection")
			if got := r.c.seen(); !reflect.DeepEqual(got[0], step{"taken", "/slow", "latency", 0}) ||
				slices.Contains(got, step{"do", "/slow", "latency", 0}) {
				t.Errorf("the controller saw %+v, want the delayed request taken unanswered, never asked", got)
			}
		})
		t.Run("latency lets a pipelined request wait its turn", func(t *testing.T) {
			r := rigged(t, "seed", defaults)
			r.add(t, Fault{Kind: Latency, Path: "/slow", Rule: fault.Rule{Probability: 1, Count: 1}, Delay: time.Second})
			c := tlsDial(t, r.addr)
			send(t, c, "GET /slow HTTP/1.1\r\n\r\nGET /next HTTP/1.1\r\n\r\n")
			if err := r.clk.BlockUntil(1, failsafe); err != nil {
				t.Fatal(err)
			}
			r.clk.Advance(time.Second)
			br := bufio.NewReader(c)
			first, _ := readAnswer(t, br)
			second, _ := readAnswer(t, br)
			if statusLine(first) != "HTTP/1.1 200 OK" || statusLine(second) != "HTTP/1.1 200 OK" {
				t.Errorf("answers %q then %q, want both, in turn", first, second)
			}
			want := []step{{"do", "/slow", "latency", 0}, {"do", "/next", "", 0}}
			if got := r.c.seen(); !reflect.DeepEqual(got, want) {
				t.Errorf("the controller saw %+v, want %+v", got, want)
			}
		})
		t.Run("a status override answers in the controller's place", func(t *testing.T) {
			r := rigged(t, "seed", defaults)
			r.add(t, Fault{Kind: Status, Path: "/x", Rule: fault.Rule{Probability: 1}, Code: 429, RetryAfter: "5",
				Body: GivenBody, Given: []byte("slow down")})
			head, body := r.answered(t, "POST", "/x")
			if statusLine(head) != "HTTP/1.1 429 Too Many Requests" || body != "slow down" ||
				!slices.Equal(headerOf(head, "Retry-After"), []string{"5"}) {
				t.Errorf("answered %q %q, want 429, Retry-After 5 and the given body", head, body)
			}
			if got := r.c.seen(); !reflect.DeepEqual(got, []step{{"taken", "/x", "status", 429}}) {
				t.Errorf("the controller saw %+v, want the request taken by the fault alone", got)
			}
		})
		t.Run("a status override's empty form has no body and says no type", func(t *testing.T) {
			r := rigged(t, "seed", defaults)
			r.add(t, Fault{Kind: Status, Path: "/x", Rule: fault.Rule{Probability: 1}, Code: 503, Body: EmptyBody})
			head, body := r.answered(t, "GET", "/x")
			if body != "" || len(headerOf(head, "Content-Type")) != 0 || len(headerOf(head, "OData-Version")) != 1 {
				t.Errorf("answered %q %q, want the failure form's head less its type, and no body", head, body)
			}
		})
		t.Run("a reset resets the connection unanswered", func(t *testing.T) {
			r := rigged(t, "seed", defaults)
			r.add(t, Fault{Kind: Reset, Path: "/x", Rule: fault.Rule{Probability: 1}})
			_, br := r.ask(t, "GET", "/x")
			if b, err := readErr(br); len(b) != 0 || !errors.Is(err, syscall.ECONNRESET) {
				t.Errorf("read %q, %v; want the connection reset with nothing written", b, err)
			}
			if got := r.c.seen(); !reflect.DeepEqual(got, []step{{"taken", "/x", "reset", 0}}) {
				t.Errorf("the controller saw %+v, want the request taken unanswered", got)
			}
		})
		t.Run("a down controller answers nothing, though a status fault matches, and no fault is taken", func(t *testing.T) {
			r := rigged(t, "seed", defaults)
			r.add(t, Fault{Kind: Status, Path: "/x", Rule: fault.Rule{Probability: 1}, Code: 503, Body: ErrorBody})
			r.c.mu.Lock()
			r.c.down = true
			r.c.mu.Unlock()
			_, br := r.ask(t, "GET", "/x")
			if b, err := readErr(br); len(b) != 0 || !errors.Is(err, syscall.ECONNRESET) {
				t.Errorf("read %q, %v; want the connection reset with nothing written", b, err)
			}
			if got := r.c.seen(); !reflect.DeepEqual(got, []step{{"do", "/x", "", 0}}) {
				t.Errorf("the controller saw %+v, want the request asked of it unfaulted", got)
			}
		})
		t.Run("a TLS failure sends what the client's TLS cannot read", func(t *testing.T) {
			r := rigged(t, "seed", defaults)
			r.add(t, Fault{Kind: TLS, Path: "/x", Rule: fault.Rule{Probability: 1}})
			_, br := r.ask(t, "GET", "/x")
			b, err := readErr(br)
			var op *net.OpError
			if len(b) != 0 || !errors.As(err, &op) || op.Op != "local error" || errors.Is(err, syscall.ECONNRESET) {
				t.Errorf("read %q, %v; want the client's TLS to fail with nothing read", b, err)
			}
			if got := r.c.seen(); !reflect.DeepEqual(got, []step{{"taken", "/x", "tls", 0}}) {
				t.Errorf("the controller saw %+v, want the request taken unanswered", got)
			}
		})
		t.Run("a truncated body declares its whole length and stops short", func(t *testing.T) {
			r := rigged(t, "seed", defaults)
			r.add(t, Fault{Kind: Truncate, Path: "/x", Rule: fault.Rule{Probability: 1}, Bytes: 3})
			_, br := r.ask(t, "GET", "/x")
			got, _ := readErr(br)
			head, rest, _ := strings.Cut(string(got), "\r\n\r\n")
			lines := strings.Split(head, "\r\n")
			if statusLine(lines) != "HTTP/1.1 200 OK" || !slices.Equal(headerOf(lines, "Content-Length"), []string{"21"}) ||
				rest != string(okAnswer.Body[:3]) {
				t.Errorf("read %q, want the head with length 21 and 3 body bytes", got)
			}
			if ev := r.c.seen(); !reflect.DeepEqual(ev, []step{{"do", "/x", "truncate", 0}}) {
				t.Errorf("the controller saw %+v, want the request answered, marked truncate", ev)
			}
		})
		t.Run("a truncated answer is closed with a close_notify", func(t *testing.T) {
			r := rigged(t, "seed", defaults)
			r.add(t, Fault{Kind: Truncate, Path: "/x", Rule: fault.Rule{Probability: 1}, Bytes: 3})
			raw, err := net.Dial("tcp", r.addr)
			if err != nil {
				t.Fatal(err)
			}
			seen := &recording{Conn: raw}
			c := tls.Client(seen, &tls.Config{InsecureSkipVerify: true, MaxVersion: tls.VersionTLS12})
			defer c.Close()
			send(t, c, "GET /x HTTP/1.1\r\n\r\n")
			if err := c.SetReadDeadline(time.Now().Add(failsafe)); err != nil {
				t.Fatal(err)
			}
			if _, err := io.ReadAll(c); err != nil {
				t.Fatalf("the truncated answer ended with %v, want a clean close", err)
			}
			if got := seen.last(); got != recordAlert {
				t.Errorf("the last record has type %d, want %d, a close_notify alert", got, recordAlert)
			}
		})
		t.Run("a truncated body never reads as whole, however many bytes are asked for", func(t *testing.T) {
			r := rigged(t, "seed", defaults)
			r.add(t, Fault{Kind: Truncate, Path: "/x", Rule: fault.Rule{Probability: 1}, Bytes: 1 << 20})
			_, br := r.ask(t, "GET", "/x")
			got, _ := readErr(br)
			if _, rest, _ := strings.Cut(string(got), "\r\n\r\n"); len(rest) >= len(okAnswer.Body) {
				t.Errorf("read %d body bytes of %d, want fewer", len(rest), len(okAnswer.Body))
			}
		})
		t.Run("an empty answer truncated is cut inside its head", func(t *testing.T) {
			r := rigged(t, "seed", defaults)
			r.c.answer = controller.Answer{Status: 204}
			r.add(t, Fault{Kind: Truncate, Path: "/x", Rule: fault.Rule{Probability: 1}})
			_, br := r.ask(t, "GET", "/x")
			if got, _ := readErr(br); len(got) == 0 || strings.Contains(string(got), "\r\n\r\n") {
				t.Errorf("read %q, want part of a head and never its end", got)
			}
		})
		t.Run("a hang takes the request and never answers, while the listener answers others", func(t *testing.T) {
			r := rigged(t, "seed", defaults)
			r.add(t, Fault{Kind: Hang, Method: "DELETE", Path: "/s/*", Rule: fault.Rule{Probability: 1}, Bytes: -1})
			hung, hungBr := r.ask(t, "DELETE", "/s/1")
			eventually(t, func() bool { return slices.Contains(r.c.seen(), step{"taken", "/s/1", "hang", 0}) },
				"the hung request was never taken")
			if head, _ := r.answered(t, "GET", "/s/1"); statusLine(head) != "HTTP/1.1 200 OK" {
				t.Errorf("another request during the hang: %q, want answered", head)
			}
			if slices.Contains(r.c.seen(), step{"do", "/s/1", "hang", 0}) {
				t.Error("the hung request reached the controller")
			}
			if err := r.stop(); err != nil {
				t.Fatal(err)
			}
			if err := hung.SetReadDeadline(time.Now().Add(failsafe)); err != nil {
				t.Fatal(err)
			}
			if b, err := readErr(hungBr); len(b) != 0 || errors.Is(err, syscall.ECONNRESET) || isTimeout(err) {
				t.Errorf("once the listener closed the hung connection read %q, %v; want it closed with nothing", b, err)
			}
		})
		t.Run("a hang ends when its client goes, and frees its connection", func(t *testing.T) {
			r := rigged(t, "seed", Limits{Conns: 1, Guard: time.Hour})
			r.add(t, Fault{Kind: Hang, Path: "/s", Rule: fault.Rule{Probability: 1, Count: 1}, Bytes: -1})
			hung, _ := r.ask(t, "GET", "/s")
			eventually(t, func() bool { return len(r.c.seen()) != 0 }, "the hung request was never taken")
			holding(t, r.fs, 1)
			hung.Close()
			holding(t, r.fs, 0)
			eventually(t, func() bool { return handshakes(r.addr) },
				"the hung connection's slot was never freed once its client went")
		})
		t.Run("a hang after the answer's head sends the head and the bytes asked for, then holds", func(t *testing.T) {
			r := rigged(t, "seed", defaults)
			released := make(chan struct{})
			r.c.answer.Done = func() { close(released) }
			r.add(t, Fault{Kind: Hang, Path: "/x", Rule: fault.Rule{Probability: 1}, Bytes: 2})
			hung, br := r.ask(t, "POST", "/x")
			head := []string{}
			for {
				line, err := br.ReadString('\n')
				if err != nil {
					t.Fatalf("the head did not arrive: %v", err)
				}
				if line = strings.TrimSuffix(line, "\r\n"); line == "" {
					break
				}
				head = append(head, line)
			}
			holding(t, r.fs, 1)
			two := make([]byte, 2)
			if _, err := io.ReadFull(br, two); err != nil || string(two) != string(okAnswer.Body[:2]) ||
				statusLine(head) != "HTTP/1.1 200 OK" {
				t.Fatalf("head %q then %q, %v; want the answer's head and its first 2 bytes", head, two, err)
			}
			if got := r.c.seen(); !reflect.DeepEqual(got, []step{{"do", "/x", "hang", 0}}) {
				t.Errorf("the controller saw %+v, want the request answered, marked hang", got)
			}
			select {
			case <-released:
			case <-time.After(failsafe):
				t.Error("the held answer was never done: the hang holds what the controller lent it")
			}
			// A held connection can only run out its client's deadline; one let go would end at once.
			if err := hung.SetReadDeadline(time.Now().Add(100 * time.Millisecond)); err != nil {
				t.Fatal(err)
			}
			if _, err := br.ReadByte(); !isTimeout(err) {
				t.Errorf("while held the connection read %v, want nothing until the client's deadline", err)
			}
			if err := r.stop(); err != nil {
				t.Fatal(err)
			}
			if err := hung.SetReadDeadline(time.Now().Add(failsafe)); err != nil {
				t.Fatal(err)
			}
			if b, err := readErr(br); len(b) != 0 || isTimeout(err) {
				t.Errorf("after the 2 bytes read %q, %v; want nothing more until the listener closed", b, err)
			}
		})
		t.Run("a forced expiry ends the request's session before the controller answers", func(t *testing.T) {
			r := rigged(t, "seed", defaults)
			r.add(t, Fault{Kind: Expire, Path: "/x", Rule: fault.Rule{Probability: 1}})
			r.answered(t, "GET", "/x", "X-Auth-Token", "tok")
			want := []step{{"expire", "/x", "expire", 0}, {"do", "/x", "expire", 0}}
			if got := r.c.seen(); !reflect.DeepEqual(got, want) {
				t.Errorf("the controller saw %+v, want the session ended and then the request answered", got)
			}
		})
		t.Run("a stale ETag stands in for the answer's own, in its form, the same each time", func(t *testing.T) {
			r := rigged(t, "seed", defaults)
			r.add(t, Fault{Kind: StaleETag, Path: "/x", Rule: fault.Rule{Probability: 1}})
			first, body := r.answered(t, "GET", "/x")
			again, _ := r.answered(t, "GET", "/x")
			tag := headerOf(first, "ETag")
			if len(tag) != 1 || tag[0] == `"0a1b2c3d"` || len(tag[0]) != len(`"0a1b2c3d"`) ||
				strings.Trim(tag[0], `"0123456789abcdef`) != "" || body != string(okAnswer.Body) {
				t.Errorf("ETag %q body %q, want another quoted lower-hex tag of the same length and the body", tag, body)
			}
			if !slices.Equal(headerOf(again, "ETag"), tag) {
				t.Errorf("a second answer carried %q, want the same stale %q", headerOf(again, "ETag"), tag)
			}
			if head, _ := r.answered(t, "GET", "/y"); !slices.Equal(headerOf(head, "ETag"), []string{`"0a1b2c3d"`}) {
				t.Errorf("an unmatched path carried %q, want its own ETag", headerOf(head, "ETag"))
			}
			if got := r.c.seen(); got[0] != (step{"do", "/x", "stale-etag", 0}) {
				t.Errorf("the controller saw %+v first, want the request answered, marked stale-etag", got[0])
			}
		})
		t.Run("a stale weak ETag stays weak, and another seed makes another", func(t *testing.T) {
			stale := func(seed string) string {
				r := rigged(t, seed, defaults)
				r.c.answer.Header = []wire.Header{{Name: "etag", Value: `W/"Ab12"`}}
				r.add(t, Fault{Kind: StaleETag, Rule: fault.Rule{Probability: 1}})
				head, _ := r.answered(t, "GET", "/x")
				tag := headerOf(head, "etag")
				if len(tag) != 1 || !strings.HasPrefix(tag[0], `W/"`) || len(tag[0]) != len(`W/"Ab12"`) ||
					tag[0] == `W/"Ab12"` {
					t.Fatalf("ETag %q, want another weak tag of the same length", tag)
				}
				return tag[0]
			}
			if a, b := stale("seed-a"), stale("seed-b"); a == b {
				t.Errorf("two seeds made the one stale tag %q", a)
			}
		})
	})
}

// handshakes says whether a new connection to addr completes its handshake.
func handshakes(addr string) bool {
	c, err := tls.Dial("tcp", addr, &tls.Config{InsecureSkipVerify: true})
	if err != nil {
		return false
	}
	defer c.Close()
	if err := c.SetDeadline(time.Now().Add(failsafe)); err != nil {
		return false
	}
	if _, err := io.WriteString(c, "GET /free HTTP/1.1\r\n\r\n"); err != nil {
		return false
	}
	line, err := bufio.NewReader(c).ReadString('\n')
	return err == nil && strings.HasPrefix(line, "HTTP/1.1 200")
}

func faultAdd(t *testing.T) {
	valid := map[string]Fault{
		"latency": {Kind: Latency, Rule: fault.Rule{Probability: 1}, Delay: time.Second},
		"status":  {Kind: Status, Rule: fault.Rule{Probability: 1}, Code: 503, Body: ErrorBody},
		"status, dated": {Kind: Status, Rule: fault.Rule{Probability: 1}, Code: 503,
			RetryAfter: "Wed, 21 Oct 2026 07:28:00 GMT", Body: EmptyBody},
		"status, given":     {Kind: Status, Rule: fault.Rule{Probability: 1}, Code: 429, Body: GivenBody, Given: []byte("{}")},
		"a bodiless status": {Kind: Status, Rule: fault.Rule{Probability: 1}, Code: 304, Body: EmptyBody},
		"reset":             {Kind: Reset, Method: "GET", Path: "/redfish/v1/*", Rule: fault.Rule{Probability: 0.25, Count: 3}},
		"tls":               {Kind: TLS, Rule: fault.Rule{Probability: 1, After: time.Second, For: time.Minute}},
		"truncate":          {Kind: Truncate, Rule: fault.Rule{Probability: 1}, Bytes: 0},
		"hang":              {Kind: Hang, Rule: fault.Rule{Probability: 1}, Bytes: -1},
		"hang after a head": {Kind: Hang, Rule: fault.Rule{Probability: 1}, Bytes: 10},
		"expire":            {Kind: Expire, Rule: fault.Rule{Probability: 1}},
		"stale-etag":        {Kind: StaleETag, Rule: fault.Rule{Probability: 1}},
	}
	invalid := map[string]Fault{
		"no kind":                    {Probability: 1},
		"an unknown kind":            {Kind: "melt", Rule: fault.Rule{Probability: 1}},
		"probability zero":           {Kind: Reset},
		"probability over one":       {Kind: Reset, Rule: fault.Rule{Probability: 1.5}},
		"probability NaN":            {Kind: Reset, Rule: fault.Rule{Probability: math.NaN()}},
		"a negative count":           {Kind: Reset, Rule: fault.Rule{Probability: 1, Count: -1}},
		"a negative window start":    {Kind: Reset, Rule: fault.Rule{Probability: 1, After: -time.Second}},
		"a negative window length":   {Kind: Reset, Rule: fault.Rule{Probability: 1, For: -time.Second}},
		"a lower-case method":        {Kind: Reset, Rule: fault.Rule{Probability: 1}, Method: "get"},
		"a relative path":            {Kind: Reset, Rule: fault.Rule{Probability: 1}, Path: "redfish/v1"},
		"a bad pattern":              {Kind: Reset, Rule: fault.Rule{Probability: 1}, Path: "/redfish/["},
		"a control byte in the path": {Kind: Reset, Rule: fault.Rule{Probability: 1}, Path: "/a\x00b"},
		"a path over the bound": {Kind: Reset, Rule: fault.Rule{Probability: 1}, Path: "/" + strings.Repeat("a",
			maxPattern)},
		"latency with no delay":   {Kind: Latency, Rule: fault.Rule{Probability: 1}},
		"latency over the bound":  {Kind: Latency, Rule: fault.Rule{Probability: 1}, Delay: fault.MaxDelay + 1},
		"a delay on another kind": {Kind: Reset, Rule: fault.Rule{Probability: 1}, Delay: time.Second},
		"a status under 200":      {Kind: Status, Rule: fault.Rule{Probability: 1}, Code: 101, Body: ErrorBody},
		"a status over 599":       {Kind: Status, Rule: fault.Rule{Probability: 1}, Code: 600, Body: ErrorBody},
		"a status with no form":   {Kind: Status, Rule: fault.Rule{Probability: 1}, Code: 503},
		"an unknown form":         {Kind: Status, Rule: fault.Rule{Probability: 1}, Code: 503, Body: "html"},
		"a bad Retry-After": {Kind: Status, Rule: fault.Rule{Probability: 1}, Code: 503, RetryAfter: "soon",
			Body: ErrorBody},
		"a negative Retry-After": {Kind: Status, Rule: fault.Rule{Probability: 1}, Code: 503, RetryAfter: "-5",
			Body: ErrorBody},
		"a given body with no form": {Kind: Status, Rule: fault.Rule{Probability: 1}, Code: 503, Body: ErrorBody,
			Given: []byte("x")},
		"a given form with no body": {Kind: Status, Rule: fault.Rule{Probability: 1}, Code: 503, Body: GivenBody},
		"a given body over the bound": {Kind: Status, Rule: fault.Rule{Probability: 1}, Code: 503, Body: GivenBody,
			Given: make([]byte, maxGiven+1)},
		"a code on another kind":    {Kind: Reset, Rule: fault.Rule{Probability: 1}, Code: 503},
		"a 204 with the error form": {Kind: Status, Rule: fault.Rule{Probability: 1}, Code: 204, Body: ErrorBody},
		"a 205 with a given body": {Kind: Status, Rule: fault.Rule{Probability: 1}, Code: 205, Body: GivenBody,
			Given: []byte("x")},
		"a 304 with the error form":    {Kind: Status, Rule: fault.Rule{Probability: 1}, Code: 304, Body: ErrorBody},
		"a negative truncation":        {Kind: Truncate, Rule: fault.Rule{Probability: 1}, Bytes: -1},
		"a truncation over the bound":  {Kind: Truncate, Rule: fault.Rule{Probability: 1}, Bytes: maxBytes + 1},
		"a hang below the bytes floor": {Kind: Hang, Rule: fault.Rule{Probability: 1}, Bytes: -2},
		"bytes on another kind":        {Kind: Reset, Rule: fault.Rule{Probability: 1}, Bytes: 3},
	}
	t.Run("adding", func(t *testing.T) {
		for name, f := range valid {
			if _, err := tableOn(t, "s").Add(f); err != nil {
				t.Errorf("%s: refused: %v", name, err)
			}
		}
		for name, f := range invalid {
			fs := tableOn(t, "s")
			if _, err := fs.Add(f); err == nil || len(fs.List()) != 0 {
				t.Errorf("%s: added (%v, %d listed), want refused", name, err, len(fs.List()))
			}
		}
		t.Run("the table holds at most its bound", func(t *testing.T) {
			fs := tableOn(t, "s")
			for i := range fault.MaxFaults {
				if _, err := fs.Add(valid["reset"]); err != nil {
					t.Fatalf("fault %d refused: %v", i+1, err)
				}
			}
			if _, err := fs.Add(valid["reset"]); err == nil || len(fs.List()) != fault.MaxFaults {
				t.Errorf("one past the bound: %v with %d listed, want refused at %d", err, len(fs.List()), fault.MaxFaults)
			}
		})
		t.Run("a listed fault is a copy, and is listed as added", func(t *testing.T) {
			fs := tableOn(t, "s")
			given := valid["status, given"]
			l, err := fs.Add(given)
			if err != nil {
				t.Fatal(err)
			}
			given.Given[0] = 'x'
			l.Fault.(Fault).Given[0] = 'y'
			if got := fs.List(); len(got) != 1 || string(got[0].Fault.(Fault).Given) != "{}" || got[0].ID != l.ID {
				t.Errorf("listed %+v, want the fault as added, untouched by its caller", got)
			}
		})
	})
}

var staleSeeds = []string{`"0a1b2c3d"`, `W/"Ab12"`, `"1"`, `""`, `W/""`, `abc`, `"x-y_z"`, `"ABCDEF"`, `"9"`, `"z"`, `"-"`}

func FuzzStale(f *testing.F) {
	for _, s := range staleSeeds {
		f.Add(s)
	}
	fs, err := fault.New(clock.NewDriven(epoch), []byte("fuzz"))
	if err != nil {
		f.Fatal(err)
	}
	f.Fuzz(func(t *testing.T, tag string) {
		got := stale(fs.Seed(), tag)
		if got == tag || stale(fs.Seed(), tag) != got {
			t.Fatalf("stale(%q) = %q, want another tag, the same each time", tag, got)
		}
		opaque, weak := strings.CutPrefix(tag, "W/")
		entity := len(opaque) >= 2 && opaque[0] == '"' && strings.IndexByte(opaque[1:], '"') == len(opaque)-2
		if !entity {
			if len(got) != 18 || got[0] != '"' || got[17] != '"' {
				t.Fatalf("stale(%q) = %q, want what is no entity tag made a quoted one", tag, got)
			}
			return
		}
		if strings.HasPrefix(got, "W/") != weak || len(got) != len(tag) && len(got) != len(tag)+1 {
			t.Fatalf("stale(%q) = %q, want its weakness and length kept, one more where nothing could change", tag, got)
		}
	})
}
