// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/controller"
	proto "github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/operator"
	"github.com/sineferro/tyto/platform"
	"github.com/sineferro/tyto/platform/profile"
	"github.com/sineferro/tyto/testing/ipmiclient"
	"github.com/sineferro/tyto/testing/machines"
	"github.com/sineferro/tyto/testing/testkit"
	"github.com/sineferro/tyto/view/ipmi"
)

const accountsPath = "/redfish/v1/AccountService/Accounts"

// Accounts of each role, beside the one a replay logs in as, which is an administrator.
var (
	ipmiOperator = controller.Account{UserName: "oper", Password: "oper-pw-0123", RoleID: "Operator"}
	ipmiReader   = controller.Account{UserName: "reader", Password: "reader-pw-0123", RoleID: "ReadOnly"}
	ipmiAuditor  = controller.Account{UserName: "auditor", Password: "auditor-pw-0123", RoleID: "Auditor"}
	ipmiBare     = controller.Account{UserName: "bare", RoleID: "Administrator"}
)

// lan is the engine of a served node's IPMI over the accounts its controller has now, and a console of it.
type lan struct {
	t   *testing.T
	ctx context.Context
	c   *ipmiclient.Client
	// looked, where set, runs as the engine has looked a user up, before it goes on.
	looked func()
}

// watched are the node's accounts, whose lookups the lan is told of.
type watched struct {
	ipmi.Accounts
	l *lan
}

func (w watched) User(name string) (ipmi.User, ipmi.Access) {
	u, access := w.Accounts.User(name)
	if w.l.looked != nil {
		w.l.looked()
	}
	return u, access
}

// probes is the function of the commands the tests register: the number of each is the level it needs.
const probes = 0x30

// lanOf is the IPMI of the node as it is now, the family's profile and the set as edit leaves them.
func lanOf(t *testing.T, r *replay, edit func(p *profile.IPMI, s *platform.IPMI)) *lan {
	t.Helper()
	p, s := r.n.res.Profile().Profile.IPMI, *r.n.model.ipmi()
	if edit != nil {
		edit(&p, &s)
	}
	cfg := ipmiConfig(p, s)
	cfg.Seed, cfg.Handlers = []byte("lan"), map[ipmi.Command]ipmi.Handler{}
	for level := proto.PrivilegeCallback; level <= proto.PrivilegeOEM; level++ {
		cfg.Handlers[ipmi.Command{NetFn: probes, Number: uint8(level)}] = ipmi.Handler{Level: level,
			Run: func(ipmi.Request) (uint8, []byte) { return 0, nil }}
	}
	l := &lan{t: t}
	e, err := ipmi.New(cfg, watched{ipmiAccountsOf(r.n.current(), p), l}, r.n.clk)
	testkit.Must(t, err)
	near, far := net.Pipe()
	go func() {
		b := make([]byte, 1<<11)
		for {
			n, err := far.Read(b)
			if err != nil {
				return
			}
			if out := e.Handle(netip.AddrPortFrom(netip.AddrFrom4([4]byte{192, 0, 2, 7}), 623), b[:n]); out != nil {
				_, _ = far.Write(out)
			}
		}
	}()
	c := ipmiclient.New(near, clock.NewDriven(time.Unix(0, 0)), []byte("console"))
	c.Fence = true
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	t.Cleanup(func() { cancel(); c.Close() })
	l.ctx, l.c = ctx, c
	return l
}

func cipherSuite(id uint8) proto.Suite {
	s, _ := proto.LookupSuite(id)
	return s
}

func (l *lan) login(a controller.Account) (*ipmiclient.Session, error) {
	return l.c.Login(l.ctx, ipmiclient.Login{Suite: cipherSuite(17), Role: 0x15, User: a.UserName, Password: a.Password})
}

// in is the login of the account, which must hold, at the level of a user or below.
func (l *lan) in(a controller.Account) *ipmiclient.Session {
	l.t.Helper()
	s, err := l.login(a)
	if err != nil {
		l.t.Fatalf("the login of %s: %v", a.UserName, err)
	}
	return s
}

// userID is the user id that Get Session Info gives of the session.
func (l *lan) userID(s *ipmiclient.Session) uint8 {
	l.t.Helper()
	m, err := s.Command(l.ctx, 0x06, 0x3d, 0)
	if err != nil || len(m.Data) < 4 {
		l.t.Fatalf("Get Session Info: %d bytes, %v", len(m.Data), err)
	}
	return m.Data[3]
}

