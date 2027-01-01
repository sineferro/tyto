// SPDX-License-Identifier: BSD-3-Clause

package nodeapi

import (
	"context"
	"errors"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock/clocktest"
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
		if want := "GET /admin/v1/machine/changes?after=3&wait=1m&mark=a.1+%26"; *asked != want {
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
