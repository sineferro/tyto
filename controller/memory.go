// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"slices"
	"time"

	"github.com/sineferro/tyto/controller/update"
	"github.com/sineferro/tyto/machine"
)

// Memory is what a controller holds of its own, apart from the machine, that its reads show, as it stood when it was taken:
// its settings and the identify state, the logs it grows, its event subscriptions, its Tasks, the boot store that no boot
// takes, and what its tags are drawn under. The accounts and the sessions are no part of it, since a stale surface judges
// and shows those as they are.
type Memory struct {
	store    []StoredValue // with the identify state and the clock at their places
	logs     []*grown
	subs     []*subscription
	captured [][]byte // the subscriptions captured that it still held
	tasks    []update.Task
	moved    []machine.Key // the quantities held apart that had moved, sorted
	tagKey   []byte
	aside    AsideBoot
	clock    reading   // the controller's clock as it was set
	at       time.Time // and what it showed
}

// Remembering is a view that holds the memory of each controller, by id, which a read on it shows in place of what that
// controller holds now; nil for a controller it holds none of.
type Remembering interface {
	Memory(id string) *Memory
}

// Memory is what the controller holds now. What a reader of it then reads of the machine is no older.
func (s *Sim) Memory() *Memory {
	m := &Memory{moved: s.apart.held(), tagKey: s.tagKey()}
	s.book.remember(m)
	if s.updates != nil {
		m.tasks = s.updates.Tasks()
	}
	now := s.clk.Now()
	m.clock = s.clock.at(now)
	m.at = m.clock.tell(now)
	s.wmu.Lock()
	defer s.wmu.Unlock()
	// The identify state is settled here: the copy goes on being read past the end of one that was set for a time.
	m.store = s.ipmi.chassis.over(s.ipmi.chassis.Identify.Path, slices.Clone(s.store), now)
	m.aside = s.ipmi.boot.asideNow()
	return m
}

// remembered is the controller's memory that a read as of snap shows, nil where it shows what the controller holds now.
func (s *Sim) remembered(snap machine.Instant) *Memory {
	if v, ok := beneath(snap).(Remembering); ok {
		return v.Memory(s.id)
	}
	return nil
}

// remember has m hold the logs and the subscriptions as they are now.
func (b *logbook) remember(m *Memory) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.sync()
	for _, g := range b.logs {
		c := *g // the entries added are appended to and cut, never changed in place
		m.logs = append(m.logs, &c)
	}
	if b.sent != nil {
		m.subs, m.captured = slices.Clone(b.sent.subs), slices.Clone(b.sent.captured)
	}
}
