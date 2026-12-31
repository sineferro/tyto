// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/encoding/jsonwalk"
	"github.com/sineferro/libhootl/ipmi"
	"github.com/sineferro/libhootl/ipmi/records"
	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/ipmitable"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/null"
)

// The IPMI user ids of a rig's accounts, and the first that is free.
const (
	adminID, admin2ID, viewerID = 2, 3, 4
	keeperID, freeID            = 8, 9
)

// table is the table as one whose session goes on has it.
func (w *wrig) table() controller.IPMITable {
	return w.sim.IPMITable(w.t.Context(), func() error { return nil })
}

// entry is the user of an id, whose ID is zero where there is none.
func (w *wrig) entry(id uint8) ipmitable.UserEntry {
	for _, u := range w.table().Users().Users {
		if u.ID == id {
			return u
		}
	}
	return ipmitable.UserEntry{}
}

func wantIs(t *testing.T, what string, err, want error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Errorf("%s: %v, want %v", what, err, want)
	}
}

// loggedIn is the token of a new Redfish session.
func (w *wrig) loggedIn(user, password string) wire.Header {
	w.t.Helper()
	got := w.sessionFor(user, password)
	if got.Status != 201 {
		w.t.Fatalf("a login of %s is answered %d", user, got.Status)
	}
	return bearing(valueOf(got, "X-Auth-Token"))
}

func (w *wrig) wantSession(what string, token wire.Header, open bool) {
	w.t.Helper()
	if got := w.do("GET", systemsPath, "", token).Status; (got == 200) != open {
		w.t.Errorf("%s: a request of the Redfish session is answered %d, and it is to be open: %v", what, got, open)
	}
}

func TestIPMIUsers(t *testing.T) {
	w := ipmiRig(t)
	w.enrolled("made", "pw-made-0123", "Operator")
	got := w.table().Users()
	if got.Max != 17 || len(got.Users) != len(configured)+1 {
		t.Fatalf("there are %d users of %d, want %d of 17", len(got.Users), got.Max, len(configured)+1)
	}
	for id, want := range map[uint8]ipmitable.UserEntry{
		adminID:      {Name: admin.UserName, Enabled: true, Fixed: true, Access: 0x10, Limit: ipmi.PrivilegeAdministrator},
		keeperID:     {Name: keeper.UserName, Enabled: true, Fixed: true, Access: 0x10}, // of a role without a level
		freeID:       {Name: "made", Enabled: true, Access: 0x10, Limit: ipmi.PrivilegeOperator},
		nullID:       {},
		freeID + 1:   {},
		got.Max + 10: {},
	} {
		if want.Name != "" {
			want.ID = id
		}
		if e := w.entry(id); e != want {
			t.Errorf("the user %d is %+v, want %+v", id, e, want)
		}
	}
}

const nullID = 1

// What is asked of the null user, of an id without a user and of one past the last is done only where it changes nothing.
func TestIPMINoUser(t *testing.T) {
	w := ipmiRig(t)
	before := w.sim.Save()
	tb := w.table()
	for what, c := range map[string]struct {
		ask         func(id uint8) error
		null, empty error
	}{
		"a password": {func(id uint8) error {
			return tb.SetPassword(id, "pw-any-0123", false)
		}, ipmitable.ErrState, ipmitable.ErrNoUser},
		"a test": {func(id uint8) error {
			return tb.TestPassword(id, "", false)
		}, ipmitable.ErrState, ipmitable.ErrNoUser},
		"to be enabled":  {func(id uint8) error { return tb.Enable(id, true) }, ipmitable.ErrState, ipmitable.ErrNoUser},
		"to be disabled": {func(id uint8) error { return tb.Enable(id, false) }, nil, nil},
		"a level":        {func(id uint8) error { return tb.SetAccess(id, nil, 4) }, ipmitable.ErrState, ipmitable.ErrNoUser},
		"messaging without a level": {func(id uint8) error {
			return tb.SetAccess(id, new(uint8(0x10)), 0)
		}, ipmitable.ErrState, ipmitable.ErrNoUser},
		"no level":  {func(id uint8) error { return tb.SetAccess(id, nil, 0) }, nil, nil},
		"no access": {func(id uint8) error { return tb.SetAccess(id, new(uint8(0)), 0) }, nil, nil},
		"no name":   {func(id uint8) error { return tb.SetName(id, "") }, nil, nil},
	} {
		wantIs(t, what+" of the null user", c.ask(nullID), c.null)
		wantIs(t, what+" of an id without a user", c.ask(freeID), c.empty)
		for _, id := range []uint8{0, 18} {
			wantIs(t, fmt.Sprintf("%s of the id %d", what, id), c.ask(id), ipmitable.ErrRange)
		}
	}
	wantIs(t, "the last id", tb.Enable(17, true), ipmitable.ErrNoUser)
	wantIs(t, "a name for the null user", tb.SetName(nullID, "root"), ipmitable.ErrState)
	if after := w.sim.Save(); len(after.Accounts) != len(before.Accounts) {
		t.Errorf("there are %d accounts, want the %d there were", len(after.Accounts), len(before.Accounts))
	}
}

