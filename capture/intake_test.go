// SPDX-License-Identifier: BSD-3-Clause

package capture

import (
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/redfish"
)

func TestIntakeHoldsNoLinkPastTheBound(t *testing.T) {
	var b strings.Builder
	for i := range 2000 {
		fmt.Fprintf(&b, `,"L%04d":{"@odata.id":"/redfish/v1/x%d"}`, i, i)
	}
	body := []byte("{" + b.String()[1:] + "}")
	none := testing.AllocsPerRun(5, func() { _, _ = redfish.Parse(body, 0, 0) })
	for name, lim := range map[string]Limits{
		"links": {MaxLinks: 1, MaxLinkBytes: math.MaxInt64},
		"bytes": {MaxLinks: math.MaxInt, MaxLinkBytes: 1},
	} {
		got := testing.AllocsPerRun(5, func() {
			c := &crawler{byKey: map[string]*item{}, tainted: map[string]capdir.Rule{}, named: map[string]bool{}}
			if st := c.intake(lim, &item{url: serviceRoot}, body); st == nil {
				t.Fatal("intake did not stop at the bound")
			}
		})
		if got > none+40 {
			t.Errorf("bounded by %s, intake allocated %v times for 2000 links, a walk keeping none %v; want the links "+
				"past the bound never built", name, got, none)
		}
	}
}

func TestTaintHoldsNoKeyLongerThanALink(t *testing.T) {
	for key, held := range map[string]bool{
		"/redfish/v1/" + strings.Repeat("k", redfish.MaxLink-len("/redfish/v1/")):   true,
		"/redfish/v1/" + strings.Repeat("k", redfish.MaxLink-len("/redfish/v1/")+1): false,
	} {
		c := &crawler{byKey: map[string]*item{}, tainted: map[string]capdir.Rule{}, named: map[string]bool{}}
		lim := Limits{MaxLinks: math.MaxInt, MaxLinkBytes: math.MaxInt64}
		if st := c.intake(lim, &item{url: serviceRoot}, []byte(`{"Image":"`+key+`"}`)); st != nil {
			t.Fatalf("intake stopped: %+v", st)
		}
		if _, ok := c.tainted[key]; ok != held || c.named[key] != held {
			t.Errorf("a key of %d bytes tainted: %v, named %v, want %v", len(key), ok, c.named[key], held)
		}
	}
}
