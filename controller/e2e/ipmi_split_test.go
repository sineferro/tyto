// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/ipmitable"
	"github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/internal/jsonwalk"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/testing/testkit"
)

// splitRig is ipmiRig of a controller whose IPMI users are a table of their own.
func splitRig(t *testing.T, more ...controller.Account) *wrig {
	t.Helper()
	return splitRigOf(t, levelsA, more...)
}

func splitRigOf(t *testing.T, levels map[string]ipmi.Privilege, more ...controller.Account) *wrig {
	t.Helper()
	ss := sessionsFrom([]byte("seed-ipmi"), append(slices.Clone(configured), more...), families[0].rules)
	ss.IPMI, ss.SplitUsers, ss.Levels, ss.Channel, ss.Locks = true, true, levels, channelA, true
	return writeRigOn(t, families[0], acctTree(acctMap, acctRoles, roomy), controller.WithSessions(ss))
}

// ipmiUser makes an enabled user over IPMI that may log in there.
func (w *wrig) ipmiUser(id uint8, name, password string, level ipmi.Privilege) {
	w.t.Helper()
	tb := w.table()
	testkit.Must(w.t, errors.Join(tb.SetName(id, name), tb.SetPassword(id, password, false),
		tb.SetAccess(id, new(uint8(0x10)), level), tb.Enable(id, true)))
}

// The table starts with the users that a joined one has, so that each login works over both surfaces.
func TestSplitStart(t *testing.T) {
	w := splitRig(t)
	if got, want := w.table().Users(), ipmiRig(t).table().Users(); got.Max != want.Max || !slices.Equal(got.Users, want.Users) {
		t.Errorf("the users are %+v, want %+v", got, want)
	}
	for _, a := range configured {
		w.wantKey("configured", a.UserName, a.Password)
		w.wantLogsIn("configured", a.UserName, a.Password)
	}
}

// No write over IPMI reaches a Redfish account, though the two have one name, one id and one password.
func TestSplitIPMIWrites(t *testing.T) {
	const other = "pw-other-0123"
	for what, write := range map[string]func(tb controller.IPMITable) error{
		"a password": func(tb controller.IPMITable) error { return tb.SetPassword(viewerID, other, false) },
		"disabled":   func(tb controller.IPMITable) error { return tb.Enable(viewerID, false) },
		"messaging off": func(tb controller.IPMITable) error {
			return tb.SetAccess(viewerID, new(uint8(0)), ipmi.PrivilegeUser)
		},
	} {
		w := splitRig(t)
		token, u := w.loggedIn(viewer.UserName, viewer.Password), w.user(viewer.UserName)
		testkit.Must(t, write(w.table()))
		if w.sim.IPMIStanding(u) != 0 {
			t.Errorf("%s: the IPMI session goes on", what)
		}
		w.wantSession(what, token, true)
		w.wantLogsIn(what, viewer.UserName, viewer.Password)
		w.wantAccount(what, viewer.UserName, viewer.RoleID, true)
	}

	w := splitRig(t)
	at := w.enrolled("same", "pw-redfish-01", "Operator")
	w.ipmiUser(freeID, "same", other, ipmi.PrivilegeAdministrator)
	w.wantKey("of the name that an account has", "same", other)
	w.wantAccount("a user of its name made", "same", "Operator", true)
	token := w.loggedIn("same", "pw-redfish-01")
	testkit.Must(t, w.table().SetName(freeID, "renamed"))
	w.wantSession("the user of its name renamed", token, true)
	testkit.Must(t, w.table().SetName(freeID, "same"))
	testkit.Must(t, w.table().SetName(freeID, ""))
	w.wantSession("the user of its name deleted", token, true)
	if w.memberOf("same") != at {
		t.Error("the account goes with the user of its name")
	}
	w.ipmiUser(freeID, "alone", other, ipmi.PrivilegeAdministrator)
	w.wantShutOut("a user made over IPMI", "alone", other)
	if w.memberOf("alone") != "" {
		t.Error("Redfish lists a user made over IPMI")
	}
}