func TestIPMIPassword(t *testing.T) {
	const first, second = "pw-first-012", "pw-second-01"
	opened := func(t *testing.T) (*wrig, wire.Header, controller.IPMIUser) {
		w := ipmiRig(t)
		w.enrolled("made", first, "Operator")
		return w, w.loggedIn("made", first), w.user("made")
	}
	t.Run("another is the password of both surfaces, and ends the sessions of both", func(t *testing.T) {
		w, token, u := opened(t)
		w.failTimes("made", 2)
		testkit.Must(t, w.table().SetPassword(freeID, second, false))
		w.wantKey("set", "made", second)
		w.wantSession("another password", token, false)
		if w.sim.IPMI().Standing(u) != 0 {
			t.Error("the IPMI session goes on")
		}
		w.failTimes("made", 2)
		w.wantLogsIn("two failures before and two after", "made", second)
		w.wantShutOut("the password before", "made", first)
	})
	t.Run("where the family keeps the sessions of Redfish, another ends those of IPMI alone", func(t *testing.T) {
		ss := sessionsFrom([]byte("seed-ipmi"), configured, families[0].rules)
		is := controller.IPMISettings{Levels: levelsA, Channel: channelA}
		ws := withReset(writesWith(families[0].forms, nil))
		ws.KeepSessions = true
		w := writeRigOn(t, families[0], acctTree(acctMap, acctRoles, roomy),
			controller.WithSessions(ss), controller.WithIPMI(is),
			controller.WithWrites(ws))
		w.enrolled("made", first, "Operator")
		token, u := w.loggedIn("made", first), w.user("made")
		testkit.Must(t, w.table().SetPassword(freeID, second, false))
		w.wantSession("another password", token, true)
		if w.sim.IPMI().Standing(u) != 0 {
			t.Error("the IPMI session goes on")
		}
	})
	t.Run("the one it has ends nothing", func(t *testing.T) {
		w, token, u := opened(t)
		w.failTimes("made", 2)
		wantIs(t, "the password it has", w.table().SetPassword(freeID, first, true), ipmitable.ErrSamePassword)
		w.wantSession("the same password", token, true)
		if w.sim.IPMI().Standing(u) == 0 {
			t.Error("the IPMI session ends")
		}
		w.failTimes("made", 1)
		w.wantNotIn("a third failure", "made", first)
	})
	t.Run("the one it has gives back the key that a restore lost", func(t *testing.T) {
		w, _, _ := opened(t)
		_, d := snapshotted(t, w.sim.Save())
		next := ipmiRig(t)
		testkit.Must(t, next.sim.Restore(d))
		next.wantKey("restored", "made", "")
		wantIs(t, "the password it has", next.table().SetPassword(freeID, first, false), ipmitable.ErrSamePassword)
		next.wantKey("set again", "made", first)
		next.wantLost()
	})
	t.Run("one that the policy refuses changes nothing", func(t *testing.T) {
		ss := sessionsFrom([]byte("seed-ipmi"), configured, families[0].rules)
		is := controller.IPMISettings{Levels: levelsA, Channel: channelA}
		w := writeRigOn(t, families[0], acctTree(acctMap, acctRoles, policyB),
			controller.WithSessions(ss), controller.WithIPMI(is))
		for _, bad := range []string{"", "pw-1", "pw-of-13-byte", "pw-a\x01bcd", "pw-a\x00bcd"} {
			wantIs(t, fmt.Sprintf("a password of %d bytes", len(bad)), w.table().SetPassword(adminID, bad, false),
				ipmitable.ErrField)
		}
		w.wantLogsIn("after the refusals", admin.UserName, admin.Password)
	})
}

// A test of a password is no login: it counts for no lockout, opens no lock and is judged on a locked or disabled account.
func TestIPMIPasswordTest(t *testing.T) {
	const password, wide = "pw-tested-01", "pw-tested-of-20-byte"
	w := ipmiRig(t)
	tb := w.table()
	w.enrolled("made", password, "Operator")
	asks := func(what, password string, long bool, want error) {
		t.Helper()
		wantIs(t, what, tb.TestPassword(freeID, password, long), want)
	}
	asks("one set over Redfish, in 16 bytes", password, false, nil)
	asks("one set over Redfish, in 20 bytes", password, true, nil)
	for range 5 {
		asks("a wrong one", password+"x", false, ipmitable.ErrPassword)
	}
	w.wantLogsIn("five wrong tests", "made", password)
	w.failTimes("made", 2)
	asks("the right one after two failures", password, false, nil)
	w.failTimes("made", 1)
	w.wantNotIn("the third failure, a right test before it", "made", password)
	asks("the right one of a locked account", password, false, nil)
	w.wantNotIn("a right test of a locked account", "made", password)
	testkit.Must(t, tb.Enable(freeID, false))
	asks("the right one of a disabled account", password, false, nil)

	testkit.Must(t, tb.SetPassword(freeID, wide, true))
	asks("set in 20 bytes and tested in 16", wide[:16], false, ipmitable.ErrPasswordSize)
	asks("set and tested in 20 bytes", wide, true, nil)
	asks("a wrong one in 20 bytes", wide[:19], true, ipmitable.ErrPassword)
	wantIs(t, "the same password in 20 bytes", tb.SetPassword(freeID, password, false), nil)
	asks("set in 16 bytes and tested in 20", password, true, ipmitable.ErrPasswordSize)
	wantIs(t, "the same password in another size", tb.SetPassword(freeID, password, true), ipmitable.ErrSamePassword)
	asks("set again in 20 bytes", password, true, nil)

	for what, d := range map[string]controller.Durable{"state handed on": w.sim.Save(),
		"a snapshot": func() controller.Durable { _, d := snapshotted(t, w.sim.Save()); return d }()} {
		next := ipmiRig(t)
		testkit.Must(t, next.sim.Restore(d))
		wantIs(t, what+", in 20 bytes", next.table().TestPassword(freeID, password, true), nil)
		wantIs(t, what+", in 16 bytes", next.table().TestPassword(freeID, password, false), ipmitable.ErrPasswordSize)
		wantIs(t, what+", a wrong one", next.table().TestPassword(freeID, password+"x", true), ipmitable.ErrPassword)
	}
	w.changed("made", password+"-b")
	asks("another one set over Redfish, in 16 bytes", password+"-b", false, nil)
}

// enabled says whether Redfish shows the account at a path as enabled.
func (w *wrig) enabled(at string) bool {
	on := w.member(at).Enabled
	return on != nil && *on
}

func TestIPMIEnable(t *testing.T) {
	const password = "pw-enable-01"
	w := ipmiRig(t)
	at := w.enrolled("made", password, "Operator")
	token, u := w.loggedIn("made", password), w.user("made")
	testkit.Must(t, w.table().Enable(freeID, true))
	w.wantSession("enabled, as it was", token, true)
	testkit.Must(t, w.table().Enable(freeID, false))
	if w.enabled(at) || w.entry(freeID).Enabled || !w.user("made").Shut {
		t.Error("the account does not show as disabled")
	}
	w.wantSession("disabled", token, false)
	w.wantShutOut("disabled", "made", password)
	testkit.Must(t, w.table().Enable(freeID, true))
	if !w.enabled(at) || w.sim.IPMI().Standing(u) != 0 {
		t.Error("the account does not show as enabled, or a session from before goes on")
	}
	w.wantLogsIn("enabled", "made", password)
}

