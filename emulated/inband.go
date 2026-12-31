// SPDX-License-Identifier: BSD-3-Clause

package emulated

import (
	"context"
	"errors"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/ipmi"
	"github.com/sineferro/libhootl/qemu/devices/inband"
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

// fullBound is how long a request may take on the controller's clock, whatever its interface does with the time: a firmware
// that stops answering fails a KCS message in three of its steps' waits, 15 s, and this ends one that is slow at every byte.
const fullBound = 30 * time.Second

// Request is an IPMI request, as the host sends it.
type Request struct {
	NetFn, LUN, Cmd uint8
	Data            []byte
	// Once is for a request that must not be carried out twice: the firmware gets it once at most. Another whose answer does not
	// come is sent again, and the firmware may have carried it out before.
	Once bool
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
// Once ctx ends no further step is taken. It never holds a lock of the controller's while it waits for the firmware, and never
// quotes what either side wrote.
func (c *Controller) Ask(ctx context.Context, rq Request) (Reply, error) {
	if c.cfg.Recipe.KCS == 0 && c.cfg.Recipe.SSIF == nil {
		return Reply{Code: CodeUnavailable}, ErrNoInband
	}
	return c.ask(ctx, rq, messageBound(), func(ctx context.Context, r *run, q ipmi.Request) (ipmi.Answer, error) {
		m := inband.Message{Request: q, Once: rq.Once}
		if c.cfg.Recipe.KCS != 0 {
			return c.overKCS(ctx, r, c.cfg.Recipe.KCS, m)
		}
		return c.overSSIF(ctx, r, m)
	})
}

// ask takes the in-band turn and sends rq by via, within bound on the controller's clock, as Ask has it.
func (c *Controller) ask(ctx context.Context, rq Request, bound time.Duration,
	via func(context.Context, *run, ipmi.Request) (ipmi.Answer, error)) (Reply, error) {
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
	r := c.monitored()
	if r == nil {
		return failed(CodeUnavailable, ErrNotRunning)
	}
	ctx, stop := clock.WithTimeout(ctx, c.cfg.Clock, bound)
	defer stop()
	defer context.AfterFunc(r.ctx, stop)()
	defer context.AfterFunc(c.quitCtx, stop)()
	answer, err := via(ctx, r, ipmi.Request{NetFn: rq.NetFn, LUN: rq.LUN, Command: rq.Cmd, Data: rq.Data})
	switch {
	case err == nil:
		return Reply{Code: answer.Completion, Data: answer.Data}, nil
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