// No write over Redfish reaches an IPMI user.
func TestSplitRedfishWrites(t *testing.T) {
	const other = "pw-other-0123"
	w := splitRig(t)
	before := w.table().Users()
	u := w.user(admin2.UserName)
	w.changed(admin2.UserName, other)
	w.wantLogsIn("changed", admin2.UserName, other)
	w.wantKey("its Redfish password changed", admin2.UserName, admin2.Password)
	if w.sim.IPMIStanding(u) != ipmi.PrivilegeAdministrator {
		t.Error("another Redfish password ends the IPMI session")
	}
	w.enrolled("made", "pw-made-0123", "Operator")
	if _, ok := w.sim.IPMIUser("made"); ok {
		t.Error("IPMI knows an account made over Redfish")
	}
	if got := w.table().Users(); !slices.Equal(got.Users, before.Users) {
		t.Errorf("the users are %+v, want %+v", got.Users, before.Users)
	}
	w.ipmiUser(freeID, "made", other, ipmi.PrivilegeOperator)
	u = w.user("made")
	w.wantDone("a delete", w.write("DELETE", w.memberOf("made"), ""))
	w.enrolled("made", "pw-again-0123", "ReadOnly")
	w.wantKey("the account of its name deleted and made again", "made", other)
	if w.sim.IPMIStanding(u) != ipmi.PrivilegeOperator {
		t.Error("the delete of the account of its name ends the IPMI session")
	}
}

// Each surface counts its own failed logins and has its own locks, under the one policy.
func TestSplitLockout(t *testing.T) {
	lock := roomy.seconds("AccountLockoutDuration")
	name, password := viewer.UserName, viewer.Password
	ipmiLogin := func(w *wrig, right bool) bool { return w.sim.IPMILogin(w.user(name), right) }
	t.Run("failures of the two do not add up, and a right login clears its own alone", func(t *testing.T) {
		w := splitRig(t)
		w.failTimes(name, 2)
		ipmiLogin(w, false)
		ipmiLogin(w, false)
		w.wantLogsIn("two failures over each", name, password) // and clears those over Redfish
		if w.user(name).Shut {
			t.Fatal("two failures over each lock the user")
		}
		ipmiLogin(w, false)
		if !w.user(name).Shut {
			t.Error("a right Redfish login clears the failures over IPMI")
		}
		w.failTimes(name, 2)
		w.after(lock)
		if !ipmiLogin(w, true) {
			t.Error("the lock does not end")
		}
	})
	t.Run("a lock of one is none of the other", func(t *testing.T) {
		w := splitRig(t)
		w.failTimes(name, 3)
		w.wantNotIn("locked over Redfish", name, password)
		if w.user(name).Shut || !ipmiLogin(w, true) {
			t.Error("three failures over Redfish shut the user out of IPMI")
		}
		w.wantNotIn("a right IPMI login later", name, password)
		w = splitRig(t)
		for range 3 {
			ipmiLogin(w, false)
		}
		if !w.user(name).Shut || ipmiLogin(w, true) {
			t.Error("three failures over IPMI leave the user open")
		}
		w.wantLogsIn("locked over IPMI", name, password)
	})
}

// The account policy holds for both tables, as it was captured and as Redfish sets it.
func TestSplitPolicy(t *testing.T) {
	w := splitRig(t)
	tb, name := w.table(), viewer.UserName
	testkit.Must(t, tb.SetPassword(viewerID, "pw-of-12-byt", false))
	wantIs(t, "a password of no login", tb.SetPassword(viewerID, "", false), ipmitable.ErrField)
	w.wantDone("another policy", w.write("PATCH", accountService, `{"MinPasswordLength":13,"AccountLockoutThreshold":2}`))
	wantIs(t, "one under the new minimum", tb.SetPassword(viewerID, "pw-is-12-byt", false), ipmitable.ErrField)
	w.wantKey("refused", name, "pw-of-12-byt")
	testkit.Must(t, tb.SetPassword(viewerID, "pw-of-13-byte", false))
	w.sim.IPMILogin(w.user(name), false)
	if w.user(name).Shut {
		t.Error("the first failure of two locks the user")
	}
	w.sim.IPMILogin(w.user(name), false)
	if !w.user(name).Shut {
		t.Error("the second failure of two leaves the user open")
	}
}

