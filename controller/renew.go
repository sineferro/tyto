// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"cmp"
	"slices"
	"strconv"
	"time"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
)

// made is what a controller was made with that its durable state goes on from: who may log in.
type made struct {
	accounts []SavedAccount
	next     int
	users    []SavedAccount // of IPMI, where they are a table of their own
	nextUser int
}

func (s *Sim) start() (m made) {
	if s.table != nil && s.writeRules != nil {
		m.accounts, m.next = s.table.saved()
		if s.split() {
			m.users, m.nextUser = s.ipmi.users.saved()
		}
	}
	return m
}

// Renew makes the controller another one of its kind, which has never been used: its accounts are those that it was made with,
// its logs are empty, and nothing else that a client or a run left is in it, the certificates that a factory default keeps among
// it. Its settings are those captured, as a client reads them on one that nobody has set. What the simulator tells of the run,
// the requests and the unmodelled writes, stays. The holder of a Hold calls it, after the act that put the part in, and has the
// controller boot by AC then where it has power.
func (s *Sim) Renew() {
	if u := cmp.Or(s.updates, s.carried); u != nil {
		u.CatchUp() // the act may have cut one, whose outcome its run then tells
	}
	s.discard()
	certified := s.recertified()
	p := Prepared{reports: s.reports.fresh(), logs: s.book.blank()}
	var err, bad error
	p.accounts, p.next, err = s.restorableAccounts(s.table, s.made.accounts, s.made.next, 0)
	if s.split() {
		p.users, p.nextUser, bad = s.restorableAccounts(s.ipmi.users, s.made.users, s.made.nextUser, 0)
	}
	if err != nil || bad != nil {
		panic("controller: it cannot start with the accounts that it was made with")
	}
	s.commit(p)
	if s.table != nil {
		s.table.mu.Lock()
		s.table.clear()
		s.table.mu.Unlock()
	}
	// By the operator, who has the new one in hand: the machine may have no AC, when no controller reaches it.
	do := func(a machine.Act) { s.m.Do(machine.Command{From: machine.Source{Kind: machine.Operator}, Act: a}) }
	s.disarm(do)
	for _, a := range certified {
		do(a)
	}
}

// recertified is what the machine is to take as the certificates are again those captured: whether each collection holds any.
func (s *Sim) recertified() (acts []machine.Act) {
	if s.writeRules == nil {
		return nil
	}
	store := s.storeNow()
	for i := range s.writeRules.Certificates {
		c := &s.writeRules.Certificates[i]
		captured, held := s.members(c, store)
		if any := strconv.FormatBool(len(captured) > 0); c.Choice != "" && (len(held) > 0) != (len(captured) > 0) &&
			s.holdsNext(c) != any {
			acts = append(acts, machine.Choose{Component: c.Component, Choice: c.Choice, Slot: statekey.Pending, Value: any})
		}
	}
	return acts
}

// Renewed is d, of a controller that no level serves now, as another one of its kind has it.
func (d Durable) Renewed() Durable {
	out := Durable{Saved: d.Saved, Reports: d.Reports}
	for _, l := range d.Logs {
		out.Logs = append(out.Logs, blankLog(l.Name))
	}
	return out
}

// FirmwareChanged is d, of a controller that no level serves now, as a restart on other firmware leaves it, whose logs are those
// of l, nil for none.
func (d Durable) FirmwareChanged(l *platform.EventLog) Durable {
	if l == nil {
		return d
	}
	d.Logs = slices.Clone(d.Logs)
	for i, k := range d.Logs {
		if l.Logs[k.Name].FirmwareClears {
			d.Logs[i] = blankLog(k.Name)
		}
	}
	return d
}

func blankLog(name string) SavedLog { return SavedLog{Name: name, Next: 1, History: &LogHistory{}} }

// blank is each log as one that nothing was ever written to.
func (b *logbook) blank() (out []SavedLog) {
	if b != nil {
		for _, g := range b.logs {
			out = append(out, blankLog(g.Name))
		}
	}
	return out
}

// fresh is every entry with the present value of its quantity, as a controller that starts now has it.
func (r *Reports) fresh() []ReportValue {
	out := r.Held()
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range out {
		e := r.entries[out[i].ID]
		at := lastRefresh(r.clk.Now(), e.Every, e.phase)
		out[i].Value = cmp.Or(r.sources[statekey.Quantity(e.Of)], out[i].Value)
		out[i].At, out[i].Shown = at, time.Time{}
	}
	return out
}
