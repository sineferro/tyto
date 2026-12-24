// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"bufio"
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/platform"
	"github.com/sineferro/tyto/testing/testkit"
	"github.com/sineferro/tyto/view/https"
	surf "github.com/sineferro/tyto/view/life"
)

// longPart is one part of an answer that long makes.
const longPart = 1 << 20

// long is a life's controller whose every answer goes on for parts more parts.
type long struct {
	hooked
	parts int
}

func (l long) Do(ctx context.Context, r *controller.Request) controller.Answer {
	a := l.hooked.Do(ctx, r)
	part := make([]byte, longPart)
	for range l.parts {
		a.Parts = append(a.Parts, part)
	}
	return a
}

// atDoor is the controller of the life n is in, behind its door.
func atDoor(n *Node) hooked {
	n.mu.Lock()
	defer n.mu.Unlock()
	l := n.life
	return hooked{l.ctl, n.index, l.door, n.current, l.surface, l.loads, n.clk}
}

// servingLong serves the life n is in on a listener of its own under guard, its answers parts longer.
func servingLong(t *testing.T, n *Node, guard time.Duration, parts int) (addr string) {
	t.Helper()
	ln, err := net.Listen("tcp", testkit.Loopback())
	testkit.Must(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- https.Serve(ctx, ln, n.cert, long{atDoor(n), parts}, https.Limits{Guard: guard}, func() {})
	}()
	t.Cleanup(func() {
		cancel()
		testkit.Must(t, nodetest.Within(t, done))
	})
	return ln.Addr().String()
}

// readLong sends a read to addr, whose answer the test reads from what it gives.
func readLong(t *testing.T, addr string) *bufio.Reader {
	t.Helper()
	c, err := tls.Dial("tcp", addr, &tls.Config{InsecureSkipVerify: true})
	testkit.Must(t, err)
	t.Cleanup(func() { c.Close() })
	_, err = io.WriteString(c, "GET /redfish/v1/ HTTP/1.1\r\nHost: x\r\n\r\n")
	testkit.Must(t, err)
	return bufio.NewReader(c)
}

// longAnswer reads the head of the answer on br.
func longAnswer(t *testing.T, br *bufio.Reader) *http.Response {
	t.Helper()
	resp, err := http.ReadResponse(br, nil)
	testkit.Must(t, err)
	if resp.StatusCode != http.StatusOK || resp.ContentLength < longPart {
		t.Fatalf("the read = %d of %d bytes, want a long 200", resp.StatusCode, resp.ContentLength)
	}
	return resp
}

