// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"bytes"
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/machinetest"
)

var (
	setUpCard = map[string]string{"gpu1.serial": "SN-NEW", "gpu1.mac.1": "02:00:5E:00:30:01", "gpu1.mac.2": "02:00:5E:00:30:03",
		"gpu1.guid.1": "02005e0300003001", bmcMAC: "02:00:5E:00:60:01"}
	setsUp    = giving(map[string]string{"gpu1.serial": "SN-NEW", "gpu1.mac.1": "02:00:5E:00:30:01", bmcMAC: "02:00:5E:00:60:01"})
	changesIt = giving(map[string]string{"gpu1.serial": "SN-LATER", "gpu1.mac.1": "02:00:5E:00:50:01",
		bmcMAC: "02:00:5E:00:70:01"})
	freezes = cmd(operator, machine.Baseline{})
	anew    = cmd(operator, machine.Baseline{Again: true})
	// settledKey is held once a baseline is settled, and firstBoot is what a first boot, which settles one, tells.
	settledKey = statekey.Quantity("node.baseline")
	firstBoot  = set(settledKey, "0")
)

func swapped(serial string) machine.Command {
	return cmd(operator, machine.Replace{Component: "gpu1", Serial: serial})
}

// numbersNow are the numbers of the cards and of the BMC in m.
func numbersNow(m *machine.Core) map[string]string {
	out := map[string]string{"gpu1.serial": numberOf(m, "gpu1.serial"), bmcMAC: numberOf(m, bmcMAC)}
	for id := range twoCards {
		out[id] = numberOf(m, id)
	}
	return out
}

func hasNumbers(t *testing.T, what string, m *machine.Core, want map[string]string) {
	t.Helper()
	if got := numbersNow(m); !maps.Equal(got, want) {
		t.Errorf("%s: the numbers are %v, want %v", what, got, want)
	}
}

// begins requires what m tells of its baseline: whether it is frozen, whether gpu1 is the first part, and two of its numbers.
func begins(t *testing.T, what string, m *machine.Core, frozen, first bool, serial, mac string) {
	t.Helper()
	if m.Frozen() != frozen || m.FirstPart("gpu1") != first {
		t.Errorf("%s: frozen %v, and the first part %v; want %v and %v", what, m.Frozen(), m.FirstPart("gpu1"), frozen, first)
	}
	if got, _ := m.BaselineOf(statekey.Serial("gpu1")); got != serial {
		t.Errorf("%s: gpu1 started as %q, want %q", what, got, serial)
	}
	if got, has := m.BaselineOf(statekey.Quantity(bmcMAC)); got != mac || has != (mac != "") {
		t.Errorf("%s: the BMC started with %q, want %q", what, got, mac)
	}
}

// What the machine has and what it started with are read as of one instant, while the one becomes the other.
func TestComparedAtOneInstant(t *testing.T) {
	t.Parallel()
	m := build(t, numbered(twoCards))
	mustDo(t, m, freezes, machine.Applied)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := range 2000 {
			for _, c := range []machine.Command{swapped(fmt.Sprint("SN-", i%2)), anew} {
				if r := m.Do(c); r.Outcome != machine.Applied {
					t.Errorf("%+v = %+v", c, r)
				}
			}
		}
	}()
	for going := true; going; {
		select {
		case <-done:
			going = false
		default:
		}
		at := m.Compared()
		v, _ := at.Value(statekey.Serial("gpu1"))
		began, _ := at.BaselineOf(statekey.Serial("gpu1"))
		if at.FirstPart("gpu1") != (v.Text == began) {
			t.Errorf("at %d the first part is in: %t, with %s, and it started with %s", at.Seq(), at.FirstPart("gpu1"),
				v.Text, began)
			going = false
		}
	}
	<-done
}

