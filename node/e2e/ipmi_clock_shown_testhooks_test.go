// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/node/nodetest"
)

// What only times things is none of the clock's: no session ends, no boot does, and what the simulator tells of itself is as the
// node has it.
func TestClockMeasuresNothing(t *testing.T) {
	t.Parallel()
	for name, by := range map[string]time.Duration{"ahead": 100000 * time.Hour, "behind": -100000 * time.Hour} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, l := clocked(t)
			none := *r
			none.Account.UserName = ""
			login := none.Fetch(t, "POST", sessionsAt,
				`{"UserName":"`+replayAccount.UserName+`","Password":"`+replayAccount.Password+`"}`)
			token, _ := wire.Get(login.Headers, "X-Auth-Token")
			s := l.Operates()
			l.SetsTime("the clock", s, 0, nowOf(t, r.n).Add(by))
			if got := tokenStatus(t, r.n, token); got != 200 {
				t.Errorf("a read in the session of before = %d", got)
			}
			l.Time(s)
			var log []controller.LogEntry
			testkit.Must(t, json.Unmarshal([]byte(nodetest.AdminRead(t, r.n, "/admin/v1/requests")), &log))
			if n := len(log); n == 0 || !log[n-1].At.Equal(epoch) {
				t.Errorf("the requests are %+v, want the last at %v", log, epoch)
			}
			adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`)
			advanced(t, r.n, r.bootTime(t)-time.Second)
			if !r.n.Sim().Down() {
				t.Error("a second before its boot ends the controller is up")
			}
			wantDate(t, "its not-ready answer", r.Fetch(t, "PATCH", theManager, `{"ServiceIdentification":"a"}`),
				nowOf(t, r.n).Add(by))
			advanced(t, r.n, time.Second)
			if r.n.Sim().Down() {
				t.Error("its boot ended, the controller is down")
			}
		})
	}
}

// An answer tells one time, whoever sets the clock as it is made.
func TestClockOneReading(t *testing.T) {
	t.Parallel()
	r, _ := clocked(t)
	table := r.n.Sim().IPMITable(t.Context(), func() error { return nil })
	stop, done := make(chan struct{}), make(chan error, 1)
	go func() {
		for n := 0; ; n++ {
			select {
			case <-stop:
				done <- nil
				return
			default:
				if err := table.SetClock(epoch.Add(time.Duration(n%2) * time.Hour)); err != nil {
					done <- err
					return
				}
			}
		}
	}()
	defer func() {
		close(stop)
		testkit.Must(t, <-done)
	}()
	for range 300 {
		got := r.Fetch(t, "GET", theManager)
		var body struct{ DateTime time.Time }
		testkit.Must(t, json.Unmarshal(got.Body, &body))
		if date, _ := wire.Get(got.Headers, "Date"); date != body.DateTime.UTC().Format(http.TimeFormat) {
			t.Fatalf("an answer of %s tells %v", date, body.DateTime)
		}
	}
}
