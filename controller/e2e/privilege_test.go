// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sineferro/tyto/controller"
)

const (
	accountService = "/redfish/v1/AccountService"
	privilegeMap   = "/redfish/v1/Managers/1/PrivilegeRegistry"
	rolesPath      = accountService + "/Roles/"
	typedSystem    = "/redfish/v1/Systems/9"
	typedBios      = typedSystem + "/Bios"
	otherAccount   = accountService + "/Accounts/7"
	protocol       = "/redfish/v1/Managers/1/NetworkProtocol"
)

// mapping is one entity's operations in a privilege map: each method's alternatives, each a set of privileges all
// needed; and the overrides of named targets.
type mapping struct {
	Entity              string               `json:"Entity"`
	OperationMap        map[string][]privSet `json:"OperationMap"`
	ResourceURIOverride []uriOverride        `json:"ResourceURIOverrides,omitempty"`
}

type privSet struct {
	Privilege []string `json:"Privilege"`
}

type uriOverride struct {
	OperationMap map[string][]privSet `json:"OperationMap"`
	Targets      []string             `json:"Targets"`
}

func needs(privs ...string) []privSet { return []privSet{{Privilege: privs}} }

// splitMap is a map that splits what one resource needs: a system's own PATCH and the BIOS's need different
// privileges, the system's actions another, and a slot's actions are overridden by target.
var splitMap = []mapping{
	{Entity: "ComputerSystem", OperationMap: map[string][]privSet{"POST": needs("ConfigureComponents")},
		ResourceURIOverride: []uriOverride{{OperationMap: map[string][]privSet{"GET": needs("Login"),
			"PATCH": needs("ConfigureComponents")}, Targets: []string{"/redfish/v1/Systems/{id}"}}}},
	{Entity: "Bios", OperationMap: map[string][]privSet{"GET": needs("ConfigureComponents"),
		"PATCH": needs("ConfigureManager")}},
	{Entity: "VirtualMedia", OperationMap: map[string][]privSet{"GET": needs("Login"), "PATCH": needs("ConfigureManager")},
		ResourceURIOverride: []uriOverride{{OperationMap: map[string][]privSet{"POST": needs("ConfigureComponents")},
			Targets: []string{"/redfish/v1/Managers/1/VirtualMedia/{Id}/Actions/VirtualMedia.InsertMedia"}}}},
	{Entity: "Syslog", OperationMap: map[string][]privSet{"GET": needs("Login"), "PATCH": needs("ConfigureManager")}},
	{Entity: "Chassis", OperationMap: map[string][]privSet{"GET": needs("NoAuth"), "PATCH": needs("NoAuth")}},
	{Entity: "Role", OperationMap: map[string][]privSet{"PATCH": needs()}},
	{Entity: "ManagerAccount", OperationMap: map[string][]privSet{"PATCH": needs("ConfigureSelf")}},
	{Entity: "ManagerNetworkProtocol", OperationMap: map[string][]privSet{"patch": needs("ConfigureManager")}},
}