// A user has a level of its own, whatever roles have it, and one that the controller was configured with keeps its role's.
func TestSplitLevels(t *testing.T) {
	levels := maps.Clone(levelsA)
	levels["Auditor"], levels["ReadOnly"] = ipmi.PrivilegeOperator, 0 // two roles at one level, and none at another
	w := splitRigOf(t, levels)
	tb := w.table()
	testkit.Must(t, tb.SetName(freeID, "new"))
	if e, want := w.entry(freeID), (ipmitable.UserEntry{ID: freeID, Name: "new"}); e != want {
		t.Errorf("a user made by its name is %+v, want %+v", e, want)
	}
	testkit.Must(t, errors.Join(tb.SetPassword(freeID, "pw-new-01234", false), tb.Enable(freeID, true)))
	if !w.user("new").Shut {
		t.Error("without messaging set, the user logs in")
	}
	for level := ipmi.Privilege(0); level <= ipmi.PrivilegeOEM; level++ {
		testkit.Must(t, tb.SetAccess(freeID, new(uint8(0x10)), level))
		if got := w.user("new"); got.Limit != level || got.Shut || w.entry(freeID).Limit != level ||
			w.sim.IPMIStanding(got) != level {
			t.Errorf("set to the level %d the user has %d", level, got.Limit)
		}
	}
	testkit.Must(t, tb.SetAccess(freeID, new(uint8(0x50)), ipmi.PrivilegeOperator))
	if got := w.user("new").Limit; got != ipmi.PrivilegeCallback {
		t.Errorf("with the callback level alone outside a callback the user has %d", got)
	}
	wantIs(t, "another level of a configured user", tb.SetAccess(adminID, new(uint8(0)), ipmi.PrivilegeUser), ipmitable.ErrState)
	if e := w.entry(adminID); e.Limit != ipmi.PrivilegeAdministrator || e.Access != 0x10 {
		t.Errorf("refused, the user is %+v", e)
	}
	testkit.Must(t, tb.SetAccess(adminID, new(uint8(0x30)), ipmi.PrivilegeAdministrator))
	if e := w.entry(adminID); e.Access != 0x30 {
		t.Errorf("at the level it has, the user is %+v", e)
	}
}

// Names are each table's own, and a configured user keeps its name.
func TestSplitNames(t *testing.T) {
	const password = "pw-named-0123"
	w := splitRig(t)
	tb := w.table()
	w.ipmiUser(freeID, "made", password, ipmi.PrivilegeUser)
	wantIs(t, "a name that a user has", tb.SetName(freeID+1, "MADE"), ipmitable.ErrField)
	wantIs(t, "another name for a configured user", tb.SetName(viewerID, "new"), ipmitable.ErrState)
	wantIs(t, "no name for a configured user", tb.SetName(viewerID, ""), ipmitable.ErrState)
	w.enrolled("made", password, "Operator") // which its own name alone may refuse
	u := w.user("made")
	testkit.Must(t, tb.SetName(freeID, ""))
	if _, ok := w.sim.IPMIUser("made"); ok {
		t.Error("the user is still there")
	}
	w.ipmiUser(freeID, "made", password, ipmi.PrivilegeUser)
	if w.sim.IPMIStanding(u) != 0 || w.sim.IPMILogin(u, true) {
		t.Error("a user made again stands for the one that had its id, its name and its password")
	}
	for id := uint8(freeID + 1); id <= 17; id++ {
		testkit.Must(t, tb.SetName(id, fmt.Sprintf("full-%d", id)))
	}
	if got := len(tb.Users().Users); got != controller.MaxAccounts {
		t.Errorf("the table holds %d users, want %d", got, controller.MaxAccounts)
	}
	w.enrolled("beside", password, "Operator") // of Redfish's own room
}

func TestSplitGates(t *testing.T) {
	w := splitRig(t)
	w.sim.Lockdown(true)
	wantIs(t, "in lockdown", w.table().Enable(viewerID, false), ipmitable.ErrState)
	w.sim.Lockdown(false)
	ended := w.sim.IPMITable(t.Context(), func() error { return ipmitable.ErrEnded })
	wantIs(t, "once the one who asks may not", ended.Enable(viewerID, false), ipmitable.ErrEnded)
	if !w.entry(viewerID).Enabled {
		t.Error("a write that was refused disables the user")
	}
}

