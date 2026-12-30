// SPDX-License-Identifier: BSD-3-Clause

// Package fault holds the protocol faults armed on a node: which are in force, which of them applies to a request, and
// how often each did. The surfaces share one table, its ids and its bound. What a fault does and which requests it matches
// are for the surface whose kind of fault it is, so this package knows no protocol.
package fault

import (
	"crypto/rand"
	"errors"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/tyto/internal/draw"
)

// Fault is one surface's fault. Its type says which surface that is.
type Fault interface {
	// When is the rule that says when it applies.
	When() Rule
	// Valid says whether the surface can apply it, its rule included.
	Valid() bool
	// Clone shares no memory with the fault.
	Clone() Fault
}

// Rule is when a fault applies to the requests it matches. A fault embeds it, so that these fields are its own.
type Rule struct {
	Probability float64 // of a match applying, in (0, 1]
	Count       int     // the most times it applies; 0 for no limit
	// After and For are its window on the node clock, from when it was added; For 0 leaves it open.
	After, For time.Duration
}

// When is r itself, which a fault that embeds a Rule gets for its interface.
func (r Rule) When() Rule { return r }

// Valid says whether each part of the rule is in range.
func (r Rule) Valid() bool {
	return r.Probability > 0 && r.Probability <= 1 && r.Count >= 0 && r.After >= 0 && r.For >= 0
}

// The bounds on a table, and on the delay that a fault of any surface may ask for.
const (
	MaxFaults = 64
	MaxDelay  = 24 * time.Hour
)

var (
	errFault = errors.New("fault: not a fault its surface can apply")
	// ErrFull is a fault the table has no room for.
	ErrFull    = errors.New("fault: the table is full")
	errNoFault = errors.New("fault: no such fault")
)

// Listed is a fault as the table holds it.
type Listed struct {
	ID      int
	Fault   Fault
	Added   time.Time // on the node clock
	Applied int
	Holding int // connections it holds now
}

// Table is the faults of a node, changed while it serves. Which matches apply is drawn from its seed, so a run with the
// same seed and the same requests applies the same faults. It is safe for concurrent use.
type Table struct {
	clk  clock.Clock
	seed []byte

	mu   sync.Mutex
	next int
	set  []*entry
}

type entry struct {
	Listed
	matched uint64 // matches seen, the index of each one's draw
}

// New returns an empty table on clk, drawing from seed; an empty seed draws one from the system.
func New(clk clock.Clock, seed []byte) (*Table, error) {
	seed = slices.Clone(seed)
	if len(seed) == 0 {
		seed = make([]byte, 32)
		if _, err := rand.Read(seed); err != nil {
			return nil, err
		}
	}
	return &Table{clk: clk, seed: seed}, nil
}

// Seed is what the table draws from, for what else a surface's faults draw.
func (t *Table) Seed() []byte { return t.seed }

// Clock is the clock its windows are on.
func (t *Table) Clock() clock.Clock { return t.clk }

// Add adds f, applying from now, and returns it as listed.
func (t *Table) Add(f Fault) (Listed, error) {
	if !f.Valid() {
		return Listed{}, errFault
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.set) >= MaxFaults {
		return Listed{}, ErrFull
	}
	t.next++
	e := &entry{Listed: Listed{ID: t.next, Fault: f.Clone(), Added: t.clk.Now()}}
	t.set = append(t.set, e)
	return e.copied(), nil
}

// copied is e as listed, sharing nothing with the table.
func (e *entry) copied() Listed {
	l := e.Listed
	l.Fault = l.Fault.Clone()
	return l
}

// List is every fault the table holds, oldest first.
func (t *Table) List() []Listed {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]Listed, 0, len(t.set))
	for _, e := range t.set {
		out = append(out, e.copied())
	}
	return out
}

// Clear removes the fault id.
func (t *Table) Clear(id int) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	i := slices.IndexFunc(t.set, func(e *entry) bool { return e.ID == id })
	if i < 0 {
		return errNoFault
	}
	t.set = slices.Delete(t.set, i, i+1)
	return nil
}

// ClearAll removes every fault.
func (t *Table) ClearAll() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.set = nil
}

// Match is the fault that applies to a request now, with its id, if one does: the first added of those that are an F and
// that matches says match the request, and whose draw for this match comes up. A draw that does not come up uses none of
// the fault's count; a fault that is not carried out after all uses its draw, and gives its count back through Unapply.
func Match[F Fault](t *Table, matches func(F) bool) (f F, id int, ok bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.clk.Now()
	for _, e := range t.set {
		f, ours := e.Fault.(F)
		if !ours {
			continue
		}
		r := f.When()
		from := e.Added.Add(r.After)
		if r.Count > 0 && e.Applied >= r.Count || !matches(f) || now.Before(from) ||
			r.For > 0 && !now.Before(from.Add(r.For)) {
			continue
		}
		n := e.matched
		e.matched++
		if r.Probability < 1 && t.draw(e.ID, n) >= r.Probability {
			continue
		}
		e.Applied++
		return f.Clone().(F), e.ID, true
	}
	return f, 0, false
}

// Unapply gives back the count the fault id applied to a request it did not answer after all.
func (t *Table) Unapply(id int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, e := range t.set {
		if e.ID == id && e.Applied > 0 {
			e.Applied--
		}
	}
}

// Holds counts a connection the fault id holds, or no longer holds; a cleared fault counts nothing.
func (t *Table) Holds(id, by int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, e := range t.set {
		if e.ID == id {
			e.Holding += by
		}
	}
}

// draw is the fault id's draw for its nth match, in [0, 1): keyed by the seed, so it is the same in every run.
func (t *Table) draw(id int, n uint64) float64 {
	return draw.Unit(t.seed, "fault-draw", strconv.Itoa(id), strconv.FormatUint(n, 10))
}