// privilegeTree is the write tree with typed resources, an account service naming a privilege map, and roles.
// The Auditor role, unknown to the family, is captured with the privilege a system's PATCH needs.
func privilegeTree(maps []mapping, roles map[string][]string) captured {
	tree := familyTree()
	typed := func(path, typ, body string) controller.Resource {
		return allowing("GET, PATCH", `{"@odata.type":"#`+typ+`","@odata.id":"`+path+`",`+body+`}`)
	}
	tree[typedSystem] = typed(typedSystem, "ComputerSystem.v1_29_0.ComputerSystem", `"AssetTag":"",`+
		`"Actions":{"#ComputerSystem.Reset":{"target":"`+typedSystem+`/Actions/ComputerSystem.Reset",`+
		`"ResetType@Redfish.AllowableValues":["On"]}}`)
	tree[typedBios] = typed(typedBios, "Bios.v1_3_0.Bios", `"Attributes":{"QuietBoot":true}`)
	tree[slotPath] = typed(slotPath, "VirtualMedia.v1_7_0.VirtualMedia", `"Image":null,`+
		`"Actions":{"#VirtualMedia.InsertMedia":{"target":"`+insertAt+`"}}`)
	tree[syslog] = typed(syslog, "VendorSyslog.v1_0_0.Syslog", `"EnableSyslog":false`)
	tree[relayedWrite] = typed(relayedWrite, "Chassis.v1_29_0.Chassis", `"Oem":{}`)
	tree[otherAccount] = typed(otherAccount, "ManagerAccount.v1_14_0.ManagerAccount", `"UserName":"someone"`)
	tree[protocol] = typed(protocol, "ManagerNetworkProtocol.v1_14_0.ManagerNetworkProtocol", `"HostName":""`)
	if maps != nil {
		b, _ := json.Marshal(map[string]any{"@odata.type": "#PrivilegeRegistry.v1_1_5.PrivilegeRegistry",
			"PrivilegesUsed": []string{"Login", "ConfigureManager", "ConfigureUsers", "ConfigureSelf",
				"ConfigureComponents"}, "Mappings": maps})
		tree[privilegeMap] = allowing("GET", string(b))
		tree[accountService] = allowing("GET, PATCH", `{"@odata.id":"`+accountService+`","PrivilegeMap":`+
			`{"@odata.id":"`+privilegeMap+`"},"Roles":{"@odata.id":"`+strings.TrimSuffix(rolesPath, "/")+`"}}`)
	}
	for id, privs := range roles {
		b, _ := json.Marshal(map[string]any{"@odata.type": "#Role.v1_3_3.Role", "Id": id, "RoleId": id,
			"AssignedPrivileges": privs, "OemPrivileges": []string{}})
		tree[rolesPath+id] = allowing("GET", string(b))
	}
	return tree
}

var capturedRoles = map[string][]string{
	"Administrator": {"Login", "ConfigureManager", "ConfigureUsers", "ConfigureSelf", "ConfigureComponents"},
	"Operator":      {"Login", "ConfigureSelf", "ConfigureComponents"},
	"ReadOnly":      {"Login", "ConfigureSelf"},
	"Auditor":       {"Login", "ConfigureComponents"},
}

