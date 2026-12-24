// SPDX-License-Identifier: BSD-3-Clause

package facts

import (
	"slices"
	"testing"

	"github.com/sineferro/tyto/internal/identity"
)

// every is each class with what the table says of it.
var every = []struct {
	class               identity.Class
	floor               floor
	listsShort, carried bool
	named, twinned      bool
	shapes              []string
	shadows             bool
}{
	{identity.Serial, floorShort, true, true, false, true, []string{ShapeHex}, false},
	{identity.UUID, FloorPlaceholder, false, true, false, false, []string{ShapeUUID}, true},
	{identity.MAC, FloorPlaceholder, false, true, false, false, []string{ShapeMAC}, true},
	{identity.IP, FloorPlaceholder, true, true, false, false, []string{ShapeIPv4, ShapeIPv6}, true},
	{identity.Name, floorShort, true, true, true, false, nil, false},
	{identity.Account, floorShort, true, true, true, false, nil, false},
	{identity.Cert, floorShort, false, false, false, false, nil, false},
	{identity.Freetext, floorShort, false, false, false, false, nil, false},
	{identity.Timestamp, floorShort, false, false, false, false, nil, false},
	{identity.Session, floorShort, true, true, false, true, nil, false},
	{identity.Secret, FloorNone, false, false, false, false, nil, false},
}

func TestFacts(t *testing.T) {
	t.Run("a class not in the table is refused everywhere", func(t *testing.T) {
		for _, c := range []identity.Class{"", "bogus", "keep", "Serial", "serial ", "mac\x00"} {
			for what, ask := range map[string]func(){
				"Floor": func() { Floor(c) }, "ListsShort": func() { ListsShort(c) }, "Carried": func() { Carried(c) },
				"Named": func() { Named(c) }, "Twinned": func() { Twinned(c) }, "Shadows": func() { Shadows(c, "hex") },
			} {
				func() {
					defer func() {
						if recover() == nil {
							t.Errorf("%s of the class %q gave an answer", what, c)
						}
					}()
					ask()
				}()
			}
		}
	})
	t.Run("the table holds every class, and no other", func(t *testing.T) {
		for _, c := range identity.Classes() {
			if table[c] == nil {
				t.Errorf("%s has no entry", c)
			}
		}
		if n := len(identity.Classes()); len(table) != n || len(every) != n {
			t.Errorf("%d entries, and %d tested, of %d classes", len(table), len(every), n)
		}
	})
	t.Run("each class says what it is", func(t *testing.T) {
		for _, e := range every {
			c := e.class
			if Floor(c) != e.floor || ListsShort(c) != e.listsShort || Carried(c) != e.carried || Named(c) != e.named ||
				Twinned(c) != e.twinned {
				t.Errorf("%s: floor %d short %v carried %v named %v twinned %v", c, Floor(c), ListsShort(c), Carried(c),
					Named(c), Twinned(c))
			}
			for _, m := range []string{ShapeMAC, ShapeIPv4, ShapeIPv6, ShapeUUID, ShapeHex} {
				found := slices.Contains(e.shapes, m)
				if got, ok := OfShape(m); found && (!ok || got != c) || !found && ok && got == c {
					t.Errorf("OfShape(%s) = %q, %v; %s finds it: %v", m, got, ok, c, found)
				}
				if Shadows(c, m) != (e.shadows && found) {
					t.Errorf("Shadows(%s, %s) = %v", c, m, Shadows(c, m))
				}
			}
		}
		if _, ok := OfShape("base64"); ok {
			t.Error("a base64 run is of a class")
		}
	})
}
