// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/machine"
)

// Durable is a controller's state as a snapshot keeps it: its configuration store, its report entries and its
// lockdown. Its readiness is not kept: a restored controller is ready, unless its machine has no AC.
//
// A restore resumes the state at the controller's now: what is pending (an account's lock and its failure window)
// keeps what was left of it at Saved, and history (a report entry's instant) keeps its instant, even one after now.
type Durable struct {
	// Saved is the instant the state was saved at, on the clock of its instants; zero for state of the restoring
	// controller's own now.
	Saved    time.Time
	Store    []Kept
	Reports  []Held
	Lockdown bool
	// Accounts are the controller's accounts: those created, and those configured whose password or lockout the
	// controller holds. The snapshot bears credentials: each password's digest.
	Accounts []Created
	// NextAccount is the id the next account created takes, so no id is given twice.
	NextAccount int
	// Moved are the quantities of the places held apart that have moved since they were captured, sorted.
	Moved []machine.Key
}

// Created is one account as a snapshot keeps it: its password only as a digest, and its lockout.
type Created struct {
	ID, UserName, RoleID string
	Configured           bool // one of the accounts the controller was configured with
	Enabled              bool
	Digest               []byte
	Failures             int       // consecutive failed logins
	Failed               time.Time // the last of them
	LockedUntil          time.Time // the end of its lock; zero for none
}

// Kept is one value of the configuration store.
type Kept struct {
	Place
	Value json.RawMessage
}

// Held is one report entry as of its last refresh.
type Held struct {
	ID    string
	Value machine.Value
	At    time.Time
}

// ErrDurable is the error Restore returns for state this controller could not have saved.
var ErrDurable = errors.New("controller: durable state this controller could not hold")

// Save is the controller's durable state.
func (s *Sim) Save() Durable {
	d := Durable{Saved: s.clk.Now()}
	if s.rep != nil {
		d.Reports = s.rep.Held()
	}
	d.Moved = s.apart.held()
	// The accounts are read first: a request holds the table while it lists an unmodelled write, which takes wmu.
	d.Accounts, d.NextAccount = s.savedAccounts()
	s.wmu.Lock()
	defer s.wmu.Unlock()
	d.Lockdown = s.locked
	for _, k := range s.store {
		d.Store = append(d.Store, Kept{Place: k.Place, Value: slices.Clone(k.Value)})
	}
	return d
}

// Restore replaces the controller's durable state with d, whole, or refuses it and changes nothing. A value is
// taken only as a PATCH would take it, and the report entries only as the controller's whole set. It must not be
// called from within a request.
func (s *Sim) Restore(d Durable) error {
	p, err := s.Prepare(d)
	if err != nil {
		return err
	}
	s.Commit(p)
	return nil
}

// Fit is d, saved by a controller of another level, with only the moves this controller can take: a quantity it holds
// no place apart for has no captured literal to leave, so its move is dropped.
func (s *Sim) Fit(d Durable) Durable {
	d.Moved = s.apart.fit(d.Moved)
	return d
}

// Prepared is a durable state the controller has checked, and would take. Commit it once: committing makes its parts
// the live state, which then moves on.
type Prepared struct {
	reports  []Held
	store    []Kept
	accounts []*account // nil when the controller holds none
	next     int
	lockdown bool
	moved    []machine.Key
}

// Prepare checks d as Restore does, changing nothing: a restored controller is ready, so a state refused here
// never ends a boot. Commit lands what it returns.
func (s *Sim) Prepare(d Durable) (Prepared, error) {
	if s.w == nil && (len(d.Store) > 0 || d.Lockdown) || s.rep == nil && len(d.Reports) > 0 {
		return Prepared{}, ErrDurable
	}
	store, err := s.restorable(d.Store)
	if err != nil {
		return Prepared{}, err
	}
	var since time.Duration
	if !d.Saved.IsZero() {
		since = s.clk.Now().Sub(d.Saved)
	}
	accounts, next, err := s.restorableAccounts(d.Accounts, d.NextAccount, since)
	if err != nil {
		return Prepared{}, err
	}
	if s.rep != nil {
		if err := s.rep.prepare(d.Reports); err != nil {
			return Prepared{}, err
		}
	}
	if err := s.apart.check(d.Moved); err != nil {
		return Prepared{}, err
	}
	return Prepared{reports: slices.Clone(d.Reports), store: store, accounts: accounts, next: next, lockdown: d.Lockdown,
		moved: slices.Clone(d.Moved)}, nil
}

// Commit makes p the controller's durable state. It cannot fail: what Prepare read is fixed once the controller is
// made, or moves only forward. It must not be called from within a request.
func (s *Sim) Commit(p Prepared) {
	defer s.operate()()
	if s.rep != nil {
		s.rep.commit(p.reports)
	}
	s.apart.commit(p.moved)
	if p.accounts != nil {
		s.restoreAccounts(p.accounts, p.next)
	}
	s.wmu.Lock()
	defer s.wmu.Unlock()
	s.store, s.locked, s.downUntil = p.store, p.lockdown, time.Time{}
}

// restorable is ks as the store holds them, or ErrDurable for one a PATCH could not have stored.
func (s *Sim) restorable(ks []Kept) ([]Kept, error) {
	seen := map[Place]bool{}
	var store []Kept
	for _, k := range ks {
		p, ok := s.w.Properties[k.Place]
		res, held := s.src.Captured(k.Path)
		kept := p.Class == WriteStored || p.Class == WriteActed
		if !ok || !kept || p.ReadOnly || seen[k.Place] || !held || res.Status/100 != 2 || len(k.Value) > MaxValue ||
			len(bytes.Trim(k.Value, ws)) != len(k.Value) || !redfish.Settable(k.Value) || !lands(res.Body, k.Pointer) {
			return nil, ErrDurable
		}
		prop := Property{Pointer: k.Pointer, Value: k.Value}
		if s.refusal(prop, holds(res.Body, []Property{prop})[0]) != nil {
			return nil, ErrDurable
		}
		seen[k.Place] = true
		store = append(store, Kept{Place: k.Place, Value: slices.Clone(k.Value)})
	}
	return store, nil
}

// keep puts each of ks in the configuration store, over any value at its place.
func (s *Sim) keep(ks []Kept) {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	for _, k := range ks {
		i := slices.IndexFunc(s.store, func(o Kept) bool { return o.Place == k.Place })
		if i < 0 {
			s.store = append(s.store, Kept{Place: k.Place, Value: slices.Clone(k.Value)})
		} else {
			s.store[i].Value = slices.Clone(k.Value)
		}
	}
}
