// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/files/bounded"
	"github.com/sineferro/tyto/internal/fetch"
	"github.com/sineferro/tyto/machine"
)

const (
	ordersPath   = "/v0/computer/orders"
	bootPath     = "/v0/computer/boot/"
	ordersWait   = 30 * time.Second // that the program is asked to hold its answer for, where it has no new order
	maxAnswer    = 16 << 10         // of the program, to a question for its last order
	maxArguments = 4 << 10          // of a boot
	maxKernel    = 3 << 30
	maxInitramfs = maxKernel + 1<<20

	kernelFile    = "order-kernel"
	initramfsFile = "order-initramfs"
)

// The orders that the program may have.
const (
	orderHold  = "hold"
	orderBoot  = "boot"
	orderReset = "reset"
)

const (
	wentOff  = "over, as the computer went off"
	heldThen = "the host is held from its next start, as the computer is off"
)

// programOrder is the last order of the program that Config.Orders names, as it answers. One that has had none says no order.
type programOrder struct {
	Number    *uint64 `json:"number"`
	Order     string  `json:"order"`
	Arguments string  `json:"arguments"`
	Held      bool    `json:"held"` // of its first answer: the computer is to be held as things stand
}

var (
	errNoAnswer = errors.New("no program answers")
	errNonsense = errors.New("the program's answer is not one to a question for its last order")
)

// parseProgramOrder reads an answer. Members that it does not know are passed over.
func parseProgramOrder(b []byte) (o programOrder, err error) {
	if len(b) > maxAnswer || json.Unmarshal(b, &o) != nil || o.Number == nil {
		return programOrder{}, errNonsense
	}
	return o, nil
}

// bootable says whether a kernel can be given the arguments: the program that runs the host takes none with a NUL, and a control
// character is no part of a command line.
func bootable(arguments string) bool {
	return len(arguments) <= maxArguments && !strings.ContainsFunc(arguments, func(r rune) bool { return r < ' ' || r == 0x7f })
}

// directBoot is what a boot order has the guest start from in place of its disk.
type directBoot struct {
	kernel, initramfs, arguments string
	bare                         bool // the file of the initramfs is empty, and the guest has none
}

// args have the program that runs the host give its firmware the kernel, and end the guest's run at a reset, as it would load the
// kernel again at each.
func (d *directBoot) args() []string {
	if d == nil {
		return nil
	}
	args := []string{"-kernel", d.kernel}
	if !d.bare {
		args = append(args, "-initrd", d.initramfs)
	}
	return append(args, "-append", d.arguments, "-action", "reboot=shutdown")
}

// drop removes the files.
func (d *directBoot) drop() {
	if d != nil {
		_ = os.Remove(d.kernel)
		_ = os.Remove(d.initramfs)
	}
}

// wantedReset is a reset that the VM asks the machine for, until the order of it comes, which has the number of the asking.
type wantedReset struct {
	ask  uint64
	boot *directBoot  // what the guest starts from then, nil for its disk
	say  func(string) // logs what becomes of it
}

// holds says whether the computer is held once the program has said o, which it was as was says. The program's last word of it
// stands, whether or not its boot comes to anything, and an order that is not known is none.
func (o programOrder) holds(was bool) bool {
	switch o.Order {
	case "":
		return o.Held
	case orderHold:
		return true
	case orderBoot, orderReset:
		return false
	}
	return was
}

// unwant ends what is wanted, the lock held.
func (v *VM) unwant() {
	if v.want != nil {
		v.want.boot.drop()
		v.want = nil
	}
}

// lapse ends what was asked for by that number, which the machine will not do, the lock held.
func (v *VM) lapse(ask uint64) {
	w := v.want
	if w == nil || w.ask != ask {
		return
	}
	v.unwant()
	v.active++
	go func() {
		w.say("the machine did not reset the computer")
		v.ended()
	}()
}

