// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"cmp"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/controller/ipmitable"
	"github.com/sineferro/tyto/machine"
)

// Lockdown sets or clears the controller's lockdown. It must not be called from within a request.
func (s *Sim) Lockdown(on bool) {
	defer s.operate()()
	s.wmu.Lock()
	defer s.wmu.Unlock()
	s.locked = on
}

func (s *Sim) lockedDown() bool {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	return s.locked
}

// StopReports stops the refresh of the controller's metric report entries, as a report service that hangs does: each
// holds its value and Timestamp, with nothing to say it is stale, while the machine and every live read move on. A resume,
// or the controller's reset or restore, has them refresh again from the first refresh due after it. A controller that
// holds no entry answers ErrNoReports.
func (s *Sim) StopReports(stop bool) error {
	return s.reports.stop(stop)
}

// Reset is the controller's own reset. It must not be called from within a request, which resets by reboot.
func (s *Sim) Reset() {
	defer s.operate()()
	s.reboot(false, true, ByControllerReset)
}

// Recover is the restart of a controller that recovered from its load by itself: a reset in all but the act it is by.
// It must not be called from within a request.
func (s *Sim) Recover() {
	defer s.operate()()
	s.reboot(false, false, ByRecovery)
}

// FactoryDefault is a reset that also takes back all that clients set, of its accounts, its IPMI, its certificate and its clock
// too, and a boot override. What stays are the certificates that clients posted, the entries of the logs, and the list of the
// unmodelled writes, which describes the run and not the controller. It must not be called from within a
// request, which resets by reboot.
func (s *Sim) FactoryDefault() {
	defer s.operate()()
	s.reboot(true, false, ByControllerReset)
}

// Hold takes the controller down, answering nothing, once each write under way has ended; a write still waiting its
// turn is not taken. It stays down until the returned func is called, which boots it where by names the act that the
// reboot is by. That makes a change to the machine around the controller one step to its clients. It must not be called
// from within a request.
func (s *Sim) Hold() func(by string) {
	s.wmu.Lock()
	s.holding = true
	s.wmu.Unlock()
	give := s.operate()
	s.book.hold()
	return func(by string) {
		defer give()
		if by != "" {
			s.reboot(false, false, by)
		}
		s.wmu.Lock()
		s.holding = false
		s.wmu.Unlock()
		s.book.release()
	}
}

// Pause holds off every write, and whatever else the controller has the machine do, until the returned func is called: what is
// read of both meanwhile is of one state. The controller goes on answering reads. It must not be called from within a request.
func (s *Sim) Pause() func() { return s.operate() }

// Continue has the controller go on where from left off, as the one that replaces it at another level of its node: it
// takes from's request logs, and the count of entries each gave way, in place of its own, and the IPMI keys of the
// users of IPMI that both hold, and boots for what is left of from's boot. from must answer no more requests. It must not be
// called from within a request.
func (s *Sim) Continue(from *Sim) {
	if s.table != nil && from.table != nil {
		from.table.mu.Lock()
		log := make([]*logged, len(from.table.log))
		for i, e := range from.table.log {
			c := *e
			log[i] = &c
		}
		size, dropped, arrivals := from.table.logBytes, from.table.dropped, from.table.arrivals
		from.table.mu.Unlock()
		s.table.mu.Lock()
		s.table.log, s.table.logBytes, s.table.dropped, s.table.arrivals = log, size, dropped, arrivals
		s.table.mu.Unlock()
		s.ipmi.users.takeKeys(from.ipmi.users)
	}
	rows, gone := from.ipmi.log.held()
	s.ipmi.log.mu.Lock()
	s.ipmi.log.rows, s.ipmi.log.dropped = rows, gone
	s.ipmi.log.mu.Unlock()
	s.carryUpdates(from)
	s.book.carried(from.book)
	s.ipmi.sensors.takeOn(from.ipmi.sensors)
	from.wmu.Lock()
	until := from.downUntil
	from.wmu.Unlock()
	if !until.After(s.clk.Now()) {
		return
	}
	s.reports.pause(until)
	if from.book == nil {
		s.book.boots(until) // there was no log to carry the boot from
	}
	s.wmu.Lock()
	defer s.wmu.Unlock()
	s.downUntil = until
}