// refused is how the setup of a session as the account ends where the console goes on to RAKP Message 3 though it could
// not verify Message 2.
func (l *lan) refused(a controller.Account) (rakp1, rakp3 error) {
	l.t.Helper()
	u, err := l.c.Setup(ipmiclient.Login{Suite: cipherSuite(17), Role: 0x14, User: a.UserName, Password: a.Password})
	testkit.Must(l.t, err)
	if _, err = u.Open(l.ctx); err != nil {
		l.t.Fatalf("Open Session: %v", err)
	}
	_, rakp1 = u.RAKP1(l.ctx)
	if errors.Is(rakp1, proto.ErrIntegrity) {
		_, rakp3 = u.RAKP3(l.ctx)
	}
	return rakp1, rakp3
}

func (l *lan) wantRefused(what string, a controller.Account, rakp1, rakp3 error) {
	l.t.Helper()
	if one, three := l.refused(a); !errors.Is(one, rakp1) || !errors.Is(three, rakp3) {
		l.t.Errorf("%s: RAKP 2 %v and RAKP 4 %v, want %v and %v", what, one, three, rakp1, rakp3)
	}
}

func named(a controller.Account, password string) controller.Account {
	a.Password = password
	return a
}

// redfish is the status of a read with the account's credentials.
func (r *replay) redfish(t *testing.T, a controller.Account) int {
	t.Helper()
	as := *r
	as.account = a
	return as.fetch(t, "GET", "/redfish/v1/Systems").Status
}

func surfaceAccounts(t *testing.T, more ...controller.Account) *replay {
	t.Helper()
	cfg := levelRig(t, "surface")
	cfg.Accounts = append(cfg.Accounts, more...)
	return modelServed(t, cfg)
}

func rakp(answer uint8, s proto.Status) error {
	return ipmiclient.StatusError{Answer: answer, Status: s}
}

