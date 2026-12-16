// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"slices"
	"testing"

	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/platform/profile"
)

// twoResources holds an owner's body and an ActionInfo's, each as the capture gives it, the ActionInfo with its status.
type twoResources struct {
	owner, info []byte
	status      int
}

func (r twoResources) Captured(path string) (Resource, bool) {
	switch path {
	case "/o":
		return Resource{Status: 200, Body: r.owner}, true
	case "/i":
		return Resource{Status: r.status, Body: r.info}, true
	}
	return Resource{}, false
}

func (twoResources) Query(string, string) (Resource, bool) { return Resource{}, false }
func (twoResources) Example(profile.Form) (Resource, bool) { return Resource{}, false }
func (twoResources) Head() []wire.Header                   { return nil }

// FuzzAdvertised reads any owner and ActionInfo body, the ActionInfo captured with any status: the values it gives are
// those the bodies hold, sorted, each once, and no more than both lists' bounds.
func FuzzAdvertised(f *testing.F) {
	info := `{"Parameters":[{"Name":"Other"},{"Name":"ResetType","AllowableValues":["On","ForceOff"]}]}`
	for _, c := range [][2]string{
		{`{"Actions":{"#A.Reset":{"target":"/t","@Redfish.ActionInfo":"/i"}}}`, info},
		{`{"Actions":{"#A.Reset":{"ResetType@Redfish.AllowableValues":["On","Nmi"],"@Redfish.ActionInfo":"/i"}}}`, info},
		{`{"Actions":{"#A.Reset":{"ResetType@Redfish.AllowableValues":["On"]}}}`, ``},
		{`{"Actions":{"#A.Reset":{"@Redfish.ActionInfo":"/elsewhere"}}}`, info},
		{`{"Actions":{"#A.Reset":{"@Redfish.ActionInfo":7}}}`, info},
		{`{"Actions":{"#A.Reset":{"@Redfish.ActionInfo":"/i"}}}`, `{"Parameters":{"Name":"ResetType"}}`},
		{`{"Actions":{"#A.Reset":{"ResetType@Redfish.AllowableValues":"On"}}}`, `[]`},
		{`{"Actions":{"#A.Reset":{"@Redfish.ActionInfo":"/i"}}}`, `{"Parameters":[{"Name":"ResetType"}]}`},
		{`{"Actions":{"#A.Reset":{"@Redfish.ActionInfo":"/i"}}}`, `{"Parameters":[{"Name":"ResetType","AllowableValues":[]}]}`},
		{`{`, `{`},
	} {
		f.Add([]byte(c[0]), []byte(c[1]), 200)
	}
	f.Add([]byte(`{"Actions":{"#A.Reset":{"@Redfish.ActionInfo":"/i"}}}`), []byte(info), 404)
	f.Fuzz(func(t *testing.T, owner, info []byte, status int) {
		vals, stated := Advertised(twoResources{owner, info, status}, "/o", "A.Reset", "ResetType")
		if len(vals) > 2*maxAdvertised || !slices.IsSorted(vals) || len(slices.Compact(slices.Clone(vals))) != len(vals) {
			t.Fatalf("advertised %d values, sorted %v", len(vals), slices.IsSorted(vals))
		}
		if len(vals) > 0 && !stated {
			t.Fatal("values advertised with no list stated")
		}
	})
}
