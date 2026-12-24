// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/controller"
	proto "github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/internal/rmcp"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/operator"
	"github.com/sineferro/tyto/testing/ipmiclient"
	"github.com/sineferro/tyto/testing/machines"
	"github.com/sineferro/tyto/testing/testkit"
)

const accountsPath = "/redfish/v1/AccountService/Accounts"

// Accounts of each role, beside the one a replay logs in as, which is an administrator.
var (
	ipmiOperator = controller.Account{UserName: "oper", Password: "oper-pw-0123", RoleID: "Operator"}
	ipmiReader   = controller.Account{UserName: "reader", Password: "reader-pw-0123", RoleID: "ReadOnly"}
	ipmiAuditor  = controller.Account{UserName: "auditor", Password: "auditor-pw-0123", RoleID: "Auditor"}
	ipmiBare     = controller.Account{UserName: "bare", RoleID: "Administrator"}
)

// lan is a console of the IPMI that a node serves.
type lan struct {
	t   *testing.T
	ctx context.Context
	c   *ipmiclient.Client
	clk *clock.Driven // the console's
}

// lanOf is a console of the node, at an address of its own. Its clock stands still, since its fence tells silence: the node
// answers the ping that follows a request once it is done with the request.
func lanOf(t *testing.T, r *replay) *lan {
	t.Helper()
	return lanOn(t, dialled(t, r.n))
}

func lanOn(t *testing.T, conn net.Conn) *lan {
	t.Helper()
	clk := clock.NewDriven(time.Unix(0, 0))
	c := ipmiclient.New(conn, clk, []byte("console"))
	c.Fence = true
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	t.Cleanup(func() { cancel(); c.Close() })
	return &lan{t: t, ctx: ctx, c: c, clk: clk}
}

// dialled is a socket connected to the node's IPMI address.
func dialled(t *testing.T, n *Node) net.Conn {
	t.Helper()
	at := n.IPMIAddr()
	if at == nil {
		t.Fatal("the node has no address for IPMI")
	}
	c, err := net.Dial(at.Network(), at.String())
	testkit.Must(t, err)
	return c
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
	if errors.Is(rakp1, rmcp.ErrIntegrity) {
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

func rakp(answer uint8, s rmcp.Status) error {
	return ipmiclient.StatusError{Answer: answer, Status: s}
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

// splitUsers has a family of the test roost keep IPMI's users in a table of their own.
func splitUsers(family string) machines.Change {
	return machines.Replace("families/"+family+".yaml", "\ndefaults:\n",
		"\ndefaults:\n  ipmi: {users: {value: split, from: manual}}\n")
}

// levelsAccounts is the levels machine with an account service, and IPMI served at the levels, L1 of bundle b1 and L2 of b2.
func levelsAccounts(t *testing.T, levels ...string) rig {
	t.Helper()
	return levelRig(t, "levels", levelsServing(levels...)...)
}

// levelsServing are the changes that make the levels machine that of levelsAccounts.
func levelsServing(levels ...string) []machines.Change {
	changes := withAccounts("levels")
	for _, level := range levels {
		changes = append(changes, machines.Replace("platforms/levels/controllers/bmc/"+level+".yaml", "stated:",
			"ipmi: {}\nstated:"))
	}
	return changes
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
	l := lanOf(t, r)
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
		l := lanOf(t, r)
		for _, a := range []controller.Account{made, changed, named(made, ""), named(changed, ""),
			named(changed, replayAccount.Password)} {
			l.wantRefused(what+": "+a.UserName, a, rakp(rmcp.PayloadRAKP2, rmcp.StatusUnauthorizedName), nil)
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
	lanOf(t, r).in(named(made, "again-pw-0123"))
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
	l := lanOf(t, r)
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
	l = lanOf(t, r)
	for _, a := range []controller.Account{changed, made, there} {
		l.wantRefused("restored where no IPMI is served", a, rakp(rmcp.PayloadRAKP2, rmcp.StatusUnauthorizedName), nil)
	}
	if got, want := lostKeys(r.n), slices.Concat(paths, wide, []string{accountsPath + "/4"}); !slices.Equal(got, want) {
		t.Errorf("after a restore where no IPMI is served the status lists %q, want %q", got, want)
	}
}

// A platform that serves IPMI at no level of its tree shows nothing of it.
func TestIPMIServedNowhere(t *testing.T) {
	t.Parallel()
	for users, changes := range map[string][]machines.Change{"joined": nil, "split": {splitUsers("levels")}} {
		r := modelServed(t, levelRig(t, "levels", append(withAccounts("levels"), changes...)...))
		r.enrolled(t, controller.Account{UserName: "wide", Password: "far-too-long-for-a-key", RoleID: "Operator"})
		if snap := snapshotOf(t, r.n); strings.Contains(snap, `"ipmi`) {
			t.Errorf("%s: the snapshot tells of IPMI", users)
		}
		if got := lostKeys(r.n); len(got) != 0 {
			t.Errorf("%s: the status lists %q", users, got)
		}
	}
}
