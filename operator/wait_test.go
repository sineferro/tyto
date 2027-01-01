// SPDX-License-Identifier: BSD-3-Clause

package operator_test

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock/clocktest"
	"github.com/sineferro/libhootl/net/httpserver"

	"github.com/sineferro/tyto/nodeapi/bodies"
	"github.com/sineferro/tyto/operator"
)

// held is a backend whose changes and stirs a test moves.
type held struct {
	mu                 sync.Mutex
	now                bodies.MachineChanges
	changed, otherwise chan struct{}
	reads              chan struct{} // has one for each read of the changes
	clk                *clocktest.ByHand
}

func newHeld() *held {
	return &held{now: bodies.MachineChanges{Seq: 7, Whole: true, Changes: []bodies.MachineChange{}},
		changed: make(chan struct{}), otherwise: make(chan struct{}), reads: make(chan struct{}, 16),
		clk: clocktest.NewByHand(noon)}
}

func (h *held) backend() operator.Backend {
	return operator.Backend{Real: h.clk,
		Changes: func(uint64) bodies.MachineChanges {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.reads <- struct{}{}
			return h.now
		},
		Stirs: func() (<-chan struct{}, <-chan struct{}) {
			h.mu.Lock()
			defer h.mu.Unlock()
			return h.changed, h.otherwise
		}}
}

// becomes has the changes answer as set leaves them, and then says that there are changes.
func (h *held) becomes(set func(*bodies.MachineChanges)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	set(&h.now)
	close(h.changed)
	h.changed = make(chan struct{})
}

const usual = `{"now":"0001-01-01T00:00:00Z","life":0,"seq":7,"structureDigest":"","presentationDigest":"",` +
	`"whole":true,"more":false,"seed":"","mark":"","changes":[],"runValidity":{}}` + "\n"

// asks gives what the call of query is answered, once it is.
func asks(ctx context.Context, handler http.Handler, query string) <-chan *httptest.ResponseRecorder {
	out := make(chan *httptest.ResponseRecorder, 1)
	r := httptest.NewRequestWithContext(ctx, http.MethodGet, "/admin/v1/machine/changes?"+query, nil)
	r.Header.Set("Authorization", "Bearer "+secret)
	go func() { out <- serve(handler, r) }()
	return out
}

func answered(t *testing.T, got <-chan *httptest.ResponseRecorder, want string) {
	t.Helper()
	if w := <-got; w.Code != 200 || w.Body.String() != want {
		t.Errorf("the answer is %d %s, want 200 %s", w.Code, w.Body, want)
	}
}

func TestChangesWait(t *testing.T) {
	t.Parallel()
	// waiting is a call that the handler holds: it has read once and armed its wait.
	waiting := func(t *testing.T, ctx context.Context) (*held, <-chan *httptest.ResponseRecorder) {
		t.Helper()
		h := newHeld()
		got := asks(ctx, handler(secret, h.backend()), "after=7&wait=1m")
		h.clk.AwaitArms(t, time.Minute, 1)
		<-h.reads
		return h, got
	}
	t.Run("a change ends it, and what tells of none does not", func(t *testing.T) {
		h, got := waiting(t, t.Context())
		h.becomes(func(c *bodies.MachineChanges) { c.Seq = 8 })
		<-h.reads
		h.becomes(func(c *bodies.MachineChanges) {
			c.Seq, c.Changes = 9, []bodies.MachineChange{{Seq: 9, At: noon, MachineValue: bodies.MachineValue{Key: "k"}}}
		})
		if w := <-got; !strings.Contains(w.Body.String(), `"changes":[{"seq":9,`) {
			t.Errorf("the answer is %d %s, want the change 9", w.Code, w.Body)
		}
	})
	t.Run("another thing to tell ends it", func(t *testing.T) {
		h, got := waiting(t, t.Context())
		h.mu.Lock()
		h.now.RunValidity.ScheduleFailed = 2
		close(h.otherwise)
		h.mu.Unlock()
		answered(t, got, strings.Replace(usual, `"runValidity":{}`, `"runValidity":{"scheduleFailed":2}`, 1))
	})
	t.Run("the time ends it, with the answer as without a wait", func(t *testing.T) {
		h, got := waiting(t, t.Context())
		h.clk.Ring(t, time.Minute)
		answered(t, got, usual)
		answered(t, asks(t.Context(), handler(secret, h.backend()), "after=7"), usual)
		answered(t, asks(t.Context(), handler(secret, h.backend()), "after=7&wait=0s"), usual)
	})
	t.Run("the caller's going ends it", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		_, got := waiting(t, ctx)
		cancel()
		answered(t, got, usual)
	})
	t.Run("what has something to tell is not held", func(t *testing.T) {
		for name, set := range map[string]func(*bodies.MachineChanges){
			"a change":  func(c *bodies.MachineChanges) { c.Changes = []bodies.MachineChange{{Seq: 8}} },
			"not whole": func(c *bodies.MachineChanges) { c.Whole = false },
			"more":      func(c *bodies.MachineChanges) { c.More = true },
		} {
			h := newHeld()
			set(&h.now)
			if w := <-asks(t.Context(), handler(secret, h.backend()), "wait=1m"); w.Code != 200 {
				t.Errorf("%s: %d", name, w.Code)
			}
		}
	})
	t.Run("another mark than the caller's is not held, and the caller's is", func(t *testing.T) {
		h := newHeld()
		h.now.Mark = "b"
		answered(t, asks(t.Context(), handler(secret, h.backend()), "after=7&wait=1m&mark=a"),
			strings.Replace(usual, `"mark":""`, `"mark":"b"`, 1))
		got := asks(t.Context(), handler(secret, h.backend()), "after=7&wait=1m&mark=b")
		h.clk.Ring(t, time.Minute)
		answered(t, got, strings.Replace(usual, `"mark":""`, `"mark":"b"`, 1))
	})
	t.Run("a wait that is none or too long is refused", func(t *testing.T) {
		h := handler(secret, newHeld().backend())
		for _, q := range []string{"wait=-1s", "wait=1m1s", "wait=10", "wait=x"} {
			refusedAs(t, q, <-asks(t.Context(), h, q), 400)
		}
	})
}

func TestChangesWaitBound(t *testing.T) {
	t.Parallel()
	h := newHeld()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	served := make(chan error, 1)
	go func() {
		served <- httpserver.Serve(ctx, l, httpserver.Config{Handler: handler(secret, h.backend()), Clients: 2, PlainText: true,
			Grace: time.Minute})
	}()
	get := func() (int, string) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet,
			"http://"+l.Addr().String()+"/admin/v1/machine/changes?after=7&wait=1m", nil)
		if err != nil {
			t.Error(err)
			return 0, ""
		}
		req.Header.Set("Authorization", "Bearer "+secret)
		resp, err := http.DefaultTransport.RoundTrip(req)
		if err != nil {
			t.Error(err)
			return 0, ""
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Error(err)
		}
		return resp.StatusCode, string(body)
	}
	first := make(chan int, 1)
	go func() {
		code, _ := get()
		first <- code
	}()
	h.clk.AwaitArms(t, time.Minute, 1)
	if code, body := get(); code != 503 || body != `{"reason":"busy"}`+"\n" {
		t.Errorf("one more than may wait is answered %d %s", code, body)
	}
	cancel() // which ends the wait of the first
	if code := <-first; code != 200 {
		t.Errorf("the one that waited is answered %d as the server stops", code)
	}
	if err := <-served; err != nil {
		t.Error(err)
	}
}
