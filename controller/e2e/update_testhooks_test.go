// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/internal/wire"
)

func TestUpdateShownEndedHoldsNothing(t *testing.T) {
	pushOf := func(image []byte) func(*testing.T, *wrig, *controller.Ledger) <-chan controller.Answer {
		return func(t *testing.T, w *wrig, _ *controller.Ledger) <-chan controller.Answer {
			return later(t, func() controller.Answer { return w.push(pushURI, image) })
		}
	}
	for _, c := range []struct {
		what, target, state string
		cfg                 func() controller.Update // nil is the update service taking SimpleUpdates
		first               func(t *testing.T, w *wrig, l *controller.Ledger) <-chan controller.Answer
	}{
		{"a SimpleUpdate whose request ends", "simple-update", controller.RunAbandoned, nil,
			func(t *testing.T, w *wrig, _ *controller.Ledger) <-chan controller.Answer {
				srv := serve(t, true, stalled(served(imgGood)))
				ctx, cancel := context.WithCancel(context.Background())
				ch := later(t, func() controller.Answer { return w.simpleBy(ctx, simpleBody(srv.uri("fw.bin"), "HTTPS")) })
				arrived(t, srv.entered)
				cancel()
				return ch
			}},
		{"a push whose body breaks off", "push", controller.RunAbandoned, nil,
			func(t *testing.T, w *wrig, _ *controller.Ledger) <-chan controller.Answer {
				broken := io.MultiReader(bytes.NewReader(imgGood[:5]), errReader{})
				return later(t, func() controller.Answer { return w.stream(pushURI, broken, int64(len(imgGood))) })
			}},
		{"a SimpleUpdate whose fetch fails", "simple-update", controller.RunRefused, nil,
			func(t *testing.T, w *wrig, _ *controller.Ledger) <-chan controller.Answer {
				srv := serve(t, true, plain(http.NotFound))
				return later(t, func() controller.Answer { return w.simple(simpleBody(srv.uri("fw.bin"), "HTTPS")) })
			}},
		{"a push that completes", "push", controller.RunCompleted, nil, pushOf(imgGood)},
		{"a push the roost refuses", "push", controller.RunRefused, nil, pushOf(imgBad)},
		{"a push refused in its transfer by phases", "push", controller.RunRefused, lockedRefusals,
			func(t *testing.T, w *wrig, l *controller.Ledger) <-chan controller.Answer {
				arming(t, w, l, controller.Arming{Form: "in-transfer"})
				return pushOf(imgGood)(t, w, l)
			}},
	} {
		t.Run(c.what+" is let go of before its run shows it ended", func(t *testing.T) {
			cfg := fetching(t, new(atomic.Int32))()
			if c.cfg != nil {
				cfg = c.cfg()
			}
			w := updateRig(t, families[0], cfg)
			shown, goOn, queued := make(chan struct{}), make(chan struct{}), make(chan struct{}, 1)
			var held atomic.Bool
			defer controller.OnEnd(func() {
				if held.CompareAndSwap(false, true) {
					close(shown)
					<-goOn
				}
			})()
			defer controller.OnWriteWait(func() {
				select {
				case queued <- struct{}{}:
				default:
				}
			})()
			free := sync.OnceFunc(func() { close(goOn) })
			defer free()
			first := c.first(t, w, cfg.Ledger)
			select {
			case <-shown:
			case <-time.After(failsafe):
				t.Fatal("the run never ended")
			}
			if r := runs(t, cfg.Ledger); len(r) != 1 || r[0].Target != c.target || r[0].State != c.state {
				t.Errorf("the ledger holds %+v, want the %s %s", r, c.target, c.state)
			}
			// The first may still hold the turn at writes, so a second it frees waits there, as a write does.
			second := later(t, func() controller.Answer { return w.push(pushURI, imgGood) })
			var answered *controller.Answer
			select {
			case <-queued:
			case a := <-second:
				answered = &a
			case <-time.After(failsafe):
				t.Fatal("a second update neither waited its turn nor was answered")
			}
			free()
			wait(t, "the first update", first)
			if answered == nil {
				a := wait(t, "the second update", second)
				answered = &a
			}
			taskOf(t, *answered)
		})
	}
}

// An image handed over read, with no stream, takes the writer's turn once, as a streamed one does.
func TestUpdateOfAReadBody(t *testing.T) {
	for _, path := range []string{pushURI, multiURI} {
		t.Run(path, func(t *testing.T) {
			cfg := updated()
			w := updateRig(t, families[0], cfg)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var waited atomic.Bool
			defer controller.OnWriteWait(func() {
				waited.Store(true)
				cancel() // it would wait for itself
			})()
			body, header := imgGood, []wire.Header{basicFor(admin)}
			if path == multiURI {
				var ct wire.Header
				body, ct = mpart(filePart(imgGood))
				header = append(header, ct)
			}
			a := w.sim.Do(ctx, &controller.Request{Method: "POST", Path: path, Body: body, Header: header})
			if waited.Load() {
				t.Fatal("the push waited for a turn")
			}
			taskOf(t, a)
		})
	}
}
