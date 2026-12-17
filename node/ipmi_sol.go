// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"context"
	"math"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"time"

	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/ingest/answerer"
	proto "github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/operator"
	"github.com/sineferro/tyto/platform"
	"github.com/sineferro/tyto/platform/profile"
	"github.com/sineferro/tyto/view/ipmi"
)

// console is the serial console of a computer of the machine, as serial over LAN has it.
type console struct {
	m        *machine.Core
	computer string
}

func (c console) Output(after uint64) ([]byte, uint64, <-chan struct{}) {
	return c.m.Output(c.computer, after)
}

func (c console) Type(b []byte) (int, bool) { return c.m.Type(c.computer, b) }

func (c console) Running() (bool, <-chan struct{}) { return c.m.Running(c.computer) }

// staleConsole is the console that a stale surface shows: as it was, but that what is typed reaches the host as that is.
type staleConsole struct {
	console
	end uint64 // of the output that it shows
	on  bool
}

func (c console) frozen() staleConsole {
	_, end, _ := c.Output(math.MaxUint64)
	on, _ := c.Running()
	return staleConsole{c, end, on}
}

func (c staleConsole) Output(after uint64) ([]byte, uint64, <-chan struct{}) {
	b, from, _ := c.console.Output(after)
	if from >= c.end {
		return nil, min(after, c.end), nil
	}
	return b[:min(uint64(len(b)), c.end-from)], from, nil
}

func (c staleConsole) Type(b []byte) (int, bool) {
	n, _ := c.console.Type(b)
	return n, c.on
}

func (c staleConsole) Running() (bool, <-chan struct{}) { return c.on, nil }

// sol is the IPMI set's serial over LAN as its controller is told of it, nil where the level serves none.
func (mo *model) sol() *proto.SOLSettings {
	set := mo.ipmi()
	if set == nil || set.SOL == nil {
		return nil
	}
	return new(set.SOL.Settings())
}

// serves has the engine's configuration cfg serve serial over LAN, where set says so.
func (v *ipmiLife) serves(cfg *ipmi.Config, set *platform.IPMI, port func() net.Addr) {
	if set.SOL == nil {
		return
	}
	cfg.SOL = &ipmi.SOL{BitRate: set.SOL.Rate(), Send: v.send,
		Port: func() uint16 { return uint16(port().(*net.UDPAddr).Port) }, //nolint:gosec // a port
		Console: func() ipmi.Console {
			if kept, stale := v.surface.Copy(); stale {
				return kept.(*tableCopy).console
			}
			return v.console
		}}
}

// remember keeps where serial over LAN streams to, once the engine answered the datagram in hand. One that activated it late is
// from elsewhere where its session moved as it waited, and is then the best there is to tell of the address that was asked.
func (v *ipmiLife) remember() {
	to := v.engine.Streaming()
	if to.IsValid() && (v.in.from == to || v.peer == nil || v.peer.from != to) {
		v.peer = &datagram{from: to, pc: v.in.pc, control: v.in.control}
	}
}

// send sends what answers no datagram to the console that serial over LAN streams to, from the address that it asked.
func (v *ipmiLife) send(to netip.AddrPort, b []byte) {
	_, _, _ = v.peer.pc.WriteMsgUDPAddrPort(b, v.peer.control, to)
}

// wakes have the goroutine that serves l look again at what is due.
type wakes [6]<-chan struct{}

// stream has the engine of l send what is due of serial over LAN, and gives when there is next something to send, zero for
// never, and what may come before. It says whether l is served still.
func (n *Node) stream(ctx context.Context, l *life) (next time.Time, on wakes, served bool) {
	v := l.ipmi
	if !v.engine.Streaming().IsValid() {
		return next, on, true
	}
	if l.surface != nil {
		on[0] = l.surface.Changed() // whose load may have left IPMI stuck with it
	}
	_, on[1], _ = v.console.m.Events(math.MaxUint64) // a reset of the host may put another channel access in force
	leave, ok := l.door.enter(nil)
	if !ok {
		return next, on, false
	}
	defer leave()
	if ctx.Err() != nil {
		return next, on, false
	}
	if !l.answersIPMI() {
		return next, on, true
	}
	var of [2]<-chan struct{}
	next, of = v.engine.Stream()
	copy(on[2:], of[:])
	lost := v.engine.Counts().Lost
	n.solLost.Add(lost - v.lost)
	v.lost = lost
	return next, on, true
}

// solRows say which computer's console serial over LAN is, its bit rate, and what is in force of what a client may set: now,
// with a client as its source where that is not as the set s has it.
func solRows(s *platform.IPMISOL, computer string, now proto.SOLSettings) []profile.Sourced {
	was := s.Settings()
	rate := "not told"
	if s.BitRate != nil {
		rate = strconv.Itoa(*s.BitRate)
	}
	rows := []profile.Sourced{}
	row := func(name, value, at string, stated bool) {
		from := profile.Provisional
		if stated {
			from = profile.Manual
		}
		if value != at {
			from = "client"
		}
		rows = append(rows, profile.Sourced{Name: "IPMI SOL " + name, Value: value, From: from})
	}
	units := func(n uint8, unit time.Duration) string { return (time.Duration(n) * unit).String() }
	level := func(p proto.Privilege) string { return (profile.NoAccess + profile.Level(p)).String() }
	row("computer", computer, computer, s.Computer != nil)
	row("bit rate", rate, rate, s.BitRate != nil)
	row("enabled", strconv.FormatBool(now.Enabled), strconv.FormatBool(was.Enabled), s.Enabled != nil)
	row("level", level(now.Level), level(was.Level), s.Level != 0)
	row("accumulate interval", units(now.Accumulate, proto.SOLAccumulateUnit), units(was.Accumulate, proto.SOLAccumulateUnit),
		s.Accumulate != nil)
	row("send threshold", strconv.Itoa(int(now.Threshold)), strconv.Itoa(int(was.Threshold)), s.SendThreshold != nil)
	row("retries", strconv.Itoa(int(now.Retries)), strconv.Itoa(int(was.Retries)), s.Retries != nil)
	row("retry interval", units(now.RetryInterval, proto.SOLRetryUnit), units(was.RetryInterval, proto.SOLRetryUnit),
		s.RetryInterval != nil)
	return rows
}

// solNow puts what is in force of serial over LAN in its rows.
func (mo *model) solNow(rows []operator.Sourced, ctl *controller.Sim) {
	set, in := mo.ipmi(), ctl.IPMITable(context.Background(), nil).SOL()
	if set.SOL == nil || in.Level == 0 { // which it is where the node moved to a level without it meanwhile
		return
	}
	for _, now := range solRows(set.SOL, mo.pl.Console(string(answerer.BMC), set), in) {
		if i := slices.IndexFunc(rows, func(r operator.Sourced) bool { return r.Name == now.Name }); i >= 0 {
			rows[i].Value, rows[i].From = now.Value, string(now.From)
		}
	}
}
