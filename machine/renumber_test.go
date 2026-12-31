// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
)

// giving is the act that gives these numbers, by the names of their keys after "q:".
func giving(numbers map[string]string) machine.Command {
	given := map[statekey.Key]string{}
	for id, text := range numbers {
		given[statekey.Quantity(id)] = text
	}
	return cmd(operator, machine.Renumber{Numbers: given})
}

const (
	bmcMAC    = "/redfish/v1/Managers/1/EthernetInterfaces/eth0#/MACAddress"
	bmcSerial = "/redfish/v1/Managers/1#/SerialNumber"
)

var twoCards = map[string]string{"gpu1.mac.1": "02:00:5E:00:20:01", "gpu1.mac.2": "02:00:5E:00:20:03",
	"gpu1.guid.1": "02005e0300002001", "gpu1.uuid": "2b0c7a51-6d3e-4f82-9a17-c45e08d1f36b", "gpu1.part-number": " GPU-1  ",
	"nic1.serial": "NIC-1", "nic1.mac.1": "02:00:5E:00:40:01", "nic1.mac.2": "02:00:5E:00:40:03", "nic1.uuid": "N/A"}

// differs requires the machine to have the numbers of was but for those of want.
func differs(t *testing.T, what string, m *machine.Core, was, want map[string]string) {
	t.Helper()
	all := map[string]string{}
	maps.Copy(all, was)
	maps.Copy(all, want)
	for _, id := range slices.Sorted(maps.Keys(all)) {
		if got := numberOf(m, id); got != all[id] {
			t.Errorf("%s: %s is %q, want %q", what, id, got, all[id])
		}
	}
}