// wantAccount checks the role and the state that Redfish shows of an account.
func (w *wrig) wantAccount(what, name, role string, enabled bool) {
	w.t.Helper()
	at := w.memberOf(name)
	if got, on := w.member(at).RoleID, w.enabled(at); got != role || on != enabled {
		w.t.Errorf("%s: %s has the role %q, enabled %v, want %q, %v", what, name, got, on, role, enabled)
	}
}

func TestIPMIAccess(t *testing.T) {
	const password = "pw-access-01"
	opened := func(t *testing.T) (*wrig, wire.Header, controller.IPMIUser) {
		w := ipmiRig(t)
		w.enrolled("made", password, "Operator")
		return w, w.loggedIn("made", password), w.user("made")
	}
	t.Run("a level is the role that has it", func(t *testing.T) {
		w, token, u := opened(t)
		spare := w.enrolled("spare", password, "ReadOnly")
		testkit.Must(t, w.table().SetAccess(freeID, nil, ipmi.PrivilegeOperator))
		w.wantSession("the level it has", token, true)
		testkit.Must(t, w.table().SetAccess(freeID, nil, ipmi.PrivilegeUser))
		w.wantAccount("a lower level", "made", "ReadOnly", true)
		w.wantSession("another role", token, true)
		w.wantForbidden("a create by a session whose account had a higher role", w.write("POST", acctsPath,
			newAcct("by-made", password, "ReadOnly"), token))
		if got := w.sim.IPMI().Standing(u); got != ipmi.PrivilegeUser {
			t.Errorf("the IPMI session stands at level %d, want the user's", got)
		}
		testkit.Must(t, w.table().SetAccess(freeID, nil, ipmi.PrivilegeAdministrator))
		w.wantDone("a delete by a session whose account had a lower role", w.write("DELETE", spare, "", token))
		if got := w.sim.IPMI().Standing(u); got != ipmi.PrivilegeAdministrator {
			t.Errorf("what the account may now is level %d, want the administrator's", got)
		}
		testkit.Must(t, w.table().SetAccess(freeID, nil, ipmi.PrivilegeUser))
		for _, none := range []ipmi.Privilege{0, ipmi.PrivilegeCallback, ipmi.PrivilegeOEM} {
			wantIs(t, fmt.Sprintf("the level %d, which no role has", none), w.table().SetAccess(freeID, nil, none),
				ipmitable.ErrState)
		}
		w.wantAccount("after the refusals", "made", "ReadOnly", true)
	})
	t.Run("a level of two roles is none to choose by, and one of a role that is not there is none", func(t *testing.T) {
		levels := maps.Clone(levelsA)
		levels["Auditor"], levels["Elsewhere"] = ipmi.PrivilegeOperator, ipmi.PrivilegeOEM
		w := ipmiRigOf(t, levels)
		w.enrolled("made", password, "Auditor")
		testkit.Must(t, w.table().SetAccess(freeID, nil, ipmi.PrivilegeOperator))
		w.wantAccount("the level that its role has", "made", "Auditor", true)
		testkit.Must(t, w.table().SetAccess(freeID, nil, ipmi.PrivilegeUser))
		wantIs(t, "the level of two roles", w.table().SetAccess(freeID, nil, ipmi.PrivilegeOperator), ipmitable.ErrState)
		wantIs(t, "the level of a role not there", w.table().SetAccess(freeID, nil, ipmi.PrivilegeOEM), ipmitable.ErrState)
		w.wantAccount("after the refusals", "made", "ReadOnly", true)
	})
	t.Run("no level is the role that has none, and a name's role has the lowest there is", func(t *testing.T) {
		levels := maps.Clone(levelsA)
		levels["Auditor"], levels["UserAdmin"] = 0, ipmi.PrivilegeCallback
		w := ipmiRigOf(t, levels)
		testkit.Must(t, w.table().SetName(freeID, "new"))
		w.wantAccount("named", "new", "UserAdmin", false)
		testkit.Must(t, w.table().SetAccess(freeID, nil, 0))
		w.wantAccount("no level", "new", "Auditor", false)
	})
	t.Run("an account whose role has no level keeps it where none is asked for", func(t *testing.T) {
		w, _, _ := opened(t)
		testkit.Must(t, w.table().SetAccess(keeperID, new(uint8(0)), 0))
		w.wantAccount("no level", keeper.UserName, keeper.RoleID, true)
	})
	t.Run("a configured account keeps its role, and a request for another sets nothing", func(t *testing.T) {
		w := ipmiRig(t)
		token := w.loggedIn(viewer.UserName, viewer.Password)
		before := w.entry(viewerID)
		for _, level := range []ipmi.Privilege{0, ipmi.PrivilegeOperator, ipmi.PrivilegeAdministrator} {
			wantIs(t, fmt.Sprintf("the level %d", level), w.table().SetAccess(viewerID, new(uint8(0x20)), level),
				ipmitable.ErrState)
		}
		if got := w.entry(viewerID); got != before {
			t.Errorf("refused, the user is %+v, want %+v", got, before)
		}
		testkit.Must(t, w.table().SetAccess(viewerID, new(uint8(0x20)), before.Limit))
		if got := w.entry(viewerID).Access; got != 0x20 {
			t.Errorf("its access is %02x, want what was set with the level it has", got)
		}
		w.wantSession("all of it", token, true)
	})
	t.Run("without messaging an account logs in over Redfish alone", func(t *testing.T) {
		w, token, u := opened(t)
		testkit.Must(t, w.table().SetAccess(freeID, new(uint8(0x20)), ipmi.PrivilegeOperator))
		if !w.user("made").Shut || w.sim.IPMI().Standing(u) != 0 || w.entry(freeID).Access != 0x20 {
			t.Error("the account may use IPMI messaging")
		}
		w.wantSession("without messaging", token, true)
		w.wantLogsIn("without messaging", "made", password)
		testkit.Must(t, w.table().SetAccess(freeID, nil, ipmi.PrivilegeOperator))
		if !w.user("made").Shut {
			t.Error("a request that leaves the access as it is gives it back")
		}
		testkit.Must(t, w.table().SetAccess(freeID, new(uint8(0x10)), ipmi.PrivilegeOperator))
		if w.user("made").Shut {
			t.Error("the account may not use IPMI messaging again")
		}
	})
	t.Run("one for callbacks has the callback level over a LAN", func(t *testing.T) {
		w, _, u := opened(t)
		testkit.Must(t, w.table().SetAccess(freeID, new(uint8(0x50)), ipmi.PrivilegeOperator))
		if a, b := w.user("made").Limit, w.sim.IPMI().Standing(u); a != ipmi.PrivilegeCallback || b != ipmi.PrivilegeCallback {
			t.Errorf("a login has the level %d and a session %d, want the callback level", a, b)
		}
		if got := w.entry(freeID).Limit; got != ipmi.PrivilegeOperator {
			t.Errorf("its level shows as %d, want the operator's", got)
		}
		testkit.Must(t, w.table().SetAccess(keeperID, new(uint8(0x50)), 0))
		if got := w.user(keeper.UserName).Limit; got != 0 {
			t.Errorf("an account of no level has the level %d for callbacks", got)
		}
	})
}