// power begins the time that a computer is on, which its next start or kill ends, the lock held. What the program ordered in one
// is never carried out in another.
func (v *VM) power(on bool) {
	if v.unpower != nil {
		v.unpower()
	}
	v.powered, v.unpower = nil, nil
	if on {
		v.powered, v.unpower = context.WithCancel(v.base)
		v.cond.Broadcast()
	}
}

// hostUp says whether the computer runs, or is held, the lock held: a guest that turned itself off is about to have it off.
func (v *VM) hostUp() bool {
	return v.powered != nil && (v.held || v.pend != nil || v.cur != nil && (!v.cur.off || v.cur.again))
}

// followOrders carries out what the program at Config.Orders orders, until the VM closes. It first asks once the computer is
// on, and the number that it is given then is of an order that is over: only a hold that stands is carried out. An answer with
// another number and no order is that of a program that has begun anew, and is taken as its first. From then on
// the number is kept while the program is away, and any other number is a new order's, which takes the place of a reset or a
// boot that the machine has yet to carry out. Between two questions there is a pause, but after one that the program held for
// all of the wait, and after files that did not come, as they do not once there is a newer order: then the pause is before
// they are asked for again. Each era begins anew.
func (v *VM) followOrders() {
	var era context.Context
	var last *uint64
	tried := struct {
		number uint64
		on     context.Context // the time in which the order was first seen
	}{}
	var complaint error
	v.awaitPower()
	for v.base.Err() == nil {
		v.mu.Lock()
		if v.era != era {
			era, last, tried.on = v.era, nil, nil
		}
		v.mu.Unlock()
		asked := v.cfg.Clock.Now()
		o, err := v.askOrder(era, last)
		if era.Err() != nil {
			continue
		}
		if err != nil && err != complaint && v.base.Err() == nil { //nolint:errorlint // it is one of two of our own
			v.logOrder(err.Error())
		}
		complaint = err
		switch {
		case err != nil:
		case o.Number == nil:
			if v.cfg.Clock.Now().Sub(asked) >= ordersWait {
				continue
			}
		case last == nil && o.Held && v.tellLate(era):
		case last == nil:
			last, o.Order = o.Number, ""
			if on, ok := v.overtake(era, o); ok {
				v.carryOut(on, o, false)
			}
		case *o.Number != *last:
			again := tried.on != nil && tried.number == *o.Number
			if again {
				v.rest(v.lim.ordersPause)
			}
			on, ok := v.overtake(era, o)
			if !ok {
				continue
			}
			if again && on != tried.on {
				on = nil // the computer went off since
			}
			tried.number, tried.on = *o.Number, on
			if !v.carryOut(on, o, again) {
				continue
			}
			last, tried.on = o.Number, nil
		}
		v.rest(v.lim.ordersPause)
	}
}

// awaitPower returns once the computer is on for the first time, or the VM closes.
func (v *VM) awaitPower() {
	v.mu.Lock()
	defer v.mu.Unlock()
	for v.powered == nil && !v.closed {
		v.cond.Wait()
	}
}

// overtake ends what an older order wants, takes whether o holds the computer, and gives the time that the computer is on, nil
// where it is off. Of an order of an era that is over it does nothing, and is not ok. It waits for the turn of the orders, as one
// that replaces the process has none in the VM meanwhile, and may be giving it an older order's files.
func (v *VM) overtake(era context.Context, o programOrder) (on context.Context, ok bool) {
	if !v.ordered() {
		return nil, false
	}
	defer func() { <-v.ord }()
	v.mu.Lock()
	defer v.mu.Unlock()
	if era.Err() != nil {
		return nil, false
	}
	v.unwant()
	v.holds = o.holds(v.holds)
	if !v.hostUp() {
		return nil, true
	}
	return v.powered, true
}

func (v *VM) rest(d time.Duration) {
	t := v.cfg.Clock.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C():
	case <-v.base.Done():
	}
}

