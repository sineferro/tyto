// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/tyto/controller"
	proto "github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/testing/ipmiclient"
	"github.com/sineferro/tyto/testing/machines"
	"github.com/sineferro/tyto/testing/testkit"
)

// The user and channel commands.
const (
	setChannelAccess = 0x40
	getChannelAccess = 0x41
	setUserAccess    = 0x43
	getUserAccess    = 0x44
	setUserName      = 0x45
	getUserName      = 0x46
	setUserPassword  = 0x47
)

// as is a session of the account at a level.
func (l *lan) as(a controller.Account, level proto.Privilege) *ipmiclient.Session {
	l.t.Helper()
	s := l.in(a)
	if got, err := s.SetPrivilege(l.ctx, level); err != nil || got != level {
		l.t.Fatalf("level %d of %s: %d, %v", level, a.UserName, got, err)
	}
	return s
}

// runs is what a command of the session answers, which must be answered with the completion code.
func (l *lan) runs(what string, s *ipmiclient.Session, code, command uint8, data ...byte) []byte {
	l.t.Helper()
	m, err := s.Command(l.ctx, proto.NetFnApp, command, data...)
	var got ipmiclient.CompletionError
	if err != nil && !errors.As(err, &got) || uint8(got) != code {
		l.t.Errorf("%s: %v, want the completion code %02x", what, err, code)
	}
	return m.Data
}

// setting is a request that sets the password of a user, in the size of 20 bytes.
func setting(id uint8, password string) []byte {
	return append([]byte{0x80 | id, 2}, append([]byte(password), make([]byte, 20-len(password))...)...)
}

