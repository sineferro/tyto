// SPDX-License-Identifier: BSD-3-Clause

package controller_test

import (
	"errors"
	"testing"
	"time"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/ipmitable"
	"github.com/sineferro/tyto/machine"
)

// A countdown goes on over a snapshot with what it had left of it, and so does the store that only a surface shows.
func TestBootRestored(t *testing.T) {
	for name, store := range map[string]controller.BootStore{"one store": oneStore, "a boot by IPMI's": ipmiTaken,
		"a boot by Redfish's": redfishTaken} {
		t.Run(name, func(t *testing.T) {
			b := bootOf(t, bootWorld{store: store})
			shown, ended := "Once Pxe UEFI", "Disabled Pxe UEFI"
			if store.Split {
				b.overrides("Once", "UefiBootNext", "UEFI")
				shown, ended = "Once UefiBootNext UEFI", "Once UefiBootNext UEFI"
			}
			b.sets(pxeOnce)
			b.after(20 * time.Second)
			saved := b.saves()
			b.after(100 * time.Second)
			b.wantFlags("after the countdown", notValid(pxeOnce))
			b.overrides("Once", "BiosSetup", "UEFI")
			b.restores(saved)
			b.wantOverride("restored", shown)
			b.after(39 * time.Second)
			b.wantFlags("restored, before its end", pxeOnce)
			b.after(time.Second)
			b.wantFlags("restored, at its end", notValid(pxeOnce))
			b.wantOverride("restored, at its end", ended)
		})
	}
	t.Run("flags that parameter 3 keeps have no end until its clearing", func(t *testing.T) {
		b := bootOf(t, bootWorld{})
		b.sets(pxeOnce)
		b.clears(ipmitable.KeepsUncontrolled)
		saved := b.saves()
		if k := saved.durable.Boot; k == nil || k.Count == nil || !k.Count.Until.IsZero() {
			t.Errorf("the state kept is %+v, want a countdown without an end", k)
		}
		b.restores(saved)
		b.after(2 * time.Minute)
		b.wantFlags("restored", pxeOnce)
		b.clears(0)
		b.after(bootExpiry)
		b.wantFlags("a minute from its clearing", notValid(pxeOnce))
	})
	t.Run("a state from before the flags leaves nothing that counts down to the end of the override there", func(t *testing.T) {
		b := bootOf(t, bootWorld{})
		b.overrides("Once", "Hdd", "UEFI")
		saved := b.saves()
		b.sets(pxeOnce)
		b.restores(saved)
		b.after(2 * time.Minute)
		b.wantOverride("two minutes after the restore", "Once Hdd UEFI")
	})
	t.Run("a state from before the store was written empties it", func(t *testing.T) {
		b := bootOf(t, bootWorld{store: redfishTaken})
		empty := b.saves()
		b.sets(pxeOnce)
		b.restores(empty)
		b.wantFlags("restored", noFlags)
	})
}

// Flags that have ended, or that a factory default took away, are kept as nobody's.
func TestBootKeepsNothing(t *testing.T) {
	asks := asking(pxeOnce, true, 0)
	for _, c := range []struct {
		name  string
		store controller.BootStore
		ends  func(b *booter)
	}{
		{"expired", oneStore, func(b *booter) { b.after(bootExpiry) }},
		{"at its factory defaults", oneStore, func(b *booter) { b.c.FactoryDefault() }},
		{"a CMOS clear that a boot took", lastingOne, (*booter).restarts},
		{"a CMOS clear that is asked for no more", lastingOne, func(b *booter) { b.sets(pxeOnce) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := bootOf(t, bootWorld{store: c.store})
			b.sets(asks)
			if b.c.Save().Boot == nil {
				t.Fatal("the state keeps nothing of the flags while they stand")
			}
			c.ends(b)
			if k := b.c.Save().Boot; k != nil {
				t.Errorf("the state kept is %+v, want none", *k)
			}
		})
	}
}

// What a state holds of the boot options that the controller could not have written is refused.
func TestBootStateRefused(t *testing.T) {
	now := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	aside := func(change func(a *controller.AsideBoot)) *controller.BootKept {
		a := &controller.AsideBoot{Enabled: machine.Once, Target: "Pxe", Mode: "UEFI"}
		change(a)
		return &controller.BootKept{Aside: a, OfIPMI: true}
	}
	count := func(left time.Duration) *controller.BootKept {
		return &controller.BootKept{Count: &controller.BootCount{Until: now.Add(left)}}
	}
	as := func(*controller.AsideBoot) {}
	redfishs := aside(as)
	redfishs.OfIPMI = false
	split := bootWorld{store: redfishTaken}
	for _, c := range []struct {
		name  string
		world bootWorld
		kept  *controller.BootKept
		takes bool
	}{
		{"nothing", split, nil, true},
		{"the store of IPMI, held aside", split, aside(as), true},
		{"that of Redfish, which a boot takes", split, redfishs, false},
		{"a store aside where there is one alone", bootWorld{}, aside(as), false},
		{"a store of IPMI's that is not there", split, &controller.BootKept{OfIPMI: true}, false},
		{"an enablement in Redfish's word", split, aside(func(a *controller.AsideBoot) { a.Enabled = "Once" }), false},
		{"a target that the capture does not list", split, aside(func(a *controller.AsideBoot) { a.Target = "Network" }), false},
		{"a mode that there is not", split, aside(func(a *controller.AsideBoot) { a.Mode = "BIOS" }), false},
		{"a next boot", split, aside(func(a *controller.AsideBoot) { a.Next = "Boot000B" }), true},
		{"a next boot that is no option", split, aside(func(a *controller.AsideBoot) { a.Next = "Boot00FF" }), false},
		{"a countdown of a whole minute", bootWorld{}, count(bootExpiry), true},
		{"a countdown of more", bootWorld{}, count(bootExpiry + 1), false},
		{"a countdown of flags that never expire", bootWorld{store: lastingOne}, count(0), false},
		{"a CMOS clear", bootWorld{}, &controller.BootKept{ClearCMOS: true}, true},
		{"a CMOS clear of a controller without flags", bootWorld{noOverride: true}, &controller.BootKept{ClearCMOS: true}, false},
		{"a countdown of a controller without flags", bootWorld{noOverride: true}, count(0), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := bootOf(t, c.world)
			d := b.c.Save()
			d.Saved, d.Boot = now, c.kept
			if _, err := b.c.Prepare(d); (err == nil) != c.takes || err != nil && !errors.Is(err, controller.ErrDurable) {
				t.Errorf("Prepare = %v, want it taken: %v", err, c.takes)
			}
		})
	}
}

