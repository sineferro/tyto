// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"errors"
	"fmt"
	"maps"
	"sync"
	"testing"
	"time"

	proto "github.com/sineferro/libhootl/ipmi"
	"github.com/sineferro/libhootl/net/rmcp"
	"github.com/sineferro/libhootl/net/rmcp/rmcptest"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/view/ipmi"
)

// Accounts of each role, beside the one a replay logs in as, which is an administrator.
var (
	ipmiReader  = controller.Account{UserName: "reader", Password: "reader-pw-0123", RoleID: "ReadOnly"}
	ipmiAuditor = controller.Account{UserName: "auditor", Password: "auditor-pw-0123", RoleID: "Auditor"}
	ipmiBare    = controller.Account{UserName: "bare", RoleID: "Administrator"}
)

// probes is the function of the commands that every node the tests make serves too: the number of each is the level it needs.
const probes = 0x30

func init() {
	hs := map[proto.Command]ipmi.Handler{}
	for level := proto.PrivilegeCallback; level <= proto.PrivilegeOEM; level++ {
		hs[proto.Command{NetFn: probes, Number: uint8(level)}] = ipmi.Handler{Level: level,
			Run: func(ipmi.Request) (uint8, []byte) { return 0, nil }}
	}
	handleIPMI(hs)
}

// edited is cfg with the IPMI of the family that the test roost's plain machines are of as edit leaves it.
func edited(cfg rig, edit func(p *profile.IPMI)) rig {
	if edit != nil {
		p := cfg.Profiles.Defaults["plain"]
		edit(&p.IPMI)
		cfg.Profiles.Defaults = maps.Clone(cfg.Profiles.Defaults)
		cfg.Profiles.Defaults["plain"] = p
	}
	return cfg
}

// surfaceEdited is surfaceAccounts of a family that edit has changed.
func surfaceEdited(t *testing.T, edit func(p *profile.IPMI), more ...controller.Account) *replay {
	t.Helper()
	cfg := edited(levelRig(t, "surface"), edit)
	cfg.Accounts = append(cfg.Accounts, more...)
	return modelServed(t, cfg)
}

