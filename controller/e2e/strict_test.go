// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"strings"
	"testing"
)

// What the controller reads of captured bodies it reads strictly: names matched with case, and a name given twice
// refused, as every other reader of a body does.
func TestCapturedReadStrictly(t *testing.T) {
	isForbidden := func(w *wrig, method, path, body string) bool {
		got := w.write(method, path, body, basicFor(auditor))
		return got.Status == w.f.rules.Forbidden.Status && string(got.Body) == string(w.f.rules.Forbidden.Body)
	}
	t.Run("a captured role's privileges", func(t *testing.T) {
		for spelling, allowed := range map[string]bool{"AssignedPrivileges": true, "assignedPrivileges": false} {
			tree := privilegeTree(splitMap, capturedRoles)
			res := tree[rolesPath+"Auditor"]
			res.Body = []byte(strings.Replace(string(res.Body), `"AssignedPrivileges"`, `"`+spelling+`"`, 1))
			tree[rolesPath+"Auditor"] = res
			w := writeRigOn(t, families[0], tree)
			if isForbidden(w, "PATCH", typedSystem, `{"AssetTag":"x"}`) == allowed {
				t.Errorf("a role captured with %s: PATCH allowed %v, want %v", spelling, !allowed, allowed)
			}
		}
	})
	t.Run("the update service's upload targets", func(t *testing.T) {
		for body, upload := range map[string]bool{
			`{"HttpPushUri":"` + pushURI + `"}`:                                   true,
			`{"httppushuri":"` + pushURI + `"}`:                                   false,
			`{"HttpPushUri":"/redfish/v1/Other","HttpPushUri":"` + pushURI + `"}`: false,
		} {
			tree := writeTree()
			tree[updateService] = allowing("GET", body)
			w := writeRigOn(t, families[0], tree)
			got := w.writeAs("POST", pushURI, []byte{0, 1}, nil)
			refused := got.Status == w.f.forms.Unsupported.V.Status
			if refused != upload {
				t.Errorf("%s: POST %s = %d, want answered as an upload %v", body, pushURI, got.Status, upload)
			}
		}
	})
}
