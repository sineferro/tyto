// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/qemu/qemutest"
	"github.com/sineferro/tyto/machine/backend"
)

// A card whose address the machine changes has the new one from the next process on, and its boot entries with it.
func TestCardAddress(t *testing.T) {
	fresh := [6]byte{0x02, 0, 0x5e, 0, 0x30, 1}
	var now [6]byte
	// Beside the firmware's, an entry of the card at an address that it had once, and one that starts at the card and names none.
	img := edited(firmwareStore(), func(vars []qemutest.NVVar) []qemutest.NVVar {
		once := qemutest.PXEPath(0x10, [6]byte{2, 0, 0x5e, 9})
		vars = append(vars, qemutest.Global("Boot000B", qemutest.LoadOption("disk", qemutest.PXEPath(0x8, netMAC))))
		return append(vars, qemutest.Global("Boot0009", qemutest.LoadOption("old", once)),
			qemutest.Global("Boot000A", qemutest.LoadOption("odd", qemutest.DiskPath(0x10, 0, 5))))
	})
	readable := true
	opened := func(t *testing.T) *bootRig {
		t.Helper()
		r := newRig(t)
		must(t, os.MkdirAll(r.dir, 0o700))
		must(t, os.WriteFile(filepath.Join(r.dir, varsFile), img, 0o600))
		c := r.bootConfig()
		c.Address = func(card string) ([6]byte, bool) { return now, readable && card == "nic" }
		return &bootRig{r, r.openWith(c)}
	}
	given := func(f *fake) string {
		i := slices.IndexFunc(f.Args, func(a string) bool { return strings.Contains(a, "mac=") })
		if i < 0 {
			return ""
		}
		_, mac, _ := strings.Cut(f.Args[i], "mac=")
		mac, _, _ = strings.Cut(mac, ",")
		return mac
	}
	const renewed = "02:00:5e:00:30:01"
	t.Run("T-HOST-109", func(t *testing.T) {
		now = netMAC
		r := opened(t)
		order := r.order()
		was := given(r.begin(1, backend.Boot{}))
		r.kill(1)
		r.forget()
		now = fresh
		if got := given(r.begin(2, backend.Boot{Target: "Pxe"})); was == renewed || got != renewed {
			t.Errorf("the card had %s, and then %s, want %s", was, got, renewed)
		}
		r.none(r.v)
		r.wantOrder("with the new address", order...)
		if got := qemutest.Numbers(r.standing("BootNext")); !slices.Equal(got, []uint16{pxeNo}) {
			t.Errorf("a boot by network starts entry %04x, want the card's own", got)
		}
		for name, path := range map[string][]byte{"Boot0003": qemutest.PXEPath(0x10, fresh),
			"Boot0004": qemutest.PXE6Path(0x10, fresh), "Boot0005": qemutest.HTTPPath(0x10, fresh)} {
			title := map[string]string{"Boot0003": "UEFI HTTPv4", "Boot0004": "UEFI PXEv4", "Boot0005": "UEFI HARDDRIVE"}[name]
			if got := r.standing(name); !slices.Equal(got, qemutest.LoadOption(title, path, 'a')) {
				t.Errorf("%s is %x", name, got)
			}
		}
		kept := slices.DeleteFunc(qemutest.ReadNVRAM(r.file()), func(v qemutest.NVVar) bool { return v.Name != cardsName })
		if len(kept) != 1 || kept[0].Attrs&4 != 0 {
			t.Errorf("the addresses are kept in %+v, want one variable that the guest does not see as it runs", kept)
		}
		for _, name := range []string{"Boot0001", "Boot0008", "Boot0009", "Boot000A", "Boot000B"} {
			if got := r.standing(name); !slices.Equal(got, qemutest.NVStanding(img, name)) {
				t.Errorf("%s, of no card, is %x", name, got)
			}
		}
	})
	t.Run("a reset gives the new one by a new process, and keeps the process that has it", func(t *testing.T) {
		now, readable = netMAC, true
		r := opened(t)
		f := r.begin(1, backend.Boot{})
		was := given(f)
		reset := func(n uint64) { r.v.Do(backend.Order{Op: backend.Reset, Start: 1, Resets: n}) }
		kept := func(what string, n uint64) {
			t.Helper()
			f.Sync()
			reset(n)
			if got := f.Sync(); !f.Alive() || !slices.Equal(got, []string{"system_reset"}) {
				t.Fatalf("%s: the process was asked %v", what, got)
			}
		}
		kept("nothing changed", 1)
		now = fresh
		reset(2)
		old := f
		if f = r.next(); old.Alive() || was == renewed || given(f) != renewed {
			t.Errorf("the card had %s, and after the reset %s, want %s in a new process", was, given(f), renewed)
		}
		kept("the new one has it", 3)
		now = [6]byte{3, 0, 0x5e, 0, 0x30, 1}
		kept("an address that no card may have", 4)
		readable = false
		kept("an address that is none to read", 5)
	})
	t.Run("another VM on the directory finds the card's entries, whatever address they have", func(t *testing.T) {
		now, readable = fresh, true
		r := opened(t)
		order := r.order()
		again := func(c Config) {
			t.Helper()
			r.v.Close()
			r.v = r.openWith(c)
			r.begin(1, backend.Boot{})
			r.kill(1)
			r.forget()
			r.wantOrder("another VM", order...)
		}
		c := r.bootConfig()
		c.Address = func(string) ([6]byte, bool) { return now, true }
		more := c
		more.Cards = append(slices.Clone(c.Cards), Card{ID: "second", MAC: [6]byte{2, 0, 0x5e, 0, 0x30, 2}})
		more.Address = nil
		for _, step := range []struct {
			c    Config
			has  [6]byte // the card's address
			want [6]byte // that of its entries
		}{{c, fresh, fresh}, {c, netMAC, netMAC}, {c, netMAC, netMAC}, {c, fresh, fresh}, {more, fresh, fresh}} {
			now = step.has
			again(step.c)
			want := qemutest.LoadOption("UEFI PXEv4", qemutest.PXE6Path(0x10, step.want), 'a')
			if got := r.standing("Boot0004"); !slices.Equal(got, want) {
				t.Errorf("the card at %x: Boot0004 is %x", step.has, got)
			}
		}
	})
	t.Run("an address that is none to read, or no card's, leaves the card's", func(t *testing.T) {
		now, readable = fresh, false
		r := opened(t)
		was := given(r.begin(1, backend.Boot{}))
		r.kill(1)
		readable, now = true, [6]byte{3, 0, 0x5e, 0, 0x30, 1}
		if got := given(r.begin(2, backend.Boot{})); was == renewed || got != was {
			t.Errorf("the card had %s, and then %s", was, got)
		}
	})
}