// reboot boots the controller, by the act by; from its factory defaults where factory is set. Its sessions end, but for
// those of a platform that keeps them across a reset, where the reset is clean: one its service exits by itself for.
func (s *Sim) reboot(factory, clean bool, by string) {
	if u := cmp.Or(s.updates, s.carried); u != nil {
		u.Reset()
	}
	if s.table != nil {
		if !clean || s.writeRules == nil || !s.writeRules.ResetKeepsSessions {
			s.table.mu.Lock()
			s.table.clear()
			s.table.mu.Unlock()
		}
		if factory {
			s.factoryAccounts()
		}
	}
	s.lives.Add(1)
	until := s.clk.Now().Add(s.boot)
	s.reports.pause(until)
	if factory { // before the boot's own entries are dated, and sent
		s.ntpClock(nil, s.m.View())
		s.book.unsubscribe()
	}
	s.book.rebooted(until)
	if factory {
		s.disarm(func(a machine.Act) { s.actOn(a) })
		if machine.ThresholdsChanged(s.m.View()) {
			s.actOn(machine.ClearThresholds{}) // which the machine takes from the controller of its computer alone
		}
	} else {
		s.invalidate(s.counting())
	}
	s.ipmi.sensors.restart(until)
	resets := s.ipmi.chassis.resets(s.m.View())
	s.wmu.Lock()
	s.downUntil = until
	s.ipmi.lan.ended++
	s.ipmi.chassis.forget()
	s.ipmi.boot.held = ipmitable.BootOptions{}
	for i := range s.ipmi.boot.more {
		s.ipmi.boot.more[i].Verbosity = 0
	}
	s.ipmi.params.setting = false
	if by == ByAC {
		s.ipmi.chassis.lostAC = resets
	}
	s.wmu.Unlock()
	// A controller whose own image is dark, or that is out, does not boot, so its reset realises nothing.
	if snap := s.m.View(); s.id != "" && !s.bricked(snap) && !unpowered(snap, s.out) {
		own := machine.Reset{Target: s.id, Class: machine.ControllerReset}
		r := s.m.Do(machine.Command{From: s.source(), Act: own})
		// An unwired controller is a fault of the platform, not of a client. A node with no power is no fault, nor is one
		// whose end overtook the reset.
		if r.Outcome != machine.Applied && r.Constraint != statekey.ACOff && r.Constraint != machine.Stopped {
			panic("controller: the machine did not take the controller's own reset")
		}
	}
	s.wmu.Lock()
	if factory {
		// The certificates are the computer's, as is what holding them made of its parts.
		s.store = slices.DeleteFunc(s.store, func(k StoredValue) bool { c, _ := s.collected(k.Path); return c == nil })
		s.locked, s.ipmi.boot.aside, s.ipmi.params.levels = false, nil, nil
		s.present(nil)
	}
	s.wmu.Unlock()
	if s.rebooted != nil {
		s.rebooted(by)
	}
}

// resetTarget is the system r resets, and whether it is a reset: a POST of a modelled system's reset action.
func (s *Sim) resetTarget(r *Request) (string, bool) {
	sys, ok := strings.CutSuffix(r.Path, "/Actions/ComputerSystem.Reset")
	if !ok || r.Method != http.MethodPost {
		return "", false
	}
	_, ok = s.writeRules.Systems[sys]
	return sys, ok
}