func TestIPMIAccounts(t *testing.T) {
	stranger := controller.Account{UserName: "stranger", Password: "stranger-pw-01"}
	t.Run("T-IPMI-002", func(t *testing.T) {
		integrity := rakpRefused(rmcp.PayloadRAKP4, rmcp.StatusInvalidCheckValue)
		for _, c := range []struct {
			name                   string
			stated                 bool // by a machine whose family states it, and not by edit
			edit                   func(p *profile.IPMI)
			unknown, unknown3      error
			wrong, locked, locked3 error
			locks                  bool
		}{
			{name: "default", unknown: rakpRefused(rmcp.PayloadRAKP2, rmcp.StatusUnauthorizedName), wrong: integrity,
				locked: rakpRefused(rmcp.PayloadRAKP2, rmcp.StatusUnauthorizedName)},
			{name: "where failures count", edit: func(p *profile.IPMI) { p.Lockout.V = true },
				unknown: rakpRefused(rmcp.PayloadRAKP2, rmcp.StatusUnauthorizedName), wrong: integrity,
				locked: rakpRefused(rmcp.PayloadRAKP2, rmcp.StatusUnauthorizedName), locks: true},
			{name: "hiding unknown users", edit: func(p *profile.IPMI) { p.HideUsers.V, p.Lockout.V = true, true },
				unknown: rmcp.ErrIntegrity, unknown3: integrity, wrong: integrity,
				locked: rmcp.ErrIntegrity, locked3: integrity, locks: true},
			{name: "with statuses of its own", edit: func(p *profile.IPMI) {
				p.Statuses.UnknownUser = manual[uint8](0x0e)
				p.Statuses.Integrity = manual[uint8](0x10)
				p.Statuses.Disabled = manual[uint8](0x02)
			}, unknown: rakpRefused(rmcp.PayloadRAKP2, 0x0e), wrong: rakpRefused(rmcp.PayloadRAKP4, 0x10),
				locked: rakpRefused(rmcp.PayloadRAKP2, 0x02)},
			{name: "of a roost that hides unknown users and counts failures", stated: true, unknown: rmcp.ErrIntegrity,
				unknown3: rakpRefused(rmcp.PayloadRAKP4, 0x10), wrong: rakpRefused(rmcp.PayloadRAKP4, 0x10),
				locked: rmcp.ErrIntegrity, locked3: rakpRefused(rmcp.PayloadRAKP4, 0x10), locks: true},
		} {
			t.Run(c.name, func(t *testing.T) {
				r := surfaceEdited(t, c.edit, ipmiOperator)
				if c.stated {
					cfg := levelRig(t, "counted", append(nodetest.WithAccounts("counted"),
						machines.Replace("families/counted.yaml",
							"{value: split,", "{value: joined,"))...)
					cfg.Accounts = append(cfg.Accounts, ipmiOperator)
					r = modelServed(t, cfg)
				}
				l := lanOf(t, r)
				l.WantRefused("an unknown user", stranger, c.unknown, c.unknown3)
				wrong := withPassword(ipmiOperator, "not-the-password")
				for range 3 {
					l.WantRefused("a wrong password", wrong, rmcp.ErrIntegrity, c.wrong)
				}
				if c.locks {
					l.WantRefused("the right password of a locked account", ipmiOperator, c.locked, c.locked3)
					if got := r.ReadsAs(t, ipmiOperator); got != 401 {
						t.Errorf("Redfish answers a locked account %d, want 401", got)
					}
					testkit.Must(t, r.n.clk.Advance(30*time.Second))
				}
				r.ReadsAs(t, wrong)
				r.ReadsAs(t, wrong)
				l.In(ipmiOperator) // which clears the failures where logins count, and else leaves them
				r.ReadsAs(t, wrong)
				if got, want := r.ReadsAs(t, ipmiOperator), map[bool]int{true: 200, false: 401}[c.locks]; got != want {
					t.Errorf("after a right login between failures over Redfish it answers %d, want %d", got, want)
				}
				for range 3 {
					r.ReadsAs(t, wrong)
				}
				l.WantRefused("an account that Redfish locked", ipmiOperator, c.locked, c.locked3)
			})
		}
	})
	t.Run("T-IPMI-003", func(t *testing.T) {
		const overridden = 0x3d // Get Session Info, which by default needs the level of a user
		all := []controller.Account{replayAccount, ipmiOperator, ipmiReader, ipmiAuditor}
		for _, c := range []struct {
			name   string
			edit   func(p *profile.IPMI)
			limit  string            // the channel's, as the set states it
			limits []proto.Privilege // of all, in order, zero for no access
			info   proto.Privilege   // what Get Session Info needs
		}{
			{"default", nil, "", []proto.Privilege{proto.PrivilegeAdministrator, proto.PrivilegeOperator, proto.PrivilegeUser, 0},
				proto.PrivilegeUser},
			{"stated", func(p *profile.IPMI) {
				p.Roles = map[string]profile.Value[profile.Level]{"Administrator": manual(profile.OEM),
					"Operator": manual(profile.Administrator), "ReadOnly": manual(profile.NoAccess),
					"Auditor": manual(profile.Callback)}
				netFn, command := uint8(0x06), uint8(overridden)
				p.CommandLevels = manual([]profile.CommandLevel{{NetFn: &netFn, Command: &command, Level: profile.Operator}})
			}, "oem", []proto.Privilege{proto.PrivilegeOEM, proto.PrivilegeAdministrator, 0, proto.PrivilegeCallback},
				proto.PrivilegeOperator},
			{"on a channel of a lower limit", nil, "operator",
				[]proto.Privilege{proto.PrivilegeOperator, proto.PrivilegeOperator, proto.PrivilegeUser, 0},
				proto.PrivilegeUser},
		} {
			var changes []machines.Change
			if c.limit != "" {
				changes = append(changes, machines.Replace("platforms/surface/controllers/bmc/L1.yaml", "ipmi: {}",
					"ipmi: {channel: {limit: "+c.limit+"}}"))
			}
			cfg := edited(levelRig(t, "surface", changes...), c.edit)
			cfg.Accounts = append(cfg.Accounts, all[1:]...)
			l := lanOf(t, modelServed(t, cfg))
			for i, a := range all {
				limit, what := c.limits[i], c.name+": "+a.RoleID
				if limit == 0 {
					l.WantRefused(what, a, rakpRefused(rmcp.PayloadRAKP2, rmcp.StatusUnauthorizedRole), nil)
					continue
				}
				s := l.In(a)
				for at := min(limit, proto.PrivilegeUser); at <= limit; at++ {
					if at > proto.PrivilegeUser {
						if got, err := s.SetPrivilege(l.Ctx, at); err != nil || got != at {
							t.Errorf("%s: Set Session Privilege Level to %d: %d, %v", what, at, got, err)
						}
					}
					for needs := proto.PrivilegeCallback; needs <= proto.PrivilegeOEM; needs++ {
						_, err := s.Command(l.Ctx, probes, uint8(needs))
						l.wantLevel(fmt.Sprintf("%s: a command of level %d at level %d", what, needs, at), err, at >= needs)
					}
					_, err := s.Command(l.Ctx, 0x06, overridden, 0)
					l.wantLevel(fmt.Sprintf("%s: Get Session Info at level %d", what, at), err, at >= c.info)
				}
				if limit == proto.PrivilegeCallback {
					_, err := s.SetPrivilege(l.Ctx, proto.PrivilegeUser)
					l.wantLevel(what+": a raise of its level, which needs the level of a user", err, false)
				}
				if limit < proto.PrivilegeOEM && limit >= proto.PrivilegeUser {
					if _, err := s.SetPrivilege(l.Ctx, limit+1); !errors.Is(err, rmcptest.CompletionError(0x81)) {
						t.Errorf("%s: a level above its limit: %v, want 81h", what, err)
					}
				}
			}
		}
		t.Run("the levels that a roost states", func(t *testing.T) {
			cfg := levelRig(t, "counted")
			cfg.Accounts = append(cfg.Accounts, ipmiOperator, ipmiReader, ipmiAuditor)
			l := lanOf(t, modelServed(t, cfg))
			l.WantRefused("a role of no access, hidden", ipmiReader, rmcp.ErrIntegrity, rakpRefused(rmcp.PayloadRAKP4, 0x10))
			for _, c := range []struct {
				of controller.Account
				at proto.Privilege
			}{{replayAccount, proto.PrivilegeUser}, {ipmiOperator, proto.PrivilegeOperator},
				{ipmiAuditor, proto.PrivilegeCallback}} {
				s := l.In(c.of)
				if c.at == proto.PrivilegeOperator {
					if _, err := s.SetPrivilege(l.Ctx, c.at); err != nil {
						t.Errorf("%s: the channel's level: %v", c.of.RoleID, err)
					}
					if _, err := s.SetPrivilege(l.Ctx, c.at+1); !errors.Is(err, rmcptest.CompletionError(0x81)) {
						t.Errorf("%s: a level above the channel's: %v, want 81h", c.of.RoleID, err)
					}
				}
				_, err := s.Command(l.Ctx, 0x06, 0x3d, 0)
				if may := c.at >= proto.PrivilegeOperator; may && err != nil ||
					!may && !errors.Is(err, rmcptest.CompletionError(0xd6)) {
					t.Errorf("%s: a command the family puts at operator, at level %d: %v", c.of.RoleID, c.at, err)
				}
			}
		})
	})
	t.Run("an account without a password opens no session, with none or any", func(t *testing.T) {
		r := surfaceEdited(t, func(p *profile.IPMI) { p.Statuses.Disabled = manual[uint8](0x02) }, ipmiBare)
		l := lanOf(t, r)
		for _, password := range []string{"", "anything"} {
			l.WantRefused("a bare account", withPassword(ipmiBare, password),
				rakpRefused(rmcp.PayloadRAKP2, rmcp.StatusUnauthorizedName), nil)
		}
		for range 3 {
			r.ReadsAs(t, withPassword(ipmiBare, "anything"))
		}
		l.WantRefused("a bare account that is locked", ipmiBare, rakpRefused(rmcp.PayloadRAKP2, rmcp.StatusUnauthorizedName), nil)
	})
	t.Run("a login counts for the account it was looked up as, whoever else logs in meanwhile", func(t *testing.T) {
		for _, others := range []bool{false, true} {
			r := surfaceEdited(t, func(p *profile.IPMI) { p.Lockout.V = true }, ipmiOperator)
			a := ipmiAccounts{r.n}
			thrice := func(login func(bool) bool) {
				if others {
					a.User(replayAccount.UserName)
				}
				for range 3 {
					login(false)
				}
			}
			before, _ := a.User(ipmiOperator.UserName)
			now := withPassword(ipmiOperator, "now-pw-0123")
			if got := r.Fetch(t, "PATCH", accountsPath+"/2", `{"Password":"`+now.Password+`"}`); got.Status/100 != 2 {
				t.Fatalf("a password change = %d", got.Status)
			}
			after, _ := a.User(ipmiOperator.UserName)
			thrice(before.Login)
			if got := r.ReadsAs(t, now); got != 200 {
				t.Errorf("another lookup %v: failures with the password before leave Redfish answering %d", others, got)
			}
			thrice(after.Login)
			if got := r.ReadsAs(t, now); got != 401 {
				t.Errorf("another lookup %v: failures with the password leave Redfish answering %d, want 401", others, got)
			}
		}
	})
	t.Run("the right password opens no session once the account is locked, changed or gone under the login", func(t *testing.T) {
		made := controller.Account{UserName: "made", Password: "made-pw-0123", RoleID: "Operator"}
		for what, act := range map[string]func(t *testing.T, r *replay){
			"nothing": func(*testing.T, *replay) {},
			"locked": func(t *testing.T, r *replay) {
				for range 3 {
					r.ReadsAs(t, withPassword(made, "not-the-password"))
				}
			},
			"deleted": func(t *testing.T, r *replay) { r.Fetch(t, "DELETE", accountsPath+"/2", "") },
			"another password": func(t *testing.T, r *replay) {
				r.Fetch(t, "PATCH", accountsPath+"/2", `{"Password":"now-pw-0123"}`)
			},
		} {
			r := surfaceEdited(t, func(p *profile.IPMI) { p.Statuses.Disabled = manual[uint8](0x02) })
			r.Enrolled(t, made)
			l := lanOf(t, r)
			lookups, judging, done := 0, make(chan struct{}, 1), make(chan struct{})
			faulting(t, func(_ int, unit string) {
				if unit != "ipmi-lookup" {
					return
				}
				if lookups++; lookups == 2 { // the lookup that RAKP Message 3 is judged by
					judging <- struct{}{}
					<-done
				}
			})
			release := sync.OnceFunc(func() { close(done) })
			t.Cleanup(release)
			ended := make(chan error, 1)
			go func() {
				_, err := l.Login(made)
				ended <- err
			}()
			nodetest.Within(t, judging)
			act(t, r)
			release()
			err := nodetest.Within(t, ended)
			want := rakpRefused(rmcp.PayloadRAKP4, 0x02)
			if what == "nothing" && err != nil || what != "nothing" && !errors.Is(err, want) {
				t.Errorf("%s: the login ends %v, want %v unless nothing happened", what, err, want)
			}
		}
	})
	t.Run("a login that shows no password changes no lockout", func(t *testing.T) {
		r := surfaceEdited(t, func(p *profile.IPMI) {
			none := uint8(0)
			p.CipherSuites = manual([]profile.CipherSuite{{ID: &none}})
		}, ipmiOperator)
		l := lanOf(t, r)
		wrong := withPassword(ipmiOperator, "not-the-password")
		r.ReadsAs(t, wrong)
		r.ReadsAs(t, wrong)
		login := rmcptest.Login{Suite: cipherSuite(0), Role: 0x14, User: ipmiOperator.UserName}
		if _, err := l.C.Login(l.Ctx, login); err != nil {
			t.Fatalf("a login under suite 0: %v", err)
		}
		r.ReadsAs(t, wrong)
		if got := r.ReadsAs(t, ipmiOperator); got != 401 {
			t.Errorf("after two failures, a login under suite 0 and a third, Redfish answers %d, want 401", got)
		}
	})
}

// wantLevel checks that a command ran where it may, and was refused for its level where it may not.
func (l *lan) wantLevel(what string, err error, may bool) {
	l.T.Helper()
	if may && err != nil || !may && !errors.Is(err, rmcptest.CompletionError(0xd4)) {
		l.T.Errorf("%s: %v, want it to run %v", what, err, may)
	}
}
