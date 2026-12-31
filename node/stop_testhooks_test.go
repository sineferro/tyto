// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"runtime"
	"sync"
	"syscall"
	"testing"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/node/nodetest"
)

// stacked waits until as many goroutines as wanted have text in their stacks. There is no event for a call that waits.
func stacked(t *testing.T, text string, want int) {
	t.Helper()
	seen := make(chan struct{})
	go func() {
		defer close(seen)
		for t.Context().Err() == nil {
			b := make([]byte, 4<<20)
			n := 0
			for one := range bytes.SplitSeq(b[:runtime.Stack(b, true)], []byte("\n\n")) {
				if bytes.Contains(one, []byte(text)) {
					n++
				}
			}
			if n >= want {
				return
			}
			runtime.Gosched()
		}
	}()
	nodetest.Within(t, seen)
}

// A stop ends although calls wait for a move, and that one for a request of the BMC's which only the node's clock ends, while
// the clock stands still, or, since a scheduled move ends such a wait, for one that takes until the stop. Each call has an end
// before Serve returns.
func TestAStopWhileCallsWait(t *testing.T) {
	type call struct {
		path, body string
		more       int // the bytes of the body that never come
	}
	level := call{path: "level", body: `{"bundle":"b2"}`}
	for name, c := range map[string]struct {
		before []call // each answered before the next
		moves  call
		wait   []call // while the move waits
		held   bool   // the request takes until the stop
	}{
		"restores, the second for the body of the first": {moves: level,
			wait: []call{{"restore", "{", 999}, {"restore", "{", 999}}},
		"a second level": {moves: level, wait: []call{level}},
		"a level that an entry of the schedule makes at once": {
			moves: call{path: "schedule/add", body: `{"after":"0s","act":"level","body":{"bundle":"b2"}}`}, held: true},
		"a level that an advance brings due": {
			before: []call{{path: "schedule/add", body: `{"after":"1m","act":"level","body":{"bundle":"b2"}}`}},
			moves:  call{path: "clock/advance", body: `{"by":"2m"}`}, wait: []call{level}, held: true},
	} {
		t.Run(name, func(t *testing.T) {
			// Every query is answered an hour later on the node's clock.
			const errs = "  errors:\n    notFound: {value: page"
			slow := machines.Replace("families/levels.yaml", errs,
				"  queries: {all: {value: {status: 400}, from: manual}, allAfter: {value: 1h, from: manual}}\n"+errs)
			n, err := levelRig(t, "levels", slow).New(t, clock.NewDriven(epoch))
			testkit.Must(t, err)
			drains := make(chan struct{})
			drain := sync.OnceFunc(func() { close(drains) })
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			asked := make(chan struct{}, 1)
			faulting(t, func(_ int, unit string) {
				switch {
				case unit == "drain":
					drain()
				case unit == "redfish" && c.held:
					asked <- struct{}{}
					<-ctx.Done()
				}
			})
			served := make(chan error, 1)
			go func() { served <- n.Serve(ctx) }()

			var calls []net.Conn
			post := func(c call) net.Conn {
				t.Helper()
				at := n.AdminAddr()
				conn, err := net.Dial(at.Network(), at.String())
				testkit.Must(t, err)
				t.Cleanup(func() { conn.Close() })
				_, err = fmt.Fprintf(conn, "POST /admin/v1/%s HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer %s\r\n"+
					"Content-Length: %d\r\n\r\n%s", c.path, nodetest.AdminSecret, len(c.body)+c.more, c.body)
				testkit.Must(t, err)
				return conn
			}
			for _, c := range c.before {
				resp, err := http.ReadResponse(bufio.NewReader(post(c)), nil)
				if err != nil || resp.StatusCode/100 != 2 {
					t.Fatalf("%s is answered %v, %v", c.path, resp, err)
				}
			}
			get, err := http.NewRequest(http.MethodGet, "https://"+n.RedfishAddr().String()+"/redfish/v1/Systems?a=b", nil)
			testkit.Must(t, err)
			get.SetBasicAuth(replayAccount.UserName, replayAccount.Password)
			go func() {
				client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
				if resp, err := client.Do(get); err == nil {
					resp.Body.Close()
				}
			}()
			if c.held {
				nodetest.Within(t, asked)
			} else {
				stacked(t, ".unreadQuery(", 1)
			}
			calls = append(calls, post(c.moves))
			nodetest.Within(t, drains)
			for _, c := range c.wait {
				calls = append(calls, post(c))
			}
			stacked(t, "operator.gate.func", len(calls))

			cancel()
			testkit.Must(t, nodetest.Within(t, served))
			for _, c := range calls {
				if _, err := io.ReadAll(c); err != nil && !errors.Is(err, syscall.ECONNRESET) {
					t.Errorf("a call that waited: %v", err)
				}
			}
			stacks := make([]byte, 4<<20)
			if stacks = stacks[:runtime.Stack(stacks, true)]; bytes.Contains(stacks, []byte("operator.gate.func")) {
				t.Errorf("a call runs after the node was served:\n%s", stacks)
			}
		})
	}
}
