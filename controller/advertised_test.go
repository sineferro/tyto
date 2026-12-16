// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// valueList is n values, the first of them On.
func valueList(n int) []string {
	out := []string{"On"}
	for i := 1; i < n; i++ {
		out = append(out, fmt.Sprintf("V%03d", i))
	}
	return out
}

func jsonOf(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// inline is an owner whose reset advertises vals inline, padded by pad bytes, and links to the ActionInfo where linked.
func inline(vals []string, pad int, linked bool) string {
	link := ""
	if linked {
		link = `,"@Redfish.ActionInfo":"/i"`
	}
	list := ""
	if vals != nil {
		list = `"ResetType@Redfish.AllowableValues":` + jsonOf(vals) + `,`
	}
	return `{"Pad":"` + strings.Repeat(" ", pad) + `","Actions":{"#A.Reset":{` + list + `"target":"/t"` + link + `}}}`
}

// actionInfo lists vals for the reset's parameter, after others parameters of other names, padded by pad bytes.
func actionInfo(vals []string, others, pad int) string {
	var ps []map[string]any
	for i := range others {
		ps = append(ps, map[string]any{"Name": fmt.Sprintf("P%03d", i)})
	}
	ps = append(ps, map[string]any{"Name": "ResetType", "AllowableValues": vals})
	return `{"Pad":"` + strings.Repeat(" ", pad) + `","Parameters":` + jsonOf(ps) + `}`
}

func TestAdvertisedBounds(t *testing.T) {
	for _, c := range []struct {
		name, owner, info string
		status            int
		want              []string
		stated            bool
	}{
		{"an inline list at the bound", inline(valueList(maxAdvertised), 0, false), "", 200,
			valueList(maxAdvertised), true},
		{"an inline list past the bound advertises none", inline(valueList(maxAdvertised+1), 0, false), "", 200, nil, true},
		{"an ActionInfo list at the bound", inline(nil, 0, true), actionInfo(valueList(maxAdvertised), 0, 0), 200,
			valueList(maxAdvertised), true},
		{"an ActionInfo list past the bound advertises none", inline(nil, 0, true),
			actionInfo(valueList(maxAdvertised+1), 0, 0), 200, nil, true},
		{"an ActionInfo of parameters at the bound", inline(nil, 0, true), actionInfo([]string{"On"}, maxAdvertised-1, 0),
			200, []string{"On"}, true},
		{"an ActionInfo of parameters past the bound states no list", inline(nil, 0, true),
			actionInfo([]string{"On"}, maxAdvertised, 0), 200, nil, false},
		{"an owner at the bound of bytes", inline([]string{"On"}, maxActionInfo-len(inline([]string{"On"}, 0, false)), false),
			"", 200, []string{"On"}, true},
		{"an owner past the bound of bytes states no list",
			inline([]string{"On"}, maxActionInfo+1-len(inline([]string{"On"}, 0, false)), false), "", 200, nil, false},
		{"an ActionInfo past the bound of bytes states no list", inline(nil, 0, true),
			actionInfo([]string{"On"}, 0, maxActionInfo+1-len(actionInfo([]string{"On"}, 0, 0))), 200, nil, false},
		{"an ActionInfo captured as an error adds nothing", inline([]string{"On"}, 0, true), actionInfo([]string{"Nmi"}, 0, 0),
			404, []string{"On"}, true},
		{"an ActionInfo captured as an error states no list", inline(nil, 0, true), actionInfo([]string{"Nmi"}, 0, 0), 404,
			nil, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			vals, stated := Advertised(twoResources{[]byte(c.owner), []byte(c.info), c.status}, "/o", "A.Reset", "ResetType")
			want := slices.Sorted(slices.Values(c.want))
			if !slices.Equal(vals, want) || stated != c.stated {
				t.Errorf("advertised %d values, stated %v; want %d, stated %v", len(vals), stated, len(want), c.stated)
			}
		})
	}
}
