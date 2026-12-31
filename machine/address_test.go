// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/libhootl/hwid"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
)

// renumbered are the numbers of gpu1 on m after a replacement that states these, by their names after "gpu1.".
func renumbered(t *testing.T, m *machine.Core, of, stated map[string]string) map[string]string {
	t.Helper()
	identity := map[statekey.Key]string{}
	for id, text := range stated {
		identity[statekey.Quantity("gpu1."+id)] = text
	}
	mustDo(t, m, cmd(operator, machine.Replace{Component: "gpu1", Serial: "SN-1", Identity: identity}), machine.Applied)
	return numbersOf(m, of)
}

func numbersOf(m *machine.Core, of map[string]string) map[string]string {
	out := map[string]string{}
	for id := range of {
		out[id] = numberOf(m, "gpu1."+id)
	}
	return out
}

// carded is the rig of a part with these numbers, and of another that has the address beside.
func carded(numbers map[string]string, beside string) rigOpts {
	all := map[string]string{"nic1.mac.1": beside}
	for id, text := range numbers {
		all["gpu1."+id] = text
	}
	return numbered(all)
}

func TestAddressesFollow(t *testing.T) {
	const beside = "02:00:5e:00:99:03"
	card := map[string]string{"mac.1": "02:00:5e:00:20:01", "mac.2": "02:00:5e:00:20:02", "mac.3": "02:00:5e:00:20:03",
		"mac.0": "02:00:5e:00:20:09",
		"guid":  "02005e0300002000", "guid.2": "02005e0300002002", "guid.7": "1122334455667701", "guid.8": "1122334455667702",
		"uuid": "N/A"}
	const local, own = `^02:5a:5a:`, `^025a5a0300`
	for name, c := range map[string]struct{ stated, want map[string]string }{ // want has a pattern where it starts with ^
		"one stated leads those of its prefix": {map[string]string{"mac.2": "02:00:5e:00:30:02"}, map[string]string{
			"mac.1": "02:00:5e:00:30:01", "mac.3": "02:00:5e:00:30:03", "guid": "02005e0300003000",
			"guid.2": "02005e0300003002"}},
		"one of another prefix": {map[string]string{"mac.1": "02:11:22:00:30:ff"}, map[string]string{
			"mac.2": "02:11:22:00:31:00", "guid": "02112203000030fe", "guid.2": "0211220300003100"}},
		"past the end of the count it goes round": {map[string]string{"mac.1": "02:00:5e:ff:ff:ff"}, map[string]string{
			"mac.2": "02:00:5e:00:00:00", "mac.3": "02:00:5e:00:00:01", "guid": "02005e0300fffffe"}},
		"and before its start": {map[string]string{"mac.1": "02:00:5e:00:00:00"}, map[string]string{
			"mac.2": "02:00:5e:00:00:01", "guid": "02005e0300ffffff"}},
		"a GUID leads the address that it is made from": {map[string]string{"guid.2": "02005e0300003002"}, map[string]string{
			"mac.1": "02:00:5e:00:30:01", "mac.2": "02:00:5e:00:30:02", "guid": "02005e0300003000"}},
		"of two that contradict each other the lowest leads, and each its own GUID": {
			map[string]string{"mac.1": "02:00:5e:00:30:01", "mac.2": "02:00:5e:00:40:02"}, map[string]string{
				"mac.2": "02:00:5e:00:40:02", "mac.3": "02:00:5e:00:30:03", "guid": "02005e0300003000",
				"guid.2": "02005e0300004002"}},
		"whatever their names": {map[string]string{"mac.0": "02:00:5e:00:40:09", "mac.1": "02:00:5e:00:30:01"},
			map[string]string{"mac.2": "02:00:5e:00:30:02", "mac.0": "02:00:5e:00:40:09"}},
		"a MAC address leads before the GUID made from it": {
			map[string]string{"guid.2": "02005e0300004002", "mac.2": "02:00:5e:00:30:02"},
			map[string]string{"mac.1": "02:00:5e:00:30:01", "guid.2": "02005e0300004002"}},
		"one that would be all zeros is drawn": {map[string]string{"mac.3": "00:00:00:00:00:02"},
			map[string]string{"mac.2": "00:00:00:00:00:01", "mac.1": local}},
		"one that is led to a number stated is drawn": {
			map[string]string{"mac.1": "02:00:5e:00:30:01", "mac.2": "02:00:5e:00:30:03"}, map[string]string{
				"mac.3": local, "guid": "02005e0300003000", "guid.2": "02005e0300003003"}},
		"one that is led to another part's is drawn": {map[string]string{"mac.1": "02:00:5e:00:99:02"}, map[string]string{
			"mac.2": local, "mac.3": "02:00:5e:00:99:04", "guid": "02005e0300009901", "guid.2": own}},
		"a GUID that is made from no address leads none that is": {
			map[string]string{"guid": "1211111122222222"}, map[string]string{"mac.1": local, "mac.2": local, "guid.2": own}},
		"nor one made from zeros": {map[string]string{"guid.2": "0000000300000000"}, map[string]string{
			"mac.2": local, "mac.1": "00:00:00:ff:ff:ff"}},
		"a GUID that no address is made into leads its like": {map[string]string{"guid.7": "aabbccddee0000ff"}, map[string]string{
			"guid.8": "aabbccddee000100", "mac.1": local}},
		"a word stays": {map[string]string{"mac.1": "02:00:5e:00:30:01"}, map[string]string{"uuid": "N/A"}},
	} {
		t.Run(name, func(t *testing.T) {
			got := renumbered(t, build(t, carded(card, beside)), card, c.stated)
			for id, want := range c.want {
				if got[id] != want && (want[0] != '^' || !regexp.MustCompile(want).MatchString(got[id])) {
					t.Errorf("%s is %s, want %s", id, got[id], want)
				}
			}
			seen := map[string]string{}
			for id, text := range got {
				if was, twice := seen[text]; twice {
					t.Errorf("%s and %s are both %s", id, was, text)
				}
				seen[text] = id
			}
		})
	}
	t.Run("a GUID that is made from no address is drawn with its neighbour", func(t *testing.T) {
		got := renumbered(t, build(t, carded(card, beside)), card, nil)
		a, b := got["guid.7"], got["guid.8"]
		if len(a) != 16 || a[:10] != b[:10] || a[:10] == card["guid.7"][:10] || (countOf(t, a)+1)%(1<<24) != countOf(t, b) {
			t.Errorf("the GUIDs are %s and %s", a, b)
		}
	})
	t.Run("what another part has in another form is not given", func(t *testing.T) {
		const first = "2b0c7a51-6d3e-4f82-9a17-c45e08d1f36b"
		part := map[string]string{"mac.1": "00:02:03:00:20:01", "mac.2": "00:02:03:00:20:02", "guid.2": "020203fffe002002",
			"guid.3": "0002030300002003", "uuid": first}
		stated := map[string]string{"mac.1": "00:02:04:00:30:01"}
		alone := renumbered(t, build(t, carded(part, beside)), part, stated)
		for _, c := range []struct{ id, given, own string }{{"guid.1", "0002040300003002", "mac.2"},
			{"guid.2", "020204fffe003002", "guid.2"}, {"mac.3", "00:02:04:00:30:03", "guid.3"}, {"uuid", alone["uuid"], "uuid"}} {
			o := carded(part, beside)
			o.state[statekey.Quantity("nic1."+c.id)] = valid(c.given)
			if got := renumbered(t, build(t, o), part, stated); got[c.own] == alone[c.own] {
				t.Errorf("beside %s %s the new part has %s %s", c.id, c.given, c.own, got[c.own])
			}
		}
	})
	t.Run("the part of the start has its own numbers beside the one that is stated", func(t *testing.T) {
		m, mine := build(t, carded(card, beside)), "02:00:5e:00:30:01"
		mustDo(t, m, cmd(operator, machine.Replace{Component: "gpu1", Serial: "SN-0000",
			Identity: map[statekey.Key]string{statekey.Quantity("gpu1.mac.1"): mine}}), machine.Applied)
		want := maps.Clone(card)
		want["mac.1"] = mine
		if got := numbersOf(m, card); !maps.Equal(got, want) {
			t.Errorf("the part has %v, want %v", got, want)
		}
	})
	t.Run("a machine that started without the number stated draws those that it lacks", func(t *testing.T) {
		drawn := renumbered(t, build(t, carded(card, beside)), card, nil)
		few := map[string]string{"mac.2": card["mac.2"], "mac.3": card["mac.3"]}
		m, from := build(t, carded(few, beside)), build(t, carded(map[string]string{"mac.1": card["mac.1"]}, beside))
		renumbered(t, from, card, map[string]string{"mac.1": "02:00:5e:00:30:01"})
		mustRestore(t, m, saved(t, from))
		got := numbersOf(m, card)
		if got["mac.1"] != "02:00:5e:00:30:01" || got["mac.2"] != drawn["mac.2"] || got["mac.3"] != drawn["mac.3"] {
			t.Errorf("restored %v, want the address stated and the others of %v", got, drawn)
		}
	})
	t.Run("a stated one leads on a machine that starts with more", func(t *testing.T) {
		stated := map[string]string{"mac.2": "02:00:5e:00:30:02"}
		m := build(t, carded(card, beside))
		want := renumbered(t, m, card, stated)
		few := build(t, carded(map[string]string{"mac.2": card["mac.2"], "guid": card["guid"]}, beside))
		renumbered(t, few, card, stated)
		mustRestore(t, m, saved(t, few))
		if got := numbersOf(m, card); !maps.Equal(got, want) {
			t.Errorf("restored %v, want %v", got, want)
		}
	})
	t.Run("one with fffe in its middle, that bit turned, and one of digits alone", func(t *testing.T) {
		maker := map[string]string{"mac.1": "00:02:03:00:20:01", "guid.1": "020203fffe002001", "guid.2": "000203fffe002001",
			"guid.3": "0002030300002002"}
		for name, c := range map[string]struct{ stated, first, turned string }{"drawn": {"", "025a5a", "005a5a"},
			"stated": {"00:02:04:00:30:01", "000204", "020204"}} {
			stated := map[string]string{}
			if c.stated != "" {
				stated["mac.1"] = c.stated
			}
			got := renumbered(t, build(t, carded(maker, beside)), maker, stated)
			mac := strings.ReplaceAll(got["mac.1"], ":", "")
			next := fmt.Sprintf("%06x", countOf(t, mac)+1)
			for id, want := range map[string]string{"mac.1": c.first + mac[6:], "guid.1": c.turned + "fffe" + mac[6:],
				"guid.2": c.first + "fffe" + mac[6:], "guid.3": c.first + "0300" + next} {
				if text := strings.ReplaceAll(got[id], ":", ""); text != want {
					t.Errorf("%s: %s is %s, want %s", name, id, text, want)
				}
			}
		}
	})
}