func TestIPMIAccounts(t *testing.T) {
	t.Parallel()
	stranger := controller.Account{UserName: "stranger", Password: "stranger-pw-01"}
	t.Run("T-IPMI-002", func(t *testing.T) {
		integrity := rakp(proto.PayloadRAKP4, proto.StatusInvalidCheckValue)
		for _, c := range []struct {
			name                   string
			stated                 bool // by a machine whose family states it, and not by edit
			edit                   func(p *profile.IPMI, s *platform.IPMI)
			unknown, unknown3      error
			wrong, locked, locked3 error
			locks                  bool
		}{
			{name: "default", unknown: rakp(proto.PayloadRAKP2, proto.StatusUnauthorizedName), wrong: integrity,
				locked: rakp(proto.PayloadRAKP2, proto.StatusUnauthorizedName), locks: true},
			{name: "hiding unknown users", edit: func(p *profile.IPMI, _ *platform.IPMI) { p.HideUsers.V = true },
				unknown: proto.ErrIntegrity, unknown3: integrity, wrong: integrity,
				locked: proto.ErrIntegrity, locked3: integrity, locks: true},
			{name: "with statuses of its own", edit: func(p *profile.IPMI, _ *platform.IPMI) {
				p.Statuses.UnknownUser = manual[uint8](0x0e)
				p.Statuses.Integrity = manual[uint8](0x10)
				p.Statuses.Disabled = manual[uint8](0x02)
			}, unknown: rakp(proto.PayloadRAKP2, 0x0e), wrong: rakp(proto.PayloadRAKP4, 0x10),
				locked: rakp(proto.PayloadRAKP2, 0x02), locks: true},
			{name: "where failures do not count", edit: func(p *profile.IPMI, _ *platform.IPMI) { p.Lockout.V = false },
				unknown: rakp(proto.PayloadRAKP2, proto.StatusUnauthorizedName), wrong: integrity},
			{name: "of a roost that hides unknown users and counts no failure", stated: true, unknown: proto.ErrIntegrity,
				unknown3: rakp(proto.PayloadRAKP4, 0x10), wrong: rakp(proto.PayloadRAKP4, 0x10)},
		} {
			t.Run(c.name, func(t *testing.T) {
				r := surfaceAccounts(t, ipmiOperator)
				if c.stated {
					cfg := levelRig(t, "counted", withAccounts("counted")...)
					cfg.Accounts = append(cfg.Accounts, ipmiOperator)
					r = modelServed(t, cfg)
				}
				l := lanOf(t, r, c.edit)
				l.wantRefused("an unknown user", stranger, c.unknown, c.unknown3)
				wrong := named(ipmiOperator, "not-the-password")
				for range 3 {
					l.wantRefused("a wrong password", wrong, proto.ErrIntegrity, c.wrong)
				}
				if !c.locks {
					r.redfish(t, wrong)
					r.redfish(t, wrong)
					l.in(ipmiOperator) // which clears the two
					r.redfish(t, wrong)
					if got := r.redfish(t, ipmiOperator); got != 200 {
						t.Errorf("failures that do not count leave Redfish answering %d", got)
					}
					return
				}
				l.wantRefused("the right password of a locked account", ipmiOperator, c.locked, c.locked3)
				if got := r.redfish(t, ipmiOperator); got != 401 {
					t.Errorf("Redfish answers a locked account %d, want 401", got)
				}
				testkit.Must(t, r.n.clk.Advance(30*time.Second))
				l.in(ipmiOperator)
				if got := r.redfish(t, ipmiOperator); got != 200 {
					t.Errorf("Redfish answers an account whose lock has ended %d", got)
				}
				for range 3 {
					r.redfish(t, wrong)
				}
				l.wantRefused("an account that Redfish locked", ipmiOperator, c.locked, c.locked3)
			})
		}
	})
	t.Run("T-IPMI-003", func(t *testing.T) {
		const overridden = 0x3d // Get Session Info, which by default needs the level of a user
		r := surfaceAccounts(t, ipmiOperator, ipmiReader, ipmiAuditor)
		all := []controller.Account{replayAccount, ipmiOperator, ipmiReader, ipmiAuditor}
		for _, c := range []struct {
			name   string
			edit   func(p *profile.IPMI, s *platform.IPMI)
			limits []proto.Privilege // of all, in order, zero for no access
			info   proto.Privilege   // what Get Session Info needs
		}{
			{"default", nil, []proto.Privilege{proto.PrivilegeAdministrator, proto.PrivilegeOperator, proto.PrivilegeUser, 0},
				proto.PrivilegeUser},
			{"stated", func(p *profile.IPMI, s *platform.IPMI) {
				p.Roles = map[string]profile.Value[profile.Level]{"Administrator": manual(profile.OEM),
					"Operator": manual(profile.Administrator), "ReadOnly": manual(profile.NoAccess),
					"Auditor": manual(profile.Callback)}
				netFn, command := uint8(0x06), uint8(overridden)
				p.CommandLevels = manual([]profile.CommandLevel{{NetFn: &netFn, Command: &command, Level: profile.Operator}})
				s.Channel.Limit = profile.OEM
			}, []proto.Privilege{proto.PrivilegeOEM, proto.PrivilegeAdministrator, 0, proto.PrivilegeCallback},
				proto.PrivilegeOperator},
			{"on a channel of a lower limit", func(_ *profile.IPMI, s *platform.IPMI) { s.Channel.Limit = profile.Operator },
				[]proto.Privilege{proto.PrivilegeOperator, proto.PrivilegeOperator, proto.PrivilegeUser, 0},
				proto.PrivilegeUser},
		} {
			l := lanOf(t, r, c.edit)
			for i, a := range all {
				limit, what := c.limits[i], c.name+": "+a.RoleID
				if limit == 0 {
					l.wantRefused(what, a, rakp(proto.PayloadRAKP2, proto.StatusUnauthorizedRole), nil)
					continue
				}
				s := l.in(a)
				for at := min(limit, proto.PrivilegeUser); at <= limit; at++ {
					if at > proto.PrivilegeUser {
						if got, err := s.SetPrivilege(l.ctx, at); err != nil || got != at {
							t.Errorf("%s: Set Session Privilege Level to %d: %d, %v", what, at, got, err)
						}
					}
					for needs := proto.PrivilegeCallback; needs <= proto.PrivilegeOEM; needs++ {
						_, err := s.Command(l.ctx, probes, uint8(needs))
						l.wantLevel(fmt.Sprintf("%s: a command of level %d at level %d", what, needs, at), err, at >= needs)
					}
					_, err := s.Command(l.ctx, 0x06, overridden, 0)
					l.wantLevel(fmt.Sprintf("%s: Get Session Info at level %d", what, at), err, at >= c.info)
				}
				if limit == proto.PrivilegeCallback {
					_, err := s.SetPrivilege(l.ctx, proto.PrivilegeUser)
					l.wantLevel(what+": a raise of its level, which needs the level of a user", err, false)
				}
				if limit < proto.PrivilegeOEM && limit >= proto.PrivilegeUser {
					if _, err := s.SetPrivilege(l.ctx, limit+1); !errors.Is(err, ipmiclient.CompletionError(0x81)) {
						t.Errorf("%s: a level above its limit: %v, want 81h", what, err)
					}
				}
			}
		}
		t.Run("the levels that a roost states", func(t *testing.T) {
			cfg := levelRig(t, "counted")
			cfg.Accounts = append(cfg.Accounts, ipmiOperator, ipmiReader, ipmiAuditor)
			l := lanOf(t, modelServed(t, cfg), nil)
			l.wantRefused("a role of no access, hidden", ipmiReader, proto.ErrIntegrity, rakp(proto.PayloadRAKP4, 0x10))
			for _, c := range []struct {
				of controller.Account
				at proto.Privilege
			}{{replayAccount, proto.PrivilegeUser}, {ipmiOperator, proto.PrivilegeOperator},
				{ipmiAuditor, proto.PrivilegeCallback}} {
				s := l.in(c.of)
				if c.at == proto.PrivilegeOperator {
					if _, err := s.SetPrivilege(l.ctx, c.at); err != nil {
						t.Errorf("%s: the channel's level: %v", c.of.RoleID, err)
					}
					if _, err := s.SetPrivilege(l.ctx, c.at+1); !errors.Is(err, ipmiclient.CompletionError(0x81)) {
						t.Errorf("%s: a level above the channel's: %v, want 81h", c.of.RoleID, err)
					}
				}
				_, err := s.Command(l.ctx, 0x06, 0x3d, 0)
				if may := c.at >= proto.PrivilegeOperator; may && err != nil ||
					!may && !errors.Is(err, ipmiclient.CompletionError(0xd6)) {
					t.Errorf("%s: a command the family puts at operator, at level %d: %v", c.of.RoleID, c.at, err)
				}
			}
		})
	})
	t.Run("an account without a password opens no session, with none or any", func(t *testing.T) {
		r := surfaceAccounts(t, ipmiBare)
		l := lanOf(t, r, func(p *profile.IPMI, _ *platform.IPMI) { p.Statuses.Disabled = manual[uint8](0x02) })
		for _, password := range []string{"", "anything"} {
			l.wantRefused("a bare account", named(ipmiBare, password),
				rakp(proto.PayloadRAKP2, proto.StatusUnauthorizedName), nil)
		}
		for range 3 {
			r.redfish(t, named(ipmiBare, "anything"))
		}
		l.wantRefused("a bare account that is locked", ipmiBare, rakp(proto.PayloadRAKP2, proto.StatusUnauthorizedName), nil)
	})
	t.Run("a login counts for the account it was looked up as, whoever else logs in meanwhile", func(t *testing.T) {
		for _, others := range []bool{false, true} {
			r := surfaceAccounts(t, ipmiOperator)
			a := ipmiAccountsOf(r.n.current(), r.n.res.Profile().Profile.IPMI)
			thrice := func(login func(bool) bool) {
				if others {
					a.User(replayAccount.UserName)
				}
				for range 3 {
					login(false)
				}
			}
			before, _ := a.User(ipmiOperator.UserName)
			now := named(ipmiOperator, "now-pw-0123")
			if got := r.fetch(t, "PATCH", accountsPath+"/2", `{"Password":"`+now.Password+`"}`); got.Status/100 != 2 {
				t.Fatalf("a password change = %d", got.Status)
			}
			after, _ := a.User(ipmiOperator.UserName)
			thrice(before.Login)
			if got := r.redfish(t, now); got != 200 {
				t.Errorf("another lookup %v: failures with the password before leave Redfish answering %d", others, got)
			}
			thrice(after.Login)
			if got := r.redfish(t, now); got != 401 {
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
					r.redfish(t, named(made, "not-the-password"))
				}
			},
			"deleted": func(t *testing.T, r *replay) { r.fetch(t, "DELETE", accountsPath+"/2", "") },
			"another password": func(t *testing.T, r *replay) {
				r.fetch(t, "PATCH", accountsPath+"/2", `{"Password":"now-pw-0123"}`)
			},
		} {
			r := surfaceAccounts(t)
			r.enrolled(t, made)
			l := lanOf(t, r, func(p *profile.IPMI, _ *platform.IPMI) { p.Statuses.Disabled = manual[uint8](0x02) })
			lookups := 0
			l.looked = func() {
				if lookups++; lookups == 2 { // the lookup that RAKP Message 3 is judged by
					act(t, r)
				}
			}
			_, err := l.login(made)
			want := rakp(proto.PayloadRAKP4, 0x02)
			if what == "nothing" && err != nil || what != "nothing" && !errors.Is(err, want) {
				t.Errorf("%s: the login ends %v, want %v unless nothing happened", what, err, want)
			}
		}
	})
	t.Run("a login that shows no password changes no lockout", func(t *testing.T) {
		r := surfaceAccounts(t, ipmiOperator)
		l := lanOf(t, r, func(p *profile.IPMI, _ *platform.IPMI) {
			none := uint8(0)
			p.CipherSuites = manual([]profile.CipherSuite{{ID: &none}})
		})
		wrong := named(ipmiOperator, "not-the-password")
		r.redfish(t, wrong)
		r.redfish(t, wrong)
		if _, err := l.c.Login(l.ctx, ipmiclient.Login{Role: 0x14, User: ipmiOperator.UserName}); err != nil {
			t.Fatalf("a login under suite 0: %v", err)
		}
		r.redfish(t, wrong)
		if got := r.redfish(t, ipmiOperator); got != 401 {
			t.Errorf("after two failures, a login under suite 0 and a third, Redfish answers %d, want 401", got)
		}
	})
}

