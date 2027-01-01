// SPDX-License-Identifier: BSD-3-Clause

package nodeapi

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/clock/clocktest"
	"github.com/sineferro/libhootl/testing/await"
)

const changesAnswer = `{"now":"2026-03-04T12:00:00Z","life":0,"seq":3,"whole":true,"more":false,"seed":"s","changes":[]`

func TestClientChangesWait(t *testing.T) {
	t.Parallel()
	node := func(t *testing.T, tail string) (*Client, *string) {
		asked := new(string)
		return startNode(t, func(w http.ResponseWriter, r *http.Request) {
			*asked = requestText(r)
			io.WriteString(w, changesAnswer+tail)
		}), asked
	}
	t.Run("the wait is asked for, and what went wrong is given", func(t *testing.T) {
		c, asked := node(t, `,"mark":"m","runValidity":{"scheduleFailed":2,"failures":[{}]}}`)
		got, err := c.ChangesWait(t.Context(), 3, "a.1 &", time.Minute)
		if err != nil || got.Mark != "m" || got.Wrong[ScheduleFailed] != 2 || got.Wrong["failures"] != 1 {
			t.Errorf("got %+v, %v", got, err)
		}
		if want := "GET /admin/v1/machine/changes?after=3&mark=a.1+%26&wait=1m"; *asked != want {
			t.Errorf("asked %s, want %s", *asked, want)
		}
		if _, err := c.ChangesWait(t.Context(), 3, "a", 0); err != nil || *asked != "GET /admin/v1/machine/changes?after=3" {
			t.Errorf("with no wait it asked %s, %v", *asked, err)
		}
	})
	t.Run("a node that tells nothing of what went wrong cannot wait, and is read all the same", func(t *testing.T) {
		c, _ := node(t, `}`)
		if _, err := c.ChangesWait(t.Context(), 3, "", time.Second); !errors.Is(err, ErrTooOld) {
			t.Errorf("it waits with %v", err)
		}
		if got, err := c.Changes(t.Context(), 3); err != nil || got.Seq != 3 || got.Wrong != nil {
			t.Errorf("got %+v, %v", got, err)
		}
	})
	t.Run("no usual limit ends a wait before its time", func(t *testing.T) {
		asked, release := make(chan struct{}), make(chan struct{})
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			asked <- struct{}{}
			<-release
			io.WriteString(w, changesAnswer+`,"runValidity":{}}`)
		}))
		t.Cleanup(s.Close)
		driven := clock.NewDriven(noon)
		c, err := dial(s.Listener.Addr().String(), func() string { return testToken }, driven)
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() {
			_, err := c.ChangesWait(context.WithoutCancel(t.Context()), 3, "", time.Minute)
			done <- err
		}()
		await.Within(t, asked, "the request")
		driven.Advance(time.Minute + defaultLimit - 1)
		// A limit that had ended the call would have taken its timer with it.
		if n := driven.Waiters(); n != 2 {
			t.Errorf("%d limits hold the call, want its own and that of the request", n)
		}
		close(release)
		if err := await.Within(t, done, "the answer"); err != nil {
			t.Errorf("it is %v", err)
		}
	})
	t.Run("the usual limit runs from the end of the wait", func(t *testing.T) {
		held := make(chan struct{})
		c := startNode(t, func(_ http.ResponseWriter, r *http.Request) {
			close(held)
			<-r.Context().Done()
		})
		clk := clocktest.NewByHand(noon)
		c.clock = clk
		failed := make(chan error, 1)
		go func() {
			_, err := c.ChangesWait(context.WithoutCancel(t.Context()), 3, "", time.Minute)
			failed <- err
		}()
		<-held
		clk.Ring(t, time.Minute+defaultLimit)
		if err := <-failed; !errors.Is(err, ErrNoAnswer) {
			t.Errorf("it is %v", err)
		}
	})
}
