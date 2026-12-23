// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"slices"
	"sync"

	"github.com/sineferro/tyto/machine"
)

// apart follows the quantities of the places held apart, each from the value it was captured with to its first move.
// Safe for concurrent use.
type apart struct {
	m     machine.Machine
	until map[machine.Key]string

	mu    sync.Mutex
	seq   uint64
	moved map[machine.Key]bool
}

// newApart follows the keys of until on m, a key already moved where m does not hold its captured value; nil where
// until is empty.
func newApart(m machine.Machine, until map[machine.Key]string) *apart {
	if len(until) == 0 {
		return nil
	}
	a := &apart{m: m, until: until}
	a.follow(nil)
	return a
}

// follow makes ks, and every key m does not hold at its captured value, the keys that moved, following m from its
// present state.
func (a *apart) follow(ks []machine.Key) {
	snap := a.m.View()
	a.moved, a.seq = map[machine.Key]bool{}, snap.Seq()
	for k := range a.until {
		if v, ok := snap.Value(k); !ok || !a.captured(k, v) {
			a.moved[k] = true
		}
	}
	for _, k := range ks {
		a.moved[k] = true
	}
}

func (a *apart) captured(k machine.Key, v machine.Value) bool {
	return v == machine.Value{Text: a.until[k], Validity: machine.Valid}
}

// holds says whether k has not moved from its captured value since the start or the last restore.
func (a *apart) holds(k machine.Key) bool {
	if a == nil {
		return false
	}
	if _, ok := a.until[k]; !ok {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.sync()
	return !a.moved[k]
}

// unmoved says whether k, the quantity of a place held apart, had not moved as of snap.
func (s *Sim) unmoved(k machine.Key, snap machine.Instant) bool {
	if m := s.remembered(snap); m != nil {
		_, moved := slices.BinarySearch(m.moved, k)
		return !moved
	}
	return s.apart.holds(k)
}

// sync takes the batches since seq. Where the machine dropped them, whether a key moved and came back is unknown,
// so every key is taken as moved: following the machine is never a false answer.
func (a *apart) sync() {
	batches, _, whole := a.m.Events(a.seq)
	if !whole {
		for k := range a.until {
			a.moved[k] = true
		}
		a.seq = a.m.View().Seq()
		return
	}
	for _, b := range batches {
		if len(b.Events) == 0 {
			continue
		}
		for _, ev := range b.Events {
			if _, ok := a.until[ev.Key]; ok && (ev.Gone || !a.captured(ev.Key, ev.Value)) {
				a.moved[ev.Key] = true
			}
		}
		a.seq = b.Events[len(b.Events)-1].Seq
	}
}

// held are the keys that moved, sorted.
func (a *apart) held() []machine.Key {
	if a == nil {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.sync()
	var out []machine.Key
	for k := range a.moved {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// check takes ks only where each is a key held apart, once.
func (a *apart) check(ks []machine.Key) error {
	seen := map[machine.Key]bool{}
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
func (a *apart) fit(ks []machine.Key) []machine.Key {
	return slices.DeleteFunc(slices.Clone(ks), func(k machine.Key) bool {
		if a == nil {
			return true
		}
		_, ok := a.until[k]
		return !ok
	})
}

// commit makes ks, and every key the machine does not hold at its captured value, the keys that moved, following the
// machine from its present state: a list saved at another level, or before moves were kept, need not name them all.
func (a *apart) commit(ks []machine.Key) {
	if a == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.follow(ks)
}