func TestBaseline(t *testing.T) {
	rig := func(state map[statekey.Key]machine.Value) rigOpts {
		o := numbered(twoCards)
		if state != nil {
			for k, v := range o.state {
				if k.Class() == statekey.QuantityKey {
					state[k] = v
				}
			}
			o.state = state
		}
		o.delays = map[string]machine.Delays{"host": {On: time.Second,
			Resets: map[machine.ResetClass]time.Duration{machine.HostReset: time.Second, machine.DCCycle: time.Second}}}
		return o
	}
	t.Run("what is set up before the first boot is of the start, and what is changed later is not", func(t *testing.T) {
		m, clk := driven(t, rig(standby()))
		start := numbersNow(m)
		begins(t, "at the start", m, false, true, "SN-0000", "")
		mustDo(t, m, setsUp, machine.Applied)
		begins(t, "set up", m, false, true, "SN-NEW", setUpCard[bmcMAC])
		was := numbersNow(m)
		mustDo(t, m, swapped("SN-1"), machine.Applied)
		begins(t, "replaced", m, false, false, "SN-NEW", setUpCard[bmcMAC])
		other := numbersNow(m)
		mustDo(t, m, giving(map[string]string{"gpu1.serial": "SN-2"}), machine.Applied)
		begins(t, "the other part's changed", m, false, false, "SN-NEW", setUpCard[bmcMAC])
		mustDo(t, m, swapped("SN-NEW"), machine.Applied)
		hasNumbers(t, "the first part again", m, was)
		begins(t, "the first part again", m, false, true, "SN-NEW", setUpCard[bmcMAC])
		mustDo(t, m, swapped("SN-0000"), machine.Applied) // which is one like any other
		if got := numberOf(m, "gpu1.mac.1"); got == start["gpu1.mac.1"] || got == was["gpu1.mac.1"] {
			t.Errorf("a part of the capture's serial number has the address %s", got)
		}
		mustDo(t, m, swapped("SN-NEW"), machine.Applied)

		mustDo(t, m, hostOp(operator, machine.On), machine.Applied)
		begins(t, "coming on", m, false, true, "SN-NEW", setUpCard[bmcMAC])
		clk.Advance(time.Second)
		begins(t, "booting", m, true, true, "SN-NEW", setUpCard[bmcMAC])
		mustDo(t, m, changesIt, machine.Applied)
		begins(t, "changed", m, true, true, "SN-NEW", setUpCard[bmcMAC])
		mustDo(t, m, swapped("SN-1"), machine.Applied)
		other[bmcMAC] = "02:00:5E:00:70:01"
		hasNumbers(t, "a part drawn after the change", m, other)
		mustDo(t, m, swapped("SN-NEW"), machine.Applied)
		was[bmcMAC] = "02:00:5E:00:70:01"
		hasNumbers(t, "the first part after the change", m, was)
	})
	t.Run("one given back to that of the start is none that was set up", func(t *testing.T) {
		m := build(t, rig(nil))
		mustDo(t, m, giving(map[string]string{"gpu1.serial": "SN-NEW"}), machine.Applied)
		mustDo(t, m, giving(map[string]string{"gpu1.serial": "SN-0000"}), machine.Applied)
		begins(t, "given back", m, false, true, "SN-0000", "")
		if blob := string(saved(t, m)); strings.Contains(blob, `"baseline"`) || !strings.Contains(blob, `"setup":true`) {
			t.Errorf("the snapshot is %s", blob)
		}
	})
	for name, boot := range map[string]machine.Command{"a reset": hostCycle(operator, machine.HostReset),
		"a DC cycle":  hostCycle(operator, machine.DCCycle),
		"an AC cycle": hostCycle(operator, machine.ACCycle)} {
		t.Run("a machine that starts on is set up until "+name, func(t *testing.T) {
			m, clk := driven(t, rig(nil))
			for _, c := range []machine.Command{setsUp, cmd(operator, machine.Reseat{Component: "gpu1"})} {
				mustDo(t, m, c, machine.Applied)
			}
			begins(t, "on from the start", m, false, true, "SN-NEW", setUpCard[bmcMAC])
			mustDo(t, m, boot, machine.Applied)
			clk.Advance(time.Minute)
			begins(t, "booted", m, true, true, "SN-NEW", setUpCard[bmcMAC])
			for _, c := range []machine.Command{changesIt, hostOp(operator, machine.Off),
				cmd(operator, machine.Feed{Feed: "feed-a"}), cmd(operator, machine.Feed{Feed: "feed-a", On: true})} {
				mustDo(t, m, c, machine.Applied)
			}
			begins(t, "without AC, and with it", m, true, true, "SN-NEW", setUpCard[bmcMAC])
			refusedBy(t, m, freezes, machine.BaselineFrozen)
			mustDo(t, m, anew, machine.Applied)
			begins(t, "taken anew", m, true, true, "SN-LATER", "02:00:5E:00:70:01")
		})
	}
	t.Run("a loss of AC, and the host going off, are no boot", func(t *testing.T) {
		m := build(t, rig(nil))
		for _, c := range []machine.Command{hostOp(operator, machine.Off), cmd(operator, machine.Feed{Feed: "feed-a"}),
			cmd(operator, machine.Feed{Feed: "feed-a", On: true})} {
			mustDo(t, m, c, machine.Applied)
		}
		begins(t, "off", m, false, true, "SN-0000", "")
	})
	t.Run("a guest that resets itself boots", func(t *testing.T) {
		o := rig(nil)
		o.hosts = none(machine.OSHonours)
		m := build(t, o)
		attachTo(t, m, "host", machinetest.NewBackend())
		begins(t, "a guest given to a host that is on", m, false, true, "SN-0000", "")
		mustDo(t, m, resetItself(1), machine.Applied)
		begins(t, "its own reset", m, true, true, "SN-0000", "")
	})
	t.Run("a snapshot has whether the machine is set up, and the numbers", func(t *testing.T) {
		open := build(t, rig(nil))
		mustDo(t, open, setsUp, machine.Applied)
		was := numbersNow(open)
		early := saved(t, open)
		mustDo(t, open, freezes, machine.Applied)
		mustDo(t, open, changesIt, machine.Applied)
		mustDo(t, open, swapped("SN-1"), machine.Applied)
		other, late := numbersNow(open), saved(t, open)

		m := build(t, rig(nil))
		mustDo(t, m, giving(map[string]string{"gpu1.serial": "SN-GONE"}), machine.Applied)
		mustDo(t, m, freezes, machine.Applied)
		mustRestore(t, m, early)
		begins(t, "restored from before", m, false, true, "SN-NEW", setUpCard[bmcMAC])
		mustDo(t, m, giving(map[string]string{bmcMAC: "02:00:5E:00:60:02"}), machine.Applied)
		begins(t, "set up further", m, false, true, "SN-NEW", "02:00:5E:00:60:02")
		mustRestore(t, m, late)
		begins(t, "restored from after", m, true, false, "SN-NEW", setUpCard[bmcMAC])
		hasNumbers(t, "restored from after", m, other)
		mustDo(t, m, swapped("SN-NEW"), machine.Applied)
		was[bmcMAC] = "02:00:5E:00:70:01"
		hasNumbers(t, "the first part in another run", m, was)
	})
	t.Run("one that says nothing of it is of a machine that has booted", func(t *testing.T) {
		m := build(t, rig(nil))
		mustDo(t, m, setsUp, machine.Applied)
		blob := mutate(t, saved(t, m), func(v map[string]any) { delete(v, "setup"); delete(v, "baseline") })
		mustRestore(t, m, blob)
		begins(t, "restored", m, true, true, "SN-0000", "")
	})
	t.Run("a machine that starts with more numbers draws those of a part that was replaced", func(t *testing.T) {
		few := map[string]string{"gpu1.mac.1": twoCards["gpu1.mac.1"]}
		for _, again := range []bool{false, true} {
			m, all := build(t, numbered(few)), build(t, rig(nil))
			for _, x := range []*machine.Core{m, all} {
				mustDo(t, x, freezes, machine.Applied)
				mustDo(t, x, swapped("SN-1"), machine.Applied)
			}
			if again {
				mustDo(t, m, anew, machine.Applied)
			}
			more := build(t, rig(nil))
			mustRestore(t, more, saved(t, m))
			hasNumbers(t, "at a level with more", more, numbersNow(all))
			begins(t, "at a level with more", more, true, again, map[bool]string{false: "SN-0000", true: "SN-1"}[again], "")
			if again {
				if got, _ := more.BaselineOf("q:gpu1.mac.2"); got != numberOf(all, "gpu1.mac.2") {
					t.Errorf("the baseline has %s at a level with more", got)
				}
				mustDo(t, more, swapped("SN-3"), machine.Applied)
				mustDo(t, more, swapped("SN-1"), machine.Applied)
				hasNumbers(t, "its own again", more, numbersNow(all))
			}
		}
	})
}