func (v *VM) logOrder(what string) {
	v.logMu.Lock()
	defer v.logMu.Unlock()
	fmt.Fprintf(v.cfg.Log, "orders: %s\n", what)
}

// askOrder asks the program for its last order: at once, or where last is given once that has another number, and then the order
// has none where the program had no other in time.
func (v *VM) askOrder(within context.Context, last *uint64) (programOrder, error) {
	allowed, query := v.lim.ordersAnswer, ""
	if last != nil {
		allowed += ordersWait
		query = "?after=" + strconv.FormatUint(*last, 10) + "&wait=" + strconv.Itoa(int(ordersWait/time.Second)) + "s"
	}
	ctx, cancel := clock.WithTimeout(within, v.cfg.Clock, allowed)
	defer cancel()
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://computer"+ordersPath+query, http.NoBody)
	if err != nil {
		return programOrder{}, errNoAnswer
	}
	once := &http.Transport{DisableKeepAlives: true, DisableCompression: true, MaxResponseHeaderBytes: maxSaidHead,
		DialContext: v.dialOrders}
	answer, err := once.RoundTrip(r)
	if err != nil {
		return programOrder{}, errNoAnswer
	}
	defer answer.Body.Close()
	switch {
	case answer.StatusCode == http.StatusNoContent && last != nil:
		return programOrder{}, nil
	case answer.StatusCode != http.StatusOK:
		return programOrder{}, errNonsense
	}
	body, err := bounded.Read(answer.Body, maxAnswer)
	switch {
	case errors.Is(err, bounded.ErrTooLong):
		return programOrder{}, errNonsense
	case err != nil:
		return programOrder{}, errNoAnswer
	}
	return parseProgramOrder(body)
}

func (v *VM) dialOrders(ctx context.Context, _, _ string) (net.Conn, error) {
	return new(net.Dialer).DialContext(ctx, "unix", v.cfg.Orders)
}

// carryOut does what o orders while the computer is on, which on ends with; nil is a computer that is off, and does nothing, as
// one with no power would, but for a hold, which overtake has taken for its next start. A program that has begun anew and holds
// nothing has a computer that stands without a host for its orders reset, as nobody else knows of it. It says whether the order
// is over, as far as it is this side's: one whose files did not come is not, which the log says the first time.
func (v *VM) carryOut(on context.Context, o programOrder, again bool) bool {
	if o.Order == "" {
		switch {
		case o.Held && on == nil:
			v.logOrder(heldThen)
		case o.Held:
			v.logOrder("the host is held, as the program has it so")
			v.holdDown(on)
		case on != nil && v.isHeld():
			v.logOrder("the host is reset, as the program that it is held for has begun anew")
			v.wantReset(on, nil, v.logOrder)
		}
		return true
	}
	say := func(what string) { v.logOrder(fmt.Sprintf("order %d: %s", *o.Number, what)) }
	if on == nil && o.Order == orderHold {
		say(heldThen)
		return true
	}
	if on == nil {
		say("passed over, as the computer is off, or went off since")
		return true
	}
	switch o.Order {
	case orderHold:
		say("the host is held")
		v.holdDown(on)
	case orderReset:
		say("the host is reset")
		v.wantReset(on, nil, say)
	case orderBoot:
		if !bootable(o.Arguments) {
			say("a boot with arguments that no kernel takes")
			return true
		}
		d := &directBoot{kernel: filepath.Join(v.cfg.Directory, kernelFile), arguments: o.Arguments,
			initramfs: filepath.Join(v.cfg.Directory, initramfsFile)}
		for _, f := range []struct {
			path, name string
			max        int64
		}{{d.kernel, "kernel", v.lim.kernel}, {d.initramfs, "initramfs", v.lim.initramfs}} {
			err := v.fetchFile(on, f.path, f.name, *o.Number, f.max)
			// A kernel that is empty is one more that the firmware refuses.
			if d.bare = errors.Is(err, fetch.ErrEmpty); d.bare || err == nil {
				continue
			}
			d.drop()
			switch {
			case v.base.Err() != nil:
				return true
			case on.Err() != nil:
				say(wentOff)
				return true
			case errors.Is(err, fetch.ErrTooLarge), errors.Is(err, fetch.ErrWrite):
				say("no boot, as its " + f.name + " is too large, or could not be written")
				return true
			case !again:
				say("its " + f.name + " did not come, and is asked for again unless there is a newer order")
			}
			return false
		}
		say("the host starts once from its files")
		v.wantReset(on, d, say)
	default:
		say("one that is not known")
	}
	return true
}

