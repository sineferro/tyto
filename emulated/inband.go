// SPDX-License-Identifier: BSD-3-Clause

package emulated

import (
	"context"
	"errors"
	"time"
)

// The completion codes of a request that the firmware did not answer: which of them the requester gets says why.
const (
	CodeTimeout     uint8 = 0xc3 // the firmware did not answer in time
	CodeUnavailable uint8 = 0xd3 // no firmware to answer: none runs, it restarted, or it refuses the interface
	CodeFailed      uint8 = 0xff // the interface broke its own rules
)

var (
	// ErrNoInband is a request to a controller whose recipe gives the host no interface to its firmware.
	ErrNoInband = errors.New("emulated: the recipe gives the host no interface to the firmware")
	// ErrNotRunning is a request that no firmware runs to take, or that was cut short by the end of the run or of the
	// controller.
	ErrNotRunning = errors.New("emulated: no firmware runs to take the request")
	// ErrRestarted is a request that the firmware's restart ended before it was answered.
	ErrRestarted = errors.New("emulated: the firmware restarted before it answered")
	// ErrStalled is a request that the firmware did not answer within its bounds.
	ErrStalled = errors.New("emulated: the firmware did not answer in time")
	// ErrNoSSIF is a firmware that refuses to be read over SMBus, whose register set takes only writes.
	ErrNoSSIF = errors.New("emulated: the firmware refuses IPMI over SMBus")
	// ErrNoKCS is an emulator that has no registers of the host's KCS channel to play.
	ErrNoKCS = errors.New("emulated: the emulator has no KCS channel to play")
	// ErrBadAnswer is an answer that is no answer to the request, or breaks the interface's rules.
	ErrBadAnswer = errors.New("emulated: the answer breaks the interface's rules")
)

const (
	// maxMessage is the most bytes of a request or an answer, which the emulator's own IPMI interface holds to.
	maxMessage = 300
)

// messageBound is how long a request may take on the controller's clock, whatever its interface does with the time: a firmware
// that stops answering fails a KCS message in three of its steps' waits, 15 s, and this ends one that is slow at every byte. A
// variable so that a test need not advance the clock by all of it, which would time out the monitor's own commands.
var messageBound = 30 * time.Second

// Request is an IPMI request, as the host sends it.
type Request struct {
	NetFn, LUN, Cmd uint8
	Data            []byte
}

// Reply is an IPMI answer: its completion code and the data after it. Of a request that failed, Code says why in one of the
// codes above.
type Reply struct {
	Code uint8
	Data []byte
}

// Ask sends the host's request to the firmware over the interface the recipe gives it, and returns the firmware's answer. One
// request is on the interface at a time, in the order they come; a later one waits for the earlier, and for as long as ctx
// allows. A request that fails comes back with the error that says why and a Reply whose Code can be given to the one who asked.
// Once ctx ends no further step is taken, but one the emulator's monitor is answering is waited for, for as long as the
// monitor's own bound: the monitor has no way to withdraw a command short of being closed, which would end the run. It never
// holds a lock of the controller's while it waits for the firmware, and never quotes what either side wrote.
func (c *Controller) Ask(ctx context.Context, rq Request) (Reply, error) {
	if c.cfg.Recipe.KCS == 0 && c.cfg.Recipe.SSIF == nil {
		return Reply{Code: CodeUnavailable}, ErrNoInband
	}
	return c.ask(ctx, rq, messageBound, func(ctx context.Context, r *run, body []byte) ([]byte, error) {
		if c.cfg.Recipe.KCS != 0 {
			return c.kcs(ctx, r, body)
		}
		return c.newSSIFHost(r).exchange(ctx, body)
	})
}

// ask takes the in-band turn and sends rq by via, within bound on the controller's clock, as Ask has it.
func (c *Controller) ask(ctx context.Context, rq Request, bound time.Duration,
	via func(context.Context, *run, []byte) ([]byte, error)) (Reply, error) {
	failed := func(code uint8, err error) (Reply, error) { return Reply{Code: code}, err }
	if len(rq.Data) > maxMessage-2 {
		return failed(CodeFailed, ErrBadAnswer)
	}
	c.hookTurn()
	select {
	case c.turn <- struct{}{}:
	case <-ctx.Done():
		return failed(CodeTimeout, ErrStalled)
	case <-c.quit:
		return failed(CodeUnavailable, ErrNotRunning)
	}
	defer func() { <-c.turn }()
	c.mu.Lock()
	r := c.cur
	up := r != nil && r.client != nil // a launch makes its run current before its monitor is up
	c.mu.Unlock()
	if !up {
		return failed(CodeUnavailable, ErrNotRunning)
	}
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	defer context.AfterFunc(r.ctx, stop)()
	defer context.AfterFunc(c.quitCtx, stop)()
	defer c.cfg.Clock.AfterFunc(bound, stop).Stop()
	raw, err := via(ctx, r, append([]byte{rq.NetFn<<2 | rq.LUN&3, rq.Cmd}, rq.Data...))
	if err == nil && (len(raw) < 3 || raw[0]>>2 != rq.NetFn+1 || raw[1] != rq.Cmd) {
		err = ErrBadAnswer
	}
	switch {
	case err == nil:
		return Reply{Code: raw[2], Data: raw[3:]}, nil
	case errors.Is(err, ErrStalled):
		return failed(CodeTimeout, err)
	case errors.Is(err, ErrBadAnswer):
		return failed(CodeFailed, err)
	}
	return failed(CodeUnavailable, err)
}

// stalled is the error of a wait that ended unanswered: the controller's or the run's end where one of them has, else a stall.
func (c *Controller) stalled(r *run) error {
	if r.ctx.Err() != nil || c.quitCtx.Err() != nil {
		return ErrNotRunning
	}
	return ErrStalled
}