func TestPrivilegeMap(t *testing.T) {
	cases := []struct {
		what, method, path, body string
		who                      controller.Account
		allowed                  bool
	}{
		{"an Operator PATCHes a system", "PATCH", typedSystem, `{"AssetTag":"x"}`, operator, true},
		{"a ReadOnly account PATCHes a system", "PATCH", typedSystem, `{"AssetTag":"x"}`, viewer, false},
		{"a captured role the family does not know PATCHes a system", "PATCH", typedSystem, `{"AssetTag":"x"}`,
			auditor, true},
		{"an account with no role PATCHes a system", "PATCH", typedSystem, `{"AssetTag":"x"}`, roleless, false},
		{"an Operator PATCHes the BIOS", "PATCH", typedBios, `{"Attributes":{"QuietBoot":false}}`, operator, false},
		{"an Administrator PATCHes the BIOS", "PATCH", typedBios, `{"Attributes":{"QuietBoot":false}}`, admin, true},
		{"an Operator resets a system", "POST", typedSystem + "/Actions/ComputerSystem.Reset", `{"ResetType":"On"}`,
			operator, true},
		{"a ReadOnly account resets a system", "POST", typedSystem + "/Actions/ComputerSystem.Reset",
			`{"ResetType":"On"}`, viewer, false},
		{"an Operator inserts media, by the target's override", "POST", insertAt, `{"Image":"x"}`, operator, true},
		{"an Operator PATCHes a slot", "PATCH", slotPath, `{"Image":"x"}`, operator, false},
		{"an Operator PATCHes manager state", "PATCH", syslog, `{"EnableSyslog":true}`, operator, false},
		{"an Administrator PATCHes manager state", "PATCH", syslog, `{"EnableSyslog":true}`, admin, true},
		// A write the map says needs no authentication is judged by the family's default, never opened wider.
		{"a ReadOnly account PATCHes what the map says needs no authentication", "PATCH", relayedWrite, `{"A":1}`,
			viewer, false},
		{"an Operator PATCHes what the map says needs no authentication", "PATCH", relayedWrite, `{"A":1}`,
			operator, true},
		{"an Operator DELETEs what the map holds no DELETE for", "DELETE", typedSystem, ``, operator, true},
		{"a ReadOnly account DELETEs what the map holds no DELETE for", "DELETE", typedSystem, ``, viewer, false},
		{"an Administrator PATCHes what the map says needs an empty set", "PATCH", rolesPath + "Operator", `{"A":1}`,
			admin, false},
		// A grant of ConfigureSelf counts for the session's own account only; ConfigureUsers manages any account.
		{"a ReadOnly account PATCHes another account", "PATCH", otherAccount, `{"Password":"x"}`, viewer, false},
		{"an Administrator PATCHes another account", "PATCH", otherAccount, `{"Password":"x"}`, admin, true},
		{"an Operator PATCHes by a map whose method is lower case", "PATCH", protocol, `{"HostName":"x"}`, operator,
			false},
		{"an Administrator PATCHes by a map whose method is lower case", "PATCH", protocol, `{"HostName":"x"}`, admin,
			true},
		{"an Operator PATCHes a resource of no entity the map names", "PATCH", sys1, `{"AssetTag":"x"}`, operator, true},
		{"a ReadOnly account PATCHes a resource of no entity the map names", "PATCH", sys1, `{"AssetTag":"x"}`, viewer,
			false},
	}
	for _, f := range families {
		w := writeRigOn(t, f, privilegeTree(splitMap, capturedRoles))
		for _, c := range cases {
			got := w.write(c.method, c.path, c.body, basicFor(c.who))
			forbidden := got.Status == f.rules.Forbidden.Status && string(got.Body) == string(f.rules.Forbidden.Body)
			if forbidden == c.allowed {
				t.Errorf("%s: %s = %d %q, want allowed %v", f.name, c.what, got.Status, got.Body, c.allowed)
			}
		}
	}
	t.Run("roles not captured hold the family's default privileges", func(t *testing.T) {
		w := writeRigOn(t, families[0], privilegeTree(splitMap, nil))
		for _, c := range []struct {
			who     controller.Account
			path    string
			allowed bool
		}{{operator, typedSystem, true}, {viewer, typedSystem, false}, {auditor, typedSystem, false},
			{operator, typedBios, false}, {admin, typedBios, true}} {
			body := `{"AssetTag":"x"}`
			if c.path == typedBios {
				body = `{"Attributes":{"QuietBoot":false}}`
			}
			got := w.write("PATCH", c.path, body, basicFor(c.who))
			if forbidden := got.Status == rulesA.Forbidden.Status; forbidden == c.allowed {
				t.Errorf("%s PATCH %s = %d, want allowed %v", c.who.RoleID, c.path, got.Status, c.allowed)
			}
		}
	})
	t.Run("with no map captured, or one the controller cannot read, Administrators and Operators write", func(t *testing.T) {
		broken := privilegeTree(splitMap, capturedRoles)
		broken[privilegeMap] = allowing("GET", `{"Mappings":[{"Entity":"ComputerSystem","OperationMap":"x"}]}`)
		for name, tree := range map[string]captured{"none": privilegeTree(nil, capturedRoles), "unreadable": broken} {
			w := writeRigOn(t, families[0], tree)
			for _, c := range []struct {
				who     controller.Account
				allowed bool
			}{{operator, true}, {admin, true}, {viewer, false}, {auditor, false}} {
				got := w.write("PATCH", typedBios, `{"Attributes":{"QuietBoot":false}}`, basicFor(c.who))
				if forbidden := got.Status == rulesA.Forbidden.Status; forbidden == c.allowed {
					t.Errorf("%s map: %s PATCH = %d, want allowed %v", name, c.who.RoleID, got.Status, c.allowed)
				}
			}
		}
	})
	t.Run("the role is judged before lockdown; nothing is judged while booting", func(t *testing.T) {
		for _, f := range families {
			w := writeRigOn(t, f, privilegeTree(splitMap, capturedRoles))
			w.sim.Reset()
			w.wantNotReady("a ReadOnly PATCH of another account while booting",
				w.write("PATCH", otherAccount, `{"Password":"x"}`, basicFor(viewer)))
			w.after(bootPause)
			w.sim.Lockdown(true)
			w.wantForm(f.name+": a ReadOnly PATCH of another account in lockdown",
				w.write("PATCH", otherAccount, `{"Password":"x"}`, basicFor(viewer)), f.rules.Forbidden)
		}
	})
	t.Run("another's session is ended by what a role holds, whatever its name, and one's own by any role", func(t *testing.T) {
		manager := []string{"Login", "ConfigureManager"}
		session := func(sets ...privSet) []mapping {
			return []mapping{{Entity: "Session", OperationMap: map[string][]privSet{"DELETE": sets}}}
		}
		base := session(privSet{Privilege: []string{"ConfigureManager"}}, privSet{Privilege: []string{"ConfigureSelf"}})
		overridden := []mapping{{Entity: "Session", OperationMap: base[0].OperationMap, ResourceURIOverride: []uriOverride{
			{OperationMap: map[string][]privSet{"DELETE": needs("ConfigureUsers")}, Targets: []string{sessionsPath + "/{id}"}}}}}
		for _, c := range []struct {
			what    string
			maps    []mapping
			role    string
			held    []string
			allowed bool
		}{
			{"no map, a role of ConfigureManager", nil, "Auditor", manager, true},
			{"no map, an Administrator without it", nil, "Administrator", []string{"Login", "ConfigureUsers"}, false},
			{"a map that holds no Session", splitMap, "Auditor", manager, true},
			{"a map that asks no authentication, a role without ConfigureManager", session(needs("NoAuth")...), "Auditor",
				[]string{"Login"}, false},
			{"the base map, a role of ConfigureManager", base, "Auditor", manager, true},
			{"the base map, an Administrator of ConfigureSelf", base, "Administrator", []string{"Login", "ConfigureSelf"}, false},
			{"a map of its own privilege, a role that holds it", session(needs("ConfigureUsers")...), "Auditor",
				[]string{"Login", "ConfigureUsers"}, true},
			{"a map of its own privilege, a role that lacks it", session(needs("ConfigureUsers")...), "Auditor", manager, false},
			{"a map that overrides the path, a role of the entity's own privilege", overridden, "Auditor", manager, false},
		} {
			w := writeRigOn(t, families[0], privilegeTree(c.maps, map[string][]string{c.role: c.held}))
			who := map[string]controller.Account{"Auditor": auditor, "Administrator": admin}[c.role]
			_, others := w.login(viewer)
			got := w.do("DELETE", others, "", basicFor(who))
			if c.allowed && !twoXX(got.Status) {
				t.Errorf("%s = %d %q, want 2xx", c.what, got.Status, got.Body)
			} else if !c.allowed {
				w.wantForm(c.what, got, rulesA.Forbidden)
			}
			token, own := w.login(who)
			if got := w.do("DELETE", own, "", bearing(token)); !twoXX(got.Status) {
				t.Errorf("%s: its own session = %d %q, want 2xx", c.what, got.Status, got.Body)
			}
		}
	})
	t.Run("reads are not judged by the map", func(t *testing.T) {
		w := writeRigOn(t, families[0], privilegeTree(splitMap, capturedRoles))
		if got := w.do("GET", typedBios, "", basicFor(viewer)); got.Status != 200 {
			t.Errorf("a ReadOnly GET of the BIOS = %d, want 200", got.Status)
		}
	})
}
