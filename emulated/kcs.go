// SPDX-License-Identifier: BSD-3-Clause

package emulated

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/sineferro/tyto/internal/qemu/qmp"
)

const (
	lpcPath = "/machine/soc/lpc"
	// kcsPoll is how often the status register is read while it is not as the host waits for it; the first read is at once.
	// Each read is a command of the monitor, which takes the emulator's lock from the firmware's processor.
	kcsPoll = 10 * time.Millisecond
	// kcsStep is how long the host waits for the firmware to take or give one byte, or to start its answer, and kcsErrors how
	// many failed steps of a message, its aborts' included, it recovers from by an abort and a new start of the message: the
	// bounds a Linux host's driver uses, which a firmware busy with a power change takes seconds of.
	kcsStep   = 5 * time.Second
	kcsErrors = 2
)

// errState is a channel that is not in the state a step of the host expects of it.
var errState = fmt.Errorf("%w: the channel is not in the state of the step", ErrBadAnswer)

// The control codes of the KCS interface, written to its command register.
const (
	kcsGetStatusAbort = 0x60
	kcsWriteStart     = 0x61
	kcsWriteEnd       = 0x62
	kcsRead           = 0x68
)

// The status register's bits: the output and input buffers' fullness, whether the last write was a command, and the state.
const (
	kcsOBF      = 1 << 0
	kcsIBF      = 1 << 1
	kcsCD       = 1 << 3
	kcsStateOf  = 6
	kcsIdle     = 0
	kcsReadSt   = 1
	kcsWriteSt  = 2
	kcsMaxReply = maxMessage
)

// kcsHost is the host's side of one KCS channel of the emulated board, played over the monitor on the registers of its LPC
// device, for one message.
type kcsHost struct {
	c    *Controller
	r    *run
	chn  string
	seen uint64 // the firmware's restarts the monitor had told of when the message began
	// patience is how long the start of the answer is waited for, and took whether the firmware took a byte of the message.
	patience time.Duration
	took     bool
}

func (h *kcsHost) reg(name string) string { return name + h.chn }

// get reads a register, which fails the message where the firmware has restarted since it began.
func (h *kcsHost) get(name string) (uint32, error) {
	v, seen, err := h.r.client.Query("qom-get", map[string]any{"path": lpcPath, "property": h.reg(name)}, resetName)
	var n uint32
	switch {
	case errors.Is(err, qmp.ErrRefused):
		return 0, ErrNoKCS
	case err != nil:
		return 0, h.c.stalled(h.r)
	case seen > h.seen:
		return 0, ErrRestarted
	case json.Unmarshal(v, &n) != nil:
		return 0, ErrNoKCS
	}
	return n, nil
}

func (h *kcsHost) put(name string, v uint32) error {
	_, seen, err := h.r.client.Query("qom-set", map[string]any{"path": lpcPath, "property": h.reg(name), "value": v}, resetName)
	switch {
	case errors.Is(err, qmp.ErrRefused):
		return ErrNoKCS
	case err != nil:
		return h.c.stalled(h.r)
	case seen > h.seen:
		return ErrRestarted
	}
	return nil
}

// wait reads the status register until ok holds of it, for as long as kcsStep on the controller's clock.
func (h *kcsHost) wait(ctx context.Context, ok func(uint32) bool) (uint32, error) {
	return h.waitWithin(ctx, kcsStep, ok)
}

func (h *kcsHost) waitWithin(ctx context.Context, d time.Duration, ok func(uint32) bool) (uint32, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer h.c.cfg.Clock.AfterFunc(d, cancel).Stop()
	for {
		if ctx.Err() != nil {
			return 0, h.c.stalled(h.r)
		}
		s, err := h.get("str")
		if err != nil || ok(s) {
			return s, err
		}
		t := h.c.cfg.Clock.NewTimer(kcsPoll)
		select {
		case <-t.C():
		case <-ctx.Done():
			t.Stop()
			return 0, h.c.stalled(h.r)
		}
	}
}

func stateOf(s uint32) uint32 { return s >> kcsStateOf & 3 }

func inputTaken(s uint32) bool { return s&kcsIBF == 0 }

// send writes one byte to the command register or the data register, once the firmware has taken the one before.
func (h *kcsHost) send(ctx context.Context, command bool, b byte) error {
	if _, err := h.wait(ctx, inputTaken); err != nil {
		return err
	}
	cd := uint32(0)
	if command {
		cd = kcsCD
	}
	if err := h.put("str", cd); err != nil {
		return err
	}
	return h.put("idr", uint32(b))
}