func TestIPMIName(t *testing.T) {
	const password = "pw-named-0123"
	t.Run("an id without a user gets an account", func(t *testing.T) {
		w := ipmiRig(t)
		tb := w.table()
		testkit.Must(t, tb.SetName(freeID+3, "new"))
		w.wantAccount("named", "new", "ReadOnly", false)
		if e := w.entry(freeID + 3); e.Name != "new" || e.Enabled || e.Access != 0 {
			t.Errorf("the user is %+v, want one without messaging", e)
		}
		w.wantShutOut("named alone", "new", password)
		_, d := snapshotted(t, w.sim.Save())
		next := ipmiRig(t)
		testkit.Must(t, next.sim.Restore(d))
		next.wantLost()
		testkit.Must(t, tb.SetPassword(freeID+3, password, false))
		testkit.Must(t, tb.SetAccess(freeID+3, nil, ipmi.PrivilegeAdministrator))
		testkit.Must(t, tb.Enable(freeID+3, true))
		w.wantLogsIn("set up", "new", password)
		if !w.user("new").Shut {
			t.Error("without messaging set, the account logs in over IPMI")
		}
		testkit.Must(t, tb.SetAccess(freeID+3, new(uint8(0x10)), ipmi.PrivilegeAdministrator))
		if w.user("new").Shut {
			t.Error("with messaging set, the account does not log in over IPMI")
		}
		w.wantKey("set up", "new", password)
		w.wantAccount("set up", "new", "Administrator", true)
		w.enrolled("later", password, "Operator")
		if got := w.user("later").ID; got != freeID {
			t.Errorf("the next account has the user id %d, want the lowest free %d", got, freeID)
		}
		if a, b := w.memberOf("new"), w.memberOf("later"); a == b {
			t.Errorf("two accounts are at %s", a)
		}
	})
	t.Run("an account has another name, or none", func(t *testing.T) {
		w := ipmiRig(t)
		tb := w.table()
		at := w.enrolled("made", password, "Operator")
		token, u := w.loggedIn("made", password), w.user("made")
		testkit.Must(t, tb.SetName(freeID, "made"))
		w.wantSession("the name it has", token, true)
		testkit.Must(t, tb.SetName(freeID, "Made"))
		if w.memberOf("Made") != at || w.memberOf("made") != "" {
			t.Error("the account is not renamed in its place")
		}
		w.wantSession("another name", token, false)
		w.wantLogsIn("renamed", "Made", password)
		testkit.Must(t, tb.SetName(freeID, "made"))
		if w.sim.IPMI().Standing(u) != 0 {
			t.Error("an IPMI session goes on over two other names")
		}
		token = w.loggedIn("made", password)
		testkit.Must(t, tb.SetName(freeID, ""))
		w.wantSession("no name", token, false)
		if w.memberOf("made") != "" || w.entry(freeID).ID != 0 {
			t.Error("the account is still there")
		}
	})
	t.Run("a name as IPMI shows it is the one that the account has", func(t *testing.T) {
		const long, cut = "a-name-of-over-16-bytes", "a-name-of-over-1"
		w := ipmiRig(t)
		w.enrolled(long, password, "Operator")
		token := w.loggedIn(long, password)
		testkit.Must(t, w.table().SetName(freeID, cut))
		w.wantSession("the name it is shown to have", token, true)
		w.wantLogsIn("the name it is shown to have", long, password)
		testkit.Must(t, w.table().SetName(freeID, cut[:15]))
		w.wantLogsIn("a shorter one", cut[:15], password)
		testkit.Must(t, w.table().SetName(freeID, cut))
		w.wantLogsIn("one of 16 bytes", cut, password)
	})
	t.Run("a name that Redfish would refuse is refused, and a configured account keeps its own", func(t *testing.T) {
		w := ipmiRig(t)
		w.enrolled("made", password, "Operator")
		for _, bad := range []string{"a:b", " a", "a\xff", "a\x01", strings.ToUpper(admin.UserName), "MADE"} {
			wantIs(t, "a name for a free id", w.table().SetName(freeID+1, bad), ipmitable.ErrField)
		}
		wantIs(t, "another's name", w.table().SetName(freeID, admin.UserName), ipmitable.ErrField)
		wantIs(t, "a configured account's name", w.table().SetName(viewerID, "new"), ipmitable.ErrState)
		wantIs(t, "no name for a configured account", w.table().SetName(viewerID, ""), ipmitable.ErrState)
		testkit.Must(t, w.table().SetName(viewerID, viewer.UserName))
		if got := len(w.roster()); got != len(configured)+1 {
			t.Errorf("there are %d accounts, want %d", got, len(configured)+1)
		}
	})
	t.Run("where two roles have the lowest level, no account is made", func(t *testing.T) {
		levels := maps.Clone(levelsA)
		levels["Auditor"], levels["UserAdmin"], levels["Elsewhere"] = ipmi.PrivilegeUser, 0, ipmi.PrivilegeCallback
		w := ipmiRigOf(t, levels)
		wantIs(t, "a name for a free id", w.table().SetName(freeID, "new"), ipmitable.ErrState)
		if got := len(w.roster()); got != len(configured) {
			t.Errorf("there are %d accounts, want %d", got, len(configured))
		}
	})
}

