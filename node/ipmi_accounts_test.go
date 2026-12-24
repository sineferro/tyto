// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/internal/rmcp"
	"github.com/sineferro/tyto/node/nodetest"
)

// Accounts of each role, beside the one a replay logs in as, which is an administrator.
var (
	ipmiReader  = controller.Account{UserName: "reader", Password: "reader-pw-0123", RoleID: "ReadOnly"}
	ipmiAuditor = controller.Account{UserName: "auditor", Password: "auditor-pw-0123", RoleID: "Auditor"}
	ipmiBare    = controller.Account{UserName: "bare", RoleID: "Administrator"}
)

// redfish is the status of a read with the account's credentials.
func (r *replay) redfish(t *testing.T, a controller.Account) int {
	t.Helper()
	as := *r
	as.Account = a
	return as.Fetch(t, "GET", "/redfish/v1/Systems").Status
}

// enrolled makes the account over Redfish.
func (r *replay) enrolled(t *testing.T, a controller.Account) {
	t.Helper()
	body := fmt.Sprintf(`{"UserName":%q,"Password":%q,"RoleId":%q}`, a.UserName, a.Password, a.RoleID)
	if got := r.Fetch(t, "POST", accountsPath, body); got.Status != 201 {
		t.Fatalf("the create of %s = %d", a.UserName, got.Status)
	}
}

// wantCarried checks that both accounts log in over IPMI with the user ids they were given, and that none is listed.
func wantCarried(t *testing.T, what string, r *replay, made, changed controller.Account) {
	t.Helper()
	l := lanOf(t, r)
	if a, b := l.userID(l.in(changed)), l.userID(l.in(made)); a != 2 || b != 3 {
		t.Errorf("%s: the accounts have user ids %d and %d, want 2 and 3", what, a, b)
	}
	if lost := withoutIPMI(r.n); len(lost) != 0 {
		t.Errorf("%s: the status lists %q without a key", what, lost)
	}
}

func TestIPMIAccountsMoved(t *testing.T) {
	t.Parallel()
	log := &guardedBuffer{}
	r, made, changed, paths := ipmiWritten(t, log, "L1", "L2")
	wantCarried(t, "as written", r, made, changed)
	adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
	wantCarried(t, "at another level", r, made, changed)

	snap := snapshotOf(t, r.n)
	adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snap)
	for _, what := range []string{"restored", "restored, and moved"} {
		if what != "restored" {
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b1"}`)
		}
		l := lanOf(t, r)
		for _, a := range []controller.Account{made, changed, withPassword(made, ""), withPassword(changed, ""),
			withPassword(changed, replayAccount.Password)} {
			l.wantRefused(what+": "+a.UserName, a, rakpRefused(rmcp.PayloadRAKP2, rmcp.StatusUnauthorizedName), nil)
		}
		for _, a := range []controller.Account{made, changed} {
			if got := r.redfish(t, a); got != 200 {
				t.Errorf("%s: Redfish answers %s %d", what, a.UserName, got)
			}
		}
		if lost := withoutIPMI(r.n); !slices.Equal(lost, paths) {
			t.Errorf("%s: the status lists %q without a key, want %q", what, lost, paths)
		}
	}
	status := nodetest.AdminRead(t, r.n, "/admin/v1/status")
	for what, s := range map[string]string{"the snapshot": snap, "the status": status, "the log": log.String(),
		"the requests": nodetest.AdminRead(t, r.n, "/admin/v1/requests")} {
		for _, a := range []controller.Account{made, changed, replayAccount} {
			if strings.Contains(s, a.Password) {
				t.Errorf("%s holds the password of %s", what, a.UserName)
			}
		}
	}
	if got := r.Fetch(t, "PATCH", paths[1], `{"Password":"again-pw-0123"}`); got.Status/100 != 2 {
		t.Fatalf("a password change = %d", got.Status)
	}
	lanOf(t, r).in(withPassword(made, "again-pw-0123"))
	if lost := withoutIPMI(r.n); !slices.Equal(lost, paths[:1]) {
		t.Errorf("once a password is set again the status lists %q, want %q", lost, paths[:1])
	}
}

// A node takes its accounts through a level that serves no IPMI, with the ids and keys of those it had and of those that
// were made there, and tells of none of it until IPMI is served again.
func TestIPMIAccountsThroughALevelWithout(t *testing.T) {
	t.Parallel()
	log := &guardedBuffer{}
	r, made, changed, paths := ipmiWritten(t, log, "L1")
	r.enrolled(t, controller.Account{UserName: "wide", Password: "far-too-long-for-a-key", RoleID: "Operator"})
	wide := []string{accountsPath + "/3"}
	if got := withoutIPMI(r.n); !slices.Equal(got, wide) {
		t.Errorf("where IPMI is served the status lists %q, want %q", got, wide)
	}
	adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
	if got := withoutIPMI(r.n); len(got) != 0 {
		t.Errorf("where no IPMI is served the status lists %q", got)
	}
	there := controller.Account{UserName: "there", Password: "there-pw-0123", RoleID: "ReadOnly"}
	r.enrolled(t, there)
	made.Password = "made-there-01"
	if got := r.Fetch(t, "PATCH", paths[1], `{"Password":"`+made.Password+`"}`); got.Status/100 != 2 {
		t.Fatalf("a password change = %d", got.Status)
	}
	snap := snapshotOf(t, r.n)
	for _, a := range []controller.Account{made, changed, there, replayAccount} {
		if strings.Contains(snap, a.Password) || strings.Contains(log.String(), a.Password) {
			t.Errorf("a snapshot where no IPMI is served, or the log, holds the password of %s", a.UserName)
		}
	}
	adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b1"}`)
	l := lanOf(t, r)
	for i, a := range []controller.Account{changed, made, there} {
		if got, want := l.userID(l.in(a)), []uint8{2, 3, 5}[i]; got != want {
			t.Errorf("back where IPMI is served %s has user id %d, want %d", a.UserName, got, want)
		}
	}
	if got := withoutIPMI(r.n); !slices.Equal(got, wide) {
		t.Errorf("back where IPMI is served the status lists %q, want %q", got, wide)
	}

	adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
	adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snap)
	adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b1"}`)
	l = lanOf(t, r)
	for _, a := range []controller.Account{changed, made, there} {
		l.wantRefused("restored where no IPMI is served", a, rakpRefused(rmcp.PayloadRAKP2, rmcp.StatusUnauthorizedName), nil)
	}
	if got, want := withoutIPMI(r.n), slices.Concat(paths, wide, []string{accountsPath + "/4"}); !slices.Equal(got, want) {
		t.Errorf("after a restore where no IPMI is served the status lists %q, want %q", got, want)
	}
}

// A platform that serves IPMI at no level of its tree shows nothing of it.
func TestIPMIServedNowhere(t *testing.T) {
	t.Parallel()
	for users, changes := range map[string][]machines.Change{"joined": nil, "split": {splitUsers("levels")}} {
		r := modelServed(t, levelRig(t, "levels", append(nodetest.WithAccounts("levels"), changes...)...))
		r.enrolled(t, controller.Account{UserName: "wide", Password: "far-too-long-for-a-key", RoleID: "Operator"})
		if snap := snapshotOf(t, r.n); strings.Contains(snap, `"ipmi`) {
			t.Errorf("%s: the snapshot tells of IPMI", users)
		}
		if got := withoutIPMI(r.n); len(got) != 0 {
			t.Errorf("%s: the status lists %q", users, got)
		}
	}
}
