// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"errors"
	"testing"

	"github.com/sineferro/tyto/controller"
)

// A restored value lands only where a PATCH's would be served: in place, or as a new member of an object the
// capture holds. It is taken only as a PATCH writes it, with no space around it.
func TestRestoreLands(t *testing.T) {
	withBios := func(body string) captured {
		tree := writeTree()
		tree[biosPending] = allowing("GET, PATCH", `{"@odata.id":"`+biosPending+`"`+body+`}`)
		return tree
	}
	for _, c := range []struct {
		name  string
		tree  captured
		value string
		ok    bool
	}{
		{"a place the capture holds", withBios(`,"Attributes":{"QuietBoot":"Enabled"}`), `"Disabled"`, true},
		{"a new member of an object the capture holds", withBios(`,"Attributes":{}`), `"Disabled"`, true},
		{"a place whose parent the capture lacks", withBios(``), `"Disabled"`, false},
		{"a place whose parent is a scalar", withBios(`,"Attributes":"none"`), `"Disabled"`, false},
		{"a place whose parent is a list", withBios(`,"Attributes":[]`), `"Disabled"`, false},
		{"a value with space before it", withBios(`,"Attributes":{}`), ` "Disabled"`, false},
		{"a value with a newline after it", withBios(`,"Attributes":{}`), "\"Disabled\"\n", false},
	} {
		w := writeRigOn(t, families[0], c.tree)
		state := controller.Durable{Store: []controller.StoredValue{kept(biosPending, "/Attributes/QuietBoot", c.value)}}
		err := w.sim.Restore(state)
		if c.ok != (err == nil) || err != nil && !errors.Is(err, controller.ErrDurable) {
			t.Errorf("%s: Restore = %v, want taken %v", c.name, err, c.ok)
			continue
		}
		if got, held := valueAt(t, w.read(biosPending), "/Attributes/QuietBoot"); c.ok && (!held || got != `"Disabled"`) {
			t.Errorf("%s: restored, served as %s (%v)", c.name, got, held)
		}
	}
}
