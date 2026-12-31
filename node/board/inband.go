// SPDX-License-Identifier: BSD-3-Clause

package board

import (
	"context"
	"errors"
	"math"
	"sync"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/ipmi"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/ipmitable"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/vm"
)

// The commands of the BIOS's ask, of the chassis' network function.
const (
	cmdSetBootOptions uint8 = 0x08
	cmdGetBootOptions uint8 = 0x09
	// ackMask and ackValue mark the boot information as handled by the BIOS: its bit alone is written, and a clear bit is
	// handled.
	ackMask, ackValue = 0x01, 0x00
	// clearWait bounds the clear of a request for one boot, apart from the hold: the machine has taken the request by then,
	// and a clear cut short would have the firmware give it again at the next start.
	clearWait = 15 * time.Second
)

// HostIPMI is the interface that the host's VM has to the controller, which is the one the firmware has: a KCS port or an SMBus
// device. A recipe that gives the host neither gives it none.
func (e *Controller) HostIPMI() *vm.IPMI {
	switch r := e.recipe; {
	case r.SSIF != nil:
		return &vm.IPMI{Address: r.SSIF.Address, Ask: e.guestAsk}
	case r.KCS != 0:
		return &vm.IPMI{Ask: e.guestAsk}
	}
	return nil
}

// guestAsk is the request that the host's software makes, once: it may be to cycle the power, and the software asks again itself
// where it wants to.
func (e *Controller) guestAsk(ctx context.Context, q ipmi.Request) ipmi.Answer {
	answer, err := e.request(ctx, q, true)
	if err != nil {
		return ipmi.Answer{Completion: answer.Completion}
	}
	return answer
}

// askFunc is emulated.Controller's Ask.
type askFunc func(ctx context.Context, rq ipmi.Request, once bool) (ipmi.Answer, error)

// request gives the firmware a request of the host's, once the host is where it can make one.
func (e *Controller) request(ctx context.Context, rq ipmi.Request, once bool) (ipmi.Answer, error) {
	e.inBoot(ctx)
	return e.ask(ctx, rq, once)
}

// Ask is the BIOS of the host that starts: it is read from its flash, asks the firmware what to boot and has the machine
// take the answer, and then, a request that was for one boot alone, has the firmware forget it. It is called for each start the
// machine holds. The ask ends within machine.BIOSWait, and the clear after it within clearWait. An answer that fails or comes
// after its hold ended is logged, and that ask takes no request; so is a clear that fails.
func (e *Controller) Ask(computer string, ask uint64) {
	ctx, ok := e.bios.enter()
	if !ok {
		return
	}
	defer e.bios.wg.Done()
	e.node.Acting(func() {
		if e.powered() { // the machine takes no word of a controller that is out, and what was not told is found the next time
			e.takeImages(e.node.Machine())
		}
	})
	flags, err := e.asked(ctx, computer, ask)
	if err != nil {
		if ctx.Err() == nil {
			e.node.Log("the BMC did not tell the host's BIOS its boot request for one of its asks, which took none (%v)", err)
		}
		return
	}
	if flags.Valid && !flags.Persistent {
		e.clear(ctx, flags)
	}
}

// inflight is the asks of a controller under way, which its close ends and waits for; none begins after the end.
type inflight struct {
	mu  sync.Mutex
	ctx context.Context
	end context.CancelFunc
	wg  sync.WaitGroup
}

func newInflight() *inflight {
	ctx, end := context.WithCancel(context.Background())
	return &inflight{ctx: ctx, end: end}
}

// enter is the context of an ask that begins, whose end is told to wg; false once the asks were ended.
func (f *inflight) enter() (context.Context, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ctx.Err() != nil {
		return nil, false
	}
	f.wg.Add(1)
	return f.ctx, true
}

// stop ends the asks under way, which wg then waits for.
func (f *inflight) stop() {
	f.mu.Lock()
	f.end()
	f.mu.Unlock()
}

