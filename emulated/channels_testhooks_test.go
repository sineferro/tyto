// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package emulated

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sineferro/libhootl/ipmi"
)

func TestAskOver(t *testing.T) {
	// askingOver sends a request over the channel in the background.
	askingOver := func(c *Controller, kcs int, patience time.Duration) (<-chan struct{}, <-chan asked) {
		done, out := make(chan struct{}), make(chan asked, 1)
		go func() {
			reply, err := c.AskOver(context.Background(), kcs, patience, getDeviceID)
			out <- asked{reply, err}
			close(done)
		}()
		return done, out
	}
	t.Run("a channel the recipe names none of is asked, and answers", func(t *testing.T) {
		r := newRig(t)
		c := r.open(recipe(time.Hour))
		bmc := r.playKCS(r.running(c), answerTo)
		done, out := askingOver(c, 3, time.Minute)
		r.drive(done, bmc)
		if got := <-out; got.err != nil || got.reply.Completion != 0 || !bytes.Equal(got.reply.Data, []byte{0x20, 1, 2, 3}) {
			t.Errorf("the request: %+v", got)
		}
	})
	t.Run("a channel no one reads is told apart from one that took the request, and is not asked again", func(t *testing.T) {
		r := newRig(t)
		c := r.open(withKCS())
		bmc := r.playKCS(r.running(c), answerTo) // it plays channel 3 only
		done, out := askingOver(c, 2, time.Minute)
		r.drive(done, bmc)
		if got := <-out; !errors.Is(got.err, ErrUntaken) || got.reply.Completion != CodeTimeout {
			t.Errorf("the request: %+v", got)
		}
		if codes := bmc.written(); !bytes.Equal(codes, []byte{kcsWriteStart}) {
			t.Errorf("the host wrote the codes %x", codes)
		}
	})
	t.Run("an answer is waited for as long as the patience given, not as long as a step", func(t *testing.T) {
		for _, c := range []struct {
			name     string
			patience time.Duration
			answered bool
		}{
			{"within it", 2 * time.Second, true},
			{"past it", time.Second, false},
		} {
			t.Run(c.name, func(t *testing.T) {
				r := newRig(t)
				rig := r.open(recipe(time.Hour))
				bmc := r.playKCS(r.running(rig), answerTo)
				bmc.set(func() { bmc.lateAnswer = true })
				done, out := askingOver(rig, 3, c.patience)
				r.held(done, bmc, 1500*time.Millisecond)
				got := <-out
				if c.answered && (got.err != nil || got.reply.Completion != 0) {
					t.Errorf("the request: %+v", got)
				}
				if !c.answered && (!errors.Is(got.err, ErrStalled) || errors.Is(got.err, ErrUntaken)) {
					t.Errorf("the request: %+v", got)
				}
				if codes := bmc.written(); !bytes.Equal(codes, []byte{kcsWriteStart, kcsWriteEnd}) {
					t.Errorf("the host wrote the codes %x", codes)
				}
			})
		}
	})
	t.Run("an SSIF whose address the firmware never takes took no byte, and one that took the request did", func(t *testing.T) {
		r := newRig(t)
		c := r.open(withSSIF())
		r.running(c)
		bmc := playSSIF(t, r, echoed)
		bmc.set(func() { bmc.refuse["W"] = 1 << 20 })
		over := func() (ipmi.Answer, error) { return c.AskOver(context.Background(), 0, time.Minute, getDeviceID) }
		if got := r.overSSIF(bmc, over); !errors.Is(got.err, ErrUntaken) || got.reply.Completion != CodeTimeout {
			t.Errorf("an address never taken: %+v", got)
		}
		bmc.set(func() { bmc.refuse["W"] = 0 })
		if got := r.overSSIF(bmc, over); got.err != nil {
			t.Fatalf("a request answered: %+v", got)
		}
		bmc.set(func() { bmc.refuse["R"] = 80 }) // longer than Ask waits
		if got := r.overSSIF(bmc, over); got.err != nil {
			t.Errorf("a request answered late, but within the patience: %+v", got)
		}
		before := len(bmc.requests())
		bmc.set(func() { bmc.refuse["R"] = 1 << 20 })
		if got := r.overSSIF(bmc, over); !errors.Is(got.err, ErrStalled) || errors.Is(got.err, ErrUntaken) {
			t.Errorf("a request taken and never answered: %+v", got)
		}
		if n := len(bmc.requests()) - before; n != 1 {
			t.Errorf("the firmware got the request %d times, want once", n)
		}
	})
	t.Run("no SSIF in the recipe", func(t *testing.T) {
		r := newRig(t)
		c := r.open(withKCS())
		r.running(c)
		if _, err := c.AskOver(context.Background(), 0, time.Minute, getDeviceID); !errors.Is(err, ErrNoInband) {
			t.Errorf("over SSIF: %v", err)
		}
	})
}