// The machine tells once a baseline is settled, and each time that one is taken, by one key whose value is another each time.
func TestBaselineTold(t *testing.T) {
	// tells requires that the changes after seq have the key once, with this value, or as gone where that is empty, and that
	// the machine holds it so.
	tells := func(t *testing.T, what string, m *machine.Core, seq uint64, want string) {
		t.Helper()
		var got []machine.Change
		for _, b := range since(t, m, seq) {
			for _, c := range changes(b) {
				if c.Key == settledKey {
					got = append(got, c)
				}
			}
		}
		now, held := m.View().Value(settledKey)
		if len(got) != 1 || got[0].Gone != (want == "") || got[0].Value.Text != want ||
			now != got[0].Value || held == got[0].Gone {
			t.Errorf("%s: it is told as %+v, and the machine has %+v; want %q once", what, got, now, want)
		}
	}
	silent := func(t *testing.T, what string, m *machine.Core, seq uint64) {
		t.Helper()
		for _, b := range since(t, m, seq) {
			for _, c := range changes(b) {
				if c.Key == settledKey {
					t.Errorf("%s: it is told as %+v", what, c)
				}
			}
		}
	}
	t.Run("the first boot settles it, and no later one tells anything", func(t *testing.T) {
		m := build(t, numbered(twoCards))
		mustDo(t, m, setsUp, machine.Applied)
		silent(t, "set up", m, 0)
		mustDo(t, m, hostCycle(operator, machine.HostReset), machine.Applied)
		tells(t, "booted", m, 0, "0")
		seq := m.View().Seq()
		mustDo(t, m, hostCycle(operator, machine.HostReset), machine.Applied)
		silent(t, "booted again", m, seq)
	})
	t.Run("each act is told, one that changes nothing too, and one that is refused is not", func(t *testing.T) {
		m := build(t, numbered(twoCards))
		mustDo(t, m, freezes, machine.Applied)
		tells(t, "taken", m, 0, "1")
		seq := m.View().Seq()
		refusedBy(t, m, freezes, machine.BaselineFrozen)
		silent(t, "refused", m, seq)
		mustDo(t, m, anew, machine.Applied)
		tells(t, "taken anew", m, seq, "2")
	})
	t.Run("a boot after the act tells nothing, and an act after a boot does", func(t *testing.T) {
		m := build(t, numbered(twoCards))
		mustDo(t, m, freezes, machine.Applied)
		seq := m.View().Seq()
		mustDo(t, m, hostCycle(operator, machine.HostReset), machine.Applied)
		silent(t, "booted", m, seq)
		m = build(t, numbered(twoCards))
		mustDo(t, m, hostCycle(operator, machine.HostReset), machine.Applied)
		seq = m.View().Seq()
		mustDo(t, m, anew, machine.Applied)
		tells(t, "taken anew", m, seq, "1")
	})
	t.Run("a restore tells of the baseline that it brings, and of none that is the same", func(t *testing.T) {
		m := build(t, numbered(twoCards))
		open := saved(t, m)
		mustDo(t, m, freezes, machine.Applied)
		first := saved(t, m)
		mustRestore(t, m, first)
		seq := m.View().Seq()
		mustRestore(t, m, first)
		silent(t, "the same", m, seq)
		mustRestore(t, m, open)
		tells(t, "one that is set up", m, seq, "")
		seq = m.View().Seq()
		mustRestore(t, m, first)
		tells(t, "one that is settled", m, seq, "1")

		other := build(t, numbered(twoCards))
		mustDo(t, other, setsUp, machine.Applied)
		mustDo(t, other, freezes, machine.Applied)
		seq = m.View().Seq()
		mustRestore(t, m, saved(t, other))
		tells(t, "another taken as often", m, seq, "1")
	})
	t.Run("a snapshot that does not say how it was settled is of a machine that booted", func(t *testing.T) {
		m := build(t, numbered(twoCards))
		mustDo(t, m, freezes, machine.Applied)
		blob := mutate(t, saved(t, m), func(v map[string]any) { delete(v["state"].(map[string]any), string(settledKey)) })
		mustRestore(t, m, blob)
		tells(t, "restored", m, 1, "0")
	})
}