// resetType is the type a reset action's body names, of those the resource at owner advertises for action, inline or in
// its ActionInfo, or the family's refusal: a body naming anything but one ResetType, one not a string, or one not
// advertised. A resource that advertises none takes those of fallback.
func (s *Sim) resetType(r *Request, owner, action string, fallback []string, now time.Time) (string, *Answer) {
	f := s.writeRules.Forms
	props := parameters(r.Write)
	if !wellFormed(props) || len(props) != 1 || props[0].Pointer != "/ResetType" {
		a := s.reply(f.Malformed.V, now, "")
		return "", &a
	}
	p := props[0]
	var rt string
	if p.Value[0] != '"' || json.Unmarshal(p.Value, &rt) != nil {
		a := s.reply(f.TypeError.V, now, "ResetType", argOf(p.Value), "ResetType")
		return "", &a
	}
	vals, stated := Advertised(s.src, owner, action, "ResetType")
	if !stated {
		vals = fallback
	}
	if !slices.Contains(vals, rt) {
		a := s.reply(f.NotInList.V, now, "ResetType", argOf(p.Value), "ResetType")
		return "", &a
	}
	return rt, nil
}

// reset is a POST of a reset of system sys: its ResetType judged whether or not a reset runs, then carried out by the
// resets, or unsupported where they take none.
func (s *Sim) reset(r *Request, sys string, snap machine.Instant) Answer {
	if _, refused := s.resetType(r, sys, "ComputerSystem.Reset", nil, snap.Now()); refused != nil {
		return *refused
	}
	if a, acted := s.actBy(s.writeRules.Resets, r, snap); acted {
		return a
	}
	s.record(r.Method, r.Path, "ResetType")
	return s.reply(s.writeRules.Forms.Unsupported.V, snap.Now(), "", "ComputerSystem.Reset")
}

// managerResets are the manager reset types that restart a controller.
var managerResets = []string{"GracefulRestart", "ForceRestart"}

// managerReset is the controller's reset of itself by its manager's action: answered, then the controller is down for
// its boot, answering nothing, its sessions gone unless the platform keeps them and the restart is not forced. A type
// the manager does not advertise is refused as not in its list, and an advertised type that is no restart as
// unsupported and listed.
func (s *Sim) managerReset(r *Request, now time.Time) Answer {
	f := s.writeRules.Forms
	rt, refused := s.resetType(r, s.writeRules.Manager, "Manager.Reset", managerResets, now)
	switch {
	case refused != nil:
		return *refused
	case !slices.Contains(managerResets, rt):
		s.record(r.Method, r.Path, "ResetType")
		return s.reply(f.Unsupported.V, now, "", "Manager.Reset")
	}
	a := s.reply(f.Done.V, now, "")
	s.reboot(false, rt != "ForceRestart", byManagerReset)
	return a
}

// itself runs do, which the controller does by itself, in the writer turn, unless it is down.
func (s *Sim) itself(do func()) {
	s.asOwn(func() {
		defer s.operate()()
		if !s.Down() {
			do()
		}
	})
}

// resetBy makes the reset r, which the controller makes by itself, as one that a client asks for: its own as the graceful
// restart of its manager, its computer's as an act of the machine's. The writer turn is held.
func (s *Sim) resetBy(r machine.Reset) machine.Result {
	if r.Class == machine.ControllerReset {
		s.reboot(false, true, byManagerReset)
		return machine.Result{Outcome: machine.Applied}
	}
	return s.actOn(r)
}

