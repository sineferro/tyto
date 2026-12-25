// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	proto "github.com/sineferro/roost/ipmi"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/internal/rmcp"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/operator"
	"github.com/sineferro/tyto/testing/ipmiclient"
)

// setting is a request that sets the password of a user, in the size of 20 bytes.
func setting(id uint8, password string) []byte {
	return append([]byte{0x80 | id, 2}, append([]byte(password), make([]byte, 20-len(password))...)...)
}

func TestIPMIUserTable(t *testing.T) {
	t.Parallel()
	t.Run("T-IPMI-004", func(t *testing.T) {
		t.Run("joined", joinedUsers)
		t.Run("split", usersSplit)
	})
}

// An account made over Redfish is a user of IPMI, and what either surface sets of it the other has.
func joinedUsers(t *testing.T) {
	t.Parallel()
	log := &guardedBuffer{}
	cfg := levelsAccounts(t, "L1", "L2")
	cfg.Log = log
	r := modelServed(t, cfg)
	made := controller.Account{UserName: "made", Password: "made-pw-0123", RoleID: "Operator"}
	r.Enrolled(t, made)
	l := lanOf(t, r)
	l.Works("made over Redfish", l.In(made))
	admin := l.As(replayAccount, proto.PrivilegeAdministrator)

	after := withPassword(made, "after-pw-0123")
	l.Runs("a password set", admin, 0, setUserPassword, setting(3, after.Password)...)
	if a, b := r.ReadsAs(t, after), r.ReadsAs(t, made); a != 200 || b != 401 {
		t.Errorf("Redfish answers the password set %d and the one before %d, want 200 and 401", a, b)
	}
	l.Works("the password set", l.In(after))
	l.WantRefused("the password before", made, rmcp.ErrIntegrity, rakpRefused(rmcp.PayloadRAKP4, rmcp.StatusInvalidCheckValue))
	l.Runs("the same password", admin, 0, setUserPassword, setting(3, after.Password)...)
	l.Runs("a password of 21 bytes", admin, 0xcc, setUserPassword, append(setting(3, after.Password), 'x')...)
	wrong := setting(3, "wrong-pw-0123")
	wrong[1] = 3
	l.Runs("a wrong password tested", admin, 0x80, setUserPassword, wrong...)

	l.walks(admin, 2, 2, map[uint8]tableUser{2: {replayAccount.UserName, 0x14}, 3: {made.UserName, 0x13}})

	// An account made over IPMI is one of Redfish's, over a level move and a restore.
	ours := controller.Account{UserName: "ours", Password: "ours-pw-0123"}
	l.Runs("a name", admin, 0, setUserName, nameRequest(9, ours.UserName)...)
	l.Runs("its password", admin, 0, setUserPassword, setting(9, ours.Password)...)
	l.Runs("its level", admin, 0, setUserAccess, 0x91, 9, 3)
	if got := r.ReadsAs(t, ours); got != 401 {
		t.Errorf("Redfish answers an account not enabled %d, want 401", got)
	}
	l.Runs("enabled", admin, 0, setUserPassword, 9, 1)
	snap := snapshotOf(t, r.n)
	adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
	if got := l.UserID(l.In(ours)); got != 9 || r.ReadsAs(t, ours) != 200 {
		t.Errorf("at another level the account made over IPMI has the user id %d, want 9, and Redfish to let it in", got)
	}
	adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snap)
	if got := r.ReadsAs(t, ours); got != 200 {
		t.Errorf("restored, Redfish answers the account made over IPMI %d, want 200", got)
	}

	wantUntold(t, r, log, snap, made.Password, after.Password, ours.Password, "wrong-pw-0123")
}

// wantUntold checks that the snapshot, the status, the log and the requests hold none of the passwords.
func wantUntold(t *testing.T, r *replay, log *guardedBuffer, snap string, passwords ...string) {
	t.Helper()
	for what, s := range map[string]string{"the snapshot": snap, "the status": nodetest.AdminRead(t, r.n, "/admin/v1/status"),
		"the log": log.String(), "the requests": nodetest.AdminRead(t, r.n, "/admin/v1/requests")} {
		for _, password := range passwords {
			if strings.Contains(s, password) {
				t.Errorf("%s holds a password", what)
			}
		}
	}
}

// tableUser is an enabled user as a walk of the table shows it: its name, and its access bits and level.
type tableUser struct {
	name   string
	access byte
}

