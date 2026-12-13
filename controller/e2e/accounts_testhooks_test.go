// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"testing"

	"github.com/sineferro/tyto/controller"
)

// A login costs one comparison whatever stands behind its name: an account, one locked, disabled or deleted, or
// none, so its timing tells a guesser nothing of which.
func TestAccountLoginsCompareOnce(t *testing.T) {
	w := acctRig(t, families[0], acctTree(acctMap, acctRoles, policyA))
	w.enrolled("right-a", "pw-a-01234", "Operator")
	w.enrolled("locked-b", "pw-b-01234", "Operator")
	gone := w.enrolled("gone-c", "pw-c-01234", "Operator")
	w.wantDone("the delete", w.write("DELETE", gone, ""))
	if got := w.write("POST", acctsPath, `{"UserName":"idle-d","Password":"pw-d-01234","RoleId":"Operator",`+
		`"Enabled":false}`); got.Status != 201 {
		t.Fatalf("the disabled create = %d", got.Status)
	}
	w.failTimes("locked-b", 3)
	for _, c := range []struct{ what, user, password string }{
		{"the right password", "right-a", "pw-a-01234"},
		{"a wrong password", "right-a", "pw-x-01234"},
		{"a locked account's right password", "locked-b", "pw-b-01234"},
		{"a deleted account's password", "gone-c", "pw-c-01234"},
		{"a disabled account's password", "idle-d", "pw-d-01234"},
		{"a name no account holds", "never-e", "pw-e-01234"},
	} {
		for _, basic := range []bool{false, true} {
			before := controller.Comparisons()
			if basic {
				w.basicGet(c.user, c.password)
			} else if got := w.sessionFor(c.user, c.password); got.Status == 201 {
				defer w.do("DELETE", valueOf(got, "Location"), "", bearing(valueOf(got, "X-Auth-Token")))
			}
			if n := controller.Comparisons() - before; n != 1 {
				t.Errorf("%s (Basic %v) made %d comparisons, want 1", c.what, basic, n)
			}
		}
	}
}