// The addresses of a card that are not near to each other, as a sanitizer draws each by itself, are numbered in a row.
func TestAddressesInARow(t *testing.T) {
	const beside = "02:00:5e:00:99:03"
	card := map[string]string{"mac.P1": "02:00:5e:5a:81:02", "mac.P2": "02:00:5e:5a:07:44", "mac.P10": "02:00:5e:5a:33:90",
		"guid": "02005e03005ac3d1", "guid.P1": "02005e03005a8102", "guid.P2": "0x02005e03005a0744",
		"guid.P11": "02005e03005a0001",
		"guid.x1":  "5a5a5a5a11112222", "guid.x2": "5a5a5a5a99990000"}
	for name, c := range map[string]struct{ stated, want map[string]string }{
		"the ports count as a person does, each GUID with its port and the rest behind them": {
			map[string]string{"mac.P1": "02:11:22:00:30:01"}, map[string]string{"mac.P2": "02:11:22:00:30:02",
				"mac.P10": "02:11:22:00:30:03", "guid.P1": "0211220300003001", "guid.P2": "0x0211220300003002",
				"guid.P11": "0211220300003004", "guid": "0211220300003005"}},
		"any port leads": {map[string]string{"mac.P10": "02:11:22:00:30:03"}, map[string]string{
			"mac.P1": "02:11:22:00:30:01", "mac.P2": "02:11:22:00:30:02", "guid": "0211220300003005"}},
		"and a GUID": {map[string]string{"guid": "0211220300003005"}, map[string]string{
			"mac.P1": "02:11:22:00:30:01", "guid.P2": "0x0211220300003002"}},
		"of several stated the first in the row leads": {
			map[string]string{"mac.P2": "02:11:22:00:30:02", "mac.P10": "02:11:22:00:50:00"}, map[string]string{
				"mac.P1": "02:11:22:00:30:01", "mac.P10": "02:11:22:00:50:00", "guid": "0211220300003005"}},
		"the count goes round": {map[string]string{"mac.P1": "02:11:22:ff:ff:ff"}, map[string]string{
			"mac.P2": "02:11:22:00:00:00", "mac.P10": "02:11:22:00:00:01"}},
		"GUIDs that are made from no address have a row of their own": {
			map[string]string{"guid.x1": "aabbccddee0000ff"}, map[string]string{"guid.x2": "aabbccddee000100"}},
		"one that another part has is drawn": {map[string]string{"mac.P1": "02:00:5e:00:99:02"}, map[string]string{
			"mac.P2": "", "mac.P10": "02:00:5e:00:99:04"}},
	} {
		t.Run(name, func(t *testing.T) {
			got := renumbered(t, build(t, carded(card, beside)), card, c.stated)
			for id, want := range c.want {
				if want == "" && (got[id] == beside || got[id] == card[id]) || want != "" && got[id] != want {
					t.Errorf("%s is %s, want %s", id, got[id], want)
				}
			}
		})
	}
	t.Run("256 apart or of two makers is no longer near", func(t *testing.T) {
		first := map[string]string{"mac.P1": "02:11:22:00:30:00"}
		for second, next := range map[string]string{
			"02:00:5e:00:20:ff": "02:11:22:00:30:ff", "02:00:5e:00:21:00": "02:11:22:00:30:01",
			"02:00:5f:00:20:01": "02:11:22:00:30:01"} {
			two := map[string]string{"mac.P1": "02:00:5e:00:20:00", "mac.P2": second}
			if got := renumbered(t, build(t, carded(two, beside)), two, first); got["mac.P2"] != next {
				t.Errorf("beside %s the second is %s, want %s", second, got["mac.P2"], next)
			}
		}
	})
	t.Run("a machine that started without the first draws from another, and the first comes before it", func(t *testing.T) {
		ports := map[string]string{"mac.P1": card["mac.P1"], "mac.P2": card["mac.P2"], "mac.P10": card["mac.P10"]}
		few := map[string]string{"mac.P2": card["mac.P2"], "mac.P10": card["mac.P10"]}
		m, from := build(t, carded(ports, beside)), build(t, carded(few, beside))
		own, held := renumbered(t, m, ports, nil), renumbered(t, from, ports, nil)
		mustRestore(t, m, saved(t, from))
		got := numbersOf(m, ports)
		first, second := countOf(t, got["mac.P1"]), countOf(t, got["mac.P2"])
		if got["mac.P2"] != held["mac.P2"] || got["mac.P10"] != held["mac.P10"] || (first+1)%(1<<24) != second ||
			(second+1)%(1<<24) != countOf(t, got["mac.P10"]) || maps.Equal(got, own) {
			t.Errorf("restored %v, want %v and P1 before them, and not %v", got, held, own)
		}
	})
	t.Run("a group's address that a capture shows gives its maker to none", func(t *testing.T) {
		first, second := statekey.MAC("nic1", "P1"), statekey.MAC("nic1", "P2")
		got := machine.PartsOf(&platform.Hardware{}, map[statekey.Key]machine.Value{first: valid("01:00:5e:00:20:01"),
			second: valid("02:00:5e:00:20:01")}).Numbers(nil, true, []byte("key"), func(hwid.Digits) bool { return false })
		if !strings.HasPrefix(got[first], "02:5a:5a:") || !strings.HasPrefix(got[second], "02:5a:5a:") {
			t.Errorf("the ports have %v", got)
		}
	})
	t.Run("whatever they were, the ports are in a row", func(t *testing.T) {
		draws := rand.New(rand.NewPCG(1, 2))
		for range 200 {
			ports, few := map[string]string{}, map[string]string{}
			n := 2 + draws.IntN(11)
			for i := 1; i <= n; i++ {
				ports[fmt.Sprintf("mac.P%d", i)] = fmt.Sprintf("02:00:5e:%02x:%02x:%02x", i*16, draws.IntN(256),
					draws.IntN(256))
			}
			for i := 1; i <= 1+draws.IntN(n); i++ {
				few[fmt.Sprintf("mac.P%d", i)] = ports[fmt.Sprintf("mac.P%d", i)]
			}
			m := build(t, carded(ports, beside))
			got := renumbered(t, m, ports, nil)
			for i := 2; i <= n; i++ {
				a, b := got[fmt.Sprintf("mac.P%d", i-1)], got[fmt.Sprintf("mac.P%d", i)]
				if (countOf(t, a)+1)%(1<<24) != countOf(t, b) || a[:8] != b[:8] {
					t.Fatalf("P%d has %s and P%d %s, of %v", i-1, a, i, b, ports)
				}
			}
			from := build(t, carded(few, beside))
			renumbered(t, from, ports, nil)
			mustRestore(t, m, saved(t, from))
			if restored := numbersOf(m, ports); !maps.Equal(restored, got) {
				t.Fatalf("a machine that started with %d of %d ports comes to %v, want %v", len(few), n, restored, got)
			}
			mustDo(t, m, cmd(operator, machine.Replace{Component: "gpu1", Serial: "SN-0000"}), machine.Applied)
			if again := numbersOf(m, ports); !maps.Equal(again, ports) {
				t.Fatalf("the part of the start has %v, want %v", again, ports)
			}
		}
	})
}