// Every administrator may be disabled, the last one too, and a factory default enables those that were configured.
func TestIPMINoAdministrator(t *testing.T) {
	w := ipmiRig(t)
	for _, id := range []uint8{adminID, admin2ID, keeperID} {
		testkit.Must(t, w.table().Enable(id, false))
	}
	w.wantShutOut("disabled", admin.UserName, admin.Password)
	w.sim.FactoryDefault()
	w.after(bootPause)
	w.wantLogsIn("after a factory default", admin.UserName, admin.Password)
}

// Each write passes the gates of an account write over Redfish.
func TestIPMIGates(t *testing.T) {
	w := ipmiRig(t)
	w.enrolled("made", "pw-made-0123", "Operator")
	tb := w.table()
	writes := map[string]func() error{
		"a name":     func() error { return tb.SetName(freeID, "other") },
		"a password": func() error { return tb.SetPassword(freeID, "pw-other-0123", false) },
		"disabled":   func() error { return tb.Enable(freeID, false) },
		"a level":    func() error { return tb.SetAccess(freeID, nil, ipmi.PrivilegeUser) },
		"the channel": func() error {
			return tb.SetChannel(func(active, _ *ipmitable.ChannelAccess) bool {
				active.Limit = ipmi.PrivilegeUser
				return false
			})
		},
	}
	refused := func(why string, want error) {
		t.Helper()
		before := w.sim.Save()
		for what, f := range writes {
			wantIs(t, why+", "+what, f(), want)
		}
		before.Saved = time.Time{}
		after := w.sim.Save()
		after.Saved = time.Time{}
		a, _ := snapshotted(t, before)
		if b, _ := snapshotted(t, after); a != b {
			t.Errorf("%s, the writes change the controller's state", why)
		}
		if active, _ := tb.Channel(); active != channelA {
			t.Errorf("%s, the channel is %+v", why, active)
		}
	}
	w.sim.Lockdown(true)
	refused("in lockdown", ipmitable.ErrState)
	wantIs(t, "in lockdown, a test of a password", tb.TestPassword(freeID, "pw-made-0123", false), nil)
	w.sim.Lockdown(false)
	w.sim.Reset()
	refused("as it boots", ipmitable.ErrEnded)
	w.after(bootPause)
	for what, f := range writes {
		wantIs(t, "open again, "+what, f(), nil)
	}
}

// A controller that takes no writes shows its table, and refuses each write of it.
func TestIPMINoWrites(t *testing.T) {
	ss := sessionsFrom([]byte("seed-ipmi"), configured, families[0].rules)
	is := controller.IPMISettings{Levels: levelsA, Channel: channelA}
	clk := clock.NewDriven(epoch)
	sim, err := controller.New(acctTree(acctMap, acctRoles, roomy), direct, null.New(clk), clk,
		controller.WithSessions(ss), controller.WithIPMI(is))
	testkit.Must(t, err)
	w := &wrig{f: families[0], rig: &rig{t: t, sim: sim, clk: clk}}
	tb := w.table()
	if active, kept := tb.Channel(); active != channelA || kept != channelA || len(tb.Users().Users) != len(configured) {
		t.Errorf("the channel is %+v and %+v, of %d users", active, kept, len(tb.Users().Users))
	}
	for what, err := range map[string]error{
		"a name":     tb.SetName(freeID, "new"),
		"a password": tb.SetPassword(viewerID, "pw-other-0123", false),
		"disabled":   tb.Enable(viewerID, false),
		"an access":  tb.SetAccess(viewerID, new(uint8(0)), ipmi.PrivilegeUser),
		"the channel": tb.SetChannel(func(_, _ *ipmitable.ChannelAccess) bool {
			t.Error("the channel is written")
			return false
		}),
	} {
		wantIs(t, what, err, ipmitable.ErrState)
	}
	if d := sim.Save(); d.Channel != nil {
		t.Error("it saves a channel")
	}
}

func TestIPMINoChannel(t *testing.T) {
	w := acctRig(t, families[0], acctTree(acctMap, acctRoles, roomy))
	if active, kept := w.table().Channel(); active != (ipmitable.ChannelAccess{}) || kept != active {
		t.Errorf("without IPMI the channel is %+v and %+v, want none", active, kept)
	}
}

// meanwhile is a reader of nothing, which is called as it is read.
type meanwhile func()

func (m meanwhile) Read([]byte) (int, error) {
	m()
	return 0, io.EOF
}

// An upload that is read while its account gets another role is judged by the role that the account has then.
func TestIPMIRoleUnderUpload(t *testing.T) {
	const password = "pw-upload-01"
	lowers := func(id uint8) func(controller.IPMITable) error {
		return func(tb controller.IPMITable) error { return tb.SetAccess(id, nil, ipmi.PrivilegeUser) }
	}
	for _, c := range []struct {
		what string
		do   func(tb controller.IPMITable) error
		ends bool
	}{
		{"a role that may not", lowers(freeID), true},
		{"none, as it is deleted", func(tb controller.IPMITable) error { return tb.SetName(freeID, "") }, true},
		{"another account's role", lowers(freeID + 1), false},
	} {
		t.Run(c.what, func(t *testing.T) {
			ss := sessionsFrom([]byte("seed-ipmi"), configured, families[0].rules)
			is := controller.IPMISettings{Levels: levelsA, Channel: channelA}
			cfg := updated()
			ws := withReset(writesWith(families[0].forms, nil))
			ws.Update = &cfg
			w := writeRigOn(t, families[0], acctTree(acctMap, acctRoles, roomy),
				controller.WithSessions(ss), controller.WithIPMI(is),
				controller.WithWrites(ws))
			for i, name := range []string{"made", "other"} {
				w.enrolled(name, password, "Administrator")
				if id := w.user(name).ID; id != freeID+uint8(i) {
					t.Fatalf("%s has the user id %d", name, id)
				}
			}
			r := io.MultiReader(meanwhile(func() { testkit.Must(t, c.do(w.table())) }), bytes.NewReader(imgGood))
			got := w.sim.Do(t.Context(), &controller.Request{Method: "POST", Path: pushURI, Stream: r,
				Length: int64(len(imgGood)), Header: []wire.Header{w.loggedIn("made", password)}})
			if !c.ends {
				wantStatus(t, got, 202, "%s: the upload", families[0].name)
			} else {
				w.wantForbidden("the upload", got)
				w.wantNoCommand("the upload")
			}
		})
	}
}

