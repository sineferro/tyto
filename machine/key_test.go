// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/machine"
)

// names are identifiers in the platform's grammar, at the edges of it.
var names = []string{"a", "A", "0", "host", "gpu1", "psu-2", "nic_1", "Z9-z_0", strings.Repeat("n", 128)}

// every is a key of each class, its owner and names built from n and m.
func every(n, m string) []machine.Key {
	return []machine.Key{
		machine.Quantity(n), machine.Quantity(n + "." + m), machine.Serial(n), machine.Held(n), machine.Biased(n),
		machine.Faulted(n, machine.FaultAbsent), machine.Faulted(n, machine.FaultPostHang),
		machine.Faulted(n, machine.FaultMisseat), machine.Region(n, machine.LinkWidth),
		machine.Region(n, machine.HealthRegion), machine.Region(n, machine.KeptHealth),
		machine.Region(n, machine.PowerRegion), machine.Region(n, machine.BootProgress),
		machine.Region(n, machine.BootProgressSince), machine.Region(n, machine.OSResponse), machine.Region(n, machine.Resets),
		machine.Region(n, machine.BootTarget), machine.Region(n, machine.BootConsumedNext),
		machine.Slot(n, m, machine.Active), machine.Slot(n, m, machine.Pending),
		machine.Staged(n, m), machine.Setting(n, m+".x.y"), machine.Attached(n, m),
		machine.Unplugged(n, m), machine.LinkDown(n, m),
	}
}

// rebuilt is k made again from its parts, as its class says.
func rebuilt(k machine.Key) machine.Key {
	switch k.Class() {
	case machine.QuantityKey:
		return machine.Quantity(k.Name())
	case machine.InputKey:
		return machine.Input(k.Name())
	case machine.FaultKey:
		return machine.Faulted(k.Owner(), k.Name())
	case machine.RegionKey:
		return machine.Region(k.Owner(), k.Name())
	case machine.SlotKey:
		return machine.Slot(k.Owner(), k.Name(), k.Slot())
	case machine.StagedKey:
		return machine.Staged(k.Owner(), k.Name())
	case machine.SettingKey:
		return machine.Setting(k.Owner(), k.Name())
	case machine.MediaKey:
		return machine.Attached(k.Owner(), k.Name())
	case machine.CableKey:
		return machine.Unplugged(k.Owner(), k.Name())
	case machine.LinkDownKey:
		return machine.LinkDown(k.Owner(), k.Name())
	}
	return ""
}