// An account made over Redfish is a user of IPMI, and what either surface sets of it the other has.
func TestIPMIUserTable(t *testing.T) {
	t.Parallel()
	log := &guardedBuffer{}
	cfg := levelsAccounts(t, "L1", "L2")
	cfg.Log = log
	r := modelServed(t, cfg)
	made := controller.Account{UserName: "made", Password: "made-pw-0123", RoleID: "Operator"}
	r.enrolled(t, made)
	l := lanOf(t, r)
	l.works("made over Redfish", l.in(made))
	admin := l.as(replayAccount, proto.PrivilegeAdministrator)

	after := named(made, "after-pw-0123")
	l.runs("a password set", admin, 0, setUserPassword, setting(3, after.Password)...)
	if a, b := r.redfish(t, after), r.redfish(t, made); a != 200 || b != 401 {
		t.Errorf("Redfish answers the password set %d and the one before %d, want 200 and 401", a, b)
	}
	l.works("the password set", l.in(after))
	l.wantRefused("the password before", made, proto.ErrIntegrity, rakp(proto.PayloadRAKP4, proto.StatusInvalidCheckValue))
	l.runs("the same password", admin, 0, setUserPassword, setting(3, after.Password)...)
	l.runs("a password of 21 bytes", admin, 0xcc, setUserPassword, append(setting(3, after.Password), 'x')...)
	wrong := setting(3, "wrong-pw-0123")
	wrong[1] = 3
	l.runs("a wrong password tested", admin, 0x80, setUserPassword, wrong...)

	for id := range uint8(19) {
		name, access, code := make([]byte, 16), []byte{17, 0x82, 2, 0x0f}, uint8(0)
		switch id {
		case 0, 18:
			name, access, code = nil, nil, 0xc9
		case 2:
			copy(name, replayAccount.UserName)
			access = []byte{17, 0x42, 2, 0x14}
		case 3:
			copy(name, made.UserName)
			access = []byte{17, 0x42, 2, 0x13}
		}
		if got := l.runs(fmt.Sprintf("the name of %d", id), admin, code, getUserName, id); !bytes.Equal(got, name) {
			t.Errorf("the name of %d is %q, want %q", id, got, name)
		}
		if got := l.runs(fmt.Sprintf("the access of %d", id), admin, code, getUserAccess, 1, id); !bytes.Equal(got, access) {
			t.Errorf("the access of %d is %x, want %x", id, got, access)
		}
	}

	// An account made over IPMI is one of Redfish's, over a level move and a restore.
	ours := controller.Account{UserName: "ours", Password: "ours-pw-0123"}
	l.runs("a name", admin, 0, setUserName, append([]byte{9}, append([]byte(ours.UserName), make([]byte, 12)...)...)...)
	l.runs("its password", admin, 0, setUserPassword, setting(9, ours.Password)...)
	l.runs("its level", admin, 0, setUserAccess, 0x91, 9, 3)
	if got := r.redfish(t, ours); got != 401 {
		t.Errorf("Redfish answers an account not enabled %d, want 401", got)
	}
	l.runs("enabled", admin, 0, setUserPassword, 9, 1)
	snap := snapshotOf(t, r.n)
	adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
	if got := l.userID(l.in(ours)); got != 9 || r.redfish(t, ours) != 200 {
		t.Errorf("at another level the account made over IPMI has the user id %d, want 9, and Redfish to let it in", got)
	}
	adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snap)
	if got := r.redfish(t, ours); got != 200 {
		t.Errorf("restored, Redfish answers the account made over IPMI %d, want 200", got)
	}

	status := nodetest.AdminRead(t, r.n, "/admin/v1/status")
	for what, s := range map[string]string{"the snapshot": snap, "the status": status, "the log": log.String(),
		"the requests": nodetest.AdminRead(t, r.n, "/admin/v1/requests")} {
		for _, password := range []string{made.Password, after.Password, ours.Password, "wrong-pw-0123"} {
			if strings.Contains(s, password) {
				t.Errorf("%s holds a password", what)
			}
		}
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
		l.runs("a password tested by a user", l.as(replayAccount, proto.PrivilegeUser), code, setUserPassword, test...)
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
			r.enrolled(t, second)
			l := lanOf(t, r)
			s := l.as(second, proto.PrivilegeAdministrator)
			l.runs(c.what, s, 0, c.command, c.data...)
			if c.ends {
				l.ended("afterwards", s)
			} else if got, err := s.SetPrivilege(l.ctx, 0); err != nil || got != c.level {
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
	r.enrolled(t, second)
	idle, admin := lanOf(t, r), lanOf(t, r)
	s := idle.as(second, proto.PrivilegeAdministrator)
	by := admin.as(replayAccount, proto.PrivilegeAdministrator)
	admin.runs("lowered", by, 0, setUserAccess, 0x01, 3, 3)
	admin.runs("put back", by, 0, setUserAccess, 0x01, 3, 4)
	if got, err := s.SetPrivilege(idle.ctx, 0); err != nil || got != proto.PrivilegeOperator {
		t.Errorf("the session is at level %d, %v, want %d", got, err, proto.PrivilegeOperator)
	}
}

func TestIPMIChannelAccess(t *testing.T) {
	t.Parallel()
	const always = 0x22
	// The channel off for now, and the limit of an operator from the next reset on.
	disabled, limited := []byte{1, 0x80, 0}, []byte{1, 0, 0x43}
	silent := func(t *testing.T, what string, l *lan) {
		t.Helper()
		if _, err := l.login(replayAccount); !errors.Is(err, ipmiclient.ErrSilent) {
			t.Errorf("%s: a login: %v, want no answer", what, err)
		}
	}
	shows := func(t *testing.T, what string, l *lan, limit byte) {
		t.Helper()
		if got := l.runs(what, l.in(replayAccount), 0, getChannelAccess, 1, 0x80); !bytes.Equal(got, []byte{always, limit}) {
			t.Errorf("%s: the channel's access is %x, want %02x%02x", what, got, always, limit)
		}
	}
	t.Run("disabled it takes no login, and an open session enables it", func(t *testing.T) {
		t.Parallel()
		r := surfaceAccounts(t)
		l := lanOf(t, r)
		shows(t, "as stated", l, 4)
		s := l.as(replayAccount, proto.PrivilegeAdministrator)
		l.runs("disabled", s, 0, setChannelAccess, disabled...)
		silent(t, "disabled", l)
		l.works("the session that is open", s)
		if got := r.redfish(t, replayAccount); got != 200 {
			t.Errorf("Redfish answers %d", got)
		}
		l.runs("enabled", s, 0, setChannelAccess, 1, 0x80|always, 0)
		l.works("enabled", l.in(replayAccount))
	})
	minute := func(t *testing.T, r *replay) { t.Helper(); testkit.Must(t, r.n.clk.Advance(time.Minute)) }
	resets := func(kind string) func(t *testing.T, r *replay) {
		return func(t *testing.T, r *replay) {
			t.Helper()
			got := r.fetch(t, "POST", "/redfish/v1/Systems/1/Actions/ComputerSystem.Reset", `{"ResetType":"`+kind+`"}`)
			if got.Status/100 != 2 {
				t.Fatalf("the reset = %d", got.Status)
			}
		}
	}
	acts := func(from machine.Source, act machine.Act) func(t *testing.T, r *replay) {
		return func(t *testing.T, r *replay) {
			t.Helper()
			if got := r.n.model.m.Do(machine.Command{From: from, Act: act}); got.Outcome != machine.Applied {
				t.Fatalf("the act is %+v", got)
			}
		}
	}
	bmc, by := machine.Source{Kind: machine.Controller, ID: "bmc"}, machine.Source{Kind: machine.Operator}
	for what, c := range map[string]struct {
		reset func(t *testing.T, r *replay)
		late  bool // it comes some time after it was asked for
	}{
		"a restart that the OS takes time over":  {resets("ForceRestart"), true},
		"a power cycle over Redfish":             {resets("PowerCycle"), false},
		"the power off, after its delay":         {resets("ForceOff"), true},
		"a reset by the operator":                {acts(by, machine.Reset{Target: "host", Class: machine.HostReset}), false},
		"a shutdown that the OS takes time over": {acts(bmc, machine.Power{Computer: "host", Op: machine.Shutdown}), true},
		"a reset of the controller": {func(t *testing.T, r *replay) {
			adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`)
			testkit.Must(t, r.n.clk.Advance(time.Second*time.Duration(r.n.model.bootTime("bmc")/time.Second+1)))
		}, false},
		"a restore": {func(t *testing.T, r *replay) {
			adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snapshotOf(t, r.n))
		}, false},
	} {
		t.Run(what+" has in force what is kept", func(t *testing.T) {
			t.Parallel()
			r := surfaceAccounts(t)
			l := lanOf(t, r)
			s := l.as(replayAccount, proto.PrivilegeAdministrator)
			l.runs("disabled", s, 0, setChannelAccess, disabled...)
			l.runs("a limit kept", s, 0, setChannelAccess, limited...)
			silent(t, "before it", l)
			c.reset(t, r)
			if c.late {
				silent(t, "until it comes", l)
				minute(t, r)
			}
			shows(t, "after it", l, 3)
		})
	}
	t.Run("the host on again, and its POST, leave in force what was set while it was off", func(t *testing.T) {
		t.Parallel()
		r := surfaceAccounts(t)
		l := lanOf(t, r)
		resets("ForceOff")(t, r)
		minute(t, r)
		l.runs("disabled", l.as(replayAccount, proto.PrivilegeAdministrator), 0, setChannelAccess, disabled...)
		resets("On")(t, r)
		minute(t, r)
		silent(t, "once it is on", l)
	})
	t.Run("a move has in force what is kept, through a level without IPMI too", func(t *testing.T) {
		t.Parallel()
		r := modelServed(t, levelsAccounts(t, "L1"))
		l := lanOf(t, r)
		if snap := snapshotOf(t, r.n); strings.Contains(snap, "ipmiChannel") {
			t.Error("nothing set, the snapshot holds a channel")
		}
		l.runs("a limit kept", l.as(replayAccount, proto.PrivilegeAdministrator), 0, setChannelAccess, limited...)
		adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
		adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snapshotOf(t, r.n))
		adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b1"}`)
		if !strings.Contains(snapshotOf(t, r.n), `"ipmiChannel":{"mode":34,"limit":3}`) {
			t.Error("the snapshot does not hold the channel")
		}
		adminWant(t, r.n, 204, "POST", "/admin/v1/controller/factory-default", `{"controller":"bmc"}`)
		if strings.Contains(snapshotOf(t, r.n), "ipmiChannel") {
			t.Error("a factory default leaves the channel as it was set")
		}
	})
	t.Run("a platform's limit and a family's logins are its first access", func(t *testing.T) {
		t.Parallel()
		r := modelServed(t, levelRig(t, "counted"))
		active, kept := r.n.current().IPMITable(t.Context(), nil).Channel()
		if want := (proto.ChannelAccess{Mode: 0x32, Limit: proto.PrivilegeOperator}); active != want || kept != want {
			t.Errorf("the channel is %+v and %+v, want %+v", active, kept, want)
		}
	})
}

// The sessions of an account change it on both surfaces at once, its own among what they change. Each request is answered, or
// not at all by a session that has ended, and the account has the password of one of them in the end.
func TestIPMISurfacesAtOnce(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "surface"))
	first := controller.Account{UserName: "busy", Password: "pw-busy-0123", RoleID: "Administrator"}
	r.enrolled(t, first)
	over := map[string]string{"IPMI": "pw-ipmi-0123", "Redfish": "pw-redfish-01"}
	var wg sync.WaitGroup
	ls := [2]*lan{lanOf(t, r), lanOf(t, r)}
	ss := [2]*ipmiclient.Session{ls[0].as(first, proto.PrivilegeAdministrator), ls[1].as(first, proto.PrivilegeAdministrator)}
	for i, l := range ls {
		wg.Go(func() {
			for range 20 {
				_, err := ss[i].Command(l.ctx, proto.NetFnApp, setUserPassword, setting(3, over["IPMI"])...)
				if err != nil && !errors.Is(err, ipmiclient.ErrSilent) {
					t.Errorf("a password set over IPMI: %v", err)
				}
			}
		})
	}
	for range 20 {
		if got := r.fetch(t, "PATCH", accountsPath+"/2", `{"Password":"`+over["Redfish"]+`"}`).Status; got/100 != 2 {
			t.Errorf("a password set over Redfish = %d", got)
		}
	}
	wg.Wait()
	right := 0
	for _, password := range over {
		if r.redfish(t, named(first, password)) == 200 {
			lanOf(t, r).in(named(first, password))
			right++
		}
	}
	if right != 1 {
		t.Errorf("the account has %d of the two passwords", right)
	}
}
