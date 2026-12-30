// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"path"
	"strings"
	"testing"

	"github.com/sineferro/libhootl/redfish"
	"github.com/sineferro/tyto/controller"
)

// FuzzAccountCreate sends any body as an Administrator's create. Whatever is created holds a name a login can
// present and that misleads no reader, logs in with the password it was sent, and no answer holds that password.
func FuzzAccountCreate(f *testing.F) {
	for _, s := range []string{
		newAcct("maker-h", "pw-h-02468", "Operator"), newAcct("", "pw-x-01234", "ReadOnly"),
		newAcct("co:lon", "pw-x-01234", "ReadOnly"), newAcct("adm\u202eni", "pw-x-01234", "ReadOnly"),
		newAcct("ne\u0085xt", "pw-x-01234", "ReadOnly"), newAcct("j@x_1.b", "pw-x-01234", "ReadOnly"),
		newAcct("odd-a", "pw\u0000-01234", "ReadOnly"),
		newAcct("short-p", "x", "ReadOnly"), newAcct("role-a", "pw-x-01234", "../Administrator"),
		newAcct(admin.UserName, "pw-x-01234", "ReadOnly"),
		`{"UserName":"idle-j","Password":"pw-j-97531","RoleId":"Operator","Enabled":false}`,
		newAcct("MAKER-H", "pw-h-02468", "Operator"),
		`{"UserName":7,"Password":"pw-x-01234","RoleId":"ReadOnly"}`, `{"UserName":{"x":"y"},"Password":"p","RoleId":"x"}`,
		`{"UserName":"mi-b","Password":"pw-x-01234"}`,
		`{"UserName":"un-a","Password":"pw-x-01234","RoleId":"ReadOnly","Description":"x"}`,
		`{"UserName":"lo\ud800ne","Password":"pw-x-01234","RoleId":"ReadOnly"}`, `["UserName"]`, ``,
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, body string) {
		w := acctRig(t, families[0], acctTree(acctMap, acctRoles, policyA))
		w.enrolled("maker-h", "pw-h-02468", "Operator")
		var parsed *controller.Write
		if sets, ok := redfish.ReadPatch([]byte(body)); ok {
			parsed = &controller.Write{Props: sets}
		}
		got := w.writeAs("POST", acctsPath, []byte(body), parsed)
		w.wantNoDigest("the answer to "+body, got.Body)
		var sent struct{ UserName, Password string }
		_ = json.Unmarshal([]byte(body), &sent)
		// A password marked as one, so no message's own words pass for an echo of it.
		marked := len(sent.Password) >= 8 && strings.ContainsAny(sent.Password, "0123456789") &&
			strings.Contains(sent.Password, "-") && sent.Password != sent.UserName
		if marked && strings.Contains(string(got.Body), sent.Password) {
			t.Fatalf("the answer to %q holds its password", body)
		}
		if got.Status != http.StatusCreated {
			if n := len(w.roster()); n != len(configured)+1 {
				t.Fatalf("a refused create (%d) of %q left %d accounts listed", got.Status, body, n)
			}
			return
		}
		v := w.member(valueOf(got, "Location"))
		if v.UserName == "" || strings.ContainsAny(v.UserName, ":") || strings.ContainsFunc(v.UserName, func(r rune) bool {
			return r < 0x20 || r >= 0x7f && r <= 0x9f || r >= 0x202a && r <= 0x202e || r >= 0x2066 && r <= 0x2069 ||
				r == 0xfffd
		}) || strings.EqualFold(v.UserName, "maker-h") {
			t.Fatalf("the create of %q made the account %+q", body, v.UserName)
		}
		a := w.sessionFor(v.UserName, sent.Password)
		if enabled := v.Enabled != nil && *v.Enabled; enabled != (a.Status == http.StatusCreated) {
			t.Fatalf("the account %+q created from %q, enabled %v, logs in with %d", v.UserName, body, enabled, a.Status)
		}
		if b, _ := json.Marshal(w.sim.Save()); marked && strings.Contains(string(b), sent.Password) {
			t.Fatalf("the save holds the password of %q", body)
		}
		named := namedRig(t)
		if got := named.writeAs("POST", acctsPath, []byte(body), parsed); got.Status == http.StatusCreated {
			loc := valueOf(got, "Location")
			u, err := url.Parse(loc)
			if err != nil || u.EscapedPath() != loc || loc != acctsPath+"/"+v.UserName || path.Clean(loc) != loc ||
				named.member(loc).UserName != v.UserName {
				t.Fatalf("the create of %q named by its user is at %q", body, loc)
			}
		}
	})
}

// FuzzAccountPatch sends any body as an account's PATCH of itself and as an Administrator's PATCH of it. A password
// set alone is all a PATCH changes: the account keeps its name, role and enabled state, logs in with the new
// password or else the old, and no answer holds the password sent or a digest.
func FuzzAccountPatch(f *testing.F) {
	for _, s := range []string{`{"Password":"pw-new-0123"}`, `{"Password":"x"}`, `{"Password":12345678}`,
		`{"Password":null}`, `{"Password":{"x":"y"}}`, `{"Locked":false}`, `{"RoleId":"Administrator"}`, `{}`,
		`{"Password":"pw-new-0123","Enabled":false}`, `{"UserName":"fz-b"}`, `{"Password":"pw\u0000-0123456"}`,
		`{"@odata.type":"#ManagerAccount.v1_14_2.ManagerAccount","Password":"pw-new-4567"}`, ``, `[`,
		`{"Links":{"Role":{}}}`, `{"Links":{},"Password":"pw-new-0123"}`, `{"Links":{},"Password":""}`} {
		f.Add(s, true)
		f.Add(s, false)
	}
	f.Fuzz(func(t *testing.T, body string, self bool) {
		w := acctRig(t, families[0], acctTree(acctMap, acctRoles, policyA))
		loc := w.enrolled("fz-a", "pw-fz-01234", "ReadOnly")
		var parsed *controller.Write
		if sets, ok := redfish.ReadPatch([]byte(body)); ok {
			parsed = &controller.Write{Props: sets}
		}
		by := basicFor(admin)
		if self {
			by = basicRaw("fz-a:pw-fz-01234")
		}
		got := w.writeAs("PATCH", loc, []byte(body), parsed, by)
		w.wantNoDigest("the answer to "+body, got.Body)
		var sent struct{ Password string }
		_ = json.Unmarshal([]byte(body), &sent)
		marked := len(sent.Password) >= 8 && strings.ContainsAny(sent.Password, "0123456789") &&
			strings.Contains(sent.Password, "-") && sent.Password != "pw-fz-01234"
		if marked && strings.Contains(string(got.Body), sent.Password) {
			t.Fatalf("the answer to %q holds its password", body)
		}
		if v := w.member(loc); v.UserName != "fz-a" || v.RoleID != "ReadOnly" || v.Enabled == nil || !*v.Enabled {
			t.Fatalf("after the PATCH %q the account reads %+v", body, v)
		}
		password := "pw-fz-01234"
		if got.Status/100 == 2 && sent.Password != "" { // one that sets none may be done too
			password = sent.Password
		}
		if a := w.sessionFor("fz-a", password); a.Status != http.StatusCreated {
			t.Fatalf("after the PATCH %q (%d) the account does not log in with %q: %d", body, got.Status, password,
				a.Status)
		}
	})
}