// wantLevel checks that a command ran where it may, and was refused for its level where it may not.
func (l *lan) wantLevel(what string, err error, may bool) {
	l.t.Helper()
	if may && err != nil || !may && !errors.Is(err, ipmiclient.CompletionError(0xd4)) {
		l.t.Errorf("%s: %v, want it to run %v", what, err, may)
	}
}

// withAccounts gives the machine an account service, whose lockout is of three failures.
func withAccounts(name string) []machines.Change {
	machine := "machines/" + name + ".yaml"
	const root, resources = "      Systems: {\"@odata.id\": /redfish/v1/Systems}\n", "\nresources:\n"
	return []machines.Change{
		machines.Replace(machine, root, root+"      AccountService: {\"@odata.id\": /redfish/v1/AccountService}\n"),
		machines.Replace(machine, resources, resources+"  - path: /redfish/v1/AccountService\n    style: bmc\n    allow: GET\n"+
			"    build: AccountService\n    version: v1_17_0\n    body: {Name: Account Service, "+
			"AccountLockoutThreshold: 3, AccountLockoutDuration: 30, AccountLockoutCounterResetAfter: 30, "+
			"Accounts: {\"@odata.id\": "+accountsPath+"}}\n  - path: "+accountsPath+"\n    style: bmc\n"+
			"    allow: GET, POST\n    collection: {type: ManagerAccountCollection, name: Accounts, members: []}\n"),
	}
}