// splitWritten is a rig whose two tables clients changed, and the passwords that were set.
func splitWritten(t *testing.T) (*wrig, []string) {
	t.Helper()
	w := splitRig(t)
	set := []string{"pw-ipmi-made", "pw-ipmi-view", "pw-redfish-01", "pw-redfish-02"}
	w.ipmiUser(freeID+2, "made", set[0], ipmi.PrivilegeOperator)
	tb := w.table()
	testkit.Must(t, errors.Join(tb.SetAccess(freeID+2, new(uint8(0x30)), ipmi.PrivilegeOperator),
		tb.SetPassword(viewerID, set[1], true), tb.Enable(admin2ID, false), tb.SetName(freeID, "none"),
		tb.SetName(freeID+1, "gone"), tb.SetName(freeID+1, ""))) // so that the next id is none that the users tell
	w.enrolled("made", set[2], "ReadOnly")
	w.changed(admin2.UserName, set[3])
	return w, set
}

func TestSplitDurable(t *testing.T) {
	w, set := splitWritten(t)
	text, read := snapshotted(t, w.sim.Save())
	check := func(what string, next *wrig) {
		t.Helper()
		if got, want := next.table().Users(), w.table().Users(); !slices.Equal(got.Users, want.Users) {
			t.Errorf("%s: the users are %+v, want %+v", what, got.Users, want.Users)
		}
		next.wantLogsIn(what, "made", set[2])
		next.wantLogsIn(what, admin2.UserName, set[3])
		next.wantLogsIn(what, viewer.UserName, viewer.Password)
		if again, _ := snapshotted(t, next.sim.Save()); again != text {
			t.Errorf("%s: saved again it is\n%s\nwant\n%s", what, again, text)
		}
	}
	keys := func(what string, next *wrig) {
		t.Helper()
		next.wantKey(what, "made", set[0])
		next.wantKey(what, viewer.UserName, set[1])
		next.wantKey(what, admin2.UserName, admin2.Password)
		wantIs(t, what+", in 16 bytes", next.table().TestPassword(viewerID, set[1], false), ipmitable.ErrPasswordSize)
	}
	t.Run("state handed on in process, and a reset", func(t *testing.T) {
		next := splitRig(t)
		testkit.Must(t, next.sim.Restore(w.sim.Save()))
		check("handed on", next)
		keys("handed on", next)
		next.sim.Reset()
		next.after(bootPause)
		check("handed on, and a reset", next)
		keys("handed on, and a reset", next)
	})
	t.Run("a snapshot, which loses the keys set, and a controller that goes on from another, which has them", func(t *testing.T) {
		next := splitRig(t)
		testkit.Must(t, next.sim.Restore(read))
		check("a snapshot", next)
		next.wantKey("a snapshot", "made", "")
		next.wantKey("a snapshot", viewer.UserName, "")
		next.wantKey("a snapshot", admin2.UserName, admin2.Password)
		next.wantLost("IPMI user 4", "IPMI user 11")
		next.sim.Continue(w.sim)
		keys("gone on", next)
		next.wantLost()
		wantIs(t, "the password it has", next.table().SetPassword(freeID+2, set[0], false), ipmitable.ErrSamePassword)
	})
	t.Run("a user made after a restore is none of those before", func(t *testing.T) {
		next := splitRig(t)
		testkit.Must(t, next.sim.Restore(w.sim.Save()))
		u := next.user("made")
		testkit.Must(t, next.table().SetName(freeID+2, ""))
		next.ipmiUser(freeID+2, "made", set[0], ipmi.PrivilegeOperator)
		if next.sim.IPMIStanding(u) != 0 {
			t.Error("the user made again stands for the one restored")
		}
	})
	t.Run("a lock has what was left of it", func(t *testing.T) {
		from := splitRig(t)
		for range 3 {
			from.sim.IPMILogin(from.user(viewer.UserName), false)
		}
		next := splitRig(t)
		next.after(time.Hour)
		testkit.Must(t, next.sim.Restore(from.sim.Save()))
		if !next.user(viewer.UserName).Shut {
			t.Error("the lock is gone")
		}
		next.wantLogsIn("locked over IPMI", viewer.UserName, viewer.Password)
		next.after(roomy.seconds("AccountLockoutDuration"))
		if next.user(viewer.UserName).Shut {
			t.Error("the lock does not end")
		}
	})
	t.Run("no password and no key is in it, nor a word of IPMI in a Redfish account", func(t *testing.T) {
		for i, password := range set {
			for _, form := range digestForms([]byte(password)) {
				if strings.Contains(text, form) {
					t.Errorf("the snapshot holds password %d in a form of %d bytes", i, len(form))
				}
			}
		}
		for _, a := range w.sim.Save().Accounts {
			if a.User != 0 || a.HadKey || !a.Key.IsZero() {
				t.Errorf("the account %s has a part in IPMI", a.ID)
			}
		}
	})
	t.Run("a factory default leaves both as configured", func(t *testing.T) {
		next, _ := splitWritten(t)
		next.sim.FactoryDefault()
		next.after(bootPause)
		if got, want := next.table().Users(), splitRig(t).table().Users(); !slices.Equal(got.Users, want.Users) {
			t.Errorf("the users are %+v, want %+v", got.Users, want.Users)
		}
		for _, a := range configured {
			next.wantKey("a factory default", a.UserName, a.Password)
			next.wantLogsIn("a factory default", a.UserName, a.Password)
		}
		if got := len(next.roster()); got != len(configured) {
			t.Errorf("there are %d accounts, want %d", got, len(configured))
		}
	})
}

