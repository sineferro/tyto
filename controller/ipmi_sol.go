// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"sync"

	"github.com/sineferro/tyto/internal/ipmi"
)

// serial is how serial over LAN is served: what is in force, which outlasts a reset of the controller, but for the mark that it
// is being set, which one ends, as does a reset of the computer or the loss of its power.
type serial struct {
	mu     sync.Mutex
	stated ipmi.SOLSettings
	now    ipmi.SOLSettings
	set    bool // now was set, so that it outlasts stated
	// As the mark was set: the controller's life, and the computer's resets.
	life   uint64
	resets string
}

// SOL is how serial over LAN is served, zero where it is not.
func (i IPMITable) SOL() ipmi.SOLSettings {
	s := i.s
	if s.serial == nil {
		return ipmi.SOLSettings{}
	}
	life, resets := s.lives.Load(), s.chassis.resets(s.m.View())
	s.serial.mu.Lock()
	defer s.serial.mu.Unlock()
	return s.serial.at(life, resets)
}

// at is what is in force in a life of the controller and after so many resets of the computer. It requires c.mu held.
func (c *serial) at(life uint64, resets string) ipmi.SOLSettings {
	out := c.now
	out.InProgress = out.InProgress && c.life == life && c.resets == resets
	return out
}

// SetSOL changes how serial over LAN is served, as change does where it gives no error. Like one of the channel, the write is
// refused with ipmi.ErrBusy while an update locks writes.
func (i IPMITable) SetSOL(change func(*ipmi.SOLSettings) error) error {
	return i.write(func() error {
		s := i.s
		if s.serial == nil {
			return ipmi.ErrState
		}
		if _, refused := s.lockedOut(false, s.clk.Now()); refused {
			return ipmi.ErrBusy
		}
		c, life, resets := s.serial, s.lives.Load(), s.chassis.resets(s.m.View())
		c.mu.Lock()
		defer c.mu.Unlock()
		before := c.at(life, resets)
		after := before
		if err := change(&after); err != nil {
			return err
		}
		c.now, c.life, c.resets = after, life, resets
		before.InProgress = after.InProgress
		c.set = c.set || after != before
		return nil
	})
}

// SetSOLAccess says whether a user may activate serial over LAN.
func (i IPMITable) SetSOLAccess(id uint8, on bool) error {
	return i.change(id, false, func(_ *table, a *account) error {
		a.noSOL = !on
		return nil
	})
}

// held is what was set, nil for nothing.
func (c *serial) held() *ipmi.SOLSettings {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.set {
		return nil
	}
	out := c.now
	out.InProgress = false
	return &out
}

// check takes what held gave.
func (c *serial) check(kept *ipmi.SOLSettings) error {
	if kept != nil && (c == nil || !kept.Valid()) {
		return ErrDurable
	}
	return nil
}

// restore puts kept in force, or what was stated where it is nil.
func (c *serial) restore(kept *ipmi.SOLSettings) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.now, c.set = c.stated, kept != nil; c.set {
		c.now = *kept
	}
}
