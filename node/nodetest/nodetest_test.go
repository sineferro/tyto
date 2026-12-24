// SPDX-License-Identifier: BSD-3-Clause

package nodetest_test

import (
	"fmt"
	"net"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/node/nodetest"
)

// stopped is a test that notes a fatal failure and stops there, as a test does, without failing the test it wraps.
type stopped struct {
	testing.TB
	fatal bool
}

func (s *stopped) Fatal(...any)          { s.fatal = true; runtime.Goexit() }
func (s *stopped) Fatalf(string, ...any) { s.fatal = true; runtime.Goexit() }

func TestStatusAt(t *testing.T) {
	for _, c := range []struct {
		status string
		fails  bool
	}{
		{`{"runValidity":{"source":[]}}`, false},
		{`{"run-validity":{"source":[]}}`, true},
		{`{}`, true},
	} {
		srv := testkit.Unstarted(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(c.status))
		}))
		srv.Start()
		got := &stopped{TB: t}
		var block map[string]string
		done := make(chan struct{})
		go func() {
			defer close(done)
			for k, v := range nodetest.StatusBlock(got, nodetest.TCPAdmin(strings.TrimPrefix(srv.URL, "http://"))) {
				block = map[string]string{k: string(v)}
			}
		}()
		nodetest.Within(t, done)
		srv.Close()
		if got.fatal != c.fails || !c.fails && block["source"] != "[]" {
			t.Errorf("StatusBlock of %s: failed %v with %v, want failed %v", c.status, got.fatal, block, c.fails)
		}
	}
}

// joining is a test that tells on erred when it is failed and goes on, and stops where it is failed fatally, without
// failing the test it wraps.
type joining struct {
	testing.TB
	erred chan struct{}
	fatal bool
}

func (j *joining) Error(...any) { close(j.erred) }
func (j *joining) FailNow()     { j.fatal = true; runtime.Goexit() }
func (j *joining) Fatal(...any) { j.FailNow() }

func TestJoined(t *testing.T) {
	t.Run("goroutines still running at the failsafe are reported, then joined before the test stops", func(t *testing.T) {
		defer nodetest.SetJoinFailsafe(time.Millisecond)()
		var wg sync.WaitGroup
		var finished atomic.Bool
		release := make(chan struct{})
		wg.Go(func() {
			<-release
			finished.Store(true)
		})
		got := &joining{TB: t, erred: make(chan struct{})}
		var early bool
		done := make(chan struct{})
		go func() {
			defer close(done)
			defer func() { early = !finished.Load() }()
			nodetest.Joined(got, &wg)
		}()
		nodetest.Within(t, got.erred)
		close(release)
		nodetest.Within(t, done)
		if early || !got.fatal {
			t.Errorf("Joined left before its goroutines were done: %v, and stopped the test: %v; want neither, and so",
				early, got.fatal)
		}
	})
}

// noting is a test that keeps what it is told, and stops where it is failed fatally, without failing the test it wraps.
type noting struct {
	testing.TB
	logged        strings.Builder
	erred, failed bool
}

func (n *noting) Log(a ...any)          { fmt.Fprint(&n.logged, a...) }
func (n *noting) Errorf(string, ...any) { n.erred = true }
func (n *noting) Fatal(...any)          { n.failed = true; runtime.Goexit() }

// adminAt is a node of which only the operator listener's address is asked.
type adminAt struct {
	nodetest.Served
	at string
}

func (a adminAt) AdminAddr() net.Addr { return nodetest.TCPAdmin(a.at).AdminAddr() }

func stuckReceiving(release <-chan struct{}) { <-release }

func TestFailsafeStacks(t *testing.T) {
	const frame = "nodetest_test.stuckReceiving("
	release, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		stuckReceiving(release)
	}()
	t.Cleanup(func() {
		close(release)
		<-done
	})
	if !nodetest.Waiting(t, done, "chan receive", frame) {
		t.Fatal("the goroutine to be found in the stacks does not wait")
	}
	run := func(f func(*noting)) *noting {
		got, ended := &noting{TB: t}, make(chan struct{})
		go func() {
			defer close(ended)
			f(got)
		}()
		nodetest.Within(t, ended)
		return got
	}

	t.Run("a wait that runs out logs every goroutine before it fails", func(t *testing.T) {
		got := run(func(n *noting) { nodetest.WithinFor(n, make(chan int), time.Millisecond) })
		if !got.failed || !strings.Contains(got.logged.String(), frame) {
			t.Errorf("failed %v having logged %q, want failed with the stack of %s", got.failed, got.logged.String(), frame)
		}
	})
	t.Run("a wait that is answered logs nothing", func(t *testing.T) {
		ready := make(chan int, 1)
		ready <- 1
		got := run(func(n *noting) { nodetest.WithinFor(n, ready, nodetest.Failsafe) })
		if got.failed || got.logged.Len() != 0 {
			t.Errorf("failed %v having logged %q, want neither", got.failed, got.logged.String())
		}
	})
	t.Run("an operator request that runs out of time logs every goroutine", func(t *testing.T) {
		unanswered := make(chan struct{})
		srv := testkit.Unstarted(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-unanswered }))
		srv.Start()
		defer srv.Close()
		defer close(unanswered)
		n := adminAt{at: strings.TrimPrefix(srv.URL, "http://")}
		got := run(func(r *noting) { nodetest.AdminSendFor(r, n, "POST", "/", "", time.Millisecond) })
		if !got.erred || !strings.Contains(got.logged.String(), frame) {
			t.Errorf("erred %v having logged %q, want erred with the stack of %s", got.erred, got.logged.String(), frame)
		}
	})
	t.Run("an operator request refused its connection logs nothing", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		testkit.Must(t, err)
		testkit.Must(t, ln.Close())
		n := adminAt{at: ln.Addr().String()}
		got := run(func(r *noting) { nodetest.AdminSendFor(r, n, "POST", "/", "", nodetest.Failsafe) })
		if !got.erred || got.logged.Len() != 0 {
			t.Errorf("erred %v having logged %q, want erred alone", got.erred, got.logged.String())
		}
	})
}
