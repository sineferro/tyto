// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/machine"
)

// A destination whose events wait past the bound misses the next, and a stream whose client has not read what it was
// sent ends; neither holds up the send.
func TestSendBounds(t *testing.T) {
	g := &grown{EventLog: EventLog{Entries: "/e", Model: platform.LogModel{Entries: map[string]platform.LogEntry{
		"e": {EntryType: "Event", Severity: "OK", Message: "m"}}}}}
	sub := &subscription{id: 1, queue: make(chan []byte, maxQueued)}
	slow, kept := &stream{feed: make(chan []byte, maxQueued)}, &stream{feed: make(chan []byte, maxQueued+1)}
	snd := &sender{nextID: 1, subs: []*subscription{sub}, streams: []*stream{slow, kept}}
	sent := make(chan struct{})
	go func() {
		defer close(sent)
		for i := range maxQueued + 1 {
			snd.send(g, AppendedEntry{ID: i + 1, Entry: "e", At: time.Unix(0, 0)})
		}
	}()
	select {
	case <-sent:
	case <-time.After(10 * time.Second):
		t.Fatal("a send waited on a destination or a stream that reads nothing")
	}
	if len(sub.queue) != maxQueued {
		t.Errorf("the destination holds %d events waiting, want the %d of the bound", len(sub.queue), maxQueued)
	}
	read := 0
drain:
	for {
		select {
		case _, open := <-slow.feed:
			if !open {
				break drain
			}
			read++
		default:
			t.Fatalf("the slow stream gave %d events and was not ended", read)
		}
	}
	if read != maxQueued || len(snd.streams) != 1 || snd.streams[0] != kept || len(kept.feed) != maxQueued+1 {
		t.Errorf("the slow stream gave %d events and %d streams are left, want it ended after %d and the other kept",
			read, len(snd.streams), maxQueued)
	}
	for id := 1; id <= 2; id++ {
		if line := string(<-kept.feed); !strings.HasPrefix(line, fmt.Sprintf("id: %d\ndata: {", id)) ||
			!strings.HasSuffix(line, "}\n\n") {
			t.Errorf("the stream was sent %q, want event %d as one id and one data line", line, id)
		}
	}
}

// waited is a driven clock that says when a timer's channel is waited on.
type waited struct {
	*clock.Driven
	waiting chan struct{}
}

func (w waited) NewTimer(d time.Duration) clock.Timer {
	return waitedTimer{w.Driven.NewTimer(d), w.waiting}
}

type waitedTimer struct {
	clock.Timer
	waiting chan struct{}
}

func (w waitedTimer) C() <-chan time.Time {
	w.waiting <- struct{}{}
	return w.Timer.C()
}

// tried is a destination that takes nothing: each request to it is put on tries, its URL and head, and answered with
// status, a body longer than the bound a push reads, and where status redirects, a place it moves to.
type tried struct {
	tries  chan *http.Request
	status int
	read   atomic.Int64 // the bytes of the answers read
}

func (d *tried) RoundTrip(req *http.Request) (*http.Response, error) {
	d.tries <- req
	h := http.Header{"Location": {"http://example.invalid/moved"}}
	body := io.NopCloser(io.TeeReader(io.LimitReader(zeros{}, 1<<20), counter{&d.read}))
	return &http.Response{StatusCode: d.status, Header: h, Body: body, Request: req}, nil
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) { clear(p); return len(p), nil }

type counter struct{ n *atomic.Int64 }

func (c counter) Write(p []byte) (int, error) { c.n.Add(int64(len(p))); return len(p), nil }

// A push that its destination does not take is tried again only once the interval has passed, at the destination
// subscribed and no other, as JSON from the event service, the answer read no further than its bound; a redirect is no
// taking, and is not followed.
func TestPush(t *testing.T) {
	for _, status := range []int{http.StatusInternalServerError, http.StatusFound} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			clk := waited{clock.NewDriven(time.Unix(0, 0)), make(chan struct{})}
			dest := &tried{tries: make(chan *http.Request), status: status}
			snd := &sender{svc: &Events{Retries: 1, Interval: time.Minute, EventService: platform.EventService{
				Timeout: time.Second}}, clk: clk}
			snd.client = pushClient()
			snd.client.Transport = dest
			sub := &subscription{destination: "http://example.invalid/d", queue: make(chan []byte, 2)}
			sub.queue <- []byte(`{"a":1}`)
			sub.queue <- []byte(`{"b":2}`)
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			go snd.push(ctx, sub, done)
			defer func() { cancel(); <-done }()
			req := <-dest.tries
			if req.URL.String() != sub.destination || req.Method != http.MethodPost ||
				req.Header.Get("Content-Type") != "application/json" || req.Header.Get("User-Agent") != userAgent {
				t.Errorf("the push was %s %s with %v, want a POST of JSON to the destination as the service", req.Method,
					req.URL, req.Header)
			}
			select {
			case <-clk.waiting:
			case req := <-dest.tries:
				t.Fatalf("the push was tried again at %s before the interval passed", req.URL)
			}
			clk.Advance(time.Minute)
			if req := <-dest.tries; req.URL.String() != sub.destination {
				t.Errorf("the second try went to %s, want the destination", req.URL)
			}
			if b, _ := io.ReadAll((<-dest.tries).Body); string(b) != `{"b":2}` {
				t.Errorf("after the last try of the first event the push sent %s, want the next", b)
			}
			<-clk.waiting
			if n := dest.read.Load(); n > 3*maxPushAnswer {
				t.Errorf("the pushes read %d bytes of their answers, want at most %d each", n, maxPushAnswer)
			}
		})
	}
}