// walks reads every user id there may be, and one past either end: each has the user given, or none, of so many enabled and
// so many whose names are fixed, the null user's among them.
func (l *lan) walks(s *ipmiclient.Session, enabled, fixed byte, users map[uint8]tableUser) {
	l.T.Helper()
	for id := range uint8(19) {
		name, access, code := make([]byte, 16), []byte{17, 0x80 | enabled, fixed, 0x0f}, uint8(0)
		if u, ok := users[id]; ok {
			copy(name, u.name)
			access[1], access[3] = 0x40|enabled, u.access
		}
		if id == 0 || id == 18 {
			name, access, code = nil, nil, 0xc9
		}
		if got := l.Runs(fmt.Sprintf("the name of %d", id), s, code, getUserName, id); !bytes.Equal(got, name) {
			l.T.Errorf("the name of %d is %q, want %q", id, got, name)
		}
		if got := l.Runs(fmt.Sprintf("the access of %d", id), s, code, getUserAccess, 1, id); !bytes.Equal(got, access) {
			l.T.Errorf("the access of %d is %x, want %x", id, got, access)
		}
	}
}

// Where IPMI's users are a table of their own it starts as the accounts do, and what either surface sets changes nothing of
// the other's, over a level move and a restore.
func usersSplit(t *testing.T) {
	t.Parallel()
	log := &guardedBuffer{}
	cfg := levelRig(t, "levels", append(levelsServing("L1", "L2"),
		machines.Replace("families/levels.yaml", "\ndefaults:\n", "\ndefaults:\n"+
			"  ipmi: {users: {value: split, from: manual}, lockout: {value: true, from: manual}}\n"))...)
	cfg.Log = log
	cfg.Accounts = append(cfg.Accounts, ipmiOperator)
	r := modelServed(t, cfg)
	l := lanOf(t, r)
	admin := l.As(replayAccount, proto.PrivilegeAdministrator)
	unknown := rakpRefused(rmcp.PayloadRAKP2, rmcp.StatusUnauthorizedName)
	wrong := rakpRefused(rmcp.PayloadRAKP4, rmcp.StatusInvalidCheckValue)
	both := func(what string, here *lan, redfish, ipmi controller.Account) {
		t.Helper()
		if a, b := r.ReadsAs(t, redfish), r.ReadsAs(t, ipmi); a != 200 || b != 401 {
			t.Errorf("%s: Redfish answers its password %d and IPMI's %d, want 200 and 401", what, a, b)
		}
		here.Works(what, here.In(ipmi))
	}

	made := controller.Account{UserName: "made", Password: "made-pw-0123", RoleID: "Operator"}
	r.Enrolled(t, made)
	l.WantRefused("made over Redfish", made, unknown, nil)
	ours := withPassword(made, "ours-pw-0123")
	l.enrols(admin, 4, ours)
	both("one name on both surfaces", l, made, ours)
	l.WantRefused("the Redfish password of the name", made, rmcp.ErrIntegrity, wrong)

	first := l.In(ipmiOperator)
	changed := withPassword(ipmiOperator, "changed-pw-012")
	if got := r.Fetch(t, "PATCH", accountsPath+"/2", `{"Password":"`+changed.Password+`"}`); got.Status/100 != 2 {
		t.Fatalf("a password change = %d", got.Status)
	}
	l.Works("the Redfish password changed", first)
	both("the Redfish password changed", l, changed, ipmiOperator)
	after := withPassword(ipmiOperator, "after-pw-0123")
	l.Runs("a password set", admin, 0, setUserPassword, setting(3, after.Password)...)
	l.Ended("the IPMI password changed", first)
	both("the IPMI password changed", l, changed, after)
	l.Runs("the same password", admin, 0, setUserPassword, setting(3, after.Password)...)
	l.Runs("a password of 21 bytes", admin, 0xcc, setUserPassword, append(setting(3, after.Password), 'x')...)
	l.Runs("another level of a configured user", admin, 0xd5, setUserAccess, 0x01, 3, 2)
	for range 3 {
		l.WantRefused("a wrong password", withPassword(after, "wrong-pw-0123"), rmcp.ErrIntegrity, wrong)
	}
	l.WantRefused("locked", after, unknown, nil)
	if got := r.ReadsAs(t, changed); got != 200 {
		t.Errorf("a user locked over IPMI is answered %d over Redfish, want 200", got)
	}
	advanced(t, r.n, 30*time.Second)
	l.walks(admin, 3, 3, map[uint8]tableUser{2: {replayAccount.UserName, 0x14}, 3: {ipmiOperator.UserName, 0x13},
		4: {ours.UserName, 0x13}})

	snap := snapshotOf(t, r.n)
	adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
	there := lanOf(t, r)
	both("at another level", there, made, ours)
	both("at another level", there, changed, after)
	if got := there.UserID(there.In(ours)); got != 4 {
		t.Errorf("at another level the user has the id %d, want 4", got)
	}
	if got := withoutIPMI(r.n); len(got) != 0 {
		t.Errorf("the status lists %q without a key", got)
	}
	adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snap)
	if got := withoutIPMI(r.n); !slices.Equal(got, []string{"IPMI user 3", "IPMI user 4"}) {
		t.Errorf("restored, the status lists %q without a key, want the two whose passwords were set", got)
	}
	there.WantRefused("restored", ours, unknown, nil)
	there.Runs("the password it had", there.As(replayAccount, proto.PrivilegeAdministrator), 0, setUserPassword,
		setting(4, ours.Password)...)
	both("restored, and its password set again", there, made, ours)
	wantUntold(t, r, log, snap, made.Password, ours.Password, changed.Password, after.Password, "wrong-pw-0123")

	if got := r.Fetch(t, "DELETE", accountsPath+"/3", ""); got.Status/100 != 2 {
		t.Fatalf("a delete = %d", got.Status)
	}
	there.In(ours)
}

