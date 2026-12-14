// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/machine"
)

// Lockdown sets or clears the controller's lockdown. It must not be called from within a request.
func (s *Sim) Lockdown(on bool) {
	defer s.operate()()
	s.wmu.Lock()
	defer s.wmu.Unlock()
	s.locked = on
}

// StopReports stops the refresh of the controller's metric report entries, as a report service that hangs does: each
// holds its value and Timestamp, with nothing to say it is stale, while the machine and every live read move on. A resume,
// or the controller's reset or restore, has them refresh again from the first refresh due after it. A controller that
// holds no entry answers ErrNoReports.
func (s *Sim) StopReports(stop bool) error {
	if s.rep == nil {
		return ErrNoReports
	}
	return s.rep.stop(stop)
}

// Reset is the controller's own reset. It must not be called from within a request, which resets by reboot.
func (s *Sim) Reset() {
	defer s.operate()()
	s.reboot(false)
}

// FactoryDefault is a reset that also clears the lockdown and empties the configuration store. The unmodelled
// writes stay listed: they describe the run, not the controller. It must not be called from within a request,
// which resets by reboot.
func (s *Sim) FactoryDefault() {
	defer s.operate()()
	s.reboot(true)
}

// Hold takes the controller down, answering nothing, once each write under way has ended; a write still waiting its
// turn is not taken. It stays down until the returned func is called, which boots it where reboot is set. That
// makes a change to the machine around the controller one step to its clients. It must not be called from within a
// request.
func (s *Sim) Hold() func(reboot bool) {
	s.wmu.Lock()
	s.holding = true
	s.wmu.Unlock()
	give := s.operate()
	return func(reboot bool) {
		defer give()
		if reboot {
			s.reboot(false)
		}
		s.wmu.Lock()
		s.holding = false
		s.wmu.Unlock()
	}
}

// Continue has the controller go on where from left off, as the one that replaces it at another level of its node: it
// takes from's request log, and the count of entries the log gave way, in place of its own, and boots for what is left
// of from's boot. from must answer no more requests. It must not be called from within a request.
func (s *Sim) Continue(from *Sim) {
	if s.t != nil && from.t != nil {
		from.t.mu.Lock()
		log := make([]*logged, len(from.t.log))
		for i, e := range from.t.log {
			c := *e
			log[i] = &c
		}
		size, dropped := from.t.logBytes, from.t.dropped
		from.t.mu.Unlock()
		s.t.mu.Lock()
		s.t.log, s.t.logBytes, s.t.dropped = log, size, dropped
		s.t.mu.Unlock()
	}
	s.carryUpdates(from)
	from.wmu.Lock()
	until := from.downUntil
	from.wmu.Unlock()
	if !until.After(s.clk.Now()) {
		return
	}
	if s.rep != nil {
		s.rep.pause(until)
	}
	s.wmu.Lock()
	defer s.wmu.Unlock()
	s.downUntil = until
}

// reboot drops the sessions and boots the controller; from its factory defaults where factory is set.
func (s *Sim) reboot(factory bool) {
	s.abandon(s.upd.lose())
	if s.t != nil {
		s.t.mu.Lock()
		s.t.live = nil
		s.t.byKey = map[[32]byte]*session{}
		s.t.mu.Unlock()
		if factory {
			s.factoryAccounts()
		}
	}
	until := s.clk.Now().Add(s.boot)
	if s.rep != nil {
		s.rep.pause(until)
	}
	s.wmu.Lock()
	s.downUntil = until
	s.wmu.Unlock()
	// A controller whose own image is dark does not boot, so its reset realises nothing.
	if s.id != "" && !s.bricked(s.m.View()) {
		own := machine.Reset{Target: s.id, Class: machine.ControllerReset}
		r := s.m.Do(machine.Command{From: machine.Source{Kind: machine.Controller, ID: s.id}, Act: own})
		// An unwired controller is a fault of the platform, not of a client; a node with no power is no fault.
		if r.Outcome != machine.Applied && r.Constraint != machine.ACOff {
			panic("controller: the machine did not take the controller's own reset")
		}
	}
	s.wmu.Lock()
	if factory {
		s.store, s.locked = nil, false
	}
	s.wmu.Unlock()
	if s.rebooted != nil {
		s.rebooted()
	}
}

// resetTarget is the system r resets, and whether it is a reset: a POST of a modelled system's reset action.
func (s *Sim) resetTarget(r *Request) (string, bool) {
	sys, ok := strings.CutSuffix(r.Path, "/Actions/ComputerSystem.Reset")
	if !ok || r.Method != http.MethodPost {
		return "", false
	}
	_, ok = s.w.Systems[sys]
	return sys, ok
}

// resetType is the type a reset action's body names, of those the resource at owner advertises for action, or the
// family's refusal: a body naming anything but one ResetType, one not a string, or one not advertised. A resource
// that advertises none takes those of fallback.
func (s *Sim) resetType(r *Request, owner, action string, fallback []string, now time.Time) (string, *Answer) {
	f := s.w.Forms
	props := written(r.Write)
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
	vals := fallback
	res, _ := s.src.Captured(owner)
	if at, err := redfish.Locate(res.Body, "/Actions/#"+action+"/ResetType@Redfish.AllowableValues"); err == nil {
		vals = nil
		_ = json.Unmarshal(res.Body[at.Start:at.End], &vals)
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
	if a, acted := s.actBy(s.w.Resets, r, snap); acted {
		return a
	}
	s.record(r.Method, r.Path, "ResetType")
	return s.reply(s.w.Forms.Unsupported.V, snap.Now(), "", "ComputerSystem.Reset")
}

// managerResets are the manager reset types that restart a controller.
var managerResets = []string{"GracefulRestart", "ForceRestart"}

// managerReset is the controller's reset of itself by its manager's action: answered, then the controller is down
// for its boot, answering nothing, its sessions gone. A type the manager does not advertise is refused as not in its
// list, and an advertised type that is no restart as unsupported and listed.
func (s *Sim) managerReset(r *Request, now time.Time) Answer {
	f := s.w.Forms
	rt, refused := s.resetType(r, s.w.Manager, "Manager.Reset", managerResets, now)
	switch {
	case refused != nil:
		return *refused
	case !slices.Contains(managerResets, rt):
		s.record(r.Method, r.Path, "ResetType")
		return s.reply(f.Unsupported.V, now, "", "Manager.Reset")
	}
	a := s.reply(f.Done.V, now, "")
	s.reboot(false)
	return a
}

// Down says whether the controller is down: its machine without AC, held, its own image dark, or booting after a reset as
// of the node clock. The machine holds the power and the image; the controller holds only its boot.
func (s *Sim) Down() bool {
	s.wmu.Lock()
	until, held := s.downUntil, s.holding
	s.wmu.Unlock()
	snap := s.m.View()
	return held || unpowered(snap) || s.bricked(snap) || s.clk.Now().Before(until)
}

// bricked says whether a part holding the controller's own image is dark in snap.
func (s *Sim) bricked(snap machine.Instant) bool {
	return slices.ContainsFunc(s.own, func(part string) bool {
		_, dark := snap.Value(machine.Faulted(part, machine.FaultDark))
		return dark
	})
}

// unpowered says whether a controller reading snap has no power: its machine has lost AC.
func unpowered(snap machine.Instant) bool {
	v, ok := snap.Value(machine.UnitPower)
	return ok && v.Text == machine.ACOff
}