// What was set over IPMI comes back with the accounts, configured ones included, until a factory default.
func TestIPMIWritesDurable(t *testing.T) {
	const password = "pw-durable-01"
	w := ipmiRig(t)
	tb := w.table()
	testkit.Must(t, tb.SetName(freeID+2, "new"))
	testkit.Must(t, tb.SetPassword(freeID+2, password, false))
	testkit.Must(t, tb.SetAccess(freeID+2, new(uint8(0x30)), ipmi.PrivilegeOperator))
	testkit.Must(t, tb.SetAccess(viewerID, new(uint8(0)), ipmi.PrivilegeUser))
	testkit.Must(t, tb.Enable(admin2ID, false))
	want := tb.Users()
	check := func(what string, w *wrig) {
		t.Helper()
		if got := w.table().Users(); !slices.Equal(got.Users, want.Users) {
			t.Errorf("%s: the users are %+v, want %+v", what, got.Users, want.Users)
		}
	}
	wantIs(t, "a configured password in 20 bytes", tb.SetPassword(viewerID, viewer.Password, true), ipmitable.ErrSamePassword)
	text, read := snapshotted(t, w.sim.Save())
	for what, d := range map[string]controller.Durable{"state handed on": w.sim.Save(), "a snapshot": read} {
		next := ipmiRig(t)
		testkit.Must(t, next.sim.Restore(d))
		check(what, next)
		next.sim.Reset()
		next.after(bootPause)
		check(what+" and a reset", next)
		next.wantLogsIn("not disabled", viewer.UserName, viewer.Password)
		wantIs(t, what+", in 16 bytes", next.table().TestPassword(viewerID, viewer.Password, false), ipmitable.ErrPasswordSize)
		if again, _ := snapshotted(t, next.sim.Save()); again != text {
			t.Errorf("%s: saved again it is\n%s\nwant\n%s", what, again, text)
		}
	}
	t.Run("another role of a configured account, or another state without IPMI, is refused", func(t *testing.T) {
		d := read
		d.Accounts = slices.Clone(read.Accounts)
		for i := range d.Accounts {
			if d.Accounts[i].UserName == viewer.UserName {
				d.Accounts[i].RoleID = "Operator"
			}
		}
		wantDurable(t, ipmiRig(t).sim.Restore(d), "another role")
		off := acctRig(t, families[0], acctTree(acctMap, acctRoles, roomy))
		for what, change := range map[string]func(a *controller.SavedAccount){
			"role":  func(a *controller.SavedAccount) { a.RoleID = "Operator" },
			"state": func(a *controller.SavedAccount) { a.Enabled = false },
		} {
			d := off.sim.Save()
			change(&d.Accounts[0])
			wantDurable(t, off.sim.Restore(d), "a configured account of another %s", what)
		}
	})
	t.Run("what could not be saved is refused", func(t *testing.T) {
		for what, change := range map[string]func(d *controller.Durable){
			"a size":    func(d *controller.Durable) { d.Accounts[0].Size = 18 },
			"an access": func(d *controller.Durable) { d.Accounts[0].Access = new(uint8(0x80)) },
			"a mode":    func(d *controller.Durable) { d.Channel = &ipmitable.ChannelAccess{Mode: 1, Limit: 4} },
			"a bit":     func(d *controller.Durable) { d.Channel = &ipmitable.ChannelAccess{Mode: 0x40, Limit: 4} },
			"a limit":   func(d *controller.Durable) { d.Channel = &ipmitable.ChannelAccess{Mode: 2} },
		} {
			d := read
			d.Accounts = slices.Clone(read.Accounts)
			change(&d)
			wantDurable(t, ipmiRig(t).sim.Restore(d), "%s that there is not", what)
		}
		d := acctRig(t, families[0], acctTree(acctMap, acctRoles, roomy)).sim.Save()
		d.Channel = &ipmitable.ChannelAccess{Mode: 2, Limit: 4}
		wantDurable(t, acctRig(t, families[0], acctTree(acctMap, acctRoles, roomy)).sim.Restore(d), "a channel without IPMI")
	})
	w.sim.FactoryDefault()
	w.after(bootPause)
	want = ipmiRig(t).table().Users()
	check("a factory default", w)
}

// An account that IPMI set nothing of is saved as it always was.
func TestIPMISavedForm(t *testing.T) {
	w := ipmiRig(t)
	w.enrolled("made", "pw-made-0123", "Operator")
	before, _ := snapshotted(t, w.sim.Save())
	for _, member := range []string{"size", "access", "ipmiChannel"} {
		if strings.Contains(before, `"`+member+`"`) {
			t.Errorf("nothing set, the state holds %s", member)
		}
	}
	testkit.Must(t, w.table().SetPassword(freeID, "pw-other-0123", true))
	testkit.Must(t, w.table().SetAccess(freeID, new(uint8(0)), ipmi.PrivilegeOperator))
	testkit.Must(t, w.table().SetChannel(func(_, kept *ipmitable.ChannelAccess) bool {
		kept.Limit = ipmi.PrivilegeUser
		return true
	}))
	text, _ := snapshotted(t, w.sim.Save())
	const account, channel = `"ipmi":{"user":9,"hadKey":true,"size":20,"access":0}`, `"ipmiChannel":{"mode":34,"limit":2}`
	for good, bads := range map[string][]string{
		account: {`"ipmi":{"user":9,"hadKey":true,"size":256}`, `"ipmi":{"user":9,"hadKey":true,"access":-1}`,
			`"ipmi":{"user":9,"hadKey":true,"access":null}`, `"ipmi":{"user":9,"size":20}`},
		channel: {`"ipmiChannel":{"mode":34}`, `"ipmiChannel":{"mode":290,"limit":2}`, `"ipmiChannel":{"mode":34,"limit":258}`,
			`"ipmiChannel":null`, `"ipmiChannel":{"mode":34,"limit":2,"more":0}`},
	} {
		if !strings.Contains(text, good) {
			t.Fatalf("the state holds no %s: %s", good, text)
		}
		for _, bad := range bads {
			if _, err := controller.ReadDurable(jsonwalk.New([]byte(strings.Replace(text, good, bad, 1))), 0, 0, 0); err == nil {
				t.Errorf("%s is read", bad)
			}
		}
	}
}