// Where one bundle alone serves IPMI, and its image alone says that the users are split, the firmware takes the node there and
// back with every user, and the other bundle tells of none of them.
func TestIPMISplitThroughALevelWithout(t *testing.T) {
	t.Parallel()
	const l2 = "withoutDateTime: true}, from: manual}\n"
	const l1 = "    version: L1\n    profile:\n      errors:\n" +
		"        members: {ManagerCollection: {value: empty, from: manual}}\n"
	for _, c := range []struct{ serves, without, level, profile string }{
		{"b1", "b2", "L1", l1}, {"b2", "b1", "L2", l2}} {
		t.Run(c.serves, func(t *testing.T) {
			t.Parallel()
			r := modelServed(t, levelRig(t, "levels", append(levelsServing(c.level), machines.Replace("families/levels.yaml",
				c.profile, c.profile+"      ipmi: {users: {value: split, from: manual}}\n"))...))
			to := func(bundle string) {
				t.Helper()
				adminWant(t, r.n, 204, "POST", "/admin/v1/machine/firmware", fmt.Sprintf(
					`{"component":"bmc","firmware":"image","slot":"active","version":"IMG-ALPHA-STD-L%s.bin"}`, bundle[1:]))
				v := r.n.Validity()
				if len(v.Fixtures) != 1 || v.Fixtures[0].Level != "L"+bundle[1:] || len(v.Unvalidated) != 0 {
					t.Fatalf("serving %+v, unvalidated %+v; want the level of %s, and no row", v.Fixtures, v.Unvalidated, bundle)
				}
				split := slices.ContainsFunc(v.Source, func(s operator.Sourced) bool {
					return s.Name == "IPMI users" && s.Value == "split"
				})
				if split != (bundle == c.serves) {
					t.Errorf("at %s the status says that the users are split: %v", bundle, split)
				}
			}
			to(c.serves)
			ours := controller.Account{UserName: "ours", Password: "ours-pw-0123"}
			l := lanOf(t, r)
			l.enrols(l.As(replayAccount, proto.PrivilegeAdministrator), 5, ours)
			to(c.without)
			snap := snapshotOf(t, r.n)
			if !strings.Contains(snap, `"ipmi":{"user":5,"hadKey":true`) || strings.Contains(snap, ours.Password) {
				t.Error("where no IPMI is served the snapshot lacks the user, its id or its mark, or holds its password")
			}
			to(c.serves)
			l = lanOf(t, r)
			if got := l.UserID(l.In(ours)); got != 5 {
				t.Errorf("back where IPMI is served the user has the id %d, want 5", got)
			}
			if got := r.ReadsAs(t, ours); got != 401 {
				t.Errorf("Redfish answers a user of IPMI's own %d, want 401", got)
			}

			to(c.without)
			adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snap)
			if got := withoutIPMI(r.n); len(got) != 0 {
				t.Errorf("where no IPMI is served the status lists %q", got)
			}
			to(c.serves)
			if got := withoutIPMI(r.n); !slices.Equal(got, []string{"IPMI user 5"}) {
				t.Errorf("after a restore where no IPMI is served the status lists %q, want the user made", got)
			}
		})
	}
}

// A family states the level that a user command needs.
func TestIPMITableLevels(t *testing.T) {
	t.Parallel()
	test := append([]byte{2, 3}, append([]byte(replayAccount.Password), make([]byte, 16-len(replayAccount.Password))...)...)
	for code, changes := range map[uint8][]machines.Change{
		0xd4: nil,
		0x00: {machines.Replace("families/plain.yaml", "defaults:\n", "defaults:\n  ipmi:\n    commandLevels: "+
			"{value: [{netFn: 0x06, command: 0x47, level: user}], from: manual}\n")},
	} {
		l := lanOf(t, modelServed(t, levelRig(t, "surface", changes...)))
		l.Runs("a password tested by a user", l.As(replayAccount, proto.PrivilegeUser), code, setUserPassword, test...)
	}
}

