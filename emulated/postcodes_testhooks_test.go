// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package emulated

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/internal/qemu/qemutest"
)

const (
	portless = "the emulator has no port for the host's POST codes"
	untaken  = "POST codes of the host that the firmware did not take within 5s, in one boot: "
)

func watching() *platform.Recipe {
	rec := recipe(time.Hour)
	rec.PostCodes = true
	return rec
}

// snooped is a run of a firmware that watches the host's port, in an emulator that has it.
func (r *rig) snooped() (*Controller, *qemutest.Proc) {
	r.t.Helper()
	r.prog.Configure(r.prog.Path, qemutest.Conf{Snoops: true})
	c := r.open(watching())
	return c, r.running(c)
}

// wrote requires that the next bytes the host wrote to its port are want, none of them over one that waited.
func (r *rig) wrote(f *qemutest.Proc, want ...byte) {
	r.t.Helper()
	for i, b := range want {
		select {
		case got := <-f.Codes():
			if got != (qemutest.SnoopWrite{Channel: "snoop0", Byte: b}) {
				r.t.Fatalf("code %d is %+v, want %#x", i, got, b)
			}
		case <-time.After(failsafe):
			r.t.Fatalf("code %d, %#x, was never written", i, b)
		}
	}
}

// wroteNoMore requires that nothing was written up to now.
func (r *rig) wroteNoMore(f *qemutest.Proc) {
	r.t.Helper()
	f.Heard()
	select {
	case got := <-f.Codes():
		r.t.Fatalf("%+v was written", got)
	default:
	}
}

// looks returns once the port was looked at n times more and found unread, each after the wait before it.
func (r *rig) looks(n int) {
	r.t.Helper()
	for range n {
		have := r.clk.Armed(postPoll)
		r.clk.Advance(postPoll)
		r.clk.AwaitArms(r.t, postPoll, have+1)
	}
}

// expires moves the clock past the wait of the codes that wait, once the first of them has been looked at.
func (r *rig) expires(looked int) {
	r.t.Helper()
	r.clk.AwaitArms(r.t, postPoll, looked+1)
	r.clk.Advance(postWait)
}