// stalling is a destination that answers 200 and never ends its body: reading is closed once the push reads it.
type stalling struct{ reading chan struct{} }

func (d stalling) RoundTrip(req *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusOK, Request: req, Body: stalled{req.Context(), d.reading}}, nil
}

type stalled struct {
	ctx     context.Context //nolint:containedctx // a body ends with its request
	reading chan struct{}
}

func (b stalled) Read([]byte) (int, error) {
	close(b.reading)
	<-b.ctx.Done()
	return 0, b.ctx.Err()
}

func (stalled) Close() error { return nil }

// A 2xx whose body never ends is no taking once the timeout passes, and is one where the push ends first.
func TestPushStalledAnswer(t *testing.T) {
	for _, c := range []struct {
		name  string
		end   func(clk *clock.Driven, cancel func())
		taken bool
	}{
		{"the timeout passes", func(clk *clock.Driven, _ func()) { clk.Advance(time.Second) }, false},
		{"the push ends", func(_ *clock.Driven, cancel func()) { cancel() }, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			clk, dest := clock.NewDriven(time.Unix(0, 0)), stalling{make(chan struct{})}
			snd := &sender{svc: &Events{EventService: platform.EventService{Timeout: time.Second}}, clk: clk,
				client: &http.Client{Transport: dest}}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			took := make(chan bool, 1)
			go func() { took <- snd.post(ctx, "http://example.invalid/d", []byte(`{}`)) }()
			<-dest.reading
			c.end(clk, cancel)
			if got := <-took; got != c.taken {
				t.Errorf("the push was taken = %v, want %v", got, c.taken)
			}
		})
	}
}

// silent is a destination that takes a push and never answers it.
type silent struct{}

func (silent) RoundTrip(r *http.Request) (*http.Response, error) {
	<-r.Context().Done()
	return nil, r.Context().Err()
}

// A push to a destination that never answers ends on wall time, as a socket guard does, while the node clock stands still.
func TestPushWallBound(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		snd := &sender{svc: &Events{EventService: platform.EventService{Timeout: time.Second}},
			clk: clock.NewDriven(time.Unix(0, 0)), client: pushClient()}
		snd.client.Transport = silent{}
		start := time.Now()
		if snd.post(t.Context(), "http://example.invalid/d", []byte(`{}`)) {
			t.Error("a push never answered was taken")
		}
		if waited := time.Since(start); waited != pushWall {
			t.Errorf("the push ended after %v of wall time, want %v", waited, pushWall)
		}
	})
}

// A GET of a path that is not the event service's is left to the controller without its logs being looked at.
func TestEventReadLooksAtItsOwnPathsAlone(t *testing.T) {
	looked := &lookedAt{history: history{whole: true}}
	s := &Sim{src: collections{}, book: &logbook{m: looked, clk: clock.NewDriven(time.Unix(0, 0)),
		sent: &sender{svc: &Events{Subscriptions: "/subscriptions", Stream: "/stream"}}}}
	for path, want := range map[string]int{"/elsewhere": 0, "*": 0, "/subscriptions//": 0, "/subscriptions/9/more": 0,
		"/subscriptions/9": 1} {
		looked.events = 0
		s.eventRead(&Request{Method: "GET", Path: path}, Live(seqAt(0)))
		if looked.events != want {
			t.Errorf("%s: the logs looked %d times, want %d", path, looked.events, want)
		}
	}
}

type lookedAt struct {
	history
	events int
}

func (c *lookedAt) Events(after uint64) ([]machine.Batch, <-chan struct{}, bool) {
	c.events++
	return c.history.Events(after)
}