// A CMOS clear outlives what the flags that ask for it do, and the verbosity does not. Neither is there without its flags.
func TestBootMoreKept(t *testing.T) {
	asks := asking(pxeOnce, true, 2)
	for _, c := range []struct {
		name  string
		store controller.BootStore
		ends  func(b *booter)
		want  bool // the CMOS clear
	}{
		{"a reset of the controller", lastingOne, func(b *booter) { b.c.Reset() }, true},
		{"a reset as a boot begins", oneStore, func(b *booter) { b.controls(chassisReset); b.c.Reset() }, true},
		{"a loss of AC", lastingOne, (*booter).losesAC, true},
		{"a restore", lastingOne, func(b *booter) { saved := b.saves(); b.sets(pxeOnce); b.restores(saved) }, true},
		{"a restore of a store of its own", redfishTaken, func(b *booter) {
			saved := b.saves()
			b.overrides("Once", "Pxe", "UEFI")
			b.sets(pxeOnce)
			b.restores(saved)
		}, true},
		{"a restore from before it", lastingOne, func(b *booter) {
			b.sets(pxeOnce)
			saved := b.saves()
			b.sets(asks)
			b.restores(saved)
		}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := bootOf(t, bootWorld{store: c.store})
			b.sets(asks)
			c.ends(b)
			b.wantFlags("after it", asking(pxeOnce, c.want, 0))
		})
	}
}

// A controller of another level takes of the flags' state what it could have made itself: the countdown where its flags
// expire, the store held aside where that is the same surface's and takes its words, and the CMOS clear where the flags that
// ask for it go too.
func TestBootMoved(t *testing.T) {
	const enabled = "BootSourceOverrideEnabled"
	split := bootWorld{store: redfishTaken}
	legacy := bootWorld{store: redfishTaken, caps: platform.BootOverride{Modes: []string{"Legacy"}}}
	without := bootWorld{noIPMI: true}
	for _, c := range []struct {
		name       string
		from       bootWorld
		both       bool // Redfish had set an override of its own
		to         []bootWorld
		then, ends bool   // the valid bit after the move, and at the end of the countdown
		clears     bool   // the CMOS clear after the move
		redfish    string // the enablement that Redfish shows at the end of the countdown
	}{
		{"joined", bootWorld{}, false, []bootWorld{{}}, true, false, true, "Disabled"},
		{"to a level without IPMI and back", bootWorld{}, false, []bootWorld{without, {}}, true, true, false, "Once"},
		{"to flags that never expire", bootWorld{}, false, []bootWorld{{store: lastingOne}}, true, true, true, "Once"},
		{"split alike", split, false, []bootWorld{split}, true, false, true, "Disabled"},
		{"split for another", split, false, []bootWorld{{store: ipmiTaken}}, false, false, false, "Disabled"},
		{"split, to joined", split, false, []bootWorld{{}}, false, false, false, "Disabled"},
		{"a boot by IPMI's, to joined", bootWorld{store: ipmiTaken}, true, []bootWorld{{}}, true, false, true, "Disabled"},
		{"split, to a set that does not take the mode", split, false, []bootWorld{legacy}, false, false, false, "Disabled"},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := bootOf(t, c.from)
			if c.both {
				b.overrides("Once", "Hdd", "UEFI")
			}
			b.sets(asking(pxeOnce, true, 0))
			b.after(20 * time.Second)
			for _, w := range c.to {
				b.moves(w)
			}
			if got := b.flags(); got.Valid != c.then || got.More.ClearCMOS != c.clears {
				t.Errorf("after the move the flags are %+v, want them valid %v, with a CMOS clear %v", got, c.then, c.clears)
			}
			b.after(40 * time.Second)
			if got := b.flags(); got.Valid != c.ends {
				t.Errorf("at the end of the countdown the flags are %+v, want them valid %v", got, c.ends)
			}
			if got := b.shows(enabled); got != c.redfish {
				t.Errorf("at the end of the countdown Redfish shows the override %s, want %s", got, c.redfish)
			}
		})
	}
}