// ActOf is what a reset act does to computer c.
func ActOf(a platform.ResetAct, c string) machine.Act {
	switch a {
	case platform.ActOn:
		return machine.Power{Computer: c, Op: machine.On}
	case platform.ActOff:
		return machine.Power{Computer: c, Op: machine.Off}
	case platform.ActShutdown:
		return machine.Power{Computer: c, Op: machine.Shutdown}
	case platform.ActRestart:
		return machine.Power{Computer: c, Op: machine.Restart}
	case platform.ActNMI:
		return machine.Power{Computer: c, Op: machine.NMI}
	case platform.ActButton:
		return machine.Power{Computer: c, Op: machine.Button}
	case platform.ActHostReset:
		return machine.Reset{Target: c, Class: machine.HostReset}
	case platform.ActDCCycle:
		return machine.Reset{Target: c, Class: machine.DCCycle}
	case platform.ActDCCycleForced:
		return machine.Reset{Target: c, Class: machine.DCCycle, Forced: true}
	case platform.ActDCCycleOrSkip:
		return machine.Reset{Target: c, Class: machine.DCCycle, Skips: true}
	case platform.ActACCycle:
		return machine.Reset{Target: c, Class: machine.ACCycle}
	}
	return nil
}

// actFor is actOn for a client, on whichever surface it asked: the logs take what their models state for a reset of the computer
// that comes of it, which they do not for one that the controller makes by itself.
func (s *Sim) actFor(act machine.Act) machine.Result {
	reset, ok := act.(machine.Reset)
	if !ok || s.book == nil {
		return s.actOn(act)
	}
	reset.Skips = false // as the machine has it in its history
	s.book.asks(machine.Command{From: s.source(), Act: reset}, string(reset.Class))
	r := s.actOn(act)
	s.book.answered(r)
	return r
}

// actOn has the machine carry out act, a write's, from the controller, and gives its answer. An AC cycle, which takes
// the controller's own power, is handed on as the request ends, the controller down from now; with nowhere to hand it,
// it is not carried out.
func (s *Sim) actOn(act machine.Act) machine.Result {
	if r, ok := act.(machine.Reset); ok && r.Class == machine.ACCycle {
		if s.acCycle == nil {
			return machine.Result{Outcome: machine.Refused}
		}
		s.wmu.Lock()
		s.cycling, s.cycle = true, r.Target
		s.wmu.Unlock()
		return machine.Result{Outcome: machine.Applied}
	}
	return s.m.Do(machine.Command{From: s.source(), Act: act})
}

func (s *Sim) source() machine.Source { return machine.Source{Kind: machine.Controller, ID: s.id} }

// handOn hands on the AC cycle a request asked for, if one waits, once the request has given its turn. The controller
// stays down until the cycle is over: a hold some other act lets go of meanwhile does not bring it up.
func (s *Sim) handOn() {
	s.wmu.Lock()
	computer := s.cycle
	s.cycle = ""
	s.wmu.Unlock()
	if computer == "" {
		return
	}
	defer func() {
		s.wmu.Lock()
		s.cycling = false
		s.wmu.Unlock()
	}()
	s.acCycle(computer)
}

// Down says whether the controller is down: its machine without AC, itself out of the machine, held, its own image dark, or
// booting after a reset as of the node clock. The machine holds the power and the image; the controller holds only its boot.
func (s *Sim) Down() bool {
	s.wmu.Lock()
	until, held := s.downUntil, s.holding || s.cycling
	s.wmu.Unlock()
	snap := s.m.View()
	return held || unpowered(snap, s.out) || s.bricked(snap) || s.clk.Now().Before(until)
}

// bricked says whether a part holding the controller's own image is dark in snap.
func (s *Sim) bricked(snap machine.Instant) bool {
	return slices.ContainsFunc(s.own, func(part string) bool {
		_, dark := snap.Value(statekey.Faulted(part, statekey.FaultDark))
		return dark
	})
}

// unpowered says whether a controller reading snap has no power: its machine has lost AC, or holds absent, the key of the part
// that it is being out.
func unpowered(snap machine.Instant, absent statekey.Key) bool {
	return acOff(snap) || holds(snap, absent)
}

func acOff(snap machine.Instant) bool {
	v, _ := snap.Value(statekey.UnitPower)
	return v.Text == statekey.ACOff
}

func holds(snap machine.Instant, k statekey.Key) bool {
	_, held := snap.Value(k)
	return held
}
