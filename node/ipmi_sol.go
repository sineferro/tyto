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

	proto "github.com/sineferro/libhootl/ipmi"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/ipmitable"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/operator"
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

func (c console) Type(b []byte) (took, running bool) { return c.m.Type(c.computer, b) }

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

func (c staleConsole) Running() (bool, <-chan struct{}) { return c.on, nil }

// solSettings are the settings that s starts with, each a default where the set does not state it.
func solSettings(s *platform.IPMISOL) ipmitable.SOLSettings {
	out := ipmitable.SOLSettings{Enabled: s.Enabled == nil || *s.Enabled, Level: proto.PrivilegeUser, Accumulate: 20,
		Threshold: 1, Retries: 7, RetryInterval: 10}
	if s.Level != 0 {
		out.Level = s.Level.Privilege()
	}
	// Each is in the bounds that a set is held to as it loads.
	//nolint:gosec // and so fits its byte
	for _, v := range []struct {
		to     *uint8
		stated bool
		n      func() int
	}{{&out.Accumulate, s.Accumulate != nil, func() int { return int(*s.Accumulate / proto.SOLAccumulateUnit) }},
		{&out.Threshold, s.SendThreshold != nil, func() int { return *s.SendThreshold }},
		{&out.Retries, s.Retries != nil, func() int { return *s.Retries }},
		{&out.RetryInterval, s.RetryInterval != nil, func() int { return int(*s.RetryInterval / proto.SOLRetryUnit) }}} {
		if v.stated {
			*v.to = uint8(v.n())
		}
	}
	return out
}

// consoleOf is the computer whose serial console serial over LAN is, of a controller whose set i is in p, empty where it serves
// none.
func consoleOf(p *platform.Platform, controller string, i *platform.IPMI) string {
	if i == nil || i.SOL == nil {
		return ""
	}
	if i.SOL.Computer != nil {
		return *i.SOL.Computer
	}
	return p.Hardware.Wiring[controller].Power
}

// sol is the IPMI set's serial over LAN as its controller is told of it, nil where the level serves none.
func (mo *model) sol() *ipmitable.SOLSettings {
	set := mo.ipmi()
	if set == nil || set.SOL == nil {
		return nil
	}
	return new(solSettings(set.SOL))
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
				return kept.(staleIPMI).console
			}
			return v.console
		}}
}

// remember keeps where serial over LAN streams to, once the engine answered the datagram in hand. One that activated it late is
// from elsewhere where its session moved as it waited, and is then the best there is to tell of the address that was asked.
// A peer that heard on another socket is of a process that ended, whose socket is closed.
func (v *ipmiLife) remember() {
	to := v.engine.Streaming()
	if to.IsValid() && (v.in.from == to || v.peer == nil || v.peer.from != to || v.peer.pc != v.in.pc) {
		v.peer = &datagram{from: to, pc: v.in.pc, control: v.in.control}
	}
}

// send sends what answers no datagram to the console that serial over LAN streams to, from the address that it asked.
func (v *ipmiLife) send(to netip.AddrPort, b []byte) {
	_, _, _ = v.peer.pc.WriteMsgUDPAddrPort(b, v.peer.control, to)
}

// wakes have the goroutine that serves l look again at what is due.
type wakes [5]<-chan struct{}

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
	copy(on[1:], of[:])
	lost := v.engine.Counts().Lost
	if lost != v.lost {
		n.solLost.Add(lost - v.lost)
		n.news.ring()
	}
	v.lost = lost
	return next, on, true
}

// solRows say which computer's console serial over LAN is, its bit rate, and what is in force of what a client may set: now,
// with a client as its source where that is not as the set s has it.
func solRows(s *platform.IPMISOL, computer string, now ipmitable.SOLSettings) []profile.Sourced {
	was := solSettings(s)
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
	for _, now := range solRows(set.SOL, consoleOf(mo.pl, string(answerer.BMC), set), in) {
		if i := slices.IndexFunc(rows, func(r operator.Sourced) bool { return r.Name == now.Name }); i >= 0 {
			rows[i].Value, rows[i].From = now.Value, string(now.From)
		}
	}
}
