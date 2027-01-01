// SPDX-License-Identifier: BSD-3-Clause

package nodetest

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/sineferro/tyto/nodeapi"
)

// waits has ChangesWait asked for after in the background, and gives its answer once it is there, with time passing meanwhile.
func (r *rig) waits(after uint64, mark string, wait time.Duration) (answer func() nodeapi.Changes) {
	var (
		c    nodeapi.Changes
		err  error
		done = make(chan struct{})
	)
	ctx := r.Context()
	go func() {
		defer close(done)
		c, err = r.Node.ChangesWait(ctx, after, mark, wait)
	}()
	return func() nodeapi.Changes {
		r.Helper()
		for {
			select {
			case <-done:
				if err != nil {
					r.Fatal(err)
				}
				return c
			default:
				r.Pass(time.Millisecond)
			}
		}
	}
}

func waitEndsWithChange(r *rig) {
	after := need(r, r.Node.Machine).Seq
	answer := r.waits(after, "", nodeapi.MaxWait)
	r.do(r.width(0))
	for {
		c := answer()
		if !c.Whole || len(c.Changes) == 0 {
			r.Fatalf("it answers %+v, want changes", c)
		}
		if slices.ContainsFunc(c.Changes, func(c nodeapi.Change) bool { return c.Key == r.linkKey() }) {
			return
		}
		answer = r.waits(c.Seq, c.Mark, nodeapi.MaxWait) // what changed first was not the link
	}
}

// The machine stands, and the wait is over all the same.
func waitEndsWithTime(r *rig) {
	r.do(scale(0))
	after := need(r, r.Node.Machine).Seq
	c := r.waits(after, "", 20*time.Millisecond)()
	if !c.Whole || c.More || len(c.Changes) != 0 || c.Seq != after {
		r.Errorf("it answers %+v, want nothing after %d", c, after)
	}
}

func waitBounded(r *rig) {
	for _, wait := range []time.Duration{-time.Second, nodeapi.MaxWait + time.Second} {
		_, err := r.Node.ChangesWait(r.Context(), 0, "", wait)
		r.refused(wait.String(), err, 400, "bad-body")
	}
	gone, cancel := context.WithCancel(r.Context())
	answered := make(chan error, 1)
	after := need(r, r.Node.Machine).Seq + 1_000_000 // not whole, so not held
	if c, err := r.Node.ChangesWait(r.Context(), after, "", nodeapi.MaxWait); err != nil || c.Whole {
		r.Errorf("past the last it answers %+v, %v", c, err)
	}
	r.do(scale(0))
	after = need(r, r.Node.Machine).Seq
	go func() {
		_, err := r.Node.ChangesWait(gone, after, "", nodeapi.MaxWait)
		answered <- err
	}()
	cancel()
	if err := <-answered; !errors.Is(err, context.Canceled) {
		r.Errorf("cancelled: %v", err)
	}
}

// Nothing of the time passes here, so that a node which holds the call on does not answer.
func waitEndsWithMark(r *rig) {
	r.do(scale(0))
	first := need(r, func(ctx context.Context) (nodeapi.Changes, error) { return r.Node.Changes(ctx, 0) })
	r.schedule(need(r, r.Node.Clock).Now.Add(-time.Second),
		nodeapi.Act{Name: "machine-link", Body: map[string]any{"component": "none", "width": 0}})
	after := need(r, r.Node.Machine).Seq
	c, err := r.Node.ChangesWait(r.Context(), after, first.Mark, nodeapi.MaxWait)
	if err != nil || c.Mark == first.Mark || c.Mark == "" {
		r.Errorf("it answers %+v, %v, want another mark than %q", c, err, first.Mark)
	}
}