// asked is the request the machine took for the hold ask, asked for within the hold.
func (e *Controller) asked(parent context.Context, computer string, ask uint64) (ipmitable.BootFlags, error) {
	ctx, cancel := clock.WithTimeout(parent, e.node.Clock, machine.BIOSWait)
	defer cancel()
	flags, err := e.bootFlags(ctx)
	if err == nil && !e.answer(computer, ask, controller.BootAsked(computer, flags)) {
		err = errLateAsk
	}
	return flags, err
}

var (
	errRefusedAsk = errors.New("the firmware refused the request")
	errShortAsk   = errors.New("the firmware's answer was not the flags")
	errLateAsk    = errors.New("the wait for it had ended")
)

// bootFlags is the boot flags that the firmware holds, where it answers.
func (e *Controller) bootFlags(ctx context.Context) (ipmitable.BootFlags, error) {
	get := ipmi.Request{NetFn: ipmi.NetFnChassis, Command: cmdGetBootOptions, Data: []byte{ipmi.BootFlagsOption, 0, 0}}
	r, err := e.request(ctx, get, false)
	switch {
	case err != nil:
		return ipmitable.BootFlags{}, err
	case r.Completion != 0:
		return ipmitable.BootFlags{}, errRefusedAsk
	case len(r.Data) != 2+ipmitable.BootFlagsSize:
		return ipmitable.BootFlags{}, errShortAsk
	}
	f, _ := ipmitable.DecodeBootFlags([ipmitable.BootFlagsSize]byte(r.Data[2:]))
	return f, nil
}

// answer gives the machine the boot request, as the controller's own, and says whether it took it: a hold that is over is no
// one's to answer.
func (e *Controller) answer(computer string, ask uint64, b machine.Boot) (taken bool) {
	b.Ask = ask
	e.node.Acting(func() { taken = e.node.Machine().Do(byBMC(b)).Outcome == machine.Applied })
	return taken
}

// clear has the firmware drop the request that the BIOS took: the flags no longer valid and of no device, as the machine keeps no
// target of a request spent, and, where the firmware serves them, the boot information marked as handled. Flags the firmware
// keeps are logged; an acknowledge it refuses is of no consequence.
func (e *Controller) clear(parent context.Context, f ipmitable.BootFlags) {
	ctx, cancel := clock.WithTimeout(parent, e.node.Clock, clearWait)
	defer cancel()
	f.Valid, f.Device = false, 0
	b := f.Bytes()
	set := ipmi.Request{NetFn: ipmi.NetFnChassis, Command: cmdSetBootOptions,
		Data: append([]byte{ipmi.BootFlagsOption}, b[:]...)}
	if r, err := e.request(ctx, set, false); err != nil || r.Completion != 0 {
		e.node.Log("the BMC did not clear the host's request for one boot: it may give it again at the next start")
	}
	if r, err := e.request(ctx, ipmi.Request{NetFn: ipmi.NetFnChassis, Command: cmdGetBootOptions,
		Data: []byte{ipmi.BootAcknowledge, 0, 0}}, false); err == nil && r.Completion == 0 {
		_, _ = e.request(ctx, ipmi.Request{NetFn: ipmi.NetFnChassis, Command: cmdSetBootOptions,
			Data: []byte{ipmi.BootAcknowledge, ackMask, ackValue}}, false)
	}
}

// followConsole carries what the host writes to its serial console to the firmware's port, from where it is now until ctx ends.
func (e *Controller) followConsole(ctx context.Context) {
	var pos uint64
	for first := true; ctx.Err() == nil; first = false {
		mo := e.node.Machine()
		if first { // from now: what was written before is not the firmware's to see
			_, pos, _ = mo.Output(mo.Computer, math.MaxUint64)
		}
		text, from, more := mo.Output(mo.Computer, pos)
		if len(text) > 0 {
			e.c.Console(text)
		}
		pos = from + uint64(len(text))
		select {
		case <-more:
		case <-e.moved:
		case <-ctx.Done():
		}
	}
}

// Rehome tells the controller that the node's machine was replaced.
func (e *Controller) Rehome() {
	select {
	case e.moved <- struct{}{}:
	default: // a word not yet taken says the same
	}
}

// typed is what the firmware writes to its host port, typed at the host's console.
func (e *Controller) typed(text []byte) {
	mo := e.node.Machine()
	mo.Type(mo.Computer, text)
}
