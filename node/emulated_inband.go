// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"context"
	"errors"
	"math"
	"sync"
	"time"

	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/emulated"
	"github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/vm"
	"github.com/sineferro/tyto/platform"
	"github.com/sineferro/tyto/platform/answerer"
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

// recipeOf is the recipe of the emulation file that holds for the node's BMC, where it has one.
func (n *Node) recipeOf() (*platform.Recipe, bool) {
	if n.model == nil {
		return nil, false
	}
	file := n.model.pl.Emulation[string(answerer.BMC)]
	if file == nil {
		return nil, false
	}
	return file.For(n.model.pl.Bundle.Controllers[string(answerer.BMC)])
}

// hostIPMI is the interface that the host's VM has to the controller, which is the one the firmware has: a KCS port or an SMBus
// device. A node that emulates no BMC, or whose recipe gives the host neither, gives it none.
func (n *Node) hostIPMI() *vm.IPMI {
	if n.cfg.Emulate == nil {
		return nil
	}
	r, ok := n.recipeOf()
	switch {
	case !ok:
		return nil
	case r.SSIF != nil:
		return &vm.IPMI{Address: r.SSIF.Address, Ask: n.guestAsk}
	case r.KCS != 0:
		return &vm.IPMI{Ask: n.guestAsk}
	}
	return nil
}

// guestAsk is the host's request to its controller.
func (n *Node) guestAsk(ctx context.Context, netFn, lun, cmd uint8, data []byte) (uint8, []byte) {
	e, ok := n.bmc.(*emulatedBMC)
	if !ok {
		return emulated.CodeUnavailable, nil
	}
	r, err := e.ask(ctx, emulated.Request{NetFn: netFn, LUN: lun, Cmd: cmd, Data: data})
	if err != nil {
		return r.Code, nil
	}
	return r.Code, r.Data
}

// Ask is the BIOS of the host that starts: it asks the firmware what to boot and has the machine take the answer, and then, a
// request that was for one boot alone, has the firmware forget it. It is called for each start the machine holds. The ask ends
// within machine.BIOSWait, and the clear after it within clearWait. An answer that fails or comes after its hold ended is logged,
// and that ask takes no request; so is a clear that fails.
func (e *emulatedBMC) Ask(computer string, ask uint64) {
	ctx, ok := e.bios.enter()
	if !ok {
		return
	}
	defer e.bios.wg.Done()
	flags, err := e.asked(ctx, computer, ask)
	if err != nil {
		if ctx.Err() == nil {
			e.n.log("the BMC did not tell the host's BIOS its boot request for one of its asks, which took none (%v)", err)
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
func (e *emulatedBMC) asked(parent context.Context, computer string, ask uint64) (ipmi.BootFlags, error) {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	defer e.n.clk.AfterFunc(machine.BIOSWait, cancel).Stop()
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
func (e *emulatedBMC) bootFlags(ctx context.Context) (ipmi.BootFlags, error) {
	get := emulated.Request{NetFn: ipmi.NetFnChassis, Cmd: cmdGetBootOptions, Data: []byte{ipmi.BootFlagsOption, 0, 0}}
	r, err := e.ask(ctx, get)
	switch {
	case err != nil:
		return ipmi.BootFlags{}, err
	case r.Code != 0:
		return ipmi.BootFlags{}, errRefusedAsk
	case len(r.Data) != 2+ipmi.BootFlagsSize:
		return ipmi.BootFlags{}, errShortAsk
	}
	f, _ := ipmi.DecodeBootFlags([ipmi.BootFlagsSize]byte(r.Data[2:]))
	return f, nil
}

// answer gives the machine the boot request, as the controller's own, and says whether it took it: a hold that is over is no
// one's to answer.
func (e *emulatedBMC) answer(computer string, ask uint64, b machine.Boot) bool {
	b.Ask = ask
	e.n.opmu.Lock()
	defer e.n.opmu.Unlock()
	mo := e.n.modelNow()
	return mo != nil && mo.m.Do(machine.Command{From: machine.Source{Kind: machine.Controller, ID: string(answerer.BMC)},
		Act: b}).Outcome == machine.Applied
}

// clear has the firmware drop the request that the BIOS took: the flags no longer valid and of no device, as the machine keeps no
// target of a request spent, and, where the firmware serves them, the boot information marked as handled. Flags the firmware
// keeps are logged; an acknowledge it refuses is of no consequence.
func (e *emulatedBMC) clear(parent context.Context, f ipmi.BootFlags) {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	defer e.n.clk.AfterFunc(clearWait, cancel).Stop()
	f.Valid, f.Device = false, 0
	b := f.Bytes()
	set := emulated.Request{NetFn: ipmi.NetFnChassis, Cmd: cmdSetBootOptions, Data: append([]byte{ipmi.BootFlagsOption}, b[:]...)}
	if r, err := e.ask(ctx, set); err != nil || r.Code != 0 {
		e.n.log("the BMC did not clear the host's request for one boot: it may give it again at the next start")
	}
	if r, err := e.ask(ctx, emulated.Request{NetFn: ipmi.NetFnChassis, Cmd: cmdGetBootOptions,
		Data: []byte{ipmi.BootAcknowledge, 0, 0}}); err == nil && r.Code == 0 {
		_, _ = e.ask(ctx, emulated.Request{NetFn: ipmi.NetFnChassis, Cmd: cmdSetBootOptions,
			Data: []byte{ipmi.BootAcknowledge, ackMask, ackValue}})
	}
}

// followConsole carries what the host writes to its serial console to the firmware's port, from where it is now until ctx ends.
func (e *emulatedBMC) followConsole(ctx context.Context) {
	var pos uint64
	for first := true; ctx.Err() == nil; first = false {
		mo := e.n.modelNow()
		if mo == nil {
			return
		}
		if first { // from now: what was written before is not the firmware's to see
			_, pos, _ = mo.m.Output(mo.computer, math.MaxUint64)
		}
		text, from, more := mo.m.Output(mo.computer, pos)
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

// rehome tells the console that the machine was replaced.
func (e *emulatedBMC) rehome() {
	select {
	case e.moved <- struct{}{}:
	default:
	}
}

// typed is what the firmware writes to its host port, typed at the host's console.
func (e *emulatedBMC) typed(text []byte) {
	if mo := e.n.modelNow(); mo != nil {
		mo.m.Type(mo.computer, text)
	}
}