// enrolled makes the account over Redfish.
func (r *replay) enrolled(t *testing.T, a controller.Account) {
	t.Helper()
	body := fmt.Sprintf(`{"UserName":%q,"Password":%q,"RoleId":%q}`, a.UserName, a.Password, a.RoleID)
	if got := r.fetch(t, "POST", accountsPath, body); got.Status != 201 {
		t.Fatalf("the create of %s = %d", a.UserName, got.Status)
	}
}

// levelsAccounts is the levels machine with an account service, and IPMI served at the levels, L1 of bundle b1 and L2 of b2.
func levelsAccounts(t *testing.T, levels ...string) rig {
	t.Helper()
	changes := withAccounts("levels")
	for _, level := range levels {
		changes = append(changes, machines.Replace("platforms/levels/controllers/bmc/"+level+".yaml", "stated:",
			"ipmi: {}\nstated:"))
	}
	return levelRig(t, "levels", changes...)
}

// ipmiWritten is a node of two levels whose client made an account and changed the password of the configured one, as they
// log in now, and the path of each.
func ipmiWritten(t *testing.T, log *guardedBuffer, levels ...string) (r *replay, made, changed controller.Account,
	paths []string) {
	t.Helper()
	cfg := levelsAccounts(t, levels...)
	cfg.Log = log
	r = modelServed(t, cfg)
	made = controller.Account{UserName: "made", Password: "made-pw-0123", RoleID: "Operator"}
	r.enrolled(t, made)
	changed = named(replayAccount, "changed-pw-0123")
	if got := r.fetch(t, "PATCH", accountsPath+"/1", `{"Password":"`+changed.Password+`"}`); got.Status/100 != 2 {
		t.Fatalf("a password change = %d", got.Status)
	}
	r.account = changed
	return r, made, changed, []string{accountsPath + "/1", accountsPath + "/2"}
}