func TestPostCodes(t *testing.T) {
	t.Run("T-EMUC-188", func(t *testing.T) {
		t.Run("the codes are written in order", func(t *testing.T) {
			r := newRig(t)
			c, f := r.snooped()
			c.Post(Posted{Begins: true, Codes: []byte{1, 2, 2}})
			c.Post(Posted{Codes: []byte{0xa5}, Rests: true})
			r.wrote(f, 1, 2, 2, 0xa5)
			c.Close()
			r.wroteNoMore(f)
			if log := r.log.String(); contains(log, "POST") {
				t.Errorf("the log:\n%s", log)
			}
		})
		for _, channel := range snoops {
			t.Run("a code waits until the firmware has read "+channel, func(t *testing.T) {
				r := newRig(t)
				c, f := r.snooped()
				f.Unread(channel)
				c.Post(Posted{Codes: []byte{7}})
				r.clk.AwaitArms(t, postPoll, 1)
				r.looks(3)
				r.wroteNoMore(f)
				f.TakeCodes(true)
				r.clk.Advance(postPoll)
				r.wrote(f, 7)
			})
		}
		t.Run("a request over KCS is answered while a code waits that the firmware never takes", func(t *testing.T) {
			r := newRig(t)
			c, f := r.snooped()
			bmc := r.playKCS(f, answerTo)
			f.TakeCodes(false)
			c.Post(Posted{Begins: true, Codes: []byte{1, 2}})
			r.wrote(f, 1)
			done, out := make(chan struct{}), make(chan asked, 1)
			go func() {
				reply, err := c.AskOver(context.Background(), 3, time.Minute, getDeviceID)
				out <- asked{reply, err}
				close(done)
			}()
			r.drive(done, bmc)
			if got := <-out; got.err != nil || got.reply.Completion != 0 {
				t.Errorf("the request: %+v", got)
			}
			if log := r.log.String(); strings.Contains(log, untaken) {
				t.Errorf("the answer came only once the code was dropped:\n%s", log)
			}
		})
		t.Run("what the firmware does not take in time is dropped, and counted once a boot", func(t *testing.T) {
			r := newRig(t)
			c, f := r.snooped()
			f.TakeCodes(false)
			c.Post(Posted{Begins: true, Codes: []byte{1, 2, 3}, Rests: true})
			r.wrote(f, 1)
			r.expires(0)
			r.log.Await(t, untaken+"3\n")
			f.TakeCodes(true)
			c.Post(Posted{Codes: []byte{4}, Rests: true})
			r.wrote(f, 4)
			f.TakeCodes(false)
			looked := r.clk.Armed(postPoll)
			c.Post(Posted{Begins: true, Codes: []byte{5}})
			r.wrote(f, 5)
			r.expires(looked)
			c.Post(Posted{Begins: true})
			r.log.Await(t, untaken+"1\n")
			if n := strings.Count(r.log.String(), untaken); n != 2 {
				t.Errorf("%d lines, want one for each boot:\n%s", n, r.log.String())
			}
		})
		t.Run("of more than the bound the last are written", func(t *testing.T) {
			r := newRig(t)
			c, f := r.snooped()
			f.Unread("snoop0")
			c.Post(Posted{Begins: true, Codes: []byte{9}})
			r.clk.AwaitArms(t, postPoll, 1) // the writer has the 9, and the rest waits
			many := make([]byte, maxPosts+2)
			for i := range many {
				many[i] = byte(i)
			}
			c.Post(Posted{Codes: many})
			f.TakeCodes(true)
			r.clk.Advance(postPoll)
			r.wrote(f, 9)
			r.wrote(f, many[2:]...)
			c.Post(Posted{Rests: true})
			r.log.Await(t, untaken+"2\n")
		})
		t.Run("what waits as the firmware resets is lost", func(t *testing.T) {
			r := newRig(t)
			reset := make(chan struct{}, 1)
			r.prog.Configure(r.prog.Path, qemutest.Conf{Snoops: true})
			cfg := r.config(watching())
			cfg.onReset = func() { reset <- struct{}{} }
			c := r.openWith(cfg)
			f := r.running(c)
			f.TakeCodes(false)
			c.Post(Posted{Begins: true, Codes: []byte{1, 2, 3}})
			r.wrote(f, 1)
			r.clk.AwaitArms(t, postPoll, 1)
			f.FirmwareReset()
			<-reset
			f.TakeCodes(true)
			r.clk.Advance(postPoll)
			c.Post(Posted{Codes: []byte{4}})
			r.wrote(f, 4)
		})
		t.Run("a run is given nothing of what came before it", func(t *testing.T) {
			r := newRig(t)
			r.prog.Configure(r.prog.Path, qemutest.Conf{Snoops: true})
			c := r.open(watching())
			c.Post(Posted{Begins: true, Codes: []byte{1}})
			f := r.running(c)
			c.Post(Posted{Codes: []byte{2}})
			r.wrote(f, 2)
			f.TakeCodes(false)
			c.Post(Posted{Codes: []byte{3, 4}})
			r.wrote(f, 3)
			c.Stop()
			c.Post(Posted{Codes: []byte{5}})
			g := r.start(c)
			c.Post(Posted{Codes: []byte{6}})
			r.wrote(g, 6)
		})
		t.Run("an emulator without the port runs without the codes, and says so once", func(t *testing.T) {
			r := newRig(t)
			c := r.open(watching())
			for range 2 {
				f := r.running(c)
				r.log.Await(t, portless)
				c.Post(Posted{Begins: true, Codes: []byte{1}, Rests: true})
				r.wroteNoMore(f)
				c.Stop()
				<-f.Gone
			}
			c.Close()
			if n := strings.Count(r.log.String(), portless); n != 1 {
				t.Errorf("said %d times:\n%s", n, r.log.String())
			}
			r.noWord()
		})
		t.Run("a port that refuses a code is written no more, and the log says so", func(t *testing.T) {
			r := newRig(t)
			c, f := r.snooped()
			c.Post(Posted{Begins: true, Codes: []byte{1}})
			r.wrote(f, 1)
			f.RefuseCodes()
			c.Post(Posted{Codes: []byte{2, 3}, Rests: true})
			r.log.Await(t, "the emulator refused a POST code of the host: the firmware is given no more "+
				"until the emulator starts again\n")
			c.Close()
			r.wroteNoMore(f)
			r.noWord()
		})
		t.Run("a recipe that does not name them has nothing written", func(t *testing.T) {
			r := newRig(t)
			r.prog.Configure(r.prog.Path, qemutest.Conf{Snoops: true})
			c := r.open(recipe(time.Hour))
			f := r.running(c)
			c.Post(Posted{Begins: true, Codes: []byte{1}, Rests: true})
			c.Close()
			r.wroteNoMore(f)
			if contains(r.log.String(), "POST") {
				t.Errorf("the log:\n%s", r.log.String())
			}
		})
	})
}