// A state says whether it holds a table of IPMI's own, and goes only to a controller that does too.
func TestSplitStateRefused(t *testing.T) {
	split, _ := splitWritten(t)
	joined := ipmiRig(t)
	before, _ := snapshotted(t, joined.sim.Save())
	if strings.Contains(before, `"ipmiUsers"`) {
		t.Error("the state of joined users holds a table of their own")
	}
	_, d := snapshotted(t, split.sim.Save())
	wantDurable(t, joined.sim.Restore(d), "split users where they are joined")
	wantDurable(t, acctRig(t, families[0], acctTree(acctMap, acctRoles, roomy)).sim.Restore(d), "split users without IPMI")
	if after, _ := snapshotted(t, joined.sim.Save()); after != before {
		t.Error("a refused restore changes the controller")
	}
	_, d = snapshotted(t, splitRig(t).sim.Save())
	wantDurable(t, ipmiRig(t).sim.Restore(d), "split users as they start, where they are joined")
	_, d = snapshotted(t, joined.sim.Save())
	held, _ := snapshotted(t, split.sim.Save())
	wantDurable(t, split.sim.Restore(d), "joined users where they are split")
	_, d = snapshotted(t, acctRig(t, families[0], acctTree(acctMap, acctRoles, roomy)).sim.Save())
	wantDurable(t, split.sim.Restore(d), "a state without IPMI where its users are split")
	if after, _ := snapshotted(t, split.sim.Save()); after != held {
		t.Error("a refused restore changes the controller")
	}

	const made, file = 8, 2 // in the order saved: the last one made, and the configured viewer
	for what, change := range map[string]func(u *controller.IPMIUsers){
		"a role for one made over IPMI":   func(u *controller.IPMIUsers) { u.Users[made].RoleID = "Operator" },
		"a level past the last":           func(u *controller.IPMIUsers) { u.Users[made].Level = 6 },
		"one without a user id":           func(u *controller.IPMIUsers) { u.Users[made].User = 0 },
		"a user id twice":                 func(u *controller.IPMIUsers) { u.Users[made].User = u.Users[made-1].User },
		"an access there is not":          func(u *controller.IPMIUsers) { u.Users[made].Access = new(uint8(1)) },
		"a level for a configured one":    func(u *controller.IPMIUsers) { u.Users[file].Level = 2 },
		"another role for one":            func(u *controller.IPMIUsers) { u.Users[file].RoleID = "Operator" },
		"a configured one without its id": func(u *controller.IPMIUsers) { u.Users[file].User = 0 },
		"a next id below zero":            func(u *controller.IPMIUsers) { u.Next = -1 },
	} {
		_, d := snapshotted(t, split.sim.Save())
		change(d.IPMIUsers)
		wantDurable(t, split.sim.Restore(d), "%s", what)
	}
	for _, i := range []int{0, len(split.sim.Save().Accounts) - 1} {
		_, d := snapshotted(t, split.sim.Save())
		d.Accounts[i].User = freeID + 7
		wantDurable(t, split.sim.Restore(d), "a user id for the account %s", d.Accounts[i].ID)
	}
	_, d = snapshotted(t, joined.sim.Save())
	d.Accounts[0].Level = 4
	wantDurable(t, joined.sim.Restore(d), "a level for an account")
	joined.enrolled("made", "pw-made-0123", "Operator")
	_, d = snapshotted(t, joined.sim.Save())
	d.Accounts[len(d.Accounts)-1].Level = 4
	wantDurable(t, joined.sim.Restore(d), "a level for an account made over Redfish")

	const user = `"ipmi":{"user":11,"hadKey":true,"size":16,"access":48,"level":3}`
	if !strings.Contains(held, user) || !strings.Contains(held, `"ipmiUsers":{"users":[`) {
		t.Fatalf("the state holds no %s: %s", user, held)
	}
	for good, bads := range map[string][]string{
		user: {strings.Replace(user, `"level":3`, `"level":256`, 1), strings.Replace(user, `"level":3`, `"level":null`, 1)},
		`"ipmiUsers":{"users":[`: {`"ipmiUsers":{"more":0,"users":[`, `"ipmiUsers":{"users":[{},`,
			`"ipmiUsers":null,"more":{"users":[`},
	} {
		for _, bad := range bads {
			if _, err := controller.ReadDurable(jsonwalk.New([]byte(strings.Replace(held, good, bad, 1))), 0, 0, 0); err == nil {
				t.Errorf("%s is read", bad)
			}
		}
	}
}