// A client that takes part after part, each within the guard, of an answer far longer than one guard can carry stands
// for one that reads a shorter answer slowly.
func TestSlowReaders(t *testing.T) {
	const (
		guard   = time.Second
		endless = 1 << 17
		whole   = 32 // past what the sockets' buffers hold
	)
	for name, act := range map[string]func(t *testing.T, n *Node) func() error{
		"a level": func(_ *testing.T, n *Node) func() error { return func() error { return n.level("b2") } },
		"a restore": func(t *testing.T, n *Node) func() error {
			snap := adminWant(t, n, 200, "GET", "/admin/v1/snapshot", "")
			return func() error { return n.restore([]byte(snap)) }
		},
	} {
		// begun starts the act, and returns once it waits for the requests under way.
		begun := func(t *testing.T, act func() error, s stops) <-chan error {
			acted := make(chan error, 1)
			go func() { acted <- act() }()
			s.draining(t)
			s.let["drain"]()
			return acted
		}
		t.Run(name+" cuts a client that has not read its answer within one guard", func(t *testing.T) {
			r := modelServed(t, levelsRig(t))
			act := act(t, r.n)
			s := stopping(t, "drain")
			resp := longAnswer(t, readLong(t, servingLong(t, r.n, guard, endless)))
			read := make(chan int64, 1)
			go func() {
				n, _ := io.Copy(io.Discard, resp.Body)
				read <- n
			}()
			testkit.Must(t, nodetest.Within(t, begun(t, act, s)))
			if got := nodetest.Within(t, read); got >= resp.ContentLength {
				t.Errorf("the client read all %d bytes, want it cut", got)
			}
		})
		t.Run(name+" leaves a client that reads its answer in time every byte", func(t *testing.T) {
			r := modelServed(t, levelsRig(t))
			act := act(t, r.n)
			s := stopping(t, "drain")
			resp := longAnswer(t, readLong(t, servingLong(t, r.n, 0, whole)))
			acted := begun(t, act, s)
			if got, err := io.Copy(io.Discard, resp.Body); err != nil || got != resp.ContentLength {
				t.Errorf("the client read %d bytes, %v; want all %d", got, err, resp.ContentLength)
			}
			testkit.Must(t, nodetest.Within(t, acted))
		})
		t.Run(name+" waits for an answer still being made, and gives it a guard once it is", func(t *testing.T) {
			r := modelServed(t, levelsRig(t))
			act := act(t, r.n)
			addr := servingLong(t, r.n, guard, 1) // short, so that a loaded machine sends it well within the guard
			s := stopping(t, "redfish", "drain")
			br := readLong(t, addr)
			nodetest.Within(t, s.at["redfish"])
			acted := begun(t, act, s)
			// A guard that began after the wait did has passed once the listener cuts a silent client.
			silent, err := net.Dial("tcp", addr)
			testkit.Must(t, err)
			defer silent.Close()
			_, _ = io.Copy(io.Discard, silent)
			s.let["redfish"]()
			resp := longAnswer(t, br)
			if got, err := io.Copy(io.Discard, resp.Body); err != nil || got != resp.ContentLength {
				t.Errorf("the client read %d bytes, %v; want all %d", got, err, resp.ContentLength)
			}
			testkit.Must(t, nodetest.Within(t, acted))
		})
		t.Run(name+" cuts a client whose answer was made while it waited", func(t *testing.T) {
			r := modelServed(t, levelsRig(t))
			act := act(t, r.n)
			addr := servingLong(t, r.n, guard, endless)
			s := stopping(t, "redfish", "drain")
			br := readLong(t, addr)
			nodetest.Within(t, s.at["redfish"])
			acted := begun(t, act, s)
			s.let["redfish"]()
			resp := longAnswer(t, br)
			go func() { _, _ = io.Copy(io.Discard, resp.Body) }()
			testkit.Must(t, nodetest.Within(t, acted))
		})
	}
}

func TestDoorHurries(t *testing.T) {
	r := modelServed(t, levelsRig(t))
	h := atDoor(r.n)
	h.surface = surf.New(r.n.clk, platform.Surface{}, nil, nil)
	read := func() *controller.Request { return &controller.Request{Method: "GET", Path: "/redfish/v1/"} }
	for name, answer := range map[string]func() controller.Answer{
		"an answer":               func() controller.Answer { return h.Do(t.Context(), read()) },
		"a fault's answer":        func() controller.Answer { return h.Failure("/redfish/v1/", 500) },
		"a load ladder's refusal": func() controller.Answer { return h.refuse(t.Context(), read(), &platform.LadderStep{}) },
	} {
		t.Run(name+" being written as the door closes is hurried, and one that has left is not", func(t *testing.T) {
			left, a := answer(), answer()
			left.Waited(func() { t.Error("an answer that had left was hurried") })
			left.Done()
			hurried, closed := make(chan struct{}), make(chan func(bool), 1)
			a.Waited(func() { close(hurried) })
			go func() { closed <- h.door.close(func() {}) }()
			nodetest.Within(t, hurried)
			select {
			case <-closed:
				t.Error("the door closed with an answer still being written")
			default:
			}
			a.Done()
			nodetest.Within(t, closed)(false)
		})
	}
}