// fetchFile gets a file of the order of that number, unless the computer goes off meanwhile.
func (v *VM) fetchFile(on context.Context, path, name string, number uint64, most int64) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return fetch.ErrWrite
	}
	u := &url.URL{Scheme: "http", Host: "computer", Path: bootPath + name, RawQuery: "number=" + strconv.FormatUint(number, 10)}
	_, err = (&fetch.Fetch{Schemes: []string{"http"}, Max: most, Total: v.lim.total, Idle: v.lim.idle, Clock: v.cfg.Clock,
		Dial: v.dialOrders}).Get(on, u, f)
	if cerr := f.Close(); err == nil && cerr != nil {
		err = fetch.ErrWrite
	}
	return err
}

// ordered takes the orders' turn, which the caller gives back, and says whether the VM is open still.
func (v *VM) ordered() bool {
	select {
	case v.ord <- struct{}{}:
		return true
	case <-v.base.Done():
		return false
	}
}

// isHeld says whether the computer is on and has no host, for an order of the program's.
func (v *VM) isHeld() bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.held
}

// holdDown ends the process of the host and leaves the computer on without one, of which the machine is told nothing. The
// program's boot or reset brings the host back, and no other reset or start does.
func (v *VM) holdDown(on context.Context) {
	if v.ordered() {
		v.oust(func() bool { return on.Err() == nil && v.hostUp() }, true)
		<-v.ord
	}
}

// refused holds the computer of p, whose firmware could not start the kernel that it was given.
func (v *VM) refused(p *proc) {
	if !v.ordered() {
		return
	}
	defer func() { <-v.ord }()
	if v.oust(func() bool { return v.cur == p }, true) {
		v.logOrder("the host is held, as its firmware could not start the kernel that it was given")
	}
}

// again starts the guest of p, which reset itself and was not to start from its kernel again, from its disk.
func (v *VM) again(p *proc) {
	if !v.ordered() {
		return
	}
	defer func() { <-v.ord }()
	if v.oust(func() bool { return v.cur == p }, false) {
		v.boot(p.start, p.resets, p.boot, nil)
	}
}

// oust ends the process of the host, which held says is to have none, if the condition is so with the lock held, and says
// whether it was. The caller has the turn of the orders.
func (v *VM) oust(still func() bool, held bool) bool {
	v.mu.Lock()
	if v.closed || !still() {
		v.mu.Unlock()
		return false
	}
	old := v.next()
	v.held = held
	v.mu.Unlock()
	if old != nil {
		v.end(old)
	}
	return true
}

// wantReset has the machine asked to reset the computer, the boot of which starts from d where that is given. The order of it
// that comes carries the number of the asking, so no other reset is taken for it, and none waits for it here: a newer order
// may come first.
func (v *VM) wantReset(on context.Context, d *directBoot, say func(string)) {
	if !v.ordered() {
		d.drop()
		return
	}
	defer func() { <-v.ord }()
	v.mu.Lock()
	up := on.Err() == nil && v.hostUp()
	if up {
		v.asks++
		v.want = &wantedReset{ask: v.asks, boot: d, say: say}
		v.push(told{act: machine.ResetWithin{Computer: v.cfg.Computer, Start: v.number, Ask: v.asks}, want: v.want})
	}
	v.mu.Unlock()
	if !up {
		d.drop()
		say(wentOff)
	}
}