// Users said to be split where no IPMI is served are none: the controller holds no key, and its state is as it would have been.
func TestSplitWithoutIPMI(t *testing.T) {
	states := map[bool]string{}
	for _, split := range []bool{false, true} {
		ss := sessionsFrom([]byte("seed-ipmi"), configured, families[0].rules)
		ss.SplitUsers = split
		w := writeRigOn(t, families[0], acctTree(acctMap, acctRoles, roomy), controller.WithSessions(ss))
		d := w.sim.Save()
		states[split], _ = snapshotted(t, d)
		if d.IPMIUsers != nil {
			t.Errorf("split %v: it holds users of IPMI's own", split)
		}
		for _, a := range configured {
			if !w.user(a.UserName).Key.IsZero() {
				t.Errorf("split %v: it holds a key of %s", split, a.UserName)
			}
		}
	}
	if states[true] != states[false] {
		t.Error("the state says that users are split")
	}
}

// The users that cannot log in are told of by their user ids, as they have no path, and no Redfish account is among them.
func TestSplitRefusals(t *testing.T) {
	const over = "pw-far-too-long-for-a-key"
	w := splitRig(t, controller.Account{UserName: "wide-file", Password: over, RoleID: "Administrator"},
		controller.Account{UserName: "a-name-of-17-byte", Password: "pw-plain-01", RoleID: "Administrator"})
	w.enrolled("wide", over, "Operator")
	testkit.Must(t, w.table().SetName(freeID+2, "bare"))
	for word, want := range map[string][]string{"password of 1 to 20 bytes": {"IPMI user 9", "IPMI user 11"},
		"user name": {"IPMI user 10"}, "restore": nil} {
		if got := w.refused(word); !slices.Equal(got, want) {
			t.Errorf("listed for the %s are %q, want %q", word, got, want)
		}
	}
}

// Both surfaces write one of a name at once, each its own.
func TestSplitConcurrent(t *testing.T) {
	const turns = 100
	w := splitRig(t)
	at := w.enrolled("busy", "pw-busy-0", "Operator")
	w.ipmiUser(freeID, "busy", "pw-busy-0", ipmi.PrivilegeOperator)
	body := `{"Password":"pw-busy-redfish"}`
	patch := &controller.Request{Method: "PATCH", Path: at, Header: []wire.Header{basicFor(admin)}, Body: []byte(body),
		Write: handed(t, body)}
	tb := w.table()
	var wg sync.WaitGroup
	for _, act := range []func(){
		func() { w.sim.Do(t.Context(), patch) },
		func() {
			if err := tb.SetPassword(freeID, "pw-busy-ipmi", false); err != nil && !errors.Is(err, ipmitable.ErrSamePassword) {
				t.Error(err)
			}
		},
		func() {
			if err := errors.Join(tb.Enable(freeID, false), tb.Enable(freeID, true)); err != nil {
				t.Error(err)
			}
		},
		func() { w.sim.IPMILogin(w.user("busy"), true) },
		func() { tb.Users(); w.sim.IPMIRefusals(); w.sim.Save() },
	} {
		wg.Go(func() {
			for range turns {
				act()
			}
		})
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(failsafe):
		t.Fatal("the writes are still waiting on each other")
	}
	w.wantKey("after the writes", "busy", "pw-busy-ipmi")
	w.wantLogsIn("after the writes", "busy", "pw-busy-redfish")
	w.wantAccount("after the writes", "busy", "Operator", true)
}