// The controller keeps the levels of the suites apart from the bytes that they came in, and gives none of its own away.
func TestIPMISuiteLevelsApart(t *testing.T) {
	w := ipmiRig(t)
	want := []byte{0, 0x43, 0, 0, 0, 0, 0, 0, 0}
	data := slices.Clone(want)
	testkit.Must(t, w.table().SetLANParameter(ipmi.LANSuiteLevels, data))
	data[1] = 0
	w.table().LANParameters()[ipmi.LANSuiteLevels].Data[1] = 0
	if got := w.table().LANParameters()[ipmi.LANSuiteLevels].Data; !bytes.Equal(got, want) {
		t.Errorf("the levels are % x, want % x", got, want)
	}
}

// A state holds the sensors that are past a threshold and no other, and one that no controller could have saved is refused.
func TestIPMISensorsSaved(t *testing.T) {
	// Raw 88 is past the upper non-critical threshold only where the status was so before, and past no other.
	full := &records.Full{Factors: records.Factors{M: 1}, PositiveHysteresis: 4,
		Thresholds: records.Thresholds{LowerNonCritical: 1, UpperNonCritical: 90}}
	full.EventType, full.Capabilities.HysteresisSupport = 1, 1
	full.AssertionMask, full.DeassertionMask = 0x1000, 0x1000
	first, second, plain := ipmi.SensorID{LUN: 1, Number: 7}, ipmi.SensorID{Number: 7}, ipmi.SensorID{Number: 8}
	with := func(sensors ...controller.Sensor) *wrig {
		ss := sessionsFrom([]byte("seed-ipmi"), configured, families[0].rules)
		is := controller.IPMISettings{Levels: levelsA, Channel: channelA, Sensors: sensors}
		return writeRigOn(t, families[0], acctTree(acctMap, acctRoles, roomy),
			controller.WithSessions(ss), controller.WithIPMI(is))
	}
	w := with(controller.Sensor{IDs: []ipmi.SensorID{first}, Full: full, Raw: 88},
		controller.Sensor{IDs: []ipmi.SensorID{second}, Full: full, Raw: 88},
		controller.Sensor{IDs: []ipmi.SensorID{plain}, States: 8})
	none, d := snapshotted(t, w.sim.Snapshot())
	if strings.Contains(none, "ipmiSensors") {
		t.Errorf("with no sensor past a threshold the state is %s", none)
	}
	const one = `"ipmiSensors":[{"lun":1,"number":7,"status":8}]`
	d.Sensors = []controller.SensorStatus{{ID: first, Status: 8}}
	testkit.Must(t, w.sim.Restore(d))
	text, again := snapshotted(t, w.sim.Snapshot())
	if !strings.Contains(text, one) || !slices.Equal(again.Sensors, d.Sensors) {
		t.Errorf("the state is %s, read as %+v, want %s in it", text, again.Sensors, one)
	}
	if left := w.sim.Save().Sensors; left != nil {
		t.Errorf("a crash leaves %+v of the sensors, which only memory holds", left)
	}
	reads := w.table().Readings()
	if reads[first].States != 8 || reads[second].States != 0 {
		t.Errorf("restored, the sensors read %+v, want the first alone past its threshold", reads)
	}
	for name, bad := range map[string][]controller.SensorStatus{
		"a sensor there is not":         {{ID: ipmi.SensorID{Number: 9}, Status: 8}},
		"one without thresholds":        {{ID: plain, Status: 8}},
		"one past none":                 {{ID: first}},
		"one past what is not compared": {{ID: first, Status: 0x18}},
		"one twice":                     {{ID: first, Status: 8}, {ID: second, Status: 8}, {ID: first, Status: 8}},
	} {
		d.Sensors = bad
		wantDurable(t, w.sim.Restore(d), "%s", name)
	}
	d.Sensors = []controller.SensorStatus{{ID: first, Status: 8}}
	wantDurable(t, with().sim.Restore(d), "a sensor of a controller without any")
	for _, bad := range []string{`"ipmiSensors":[{"lun":1,"number":7}]`, `"ipmiSensors":[{"lun":1,"number":263,"status":8}]`,
		`"ipmiSensors":[{"lun":257,"number":7,"status":8}]`, `"ipmiSensors":[{"lun":1,"number":7,"status":264}]`,
		`"ipmiSensors":[{"lun":1,"number":7,"status":8,"more":0}]`, `"ipmiSensors":null`} {
		if _, err := controller.ReadDurable(jsonwalk.New([]byte(strings.Replace(text, one, bad, 1))), 0, 0, 0); err == nil {
			t.Errorf("%s is read", bad)
		}
	}
}