func TestBaselineTaken(t *testing.T) {
	t.Run("before a boot it ends the setup, with the numbers and the parts that are in", func(t *testing.T) {
		for name, act := range map[string]machine.Command{"plain": freezes, "again": anew} {
			m := build(t, numbered(twoCards))
			mustDo(t, m, setsUp, machine.Applied)
			mustDo(t, m, swapped("SN-1"), machine.Applied)
			was := numbersNow(m)
			mustDo(t, m, act, machine.Applied)
			hasNumbers(t, name, m, was)
			begins(t, name, m, true, true, "SN-1", setUpCard[bmcMAC])
			mustDo(t, m, changesIt, machine.Applied)
			mustDo(t, m, swapped("SN-NEW"), machine.Applied)
			if got := numberOf(m, "gpu1.mac.1"); got == setUpCard["gpu1.mac.1"] {
				t.Errorf("%s: the part before has its address %s yet", name, got)
			}
			mustDo(t, m, swapped("SN-1"), machine.Applied)
			was[bmcMAC] = "02:00:5E:00:70:01"
			hasNumbers(t, name+", the part of the baseline", m, was)
		}
	})
	t.Run("after it, only again takes one, of a part that is out too", func(t *testing.T) {
		m := build(t, numbered(twoCards))
		mustDo(t, m, freezes, machine.Applied)
		mustDo(t, m, swapped("SN-1"), machine.Applied)
		mustDo(t, m, changesIt, machine.Applied)
		mustDo(t, m, gpu1Gone, machine.Applied)
		seq, blob := m.View().Seq(), string(saved(t, m))
		refusedBy(t, m, freezes, machine.BaselineFrozen)
		nothingPublished(t, m, seq, "a baseline refused")
		if string(saved(t, m)) != blob {
			t.Error("a baseline refused changed the machine")
		}
		was := numbersNow(m)
		mustDo(t, m, anew, machine.Applied)
		for _, c := range since(t, m, seq) {
			for _, e := range c.Events {
				if !machine.IsMark(e.Key) && e.Key != settledKey {
					t.Errorf("%s changed", e.Key)
				}
			}
		}
		hasNumbers(t, "again", m, was)
		begins(t, "again", m, true, true, "SN-LATER", "02:00:5E:00:70:01")
		mustDo(t, m, swapped("SN-0000"), machine.Applied)
		if got := numberOf(m, "gpu1.mac.1"); got == twoCards["gpu1.mac.1"] {
			t.Error("the first serial number of before has its address yet")
		}
		mustDo(t, m, swapped("SN-LATER"), machine.Applied)
		hasNumbers(t, "the part of the baseline", m, was)
	})
	t.Run("one with nothing changed holds no number", func(t *testing.T) {
		m := build(t, numbered(twoCards))
		mustDo(t, m, anew, machine.Applied)
		if blob := string(saved(t, m)); strings.Contains(blob, `"baseline"`) || strings.Contains(blob, "setup") {
			t.Errorf("the snapshot is %s", blob)
		}
	})
	t.Run("a quantity of a part's own name is no number, though the part's numbers changed", func(t *testing.T) {
		reads := func(text string) *machine.Core {
			o := numbered(twoCards)
			o.state["q:gpu1"] = valid(text)
			return build(t, o)
		}
		was, m := reads("7"), reads("8")
		mustDo(t, was, setsUp, machine.Applied)
		mustRestore(t, m, saved(t, was))
		mustDo(t, m, freezes, machine.Applied)
		mustRestore(t, reads("8"), saved(t, m))
	})
	t.Run("only the operator takes one", func(t *testing.T) {
		mustDo(t, build(t, numbered(twoCards)), cmd(bmc, machine.Baseline{}), machine.Unreachable)
	})
}

