// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"bytes"
	"slices"

	"github.com/sineferro/tyto/machine/vm/efivars"
)

// addressed is the VM's cards, each at the address that it has now.
func (v *VM) addressed() []Card {
	v.mu.Lock()
	out := slices.Clone(v.cards)
	v.mu.Unlock()
	if v.cfg.Address == nil {
		return out
	}
	for i, c := range out {
		if mac, ok := v.cfg.Address(c.ID); ok && ValidMAC(mac) {
			out[i].MAC = mac
		}
	}
	return out
}

// cardsName is the variable that holds the addresses that the store's entries have of the cards, once they were others than the
// VM was opened with: the store outlives the VM.
const cardsName = "TytoCards"

// readdress has the store's cards be next, which are as many: in st, each boot entry of a card at its old address is at the new
// one, in its place in the boot order: the firmware would make another beside it, and put that last. The store lock is held.
func (s *store) readdress(st *efivars.Store, next []Card) {
	now := addresses(next)
	was, ok := st.Get(markGUID, cardsName)
	if !ok || len(was) != len(now) {
		was = addresses(s.opened)
	}
	s.cards = next
	if bytes.Equal(was, now) {
		return
	}
	for _, o := range st.Options() {
		nodes, at, ok := placeOf(o.Path)
		if !ok || at.device != netCard || at.index >= len(next) || !is(nodes[2], typeMessage, subMAC) ||
			!bytes.HasPrefix(nodes[2].Data, was[6*at.index:][:6]) {
			continue
		}
		nodes[2].Data = slices.Concat(now[6*at.index:][:6], nodes[2].Data[6:])
		o.Path = efivars.PathOf(nodes...)
		st.Set(efivars.Global, bootName(o.Number), varAttrs, o.Bytes())
	}
	st.Set(markGUID, cardsName, varAttrs&^4, now)
}

func addresses(cards []Card) []byte {
	var out []byte
	for _, c := range cards {
		out = append(out, c.MAC[:]...)
	}
	return out
}
