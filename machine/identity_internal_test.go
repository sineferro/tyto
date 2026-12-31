// SPDX-License-Identifier: BSD-3-Clause

package machine

import (
	"fmt"
	"maps"
	"math/rand"
	"slices"
	"testing"

	"github.com/sineferro/libhootl/hwid"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
)

// oneByOne is Numbers with the parts taken in order, each while those after it have the addresses that they leave.
func (p Parts) oneByOne(stated map[statekey.Key]string, drawn bool, key []byte) map[statekey.Key]string {
	vals, out := maps.Clone(p.begun), map[statekey.Key]string{}
	for k, text := range stated {
		out[k] = WrittenAs(k, p.begun[k].Text, text)
		vals[k] = Value{Text: out[k], Validity: Valid}
	}
	parts := map[string]bool{}
	for k := range p.begun {
		part, _ := p.partOf(k)
		parts[part] = true
	}
	for _, part := range slices.Sorted(maps.Keys(parts)) {
		lacked, _ := p.following(part, stated, drawn)
		p.renumber(vals, part, lacked, renewal{key: key, keepMaker: true, taken: func(hwid.Digits) bool { return false }})
		for _, k := range lacked {
			out[k] = vals[k].Text
		}
	}
	return out
}

// Numbers are those of the parts taken one by one while at most one of them has an address stated, in machines whose addresses
// are crowded enough to collide; and no two are alike of which neither was stated.
func TestNumbersOfOnePart(t *testing.T) {
	t.Parallel()
	compared := 0
	for seed := range int64(2000) {
		rnd := rand.New(rand.NewSource(seed)) //nolint:gosec // machines to compare, by a seed that names them
		start, used := map[statekey.Key]Value{}, map[string]bool{}
		for c := range 1 + rnd.Intn(3) {
			maker := rnd.Intn(2)
			for port := range 1 + rnd.Intn(3) {
				mac := ""
				for mac == "" || used[mac] {
					mac = fmt.Sprintf("02:00:5E:0%d:00:%02X", maker, rnd.Intn(24))
				}
				used[mac] = true
				start[statekey.MAC(fmt.Sprint("c", c), fmt.Sprint("P", port))] = Value{Text: mac, Validity: Valid}
			}
		}
		p := PartsOf(&platform.Hardware{}, start)
		stated, of := map[statekey.Key]string{}, map[string]bool{}
		for _, k := range slices.Sorted(maps.Keys(start)) {
			if rnd.Intn(4) == 0 {
				part, _ := p.partOf(k)
				stated[k], of[part] = fmt.Sprintf("02:00:5E:0%d:00:%02X", rnd.Intn(2), rnd.Intn(24)), true
			}
		}
		for _, drawn := range []bool{false, true} {
			if _, kept := p.Kept(stated); kept && !drawn {
				continue // which --identity refuses
			}
			got := p.Numbers(stated, drawn, []byte("k"), func(hwid.Digits) bool { return false })
			if len(of) < 2 {
				compared++
				if want := p.oneByOne(stated, drawn, []byte("k")); !maps.Equal(got, want) {
					t.Fatalf("machine %d, drawn %v: %v with %v stated, want %v", seed, drawn, got, stated, want)
				}
			}
			has := map[string]statekey.Key{}
			for _, k := range slices.Sorted(maps.Keys(start)) {
				text, given := got[k]
				if !given {
					text = start[k].Text
				}
				if other, twice := has[text]; twice && stated[k] == "" && stated[other] == "" {
					t.Fatalf("machine %d, drawn %v: %s and %s have one address, with %v stated", seed, drawn, k, other, stated)
				}
				has[text] = k
			}
		}
	}
	if compared < 1000 {
		t.Errorf("%d machines were compared", compared)
	}
}

// An address that follows may be one that another part leaves by the same statement, in whichever order the parts are.
func TestNumbersLeftToAnother(t *testing.T) {
	a1, a2, b1, b2 := statekey.MAC("a", "P1"), statekey.MAC("a", "P2"), statekey.MAC("b", "P1"), statekey.MAC("b", "P2")
	p := PartsOf(&platform.Hardware{}, map[statekey.Key]Value{a1: {Text: "02:00:5E:00:00:01"}, a2: {Text: "02:00:5E:00:00:02"},
		b1: {Text: "02:00:5E:00:00:11"}, b2: {Text: "02:00:5E:00:00:12"}})
	got := p.Numbers(map[statekey.Key]string{a1: "02:00:5E:00:00:11", b1: "02:00:5E:00:00:01"}, false, []byte("k"),
		func(hwid.Digits) bool { return false })
	want := map[statekey.Key]string{a1: "02:00:5E:00:00:11", a2: "02:00:5E:00:00:12", b1: "02:00:5E:00:00:01",
		b2: "02:00:5E:00:00:02"}
	if !maps.Equal(got, want) {
		t.Errorf("the numbers are %v, want %v", got, want)
	}
}