// A new part may have a number of the old one, which no draw gives it.
func TestBaselineOfPartWithOldNumber(t *testing.T) {
	m := build(t, numbered(twoCards))
	mustDo(t, m, cmd(operator, machine.Replace{Component: "gpu1", Serial: "SN-1", Identity: map[statekey.Key]string{
		"q:gpu1.uuid": twoCards["gpu1.uuid"]}}), machine.Applied)
	mustDo(t, m, freezes, machine.Applied)
	if got, _ := m.BaselineOf("q:gpu1.uuid"); got != twoCards["gpu1.uuid"] {
		t.Errorf("the baseline has %s", got)
	}
}

// A baseline taken where the machine shows few of a part's numbers has the others too, as they were stated elsewhere.
func TestBaselineTakenWithFew(t *testing.T) {
	m, few := build(t, numbered(twoCards)), build(t, numbered(map[string]string{"gpu1.mac.1": twoCards["gpu1.mac.1"]}))
	mustDo(t, m, cmd(operator, machine.Replace{Component: "gpu1", Serial: "SN-1", Identity: map[statekey.Key]string{
		statekey.Quantity("gpu1.uuid"): "5e0c7a51-6d3e-4f82-9a17-c45e08d1f36b"}}), machine.Applied)
	was := numbersNow(m)
	mustRestore(t, few, saved(t, m))
	mustDo(t, few, freezes, machine.Applied)
	mustRestore(t, m, saved(t, few))
	mustDo(t, m, swapped("SN-2"), machine.Applied)
	mustDo(t, m, swapped("SN-1"), machine.Applied)
	hasNumbers(t, "the part of the baseline", m, was)
}