// A session that changes the account it is of is answered, and is over where a session of it is to end.
func TestIPMIOwnAccount(t *testing.T) {
	t.Parallel()
	second := controller.Account{UserName: "second", Password: "second-pw-012", RoleID: "Administrator"}
	for _, c := range []struct {
		what    string
		command uint8
		data    []byte
		ends    bool
		level   proto.Privilege // of the session after it
	}{
		{"its password", setUserPassword, setting(3, "other-pw-0123"), true, 0},
		{"the password it has", setUserPassword, setting(3, second.Password), false, proto.PrivilegeAdministrator},
		{"disabled", setUserPassword, []byte{3, 0}, true, 0},
		{"its messaging off", setUserAccess, []byte{0x81, 3, 4}, true, 0},
		{"a lower level", setUserAccess, []byte{0x01, 3, 3}, false, proto.PrivilegeOperator},
		{"its name cleared", setUserName, append([]byte{3}, make([]byte, 16)...), true, 0},
	} {
		t.Run(c.what, func(t *testing.T) {
			t.Parallel()
			r := modelServed(t, levelRig(t, "surface"))
			r.Enrolled(t, second)
			l := lanOf(t, r)
			s := l.As(second, proto.PrivilegeAdministrator)
			l.Runs(c.what, s, 0, c.command, c.data...)
			if c.ends {
				l.Ended("afterwards", s)
			} else if got, err := s.SetPrivilege(l.Ctx, 0); err != nil || got != c.level {
				t.Errorf("afterwards the session is at level %d, %v, want %d", got, err, c.level)
			}
		})
	}
}

// A session keeps the level that its account was lowered to, though the account has its level back before the session asks again.
func TestIPMILevelPutBack(t *testing.T) {
	t.Parallel()
	second := controller.Account{UserName: "second", Password: "second-pw-012", RoleID: "Administrator"}
	r := modelServed(t, levelRig(t, "surface"))
	r.Enrolled(t, second)
	idle, admin := lanOf(t, r), lanOf(t, r)
	s := idle.As(second, proto.PrivilegeAdministrator)
	by := admin.As(replayAccount, proto.PrivilegeAdministrator)
	admin.Runs("lowered", by, 0, setUserAccess, 0x01, 3, 3)
	admin.Runs("put back", by, 0, setUserAccess, 0x01, 3, 4)
	if got, err := s.SetPrivilege(idle.Ctx, 0); err != nil || got != proto.PrivilegeOperator {
		t.Errorf("the session is at level %d, %v, want %d", got, err, proto.PrivilegeOperator)
	}
}

// The sessions of an account change it on both surfaces at once, its own among what they change. Each request is answered, or
// not at all by a session that has ended, and the account has the password of one of them in the end. Where the users are split
// each surface has its own.
func TestIPMISurfacesAtOnce(t *testing.T) {
	t.Parallel()
	t.Run("joined", func(t *testing.T) { t.Parallel(); surfacesAtOnce(t, false) })
	t.Run("split", func(t *testing.T) { t.Parallel(); surfacesAtOnce(t, true, splitUsers("plain")) })
}

func surfacesAtOnce(t *testing.T, split bool, changes ...machines.Change) {
	cfg := levelRig(t, "surface", changes...)
	first := controller.Account{UserName: "busy", Password: "pw-busy-0123", RoleID: "Administrator"}
	cfg.Accounts = append(cfg.Accounts, first)
	r := modelServed(t, cfg)
	over := map[string]string{"IPMI": "pw-ipmi-0123", "Redfish": "pw-redfish-01"}
	var wg sync.WaitGroup
	ls := [2]*lan{lanOf(t, r), lanOf(t, r)}
	ss := [2]*ipmiclient.Session{ls[0].As(first, proto.PrivilegeAdministrator), ls[1].As(first, proto.PrivilegeAdministrator)}
	for i, l := range ls {
		wg.Go(func() {
			for range 20 {
				_, err := ss[i].Command(l.Ctx, proto.NetFnApp, setUserPassword, setting(3, over["IPMI"])...)
				if err != nil && !errors.Is(err, ipmiclient.ErrSilent) {
					t.Errorf("a password set over IPMI: %v", err)
				}
			}
		})
	}
	for range 20 {
		if got := r.Fetch(t, "PATCH", accountsPath+"/2", `{"Password":"`+over["Redfish"]+`"}`).Status; got/100 != 2 {
			t.Errorf("a password set over Redfish = %d", got)
		}
	}
	wg.Wait()
	if split {
		if got := r.ReadsAs(t, withPassword(first, over["Redfish"])); got != 200 {
			t.Errorf("Redfish answers its own password %d, want 200", got)
		}
		lanOf(t, r).In(withPassword(first, over["IPMI"]))
		return
	}
	right := 0
	for _, password := range over {
		if r.ReadsAs(t, withPassword(first, password)) == 200 {
			lanOf(t, r).In(withPassword(first, password))
			right++
		}
	}
	if right != 1 {
		t.Errorf("the account has %d of the two passwords", right)
	}
}
