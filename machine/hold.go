// SPDX-License-Identifier: BSD-3-Clause

package machine

import "github.com/sineferro/roost/platform/statekey"

// SetSignal holds a signal at a value the operator chose. With no text it releases the signal, to be sampled again at
// the next tick: from its hold or freeze where one stands, and else from its offset. An offset set under a hold shows
// once a release ends the hold.
type SetSignal struct{ Quantity, Text string }

func (a SetSignal) form(m *Core, _ Source) (scope, bool) {
	_, known := m.sig.ix[a.Quantity]
	return scope{}, known && (a.Text == "" || m.sig.graph.Takes(a.Quantity, a.Text))
}

// do holds a signal at a's text from now and at every tick. With no text it releases the signal to be sampled at the
// next tick: from its hold or freeze where one stands, which an offset set beneath it outlasts, and else from its
// offset.
func (a SetSignal) do(m *Core, tx *txn, _ Source) Result {
	k := statekey.Held(a.Quantity)
	if a.Text == "" {
		if _, ok := tx.get(k); !ok {
			k = statekey.Biased(a.Quantity)
		}
		tx.clear(k)
		return Result{}
	}
	tx.put(k, a.Text)
	if !m.kept(tx, m.sig.ix[a.Quantity]) {
		tx.put(statekey.Quantity(a.Quantity), a.Text)
	}
	return Result{}
}

// Freeze holds a signal at the reading it last had, as a sensor that stops updating does: valid, and read by
// everything derived from it.
type Freeze struct{ Quantity string }

func (a Freeze) form(m *Core, _ Source) (scope, bool) {
	// A signal never read has no reading to keep.
	return scope{}, m.sig.graph.Takes(a.Quantity, m.head.text(statekey.Quantity(a.Quantity)))
}

func (a Freeze) do(m *Core, tx *txn, _ Source) Result {
	tx.put(statekey.Held(a.Quantity), tx.text(statekey.Quantity(a.Quantity)))
	return Result{}
}

// Offset adds By, decimal text, to each reading the model gives a signal from the next tick, as a sensor reading out of
// its range does; what reads the signal follows it. Neither a count nor a hysteresis takes one, nor a signal that the
// offset could drive past the range a number can be written in, from the value it was given where it is an input given one.
type Offset struct{ Quantity, By string }

func (a Offset) form(m *Core, _ Source) (scope, bool) {
	return scope{}, m.sig.graph.Shifts(a.Quantity, a.By, m.head.text(statekey.Input(a.Quantity)))
}

func (a Offset) do(m *Core, tx *txn, _ Source) Result {
	tx.put(statekey.Biased(a.Quantity), a.By)
	return Result{}
}

// SetInput gives an input signal the value something outside the machine has it at, decimal text, to read from the next
// tick until it is given another. With no text it takes that value back, so that the signal reads its constant and the physics
// go by what the machine itself makes of it. It is no fault, and a hold, a freeze or an offset stands over it. It takes nothing
// by which the signal's offset would drive it past the range a number can be written in.
type SetInput struct{ Quantity, Text string }

func (a SetInput) form(m *Core, _ Source) (scope, bool) {
	by := m.head.text(statekey.Biased(a.Quantity))
	_, input := m.pl.known[statekey.Input(a.Quantity)]
	return scope{}, input && (a.Text == "" || m.sig.graph.Takes(a.Quantity, a.Text)) &&
		(by == "" || m.sig.graph.Shifts(a.Quantity, by, a.Text))
}

func (a SetInput) do(m *Core, tx *txn, _ Source) Result {
	k := statekey.Input(a.Quantity)
	if a.Text == "" {
		tx.clear(k)
		return Result{}
	}
	tx.put(k, a.Text)
	return Result{}
}

// SetInputs sets many inputs at one instant, each as SetInput does: all of them, or none where one would be refused. No signal
// is named twice.
type SetInputs struct{ Inputs []SetInput }

func (a SetInputs) form(m *Core, from Source) (scope, bool) {
	named := map[string]bool{}
	for _, in := range a.Inputs {
		if _, ok := in.form(m, from); !ok || named[in.Quantity] {
			return scope{}, false
		}
		named[in.Quantity] = true
	}
	return scope{}, len(named) > 0
}

func (a SetInputs) do(m *Core, tx *txn, from Source) Result {
	for _, in := range a.Inputs {
		in.do(m, tx, from)
	}
	return Result{}
}
