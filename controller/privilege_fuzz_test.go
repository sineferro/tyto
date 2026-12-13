// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"bytes"
	"testing"

	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/platform/profile"
)

// mapSource is a capture holding an account service, a privilege map body and one role body.
type mapSource map[string][]byte

func (m mapSource) Captured(p string) (Resource, bool) {
	b, ok := m[p]
	return Resource{Status: 200, Body: b}, ok
}
func (mapSource) Query(string, string) (Resource, bool) { return Resource{}, false }
func (mapSource) Example(profile.Form) (Resource, bool) { return Resource{}, false }
func (mapSource) Head() []wire.Header                   { return nil }

func FuzzPrivileges(f *testing.F) {
	f.Add([]byte(`{"Mappings":[{"Entity":"ComputerSystem","OperationMap":{"PATCH":[{"Privilege":["ConfigureComponents"]}]},`+
		`"ResourceURIOverrides":[{"OperationMap":{"POST":[{"Privilege":["Login"]}]},"Targets":["/redfish/v1/Systems/{id}"]}]}]}`),
		[]byte(`{"AssignedPrivileges":["Login","ConfigureComponents"],"OemPrivileges":[]}`), "PATCH", "/redfish/v1/Systems/1")
	f.Add([]byte(`{"Mappings":[{"Entity":"X","OperationMap":{"PATCH":[{"Privilege":[]}]}}]}`), []byte(`{}`), "PATCH",
		"/redfish/v1/x/Actions/A")
	f.Add([]byte(`{"Mappings":[{"Entity":"","OperationMap":{}}]}`), []byte(`[]`), "DELETE", "/")
	f.Add([]byte(`{"Mappings":"x"}`), []byte(`{"AssignedPrivileges":"Login"}`), "POST", "//")
	f.Fuzz(func(t *testing.T, registry, role []byte, method, path string) {
		src := mapSource{accountService: []byte(`{"PrivilegeMap":{"@odata.id":"/map"},"Roles":{"@odata.id":"/roles"}}`),
			"/map": registry, "/roles/R": role,
			"/redfish/v1/Systems/1": []byte(`{"@odata.type":"#ComputerSystem.v1_0_0.ComputerSystem"}`)}
		s := &Sim{src: src, priv: readPrivileges(src)}
		r := &Request{Method: method, Path: path}
		got := s.may("R", r)
		if s.priv == nil && got != writers["R"] {
			t.Fatalf("with no map read, R may write %v", got)
		}
		if s.priv != nil {
			for _, o := range s.priv.overrides {
				for _, ov := range o {
					if len(ov.targets) > maxMappings {
						t.Fatalf("an override of %d targets was read", len(ov.targets))
					}
				}
			}
		}
		// A role that holds nothing may write only where the family's default lets it, which R's never does.
		if bytes.Equal(role, []byte(`{"AssignedPrivileges":[],"OemPrivileges":[]}`)) && got {
			t.Fatalf("a role with no privileges may %s %s", method, path)
		}
	})
}