// What is set for now lasts until the system or the controller is reset, when what is set to be kept comes into force.
func TestIPMIChannel(t *testing.T) {
	now, later := ipmitable.ChannelAccess{Mode: 0, Limit: 2}, ipmitable.ChannelAccess{Mode: 0x32, Limit: 1}
	set := func(t *testing.T) *wrig {
		w := ipmiRig(t)
		if active, kept := w.table().Channel(); active != channelA || kept != channelA {
			t.Errorf("as stated the channel is %+v and %+v", active, kept)
		}
		testkit.Must(t, w.table().SetChannel(func(_, kept *ipmitable.ChannelAccess) bool { *kept = later; return true }))
		if active, _ := w.table().Channel(); active != channelA {
			t.Errorf("what is to be kept is in force as %+v", active)
		}
		testkit.Must(t, w.table().SetChannel(func(active, _ *ipmitable.ChannelAccess) bool { *active = now; return false }))
		return w
	}
	wants := func(t *testing.T, what string, w *wrig, active, kept ipmitable.ChannelAccess) {
		t.Helper()
		if a, k := w.table().Channel(); a != active || k != kept {
			t.Errorf("%s: %+v and %+v, want %+v and %+v", what, a, k, active, kept)
		}
	}
	moved := func(w *wrig, part, region, text string) {
		w.m.Publish(machine.Command{From: machine.Source{Kind: machine.Operator}, Act: machine.Power{Computer: part}},
			machine.Change{Key: statekey.Region(part, region), Value: ok(text)})
	}
	t.Run("a reset of a system, or its power going", func(t *testing.T) {
		w := set(t)
		for i, system := range []string{"host", "host2", "host"} {
			testkit.Must(t, w.table().SetChannel(func(active, _ *ipmitable.ChannelAccess) bool { *active = now; return false }))
			wants(t, "before one of "+system, w, now, later)
			moved(w, system, statekey.Resets, strconv.Itoa(i+1))
			w.m.Forget(w.m.View().Seq())
			wants(t, "after one of "+system, w, later, later)
		}
	})
	t.Run("what is no reset of a system", func(t *testing.T) {
		w := set(t)
		moved(w, "switch", statekey.Resets, "1")
		moved(w, "host", statekey.PowerRegion, statekey.PowerOn)
		moved(w, "host", statekey.BootProgress, statekey.BootNone)
		moved(w, "host", statekey.BootProgressSince, "2026-01-01T00:00:00Z")
		w.m.Forget(w.m.View().Seq())
		wants(t, "after it", w, now, later)
	})
	t.Run("one before it was set", func(t *testing.T) {
		w := ipmiRig(t)
		moved(w, "host", statekey.Resets, "1")
		testkit.Must(t, w.table().SetChannel(func(active, _ *ipmitable.ChannelAccess) bool { *active = now; return false }))
		wants(t, "set after it", w, now, channelA)
	})
	t.Run("what is set to be kept as it was stated is kept all the same", func(t *testing.T) {
		w := ipmiRig(t)
		testkit.Must(t, w.table().SetChannel(func(active, _ *ipmitable.ChannelAccess) bool { *active = now; return false }))
		if w.sim.Save().Channel != nil {
			t.Error("it saves a channel that was set for now alone")
		}
		testkit.Must(t, w.table().SetChannel(func(_, _ *ipmitable.ChannelAccess) bool { return true }))
		if got := w.sim.Save().Channel; got == nil || *got != channelA {
			t.Errorf("it saves the channel %+v, want %+v", got, channelA)
		}
	})
	t.Run("a reset of the controller", func(t *testing.T) {
		w := set(t)
		w.sim.Reset()
		w.after(bootPause)
		wants(t, "after it", w, later, later)
		testkit.Must(t, w.table().SetChannel(func(active, _ *ipmitable.ChannelAccess) bool { *active = now; return false }))
		wants(t, "set after it", w, now, later)
	})
	t.Run("a restore", func(t *testing.T) {
		w := set(t)
		_, read := snapshotted(t, w.sim.Save())
		next := ipmiRig(t)
		testkit.Must(t, next.sim.Restore(read))
		wants(t, "of a snapshot", next, later, later)
		testkit.Must(t, w.sim.Restore(ipmiRig(t).sim.Save()))
		wants(t, "of one where nothing was set", w, channelA, channelA)
		if w.sim.Save().Channel != nil {
			t.Error("it saves a channel again")
		}
	})
	t.Run("a factory default", func(t *testing.T) {
		w := set(t)
		w.sim.FactoryDefault()
		w.after(bootPause)
		wants(t, "after it", w, channelA, channelA)
		if w.sim.Save().Channel != nil {
			t.Error("it saves a channel")
		}
	})
}

// An account written on both surfaces at once is whole after each write: it has one password, which both take.
func TestIPMIWritesConcurrent(t *testing.T) {
	const turns = 100
	w := ipmiRig(t)
	at := w.enrolled("busy", "pw-busy-0", "Operator")
	redfish := `{"Password":"pw-busy-redfish"}`
	patch := &controller.Request{Method: "PATCH", Path: at, Header: []wire.Header{basicFor(admin)}, Body: []byte(redfish),
		Write: handed(t, redfish)}
	tb := w.table()
	var wg sync.WaitGroup
	wrote := func(err error) {
		if err != nil {
			t.Error(err)
		}
	}
	for _, act := range []func(){
		func() { w.sim.Do(t.Context(), patch) },
		func() {
			if err := tb.SetPassword(freeID, "pw-busy-ipmi", false); err != nil && !errors.Is(err, ipmitable.ErrSamePassword) {
				t.Error(err)
			}
		},
		func() { wrote(errors.Join(tb.Enable(freeID, false), tb.Enable(freeID, true))) },
		func() { wrote(tb.SetAccess(freeID, nil, ipmi.PrivilegeUser)) },
		func() {
			wrote(tb.SetChannel(func(active, kept *ipmitable.ChannelAccess) bool {
				*active, *kept = channelA, channelA
				return true
			}))
		},
		func() { w.sim.IPMI().Standing(w.user("busy")) },
		func() { tb.Users(); tb.Channel(); w.sim.Save() },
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
	right := 0
	for _, password := range []string{"pw-busy-redfish", "pw-busy-ipmi"} {
		if tb.TestPassword(freeID, password, false) == nil {
			w.wantKey("after the writes", "busy", password)
			w.wantLogsIn("after the writes", "busy", password)
			right++
		}
	}
	if right != 1 {
		t.Errorf("the account has %d of the two passwords", right)
	}
	w.wantAccount("after the writes", "busy", "ReadOnly", true)
}
