// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/sineferro/tyto/controller"
)

// wantNotIn fails unless one session login of user with password gets the login-refused form. One attempt only,
// so a live account it names is not locked by the check.
func (w *wrig) wantNotIn(what, user, password string) {
	w.t.Helper()
	if got := w.sessionFor(user, password); !isForm(got, w.f.rules.LoginRefused) {
		w.t.Errorf("%s: %s: session create = %d %q, want the login-refused form", w.f.name, what, got.Status, got.Body)
	}
}

// withEntity is acctMap with entity's mapping replaced by ops, or left out where ops is nil.
func withEntity(entity string, ops map[string][]privSet) []mapping {
	out := slices.DeleteFunc(slices.Clone(acctMap), func(m mapping) bool { return m.Entity == entity })
	if ops != nil {
		out = append(out, mapping{Entity: entity, OperationMap: ops})
	}
	return out
}

// altMap grants a member's PATCH to ConfigureComponents, or to the account itself.
var altMap = withEntity("ManagerAccount", map[string][]privSet{"GET": needs("Login"),
	"PATCH":  {{Privilege: []string{"ConfigureComponents"}}, {Privilege: []string{"Login", "ConfigureSelf"}}},
	"DELETE": needs("ConfigureUsers")})

func TestAccountReach(t *testing.T) {
	t.Run("an account manager reaches only accounts whose role's privileges it holds", func(t *testing.T) {
		forAccounts(t, func(f family, w *wrig, p policy) {
			conf := w.memberOf(admin2.UserName)
			made := w.enrolled("made-adm", "pw-adm-0123", "Administrator")
			low := w.enrolled("made-low", "pw-low-0123", "ReadOnly")
			peer := w.enrolled("made-peer", "pw-peer-012", "UserAdmin")
			by := basicFor(keeper)
			w.wantForbidden("UserAdmin's change of a configured Administrator's password", w.write("PATCH", conf,
				`{"Password":"pw-taken-01"}`, by))
			w.wantForbidden("UserAdmin's change of a created Administrator's password", w.write("PATCH", made,
				`{"Password":"pw-taken-01"}`, by))
			w.wantForbidden("UserAdmin's delete of a configured Administrator", w.write("DELETE", conf, "", by))
			w.wantForbidden("UserAdmin's delete of a created Administrator", w.write("DELETE", made, "", by))
			w.wantLogsIn("the configured Administrator after them", admin2.UserName, admin2.Password)
			w.wantLogsIn("the created Administrator after them", "made-adm", "pw-adm-0123")
			w.wantDone("UserAdmin's change of a ReadOnly account's password", w.write("PATCH", low,
				`{"Password":"pw-low-4567"}`, by))
			w.wantLogsIn("the ReadOnly account's new password", "made-low", "pw-low-4567")
			w.wantDone("UserAdmin's change of another UserAdmin's password", w.write("PATCH", peer,
				`{"Password":"pw-peer-345"}`, by))
			w.wantDone("UserAdmin's delete of a ReadOnly account", w.write("DELETE", low, "", by))
			w.wantDone("UserAdmin's delete of another UserAdmin", w.write("DELETE", peer, "", by))
			w.wantDone("an Administrator's change of a created Administrator's password", w.write("PATCH", made,
				`{"Password":"pw-adm-4567"}`))
			w.wantDone("an Administrator's delete of a created Administrator", w.write("DELETE", made, ""))
			w.wantUnmodelled("reach refusals")
		})
	})
	t.Run("an Operator the map lets change passwords reaches only roles it covers", func(t *testing.T) {
		for i, f := range families {
			w := acctRig(t, f, acctTree(altMap, acctRoles, policies[i]))
			low := w.enrolled("made-low", "pw-low-0123", "ReadOnly")
			same := w.enrolled("made-op", "pw-op-01234", "Operator")
			made := w.enrolled("made-adm", "pw-adm-0123", "Administrator")
			by := basicFor(operator)
			w.wantDone("an Operator's change of a ReadOnly account's password", w.write("PATCH", low,
				`{"Password":"pw-low-4567"}`, by))
			w.wantDone("an Operator's change of another Operator's password", w.write("PATCH", same,
				`{"Password":"pw-op-45678"}`, by))
			w.wantForbidden("an Operator's change of a created Administrator's password", w.write("PATCH", made,
				`{"Password":"pw-taken-01"}`, by))
			w.wantForbidden("an Operator's change of a configured Administrator's password", w.write("PATCH",
				w.memberOf(admin2.UserName), `{"Password":"pw-taken-01"}`, by))
			w.wantForbidden("an Operator's change of UserAdmin's password", w.write("PATCH", w.memberOf(keeper.UserName),
				`{"Password":"pw-taken-01"}`, by))
			w.wantLogsIn("the created Administrator", "made-adm", "pw-adm-0123")
			w.wantLogsIn("the configured Administrator", admin2.UserName, admin2.Password)
			w.wantLogsIn("UserAdmin", keeper.UserName, keeper.Password)
		}
	})
	t.Run("both slash forms of the collection and of a member are judged alike", func(t *testing.T) {
		for name, maps := range map[string][]mapping{"the map": acctMap, "no map": nil} {
			for i, f := range families {
				w := acctRig(t, f, acctTree(maps, acctRoles, policies[i]))
				for n, col := range []string{acctsPath, acctsPath + "/"} {
					for _, who := range []controller.Account{operator, viewer} {
						w.wantForbidden(name+": "+who.UserName+"'s create at "+col, w.enrol2(who, col, "no-"+who.UserName))
					}
					wantStatus(t, w.enrol2(admin, col, "slash-"+string(rune('a'+n))), http.StatusCreated,
						"%s: %s: an Administrator's create at %s", f.name, name, col)
					w.wantLogsIn(name+": the account created at "+col, "slash-"+string(rune('a'+n)), "pw-s-01234")
				}
				for n, slash := range []string{"", "/"} {
					loc := w.enrolled("tgt-"+string(rune('a'+n)), "pw-t-01234", "ReadOnly")
					at := loc + slash
					if v := w.member(at); v.UserName != "tgt-"+string(rune('a'+n)) {
						t.Errorf("%s: %s: GET %s reads %+v", f.name, name, at, v)
					}
					for _, who := range []controller.Account{operator, viewer} {
						w.wantForbidden(name+": "+who.UserName+"'s password change at "+at, w.write("PATCH", at,
							`{"Password":"pw-u-01234"}`, basicFor(who)))
						w.wantForbidden(name+": "+who.UserName+"'s delete at "+at, w.write("DELETE", at, "", basicFor(who)))
					}
					w.wantDone(name+": an Administrator's password change at "+at, w.write("PATCH", at,
						`{"Password":"pw-u-01234"}`))
					w.wantLogsIn(name+": the password set at "+at, "tgt-"+string(rune('a'+n)), "pw-u-01234")
					w.wantDone(name+": an Administrator's delete at "+at, w.write("DELETE", at, ""))
					w.wantNotIn(name+": the account deleted at "+at, "tgt-"+string(rune('a'+n)), "pw-u-01234")
				}
				w.wantUnmodelled(name + ": slash forms")
			}
		}
	})
	t.Run("PUT and POST on a member are not allowed and are listed; the account is unchanged", func(t *testing.T) {
		forAccounts(t, func(f family, w *wrig, p policy) {
			loc := w.enrolled("put-a", "pw-put-012", "ReadOnly")
			for _, m := range []string{"PUT", "POST"} {
				wantStatus(t, w.write(m, loc, `{"Password":"pw-new-012"}`), http.StatusMethodNotAllowed, "%s: %s of a member",
					f.name, m)
			}
			w.wantLogsIn("the account after PUT and POST", "put-a", "pw-put-012")
			w.wantUnmodelled("PUT and POST on a member", controller.UnmodelledWrite{Method: "PUT", Path: loc, Count: 1},
				controller.UnmodelledWrite{Method: "POST", Path: loc, Count: 1})
		})
	})
	t.Run("a DELETE of the collection is refused and listed; one of a configured account is the model's refusal",
		func(t *testing.T) {
			w := acctRig(t, families[0], acctTree(acctMap, acctRoles, policyA))
			conf := w.memberOf(admin2.UserName)
			if got := w.write("DELETE", conf, ""); conf == "" || got.Status != http.StatusMethodNotAllowed {
				t.Errorf("DELETE of the configured account at %q = %d, want 405", conf, got.Status)
			}
			w.wantUnmodelled("a DELETE of a configured account")
			wantStatus(t, w.write("DELETE", acctsPath, ""), http.StatusMethodNotAllowed, "DELETE of the collection")
			w.wantUnmodelled("a DELETE of the collection",
				controller.UnmodelledWrite{Method: "DELETE", Path: acctsPath, Count: 1})
			w.wantLogsIn("an account after a DELETE of the collection", admin2.UserName, admin2.Password)
		})
	t.Run("a map silent on the account entities, or saying NoAuth, leaves them to ConfigureUsers", func(t *testing.T) {
		noAuth := map[string][]privSet{"GET": needs("Login"), "POST": needs("NoAuth"), "PATCH": needs("NoAuth"),
			"DELETE": needs("NoAuth")}
		for name, maps := range map[string][]mapping{
			"no collection entity":     withEntity("ManagerAccountCollection", nil),
			"no account entity":        withEntity("ManagerAccount", nil),
			"NoAuth on the collection": withEntity("ManagerAccountCollection", noAuth),
			"NoAuth on the account":    withEntity("ManagerAccount", noAuth),
		} {
			w := acctRig(t, families[0], acctTree(maps, acctRoles, policyA))
			for _, who := range []controller.Account{operator, viewer, auditor} {
				w.wantForbidden(name+": "+who.UserName+"'s create", w.enrol(who, "no-"+who.UserName, "pw-n-01234", "ReadOnly"))
			}
			loc := w.enrolled("tgt-a", "pw-t-01234", "ReadOnly")
			if got := w.enrol(keeper, "kept-a", "pw-k-01234", "ReadOnly"); got.Status != http.StatusCreated {
				t.Errorf("%s: UserAdmin's create = %d, want 201", name, got.Status)
			}
			for _, who := range []controller.Account{operator, viewer, auditor} {
				w.wantForbidden(name+": "+who.UserName+"'s password change", w.write("PATCH", loc,
					`{"Password":"pw-x-01234"}`, basicFor(who)))
				w.wantForbidden(name+": "+who.UserName+"'s delete", w.write("DELETE", loc, "", basicFor(who)))
			}
			w.wantDone(name+": the account's own password change", w.write("PATCH", loc, `{"Password":"pw-t-56789"}`,
				basicRaw("tgt-a:pw-t-01234")))
			w.wantDone(name+": UserAdmin's delete", w.write("DELETE", loc, "", basicFor(keeper)))
		}
	})
	t.Run("a map that needs an empty set of privileges for a create or a delete grants it to no one", func(t *testing.T) {
		none := []privSet{{Privilege: []string{}}}
		w := acctRig(t, families[0], acctTree(withEntity("ManagerAccountCollection", map[string][]privSet{"POST": none}),
			acctRoles, policyA))
		for _, who := range []controller.Account{viewer, admin} {
			w.wantForbidden(who.UserName+"'s create", w.enrol(who, "no-"+who.UserName, "pw-n-01234", "ReadOnly"))
		}
		w = acctRig(t, families[0], acctTree(withEntity("ManagerAccount", map[string][]privSet{"DELETE": none}), acctRoles,
			policyA))
		loc := w.enrolled("tgt-a", "pw-t-01234", "ReadOnly")
		for _, who := range []controller.Account{viewer, admin} {
			w.wantForbidden(who.UserName+"'s delete", w.write("DELETE", loc, "", basicFor(who)))
		}
	})
	t.Run("with no map, ConfigureUsers manages the accounts it covers and each account its own password", func(t *testing.T) {
		w := acctRig(t, families[0], acctTree(nil, acctRoles, policyA))
		low := w.enrolled("low-a", "pw-low-0123", "ReadOnly")
		wantStatus(t, w.enrol(keeper, "kept-a", "pw-k-01234", "ReadOnly"), http.StatusCreated, "UserAdmin's create")
		w.wantDone("the account's own password change", w.write("PATCH", low, `{"Password":"pw-low-4567"}`,
			basicRaw("low-a:pw-low-0123")))
		w.wantDone("UserAdmin's password change", w.write("PATCH", low, `{"Password":"pw-low-8901"}`, basicFor(keeper)))
		w.wantDone("one beside an object without a member", w.write("PATCH", low, `{"Links":{},"Password":"pw-low-8901"}`))
		w.wantDone("an Administrator's password change", w.write("PATCH", low, `{"Password":"pw-low-2345"}`))
		w.wantForbidden("an Operator's password change", w.write("PATCH", low, `{"Password":"pw-x-01234"}`,
			basicFor(operator)))
		w.wantLogsIn("the password the Administrator set", "low-a", "pw-low-2345")
		w.wantDone("UserAdmin's delete", w.write("DELETE", low, "", basicFor(keeper)))
	})
	t.Run("Locked, Enabled and UserName are not writable, for every caller who may reach the account, and are listed",
		func(t *testing.T) {
			forAccounts(t, func(f family, w *wrig, p policy) {
				self := w.enrolled("self-r", "pw-r-01234", "ReadOnly")
				other := w.enrolled("other-s", "pw-s-01234", "ReadOnly")
				own := w.memberOf(admin.UserName)
				type reach struct {
					what, path string
					by         controller.Account
				}
				counts := map[controller.UnmodelledWrite]int{}
				for _, r := range []reach{{"its own account", self, controller.Account{UserName: "self-r",
					Password: "pw-r-01234"}}, {"another account by an Administrator", other, admin},
					{"an Administrator's own account", own, admin}} {
					for _, c := range []struct{ body, prop string }{
						{`{"Locked":false}`, "Locked"}, {`{"Locked":true}`, "Locked"}, {`{"Enabled":false}`, "Enabled"},
						{`{"UserName":"renamed-x"}`, "UserName"}, {`{"Password":"pw-z-01234","Locked":false}`, "Locked"},
						{`{"Password":"pw-z-01234","Enabled":false}`, "Enabled"},
						{`{"Password":"pw-z-01234","UserName":"renamed-x"}`, "UserName"},
					} {
						w.wantPropRefusal(r.what+": "+c.body, w.write("PATCH", r.path, c.body, basicFor(r.by)),
							f.forms.NotWritable, c.prop)
						counts[controller.UnmodelledWrite{Method: "PATCH", Path: r.path, Property: c.prop}]++
					}
					for _, body := range []string{`{}`, `{"@odata.etag":"x"}`} {
						w.wantRefusal(r.what+": "+body, w.write("PATCH", r.path, body, basicFor(r.by)), f.forms.Malformed)
					}
					w.wantDone(r.what+": no member of an object", w.write("PATCH", r.path, `{"Links":{"Role":{}}}`,
						basicFor(r.by)))
				}
				w.wantForbidden("a ReadOnly account's Locked on another", w.write("PATCH", other, `{"Locked":false}`,
					basicRaw("self-r:pw-r-01234")))
				got := map[controller.UnmodelledWrite]int{}
				for _, u := range w.sim.Unmodelled() {
					got[controller.UnmodelledWrite{Method: u.Method, Path: u.Path, Property: u.Property}] = u.Count
				}
				if len(got) != len(counts) {
					t.Errorf("%s: unmodelled %v, want %v", f.name, got, counts)
				}
				for k, n := range counts {
					if got[k] != n {
						t.Errorf("%s: %s %s listed %d times, want %d", f.name, k.Path, k.Property, got[k], n)
					}
				}
				w.wantLogsIn("the account after refused PATCHes", "self-r", "pw-r-01234")
				w.wantLogsIn("the other account after refused PATCHes", "other-s", "pw-s-01234")
				w.wantLogsIn("the Administrator after refused PATCHes", admin.UserName, admin.Password)
				if v := w.member(self); v.UserName != "self-r" || v.Enabled == nil || !*v.Enabled || v.Locked == nil ||
					*v.Locked {
					t.Errorf("%s: the account reads %+v after refused PATCHes", f.name, v)
				}
			})
		})
}

// enrol2 sends a create of name, a ReadOnly account with a fixed password, by who to the collection at col.
func (w *wrig) enrol2(who controller.Account, col, name string) controller.Answer {
	w.t.Helper()
	return w.write("POST", col, newAcct(name, "pw-s-01234", "ReadOnly"), basicFor(who))
}