// noBaselines are snapshots whose baseline, or whether the machine is set up, is of no form, and of has one with a mark.
func noBaselines(t testing.TB) (of []byte, bad map[string][]byte) {
	t.Helper()
	m := build(t, numbered(twoCards))
	mustDo(t, m, setsUp, machine.Applied)
	blob := saved(t, m)
	with := func(key string, v any) []byte {
		return mutate(t, blob, func(top map[string]any) { top["baseline"].(map[string]any)[key] = v })
	}
	counted := func(text string, setup bool) []byte {
		return mutate(t, blob, func(top map[string]any) {
			top["state"].(map[string]any)[string(settledKey)] = map[string]any{"text": text, "validity": "valid"}
			if !setup {
				delete(top, "setup")
			}
		})
	}
	renewed := string(statekey.Region("gpu1", statekey.Renewed))
	return with(renewed, ""), map[string][]byte{
		"a number that is no text":            with(string(statekey.Serial("gpu1")), 1),
		"a reading":                           with("q:gpu1.temp0", "40"),
		"a state":                             with(string(gpuActive), "1.0"),
		"a mark with a text":                  with(renewed, "x"),
		"a mark of no part":                   with(string(statekey.Region("none", statekey.Renewed)), ""),
		"a count that is none":                counted("-1", false),
		"a count that is no text":             counted("01", false),
		"a count of a machine that is set up": counted("1", true),
		"a list":                              mutate(t, blob, func(v map[string]any) { v["baseline"] = []any{} }),
		"a setup that is false":               mutate(t, blob, func(v map[string]any) { v["setup"] = false }),
		"a setup that is a text":              mutate(t, blob, func(v map[string]any) { v["setup"] = "true" }),
		"a number given twice": appendTop(t, mutate(t, blob, func(v map[string]any) { delete(v, "baseline") }),
			`"baseline":{"q:gpu1.serial":"A","q:gpu1.serial":"B"}`),
	}
}

func TestReaderBaseline(t *testing.T) {
	of, bad := noBaselines(t)
	mustRestore(t, build(t, numbered(twoCards)), of)
	for name, blob := range bad {
		t.Run(name, func(t *testing.T) { tryRestore(t, blob, machine.ErrSnapshot) })
	}
}

// FuzzRestoreBaseline holds, for any bytes, that a machine takes them with a baseline that it saves and restores again as it is,
// or not at all, and that its parts can be replaced, and be taken as the first ones, by whatever numbers that has.
func FuzzRestoreBaseline(f *testing.F) {
	of, bad := noBaselines(f)
	f.Add(of)
	for _, blob := range bad {
		f.Add(blob)
	}
	for _, text := range []string{"", " ", "x", "02:00:5E", "FF:FF:FF:FF:FF:FF", "02:00:5E:00:20:01 02:00:5E:00:20:02"} {
		f.Add(mutate(f, of, func(v map[string]any) {
			for _, id := range []string{"q:gpu1.mac.1", "q:gpu1.guid.1", "q:gpu1.uuid"} {
				v["baseline"].(map[string]any)[id] = text
			}
		}))
	}
	m := build(f, numbered(twoCards))
	for _, c := range []machine.Command{setsUp, swapped("SN-1"), changesIt, anew, swapped("SN-2")} {
		mustDo(f, m, c, machine.Applied)
	}
	f.Add(saved(f, m))
	f.Fuzz(func(t *testing.T, data []byte) {
		m := build(t, numbered(twoCards))
		before, seq := saved(t, m), m.View().Seq()
		if err := m.Restore(bytes.NewReader(data)); err != nil {
			refused(t, m, err, before, seq, sentinels...)
			return
		}
		restores := func(what string) {
			t.Helper()
			blob, other := saved(t, m), build(t, numbered(twoCards))
			if err := other.Restore(bytes.NewReader(blob)); err != nil {
				t.Fatalf("%s: what was saved does not restore: %v\n%s", what, err, blob)
			}
			if again := saved(t, other); !bytes.Equal(again, blob) {
				t.Fatalf("%s: saved again it is\n%s\nand was\n%s", what, again, blob)
			}
		}
		restores("restored")
		first, _ := m.BaselineOf(statekey.Serial("gpu1"))
		for _, c := range []machine.Command{swapped("SN-7"), swapped(first), anew, swapped("SN-8"), changesIt} {
			m.Do(c)
			restores("gone on")
		}
	})
}