// lostKeys are the accounts that the node's status lists as without IPMI.
func lostKeys(n *Node) (out []string) {
	for _, d := range n.Validity().Divergences {
		if d.Kind == operator.NoIPMILogin {
			out = append(out, d.Where)
		}
	}
	return out
}

// wantCarried checks that both accounts log in over IPMI with the user ids they were given, and that none is listed.
func wantCarried(t *testing.T, what string, r *replay, made, changed controller.Account) {
	t.Helper()
	l := lanOf(t, r, nil)
	if a, b := l.userID(l.in(changed)), l.userID(l.in(made)); a != 2 || b != 3 {
		t.Errorf("%s: the accounts have user ids %d and %d, want 2 and 3", what, a, b)
	}
	if lost := lostKeys(r.n); len(lost) != 0 {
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
		l := lanOf(t, r, nil)
		for _, a := range []controller.Account{made, changed, named(made, ""), named(changed, ""),
			named(changed, replayAccount.Password)} {
			l.wantRefused(what+": "+a.UserName, a, rakp(proto.PayloadRAKP2, proto.StatusUnauthorizedName), nil)
		}
		for _, a := range []controller.Account{made, changed} {
			if got := r.redfish(t, a); got != 200 {
				t.Errorf("%s: Redfish answers %s %d", what, a.UserName, got)
			}
		}
		if lost := lostKeys(r.n); !slices.Equal(lost, paths) {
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
	if got := r.fetch(t, "PATCH", paths[1], `{"Password":"again-pw-0123"}`); got.Status/100 != 2 {
		t.Fatalf("a password change = %d", got.Status)
	}
	lanOf(t, r, nil).in(named(made, "again-pw-0123"))
	if lost := lostKeys(r.n); !slices.Equal(lost, paths[:1]) {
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
	if got := lostKeys(r.n); !slices.Equal(got, wide) {
		t.Errorf("where IPMI is served the status lists %q, want %q", got, wide)
	}
	adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
	if got := lostKeys(r.n); len(got) != 0 {
		t.Errorf("where no IPMI is served the status lists %q", got)
	}
	there := controller.Account{UserName: "there", Password: "there-pw-0123", RoleID: "ReadOnly"}
	r.enrolled(t, there)
	made.Password = "made-there-01"
	if got := r.fetch(t, "PATCH", paths[1], `{"Password":"`+made.Password+`"}`); got.Status/100 != 2 {
		t.Fatalf("a password change = %d", got.Status)
	}
	snap := snapshotOf(t, r.n)
	for _, a := range []controller.Account{made, changed, there, replayAccount} {
		if strings.Contains(snap, a.Password) || strings.Contains(log.String(), a.Password) {
			t.Errorf("a snapshot where no IPMI is served, or the log, holds the password of %s", a.UserName)
		}
	}
	adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b1"}`)
	l := lanOf(t, r, nil)
	for i, a := range []controller.Account{changed, made, there} {
		if got, want := l.userID(l.in(a)), []uint8{2, 3, 5}[i]; got != want {
			t.Errorf("back where IPMI is served %s has user id %d, want %d", a.UserName, got, want)
		}
	}
	if got := lostKeys(r.n); !slices.Equal(got, wide) {
		t.Errorf("back where IPMI is served the status lists %q, want %q", got, wide)
	}

	adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
	adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snap)
	adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b1"}`)
	l = lanOf(t, r, nil)
	for _, a := range []controller.Account{changed, made, there} {
		l.wantRefused("restored where no IPMI is served", a, rakp(proto.PayloadRAKP2, proto.StatusUnauthorizedName), nil)
	}
	if got, want := lostKeys(r.n), slices.Concat(paths, wide, []string{accountsPath + "/4"}); !slices.Equal(got, want) {
		t.Errorf("after a restore where no IPMI is served the status lists %q, want %q", got, want)
	}
}

// A platform that serves IPMI at no level of its tree shows nothing of it.
func TestIPMIServedNowhere(t *testing.T) {
	t.Parallel()
	r, _, _, _ := ipmiWritten(t, &guardedBuffer{})
	r.enrolled(t, controller.Account{UserName: "wide", Password: "far-too-long-for-a-key", RoleID: "Operator"})
	if snap := snapshotOf(t, r.n); strings.Contains(snap, `"ipmi"`) {
		t.Error("the snapshot tells of IPMI")
	}
	if got := lostKeys(r.n); len(got) != 0 {
		t.Errorf("the status lists %q", got)
	}
}