func TestParseKey(t *testing.T) {
	t.Run("every class's constructor output parses, prints the same bytes and takes apart to itself", func(t *testing.T) {
		n := 0
		for _, owner := range names {
			for _, name := range names {
				for _, k := range every(owner, name) {
					n++
					got, err := machine.ParseKey(k.String())
					if err != nil || got != k || rebuilt(got) != k || k.Class() == 0 {
						t.Errorf("ParseKey(%q) = %q, %v; rebuilt %q", k, got, err, rebuilt(got))
					}
				}
			}
		}
		if n < 1000 {
			t.Errorf("%d keys tried", n)
		}
	})
	t.Run("a key says its class, owner and names", func(t *testing.T) {
		for _, c := range []struct {
			key               machine.Key
			class             machine.KeyClass
			owner, name, slot string
		}{
			{"q:gpu1.temp0", machine.QuantityKey, "", "gpu1.temp0", ""},
			{"i:psu1.load0", machine.InputKey, "", "psu1.load0", ""},
			{"f:psu1.out.hold", machine.FaultKey, "psu1.out", "hold", ""},
			{"f:host.absent", machine.FaultKey, "host", "absent", ""},
			{"node.power", machine.RegionKey, "node", "power", ""},
			{"host.boot-order", machine.RegionKey, "host", "boot-order", ""},
			{"gpu1.fw.pending", machine.SlotKey, "gpu1", "fw", "pending"},
			{"host.setting.a.b.c", machine.SettingKey, "host", "a.b.c", ""},
			{"host.staged.Boot Mode", machine.StagedKey, "host", "Boot Mode", ""},
			{"host.media.Slot1", machine.MediaKey, "host", "Slot1", ""},
			{"host.cable.NIC.Slot.1", machine.CableKey, "host", "NIC.Slot.1", ""},
			{"host.link-down.NIC.Slot.1", machine.LinkDownKey, "host", "NIC.Slot.1", ""},
		} {
			got, err := machine.ParseKey(c.key.String())
			if err != nil || got.Class() != c.class || got.Owner() != c.owner || got.Name() != c.name ||
				got.Slot() != c.slot {
				t.Errorf("%q: class %d, owner %q, name %q, slot %q (%v); want %d, %q, %q, %q", c.key, got.Class(),
					got.Owner(), got.Name(), got.Slot(), err, c.class, c.owner, c.name, c.slot)
			}
		}
	})
	t.Run("a setting name holding dots parses whole", func(t *testing.T) {
		k, err := machine.ParseKey("host.setting.Order/Order.0.x")
		if err != nil || k.Name() != "Order/Order.0.x" || k.Owner() != "host" {
			t.Errorf("%q, %v; want the whole name under host", k.Name(), err)
		}
	})
	t.Run("text outside the grammar is refused, quoting none of it", func(t *testing.T) {
		const canary = "zq9canary"
		for name, s := range map[string]string{
			"nothing":                     "",
			"an empty owner":              ".power",
			"an empty owner of a slot":    ".fw.active",
			"a bare quantity":             "q:",
			"a bare input":                "i:",
			"a bare fault":                "f:",
			"a prefix of no class":        "x:host.power",
			"a trailing dot":              "host.power.",
			"a region and a dot":          "host.",
			"an owner alone":              "host",
			"a word that is no region":    "host." + canary,
			"a word of the wrong case":    "host.Power",
			"a slot that is neither":      "gpu1.fw.old",
			"a slot with a dot":           "gpu1.fw.active.x",
			"a setting with no name":      "host.setting.",
			"a staged with no name":       "host.staged.",
			"a media with no slot":        "host.media.",
			"an owner that is no name":    "a b.power",
			"an owner with a dot":         "a.b.power",
			"a fault with no target":      "f:.hold",
			"a fault that is none":        "f:host.melted",
			"a fault with no fault":       "f:host",
			"a fault of a target no name": "f:a b.absent",
			"text that is no UTF-8":       "host.setting.\xff",
			"a key over the bound":        "q:" + strings.Repeat("x", 1<<20),
		} {
			k, err := machine.ParseKey(s)
			if !errors.Is(err, machine.ErrKey) || k != "" || strings.Contains(err.Error(), canary) {
				t.Errorf("%s: %q, %v; want ErrKey, quoting nothing", name, k, err)
			}
		}
	})
	t.Run("the names of the grammar are the platform's identifiers", func(t *testing.T) {
		for _, n := range []string{"", "-a", "_a", "a.b", "a b", "a/b", "a:b", "é"} {
			if platform.IsName(n) {
				t.Errorf("%q is taken for a name", n)
			}
			if k, err := machine.ParseKey(n + ".power"); err == nil {
				t.Errorf("the owner %q parsed as %q", n, k)
			}
		}
	})
}

func FuzzParseKey(f *testing.F) {
	for _, k := range every("host", "name") {
		f.Add(k.String())
	}
	for _, s := range []string{"", "q:", "f:", "i:", "i:a.b", "node.power", "a.b.c.d", "x.setting.", ".", "..", "q:\xff",
		"f:a.b.hold", "f:a.b.offset", "f:.offset", "f:a.b.misseat", "a.health-kept.x", "a.cable.", "a.cable.b.c", "a.link-down.",
		"a.link-down.b.c"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		k, err := machine.ParseKey(s)
		if err != nil {
			if k != "" || k.Class() != 0 || !errors.Is(err, machine.ErrKey) {
				t.Fatalf("a refusal gave %q, class %d, %v", k, k.Class(), err)
			}
			return
		}
		again, err := machine.ParseKey(k.String())
		if err != nil || again != k || k.String() != s || rebuilt(k) != k {
			t.Fatalf("%q parsed to %q, then %q (%v), rebuilt %q", s, k, again, err, rebuilt(k))
		}
	})
}

// The platform reads a computer's boot progress by the region word machine keys it by, which it cannot import.
func TestBootProgressIsTheWordPlatformReads(t *testing.T) {
	p := &platform.Platform{Hardware: platform.Hardware{
		Wiring:     map[string]platform.Wiring{"bmc": {Power: "host"}},
		Statechart: map[string]platform.Chart{"host": {Regions: []string{machine.PowerRegion, machine.BootProgress}}}}}
	if !p.Booting("bmc") {
		t.Error("a computer with the machine's boot progress region does not boot")
	}
}