func TestRenumber(t *testing.T) {
	moved := map[string]string{"gpu1.mac.1": "02:00:5E:00:30:01", "gpu1.mac.2": "02:00:5E:00:30:03",
		"gpu1.guid.1": "02005e0300003001"}
	for _, c := range []struct {
		name        string
		given, want map[string]string
	}{
		{"an address leads those of its part, and no other's", map[string]string{"gpu1.mac.1": "02-00-5e-00-30-01"}, moved},
		{"one that is stated too does not follow", map[string]string{"gpu1.mac.1": "02:00:5E:00:30:01",
			"gpu1.mac.2": "02:00:5E:00:50:01"}, map[string]string{"gpu1.mac.1": "02:00:5E:00:30:01",
			"gpu1.mac.2": "02:00:5E:00:50:01", "gpu1.guid.1": "02005e0300003001"}},
		{"nor does one stated as it is", map[string]string{"gpu1.mac.1": "02:00:5E:00:30:01", "gpu1.mac.2": "02:00:5E:00:20:03",
			"gpu1.guid.1": "02005e0300002001"}, map[string]string{"gpu1.mac.1": "02:00:5E:00:30:01"}},
		{"one given as it is leads no other", map[string]string{"gpu1.mac.1": "02:00:5E:00:20:01",
			"gpu1.mac.2": "02:00:5E:00:30:03"}, map[string]string{"gpu1.mac.2": "02:00:5E:00:30:03"}},
		{"a serial number draws no other", map[string]string{"gpu1.serial": "SN-9"}, map[string]string{"gpu1.serial": "SN-9"}},
		{"a part number is padded as it was", map[string]string{"gpu1.part-number": "GPU-20"},
			map[string]string{"gpu1.part-number": " GPU-20 "}},
		{"two parts may change their addresses", map[string]string{"gpu1.mac.1": "02:00:5E:00:40:01",
			"nic1.mac.1": "02:00:5E:00:20:01"}, map[string]string{"gpu1.mac.1": "02:00:5E:00:40:01",
			"gpu1.mac.2": "02:00:5E:00:40:03", "gpu1.guid.1": "02005e0300004001", "nic1.mac.1": "02:00:5E:00:20:01",
			"nic1.mac.2": "02:00:5E:00:20:03"}},
		{"an address another part has is taken", map[string]string{"gpu1.mac.2": "02:00:5E:00:40:03",
			"gpu1.mac.1":  "02:00:5E:00:20:01",
			"gpu1.guid.1": "02005e0300002001"}, map[string]string{"gpu1.mac.2": "02:00:5E:00:40:03"}},
		{"places that no part has the numbers of", map[string]string{bmcMAC: "02:00:5E:00:60:01", bmcSerial: "BMC-2"},
			map[string]string{bmcMAC: "02:00:5E:00:60:01", bmcSerial: "BMC-2"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := build(t, numbered(twoCards))
			was := maps.Clone(twoCards)
			was["gpu1.serial"] = "SN-0000"
			mustDo(t, m, giving(c.given), machine.Applied)
			differs(t, "given", m, was, c.want)
		})
	}
	t.Run("all that it has, given back, is no event", func(t *testing.T) {
		m := build(t, numbered(twoCards))
		mustDo(t, m, giving(map[string]string{bmcMAC: "02:00:5E:00:60:01"}), machine.Applied)
		all := map[statekey.Key]string{statekey.Quantity(bmcMAC): "02:00:5E:00:60:01"}
		maps.Insert(all, m.Numbered().All())
		if len(all) != len(twoCards)+2 {
			t.Fatalf("the machine's numbers are %v", all)
		}
		seq := m.View().Seq()
		mustDo(t, m, cmd(operator, machine.Renumber{Numbers: all}), machine.Applied)
		nothingPublished(t, m, seq, "the numbers that it has")
	})
	t.Run("the distances are those of now, and not of the start", func(t *testing.T) {
		m := build(t, numbered(twoCards))
		mustDo(t, m, giving(map[string]string{"gpu1.mac.2": "02:00:5E:00:20:09", "gpu1.mac.1": "02:00:5E:00:20:01"}),
			machine.Applied)
		mustDo(t, m, giving(map[string]string{"gpu1.mac.1": "02:00:5E:00:30:01"}), machine.Applied)
		differs(t, "moved twice", m, twoCards, map[string]string{"gpu1.mac.1": "02:00:5E:00:30:01",
			"gpu1.mac.2": "02:00:5E:00:30:09", "gpu1.guid.1": "02005e0300003001"})
	})
	t.Run("a number changed is marked, a part's by the part, and no other", func(t *testing.T) {
		m := build(t, numbered(twoCards))
		mustDo(t, m, giving(map[string]string{"gpu1.mac.1": "02:00:5E:00:30:01", "nic1.mac.1": "02:00:5E:00:40:01",
			bmcMAC: "02:00:5E:00:60:01"}), machine.Applied)
		var marked []statekey.Key
		_, held := m.State()
		for _, c := range held {
			if machine.IsMark(c.Key) {
				marked = append(marked, c.Key)
			}
		}
		want := []statekey.Key{machine.Renumbered(statekey.Quantity(bmcMAC)), machine.Renumbered(statekey.UUID("gpu1"))}
		if !slices.Equal(marked, want) {
			t.Errorf("the marks are %v, want %v", marked, want)
		}
	})
	t.Run("a placeholder that blanks pad, given back without them, is no event", func(t *testing.T) {
		padded := maps.Clone(twoCards)
		padded["nic1.uuid"] = "N/A "
		m := build(t, numbered(padded))
		seq := m.View().Seq()
		mustDo(t, m, giving(map[string]string{"nic1.uuid": "N/A"}), machine.Applied)
		nothingPublished(t, m, seq, "a padded placeholder")
	})
	t.Run("a part's number, given back with other white space around it, is no event", func(t *testing.T) {
		m := build(t, numbered(twoCards))
		seq := m.View().Seq()
		mustDo(t, m, giving(map[string]string{"nic1.serial": "\tNIC-1\r\n", "gpu1.part-number": "GPU-1\n"}), machine.Applied)
		nothingPublished(t, m, seq, "the numbers that it has")
		differs(t, "given back", m, twoCards, nil)
	})
	t.Run("no more numbers than a snapshot can hold", func(t *testing.T) {
		m := build(t, numbered(twoCards))
		_, held := m.State()
		quantities := 0
		for _, c := range held {
			if c.Key.Class() == statekey.QuantityKey {
				quantities++
			}
		}
		defer machine.SetQuantities(quantities + 2)() // a place's number and its mark
		mustDo(t, m, giving(map[string]string{bmcMAC: "02:00:5E:00:60:01"}), machine.Applied)
		mustRestore(t, m, saved(t, m))
		mustDo(t, m, freezes, machine.Applied) // which is told by a quantity that is no number
		mustRestore(t, m, saved(t, m))
		mustDo(t, m, giving(map[string]string{bmcMAC: "02:00:5E:00:60:02"}), machine.Applied)
		seq := m.View().Seq()
		if r := m.Do(giving(map[string]string{bmcSerial: "BMC-2"})); r.Outcome != machine.Refused ||
			r.Constraint != machine.TooManyNumbers {
			t.Errorf("one more is %+v", r)
		}
		nothingPublished(t, m, seq, "one that is refused")
	})
	t.Run("nothing else changes, and nothing ends what was given", func(t *testing.T) {
		m, clk := driven(t, numbered(twoCards))
		mustDo(t, m, cmd(operator, machine.Condition{Component: "gpu1", Health: statekey.HealthWarning}), machine.Applied)
		_, before := m.State()
		mustDo(t, m, giving(map[string]string{"gpu1.mac.1": "02:00:5E:00:30:01", "gpu1.serial": "SN-9",
			bmcMAC: "02:00:5E:00:60:01"}), machine.Applied)
		want := maps.Clone(moved)
		want["gpu1.serial"], want[bmcMAC] = "SN-9", "02:00:5E:00:60:01"
		_, after := m.State()
		was := map[statekey.Key]machine.Value{}
		for _, c := range before {
			was[c.Key] = c.Value
		}
		for _, c := range after {
			_, given := want[c.Key.Name()]
			if v, held := was[c.Key]; !given && !machine.IsMark(c.Key) && (!held || v != c.Value) {
				t.Errorf("%s was %v and is %v", c.Key, v, c.Value)
			}
		}
		kept := func(what string) {
			t.Helper()
			differs(t, what, m, twoCards, want)
			if v, _ := m.View().Value(statekey.Quantity(bmcMAC)); v.Validity != machine.Valid {
				t.Errorf("%s: the place's number is %s", what, v.Validity)
			}
		}
		blob := saved(t, m)
		mustDo(t, m, cmd(operator, machine.Reset{Target: "host", Class: machine.ACCycle}), machine.Applied)
		clk.Advance(time.Minute)
		kept("an AC cycle")
		mustDo(t, m, cmd(operator, machine.Feed{Feed: "feed-a"}), machine.Applied)
		kept("no AC")
		mustDo(t, m, giving(map[string]string{"gpu1.mac.1": "02:00:5E:00:70:01", bmcMAC: "02:00:5E:00:70:09"}), machine.Applied)
		mustRestore(t, m, blob)
		kept("a restore")
		// As at a move to a level that shows other numbers.
		few := build(t, numbered(map[string]string{"gpu1.mac.1": twoCards["gpu1.mac.1"]}))
		mustRestore(t, few, blob)
		mustRestore(t, m, saved(t, few))
		kept("another level, and back")
	})
	t.Run("a part replaced after it has its own numbers, and those of the start with its serial number", func(t *testing.T) {
		m, plain := build(t, numbered(twoCards)), build(t, numbered(twoCards))
		mustDo(t, m, cmd(operator, machine.Baseline{}), machine.Applied) // a change from here on
		mustDo(t, m, giving(map[string]string{"gpu1.mac.1": "02:00:5E:00:30:01", "gpu1.part-number": "GPU-2"}), machine.Applied)
		for _, x := range []*machine.Core{m, plain} {
			mustDo(t, x, cmd(operator, machine.Replace{Component: "gpu1", Serial: "SN-1"}), machine.Applied)
		}
		if got, want := numberOf(m, "gpu1.mac.1"), numberOf(plain, "gpu1.mac.1"); got != want {
			t.Errorf("the new part has %s, want %s", got, want)
		}
		if got := numberOf(m, "gpu1.part-number"); got != " GPU-2  " {
			t.Errorf("the new part is a %q", got)
		}
		mustDo(t, m, cmd(operator, machine.Replace{Component: "gpu1", Serial: "SN-0000"}), machine.Applied)
		differs(t, "the part of the start", m, twoCards, nil)
	})
	t.Run("a number that a level adds is that of the level", func(t *testing.T) {
		few := build(t, numbered(map[string]string{"gpu1.mac.1": twoCards["gpu1.mac.1"]}))
		mustDo(t, few, giving(map[string]string{"gpu1.mac.1": "02:00:5E:00:30:01"}), machine.Applied)
		m := build(t, numbered(twoCards))
		mustRestore(t, m, saved(t, few))
		differs(t, "a level with more", m, twoCards, map[string]string{"gpu1.mac.1": "02:00:5E:00:30:01"})
	})
	t.Run("what is no number of the machine's, or of the kind, is invalid", func(t *testing.T) {
		m := build(t, numbered(twoCards))
		acts := []machine.Command{cmd(operator, machine.Renumber{}),
			cmd(operator, machine.Renumber{Numbers: map[statekey.Key]string{gpuActive: "2.0"}})}
		for id, text := range map[string]string{"gpu1.mac.1": "03:00:5E:00:20:01", "gpu1.mac.7": "02:00:5E:00:30:01",
			"gpu1.uuid": "N/A", "gpu1.serial": " ", "gpu1.part-number": "A\nB", "gpu1.temp": "50", "none.serial": "SN-2",
			bmcMAC: "01:00:5E:00:60:01", bmcSerial: strings.Repeat("x", statekey.MaxText+1),
			"/redfish/v1/Managers/1#/Name": "BMC"} {
			// Beside one that would be taken: all of them are, or none.
			acts = append(acts, giving(map[string]string{id: text, "nic1.serial": "NIC-2"}))
		}
		refusedAll(t, m, machine.Invalid, acts...)
	})
}
