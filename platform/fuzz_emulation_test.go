// SPDX-License-Identifier: BSD-3-Clause

package platform_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/sineferro/tyto/platform"
)

// FuzzEmulation holds the emulation file to its rules: whatever it says, the tree is refused or loads with recipes whose
// pieces lie within their storage and do not overlap, whose environment lies within the boot flash and holds its
// variables, that serve on exactly one port, and whose levels no other recipe holds.
func FuzzEmulation(f *testing.F) {
	f.Add(emuRich)
	f.Add(emuFile(f, "sdk.yaml", "v11.01", "STD-1.0.1"))
	f.Add(emuFile(f, "catalina.yaml", "20250619123021", "STD-1.0.2"))
	f.Add(emuFile(f, "romulus.yaml", "20250128071340", "STD-1.0.1"))
	f.Add(emuFile(f, "catalina-cpld.yaml", "20251217025154", "STD-1.0.2"))
	for _, r := range append(emuBroken, emuHostile...) {
		f.Add(r.mutate(emuRich))
	}
	for _, usb := range []string{"hub: /machine/soc/vhub, driver: soc.vhub-hub, ports: 7", "hub: /machine/soc/vhub, ports: 7",
		"hub: /machine/soc/vhub, driver: soc.vhub-hub, ports: 8", "hub: \"/machine/a,b\", driver: soc.vhub-hub, ports: 1",
		"hub: /machine/soc/../vhub, driver: soc.vhub-hub, ports: 1", "hub: /machine//vhub, driver: soc.vhub-hub, ports: 1",
		"hub: /machine/vhub/, driver: soc.vhub-hub, ports: 1", "hub: /machine/.vhub, driver: soc.vhub-hub, ports: 1",
		"hub: \"/machine/a\\tb\", driver: soc.vhub-hub, ports: 1", "hub: \"/machine/a[0]\", driver: soc.vhub-hub, ports: 1",
		"hub: /machine/soc/vhub, driver: \"a,b\", ports: 1"} {
		f.Add(emuSub("    kcs: 3\n", "    usb: {"+usb+"}\n    kcs: 3\n")(emuRich))
	}
	f.Add(emuStorage(emuFirst, "{as: emmc, size: 64GiB, pieces: [{at: 0, length: 8GiB}]}")(emuRich))
	f.Add(emuStorage(emuFirst, "{as: emmc, size: 65GiB, pieces: [{at: 0, from: 64GiB}]}")(emuRich))
	f.Add(emuSub("    clock: {", emuPLDM+"    clock: {")(emuRich))
	f.Add("apiVersion: tyto/v1\nkind: Emulation\nrecipes: []\n")
	f.Add("apiVersion: tyto/v1\nkind: Emulation\n")
	f.Fuzz(func(t *testing.T, doc string) {
		if doc == "" {
			t.Skip("an empty body removes the file from the test tree")
		}
		p, err := platform.Load(emuTree(map[string]string{emuBMC: doc}), b1)
		if err != nil {
			if !errors.Is(err, platform.ErrMalformed) && !errors.Is(err, platform.ErrReference) &&
				!errors.Is(err, platform.ErrVersion) && !errors.Is(err, platform.ErrTooLarge) {
				t.Fatalf("refused as %v, want a fixed class", err)
			}
			return
		}
		e := p.Emulation["bmc"]
		if e == nil || len(e.Recipes) == 0 {
			t.Fatal("a tree with the file loaded with no recipe")
		}
		seen := map[string]bool{}
		for i, r := range e.Recipes {
			for _, l := range r.Levels {
				if seen[l] {
					t.Fatalf("recipe %d holds for a level another holds for", i)
				}
				seen[l] = true
			}
			if len(r.Levels) == 0 && len(e.Recipes) > 1 {
				t.Fatalf("recipe %d holds for every level beside others", i)
			}
			checkRecipe(t, i, &r)
		}
	})
}

func checkRecipe(t *testing.T, i int, r *platform.Recipe) {
	t.Helper()
	serving := 0
	ports := map[string]bool{}
	for _, n := range r.Network {
		ports[n.Port] = true
		if n.Serves {
			serving++
		}
	}
	if serving != 1 {
		t.Fatalf("recipe %d serves on %d ports", i, serving)
	}
	if len(r.Storage) == 0 || r.Storage[0].As != platform.StorageFlash {
		t.Fatalf("recipe %d has no boot flash first", i)
	}
	for _, s := range r.Storage {
		largest := platform.Size(4 << 30)
		if s.As == platform.StorageEMMC {
			largest = 64 << 30
		}
		if s.Size <= 0 || s.Size > largest {
			t.Fatalf("recipe %d has a storage of %d bytes", i, s.Size)
		}
		for j, a := range s.Pieces {
			if a.At < 0 || a.At >= s.Size || a.Length < 0 || a.At+a.Length > s.Size {
				t.Fatalf("recipe %d piece %d at %d length %d outside its %d bytes", i, j, a.At, a.Length, s.Size)
			}
			for _, b := range s.Pieces[:j] {
				if a.Length > 0 && b.Length > 0 && a.At < b.At+b.Length && b.At < a.At+a.Length {
					t.Fatalf("recipe %d has pieces that overlap", i)
				}
			}
		}
	}
	flashes := platform.Size(0)
	for _, s := range r.Storage {
		if s.As == platform.StorageFlash {
			flashes += s.Size
		}
	}
	if flashes > 16<<30 {
		t.Fatalf("recipe %d has flashes of %d bytes", i, flashes)
	}
	if u := r.USB; u != nil && (u.Ports < 1 || u.Ports > 7 || !hubShaped(u.Hub)) {
		t.Fatalf("recipe %d has usb %+v", i, *u)
	}
	env := r.Environment
	if env == nil {
		return
	}
	if env.Size < 8 || env.Size > 1<<20 || env.At < 0 || env.At+env.Size > r.Storage[0].Size {
		t.Fatalf("recipe %d environment at %d of %d bytes outside its flash", i, env.At, env.Size)
	}
	used := platform.Size(1)
	for _, v := range env.Set {
		text := v.Value.Text
		if v.Value.MAC != "" {
			if !ports[v.Value.MAC] {
				t.Fatalf("recipe %d sets a variable to the address of a port it has not", i)
			}
			text = "aa:bb:cc:dd:ee:ff"
		}
		used += platform.Size(len(v.Name) + 1 + len(text) + 1)
	}
	if used > env.Size-4 {
		t.Fatalf("recipe %d environment holds %d bytes of variables in %d", i, used, env.Size)
	}
}

// hubShaped says whether a hub's path is one under /machine of at most 128 bytes whose every part is printable ASCII, is
// not empty, starts with no dot, and holds no comma, equals sign, space or bracket.
func hubShaped(hub string) bool {
	rest, ok := strings.CutPrefix(hub, "/machine/")
	if !ok || len(hub) > 128 {
		return false
	}
	for part := range strings.SplitSeq(rest, "/") {
		if part == "" || part[0] == '.' || strings.ContainsFunc(part, func(r rune) bool {
			return r <= ' ' || r > '~' || strings.ContainsRune(",=[](){}<>", r)
		}) {
			return false
		}
	}
	return true
}
