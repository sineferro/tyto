// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"slices"
	"sync"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
)

// apart tells which quantities of the places held apart have moved from the value they were captured with. Safe for
// concurrent use.
type apart struct {
	m     machine.Machine
	until map[statekey.Key]string

	mu sync.Mutex
	// moved are the keys that had moved as of since, each other then at its captured value: any change after it is a move.
	moved map[statekey.Key]bool
	since uint64
}

// newApart follows the keys of until on m, a key already moved where m does not hold its captured value; nil where
// until is empty.
func newApart(m machine.Machine, until map[statekey.Key]string) *apart {
	if len(until) == 0 {
		return nil
	}
	a := &apart{m: m, until: until}
	a.follow(nil)
	return a
}

// follow makes ks, and every key m does not hold at its captured value, the keys that moved, following m from its
// present state.
func (a *apart) follow(ks []statekey.Key) {
	snap := a.m.View()
	a.moved, a.since = map[statekey.Key]bool{}, snap.Seq()
	for k := range a.until {
		if v, ok := snap.Value(k); !ok || !a.captured(k, v) {
			a.moved[k] = true
		}
	}
	for _, k := range ks {
		a.moved[k] = true
	}
}

// hasMoved says whether k has moved. It requires a.mu held.
func (a *apart) hasMoved(k statekey.Key) bool { return a.moved[k] || a.m.LastChange(k) > a.since }

func (a *apart) captured(k statekey.Key, v machine.Value) bool {
	return v == machine.Value{Text: a.until[k], Validity: machine.Valid}
}

// holds says whether k has not moved from its captured value since the start or the last restore.
func (a *apart) holds(k statekey.Key) bool {
	if a == nil {
		return false
	}
	if _, ok := a.until[k]; !ok {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return !a.hasMoved(k)
}

// unmoved says whether k, the quantity of a place held apart, had not moved as of view.
func (s *Sim) unmoved(k statekey.Key, view View) bool {
	if m := s.remembered(view); m != nil {
		_, moved := slices.BinarySearch(m.moved, k)
		return !moved
	}
	return s.apart.holds(k)
}

// held are the keys that moved, sorted.
func (a *apart) held() []statekey.Key {
	if a == nil {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []statekey.Key
	for k := range a.until {
		if a.hasMoved(k) {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out
}

// check takes ks only where each is a key held apart, once.
func (a *apart) check(ks []statekey.Key) error {
	seen := map[statekey.Key]bool{}
	for _, k := range ks {
		if a == nil || seen[k] {
			return ErrDurable
		}
		if _, ok := a.until[k]; !ok {
			return ErrDurable
		}
		seen[k] = true
	}
	return nil
}

// fit is ks without the keys a holds no place apart for.
func (a *apart) fit(ks []statekey.Key) []statekey.Key {
	return slices.DeleteFunc(slices.Clone(ks), func(k statekey.Key) bool {
		if a == nil {
			return true
		}
		_, ok := a.until[k]
		return !ok
	})
}

// commit makes ks, and every key the machine does not hold at its captured value, the keys that moved, following the
// machine from its present state: a list saved at another level, or before moves were kept, need not name them all.
func (a *apart) commit(ks []statekey.Key) {
	if a == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.follow(ks)
}