// countOf is the last 24 bits of an address in any notation.
func countOf(t *testing.T, text string) uint64 {
	t.Helper()
	digits := strings.ReplaceAll(text, ":", "")
	n, err := strconv.ParseUint(digits[len(digits)-6:], 16, 32)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// Addresses that are near stay as far apart as they were and others come in a row, whichever of them the machine started with,
// and none is another part's.
func FuzzAddressesFollow(f *testing.F) {
	f.Add(uint32(0x2001), uint32(1), uint32(0), false)
	f.Add(uint32(0x20ff), uint32(1), uint32(0x30ff), true)
	f.Add(uint32(0xffffff), uint32(1), uint32(0xffffff), true)
	f.Add(uint32(0x2001), uint32(255), uint32(0), false)
	f.Add(uint32(0x2001), uint32(256), uint32(0), false)
	f.Add(uint32(0x1), uint32(0xfffffd), uint32(0x5a5a5a), true)
	f.Fuzz(func(t *testing.T, first, gap, to uint32, states bool) {
		const counts = 1 << 24
		at := func(n uint32) string {
			n %= counts
			return fmt.Sprintf("02:00:5e:%02x:%02x:%02x", n>>16, n>>8&0xff, n&0xff)
		}
		if first %= counts; gap%counts == 0 {
			gap = 1
		}
		card := map[string]string{"mac.1": at(first), "mac.2": at(first + gap), "guid": fmt.Sprintf("02005e0300%06x", first)}
		stated, prefix := map[string]string{}, "02:5a:5a"
		if states {
			stated["mac.1"], prefix = at(to), "02:00:5e"
		}
		m := build(t, carded(card, "02:77:77:00:00:01"))
		got := renumbered(t, m, card, stated)
		if between := gap % counts; min(between, counts-between) >= 256 {
			gap = 1
		}
		one, two := countOf(t, got["mac.1"]), countOf(t, got["mac.2"])
		if (one+uint64(gap))%counts != two || countOf(t, got["guid"]) != one ||
			!strings.HasPrefix(got["mac.1"], prefix) || !strings.HasPrefix(got["mac.2"], prefix) {
			t.Errorf("%v became %v", card, got)
		}
		few := build(t, carded(map[string]string{"mac.1": card["mac.1"]}, "02:77:77:00:00:01"))
		renumbered(t, few, card, stated)
		mustRestore(t, m, saved(t, few))
		if restored := numbersOf(m, card); !maps.Equal(restored, got) {
			t.Errorf("a machine that started with one of them comes to %v, want %v", restored, got)
		}
		// Beside a part that has the second, neither is as before unless it is stated.
		near := renumbered(t, build(t, carded(card, got["mac.2"])), card, stated)
		if near["mac.2"] == got["mac.2"] || (near["mac.1"] == got["mac.1"]) != states {
			t.Errorf("beside a part with %s the numbers are %v", got["mac.2"], near)
		}
	})
}