// taken waits for the firmware to take the byte just sent, and requires it to be in the state a write has it in, then reads
// away the byte it left for us.
func (h *kcsHost) taken(ctx context.Context) error {
	s, err := h.wait(ctx, inputTaken)
	if err != nil {
		return err
	}
	h.took = true
	if stateOf(s) != kcsWriteSt {
		return errState
	}
	if s&kcsOBF != 0 {
		_, err = h.get("odr")
	}
	return err
}

// kcs sends body, the request's netfn and LUN byte, command and data, and reads the answer, over the channel the recipe names. A
// step the firmware does not answer in time, or answers in a state the step does not expect, is followed by an abort and a new
// start of the message, until kcsErrors are spent; once ctx ends, every wait fails at once and nothing more is written. A
// message that fails leaves the channel to the next one's start.
func (c *Controller) kcs(ctx context.Context, r *run, body []byte) ([]byte, error) {
	h := &kcsHost{c: c, r: r, chn: strconv.Itoa(c.cfg.Recipe.KCS), seen: r.client.Seen(resetName), patience: kcsStep}
	raw, err := h.exchange(ctx, body)
	for errs := 1; err != nil && errs <= kcsErrors && recoverable(err); errs++ {
		if err = h.abortSteps(ctx); err == nil {
			raw, err = h.exchange(ctx, body)
		}
	}
	return raw, err
}

// recoverable is a failed step that an abort recovers from: a wait that ran out, or a state the step does not expect.
func recoverable(err error) bool { return errors.Is(err, ErrStalled) || errors.Is(err, errState) }

func (h *kcsHost) exchange(ctx context.Context, body []byte) ([]byte, error) {
	s, err := h.wait(ctx, inputTaken)
	if err != nil {
		return nil, err
	}
	if stateOf(s) != kcsIdle {
		return nil, errState
	}
	if s&kcsOBF != 0 {
		if _, err := h.get("odr"); err != nil {
			return nil, err
		}
	}
	if err := h.send(ctx, true, kcsWriteStart); err != nil {
		return nil, err
	}
	if err := h.taken(ctx); err != nil {
		return nil, err
	}
	for i, b := range body {
		if i == len(body)-1 {
			if err := h.send(ctx, true, kcsWriteEnd); err != nil {
				return nil, err
			}
			if err := h.taken(ctx); err != nil {
				return nil, err
			}
		}
		if err := h.send(ctx, false, b); err != nil {
			return nil, err
		}
		if i < len(body)-1 {
			if err := h.taken(ctx); err != nil {
				return nil, err
			}
		}
	}
	return h.answer(ctx)
}

// answer reads the firmware's answer: a byte at a time, each asked for by the read control code, until the channel is idle. An
// answer too long is read to its end all the same, so that the next message finds the channel idle.
func (h *kcsHost) answer(ctx context.Context) ([]byte, error) {
	var out []byte
	long := false
	within := h.patience
	for {
		s, err := h.waitWithin(ctx, within, func(s uint32) bool {
			return inputTaken(s) && (stateOf(s) != kcsReadSt || s&kcsOBF != 0)
		})
		within = kcsStep
		if err != nil {
			return nil, err
		}
		switch stateOf(s) {
		case kcsReadSt:
			b, err := h.get("odr")
			if err != nil {
				return nil, err
			}
			if len(out) == kcsMaxReply {
				long = true
			} else {
				out = append(out, byte(b)) //nolint:gosec // the data register holds a byte
			}
			if err := h.send(ctx, false, kcsRead); err != nil {
				return nil, err
			}
		case kcsIdle:
			if s&kcsOBF != 0 {
				if _, err := h.get("odr"); err != nil {
					return nil, err
				}
			}
			if long {
				return nil, ErrBadAnswer
			}
			return out, nil
		default:
			return nil, errState
		}
	}
}

// abortSteps is the host's abort of a message: the abort control code, a zero byte, and a read of the status the firmware
// gives in its read state, each step waited for within kcsStep. It ends in an error where the firmware does not follow. The
// channel's return to idle is left to the message's new start, which requires it.
func (h *kcsHost) abortSteps(ctx context.Context) error {
	if err := h.send(ctx, true, kcsGetStatusAbort); err != nil {
		return err
	}
	if _, err := h.wait(ctx, inputTaken); err != nil {
		return err
	}
	if _, err := h.get("odr"); err != nil {
		return err
	}
	if err := h.send(ctx, false, 0); err != nil {
		return err
	}
	s, err := h.wait(ctx, inputTaken)
	if err != nil {
		return err
	}
	if stateOf(s) != kcsReadSt {
		return errState
	}
	if _, err := h.wait(ctx, func(s uint32) bool { return s&kcsOBF != 0 }); err != nil {
		return err
	}
	if _, err := h.get("odr"); err != nil {
		return err
	}
	return h.send(ctx, false, kcsRead)
}
