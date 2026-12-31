// SPDX-License-Identifier: BSD-3-Clause

package machine

import (
	"cmp"
	"encoding/hex"
	"iter"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/sineferro/libhootl/hwid"
	"github.com/sineferro/roost/identity"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/internal/framing"
	"github.com/sineferro/tyto/machine/backend"
)

// bodied are the controllers that part is, sorted; none for any other part.
func (m *Core) bodied(part string) []string {
	var out []string
	for ctl, p := range m.pl.bodies {
		if p == part {
			out = append(out, ctl)
		}
	}
	slices.Sort(out)
	return out
}

// out says whether the part that controller is is out of the machine, as it then has no power.
func (m *Core) out(get func(statekey.Key) (Value, bool), controller string) bool {
	part, has := m.pl.bodies[controller]
	if !has {
		return false
	}
	_, out := get(statekey.Faulted(part, statekey.FaultAbsent))
	return out
}

// unplug cuts what the controllers that are among parts write into other parts, as their loss of power does, and the media that
// they serve. An install is the computer's, which goes on.
func (m *Core) unplug(tx *txn, parts []string) {
	for _, part := range parts {
		for _, ctl := range m.bodied(part) {
			m.interrupt(tx, slices.DeleteFunc(slices.Clone(m.pl.flashes[ctl]), func(p string) bool { return m.awaits(tx, p) }))
		}
	}
	m.serve(tx, parts)
}

// serve has the backends of the computers of the controllers among parts told of the media that these serve now.
func (m *Core) serve(tx *txn, parts []string) {
	for _, part := range parts {
		for _, ctl := range m.bodied(part) {
			if computer := m.hw.Wiring[ctl].Power; computer != "" {
				m.told(tx, computer, backend.Media)
			}
		}
	}
}

// swapped has a new controller be at part: it holds the serial number and the numbers of places that a gives, and nothing that
// the one before it held for its computer, which is the media that it had attached and the settings that it had staged.
func (m *Core) swapped(tx *txn, a Replace) {
	serial := statekey.Serial(a.Component)
	if m.parts.begun[serial] == (Value{}) {
		tx.put(serial, unpadded(a.Serial)) // a row's is written by renew, as the row has it
	}
	tx.put(Renumbered(serial), "")
	for _, k := range slices.Sorted(maps.Keys(a.Places)) {
		v, has := m.head.Value(k)
		if text := WrittenAs(k, v.Text, a.Places[k]); !has || v.Text != text {
			tx.put(k, text)
		}
		tx.put(Renumbered(k), "")
	}
	for _, ctl := range m.bodied(a.Component) {
		computer := m.hw.Wiring[ctl].Power
		if computer == "" {
			continue
		}
		for _, k := range tx.keys(statekey.MediaKey, computer) {
			tx.drop(k)
		}
		if m.hosts[computer].SettingsPart == a.Component {
			for _, k := range tx.keys(statekey.StagedKey, computer) {
				tx.drop(k)
			}
		}
	}
}

// Controllers are the controllers that part is or carries, sorted: those that lose their power as it goes out.
func (m *Core) Controllers(part string) []string {
	var out []string
	for _, p := range m.seated(nil, part) {
		out = append(out, m.bodied(p)...)
	}
	slices.Sort(out)
	return out
}

// Bodied are the controllers that part is, sorted.
func (m *Core) Bodied(part string) []string { return m.bodied(part) }

// Out says whether controller is out of the machine, by itself or with what carries it.
func (m *Core) Out(controller string) bool { return m.out(m.pub.cur.Load().Value, controller) }

// unserialed is what the serial number of a part that has none is drawn as, in its form.
const unserialed = "SN0000000001"

// NextSerial is a serial number for the new part in the place of part, drawn from that of the old one, or from first where the
// machine holds none for it: the same for the same part, and written as that is. No part has it, or has it in the baseline.
func (m *Core) NextSerial(part, first string) string {
	now, was := m.Compared(), first
	if v, has := now.Value(statekey.Serial(part)); has {
		was = unpadded(v.Text)
	}
	key := framing.Seed([]byte(strconv.FormatUint(now.first.seed, 10)), "serial", part, was)
	taken := map[string]bool{strings.ToLower(first): true}
	for _, numbers := range []iter.Seq2[statekey.Key, Value]{now.view.all(), maps.All(now.first.parts.begun)} {
		for k, v := range numbers {
			if KindOf(k) == statekey.SerialKind {
				taken[strings.ToLower(unpadded(v.Text))] = true
			}
		}
	}
	drawn, err := identity.Pseudonyms(key, []identity.Original{{Class: identity.Serial, Value: cmp.Or(was, unserialed)}},
		identity.Options{Taken: func(_ identity.Class, p string) bool { return taken[p] }})
	if err != nil {
		drawn = []string{strings.ToUpper(hex.EncodeToString(key[:6]))} // of a serial too short to have another in its form
	}
	return drawn[0]
}

// Drawn are the MAC addresses and UUIDs of a new part with that serial number at the keys of places of first, which are those
// that the places started with: as stated, and else by the rules of a new part's own. The addresses stay as far apart as in
// first, follow one that is stated, and are locally administered where none is. None is one that taken says another has, or
// that a part of the machine has or has in the baseline. The same serial number gives the same numbers.
func (m *Core) Drawn(part, serial string, first, stated map[statekey.Key]string,
	taken func(address hwid.Digits) bool) map[statekey.Key]string {
	now := m.Compared()
	key := framing.Seed([]byte(strconv.FormatUint(now.first.seed, 10)), "replace", part, serial)
	had := map[hwid.Digits]bool{}
	for _, state := range []iter.Seq2[statekey.Key, Value]{now.view.all(), maps.All(now.first.parts.begun)} {
		for k, v := range state {
			if _, own := first[k]; !own && IsNumber(k) {
				had[AddressOf(hwid.Read(Bare(k, v.Text)))] = true
			}
		}
	}
	r := renewal{key: key, taken: func(address hwid.Digits) bool { return had[address] || taken(address) }}
	out := map[statekey.Key]string{}
	addresses, alias := map[statekey.Key]Value{}, map[statekey.Key]statekey.Key{}
	draw := func(begun map[statekey.Key]Value) {
		p, vals := Parts{begun: begun}, map[statekey.Key]Value{}
		var lacked []statekey.Key
		for as := range begun {
			if text, has := stated[alias[as]]; has {
				vals[as] = Value{Text: WrittenAs(as, begun[as].Text, text), Validity: Valid}
			} else {
				lacked = append(lacked, as)
			}
		}
		slices.Sort(lacked)
		p.renumber(vals, part, lacked, r)
		for as := range begun {
			out[alias[as]] = vals[as].Text
		}
	}
	for i, k := range slices.Sorted(maps.Keys(first)) {
		v := Value{Text: first[k], Validity: Valid}
		switch KindOf(k) {
		case statekey.MACKind:
			as := statekey.Quantity(part + ".mac." + strconv.Itoa(i))
			addresses[as], alias[as] = v, k
		case statekey.UUIDKind:
			as := statekey.Quantity(part + ".uuid")
			alias[as] = k
			draw(map[statekey.Key]Value{as: v})
		}
	}
	draw(addresses)
	return out
}
