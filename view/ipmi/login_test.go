// SPDX-License-Identifier: BSD-3-Clause

package ipmi_test

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/internal/rmcp"
	"github.com/sineferro/tyto/testing/ipmiclient"
	view "github.com/sineferro/tyto/view/ipmi"
)

// What a console meets on its way to a session: what the surface says of itself, the suites, and the refusals of a suite that
// is not offered and of an IPMI 1.5 session. testing/clients/goipmi goes the same way with a client that shares no code.
func TestLogin(t *testing.T) {
	t.Run("T-IPMI-001", func(t *testing.T) {
		for _, c := range []struct {
			name         string
			cfg          view.Config
			capabilities []byte
			suites       []uint8
			unoffered    uint8
			noSuite      rmcp.Status
			unserved     uint8
		}{
			{"stated", view.Config{Channel: 3, Suites: []view.Suite{{ID: 16}, {ID: 1}, {ID: 8}, {ID: 2}},
				Capabilities: &view.Capabilities{Types: 0x15},
				Statuses:     view.Statuses{NoSuite: rmcp.StatusNoMatchingIntegrity}, Codes: view.Codes{Unserved: 0xc2}},
				[]byte{3, 0x95, 0, 2, 0, 0, 0, 0}, []uint8{16, 1, 8, 2}, 17, rmcp.StatusNoMatchingIntegrity, 0xc2},
			{"default", view.Config{}, []byte{1, 0x80, 4, 2, 0, 0, 0, 0}, []uint8{3, 17}, 8, rmcp.StatusNoSuiteMatch, 0xc1},
		} {
			t.Run(c.name, func(t *testing.T) {
				r := serving(t, c.cfg)
				con := r.console(1)
				if got, err := con.Capabilities(r.ctx, administrator); err != nil || !bytes.Equal(got, c.capabilities) {
					t.Errorf("capabilities %x, %v, want %x", got, err, c.capabilities)
				}
				var records []byte
				for _, id := range c.suites {
					records = suite(id).AppendRecord(records)
				}
				if got, err := con.CipherSuites(r.ctx); err != nil || !bytes.Equal(got, records) {
					t.Errorf("cipher suites %x, %v, want %x", got, err, records)
				}
				for _, id := range c.suites {
					s := r.login(con, under(id, as("root")))
					r.works(s)
					if err := s.Close(r.ctx); err != nil {
						t.Errorf("closing the session of suite %d: %v", id, err)
					}
				}
				_, err := con.Login(r.ctx, under(c.unoffered, as("root")))
				wantErr(t, "a suite not offered", err, status(rmcp.PayloadOpenResponse, c.noSuite))
				_, err = con.LegacyCommand(r.ctx, app, getChallenge, append([]byte{0}, make([]byte, 16)...)...)
				wantErr(t, "Get Session Challenge", err, code(c.unserved))
				_, err = con.LegacyCommand(r.ctx, app, activateSession, append([]byte{0, 4}, make([]byte, 20)...)...)
				wantErr(t, "Activate Session", err, code(c.unserved))
				r.dropped(view.Dropped{})
			})
		}
	})
}

func TestPing(t *testing.T) {
	r := serving(t, view.Config{})
	pong, err := r.console(1).Ping(r.ctx)
	want := rmcp.Pong{Tag: pong.Tag, Enterprise: rmcp.ASFEnterprise, Entities: rmcp.EntitiesIPMI}
	if err != nil || pong != want {
		t.Errorf("a ping is answered with %+v, %v", pong, err)
	}
	if b := r.engine.Handle(address(1), sealed(rmcp.Encode(rmcp.Ping{Tag: 0xff}))); b != nil {
		t.Errorf("a ping that asks for no answer is given %d bytes", len(b))
	}
	r.dropped(view.Dropped{})
}

// stated is every status as a family may state it, no two alike and none a default.
var stated = view.Statuses{NoSuite: 0x31, NoResources: 0x32, UnknownUser: 0x33, NameLength: 0x34, Privilege: 0x35,
	Integrity: 0x36, Level: 0x37, Disabled: 0x38}

var defaults = view.Statuses{NoSuite: rmcp.StatusNoSuiteMatch, NoResources: rmcp.StatusNoResources,
	UnknownUser: rmcp.StatusUnauthorizedName, NameLength: rmcp.StatusInvalidNameLength, Privilege: rmcp.StatusUnauthorizedRole,
	Integrity: rmcp.StatusInvalidCheckValue, Level: rmcp.StatusInvalidRole, Disabled: rmcp.StatusUnauthorizedName}

// named has a console send RAKP Message 1 with another name field, which starts with the byte of its length.
func named(c *ipmiclient.Client, field string) {
	c.Outgoing = func(b []byte) [][]byte {
		d, err := rmcp.Decode(b, len(b))
		if p, ok := d.(rmcp.Packet); err == nil && ok && p.Type == rmcp.PayloadRAKP1 {
			b = sealed(rmcp.Encode(rmcp.Packet{Type: p.Type, Payload: append(slices.Clone(p.Payload[:27]), field...)}))
		}
		return [][]byte{b}
	}
}

// Each refusal of a login has its own status, in the message that answers the one that is refused. None opens a session, and
// the accounts hear of a wrong password alone.
func TestRefusedLogins(t *testing.T) {
	const rakp2, rakp4 = rmcp.PayloadRAKP2, rmcp.PayloadRAKP4
	for _, c := range []struct {
		name   string
		login  ipmiclient.Login
		field  string // of the name, where not the login's
		answer uint8
		status func(view.Statuses) rmcp.Status
		told   []string
	}{
		{"an unknown user", as("nobody"), "", rakp2, func(s view.Statuses) rmcp.Status { return s.UnknownUser }, nil},
		{"the null user", as(""), "", rakp2, func(s view.Statuses) rmcp.Status { return s.UnknownUser }, nil},
		{"a user that is disabled", as("barred"), "", rakp2, func(s view.Statuses) rmcp.Status { return s.Disabled }, nil},
		{"a user of an access that there is not", as("odd"), "", rakp2,
			func(s view.Statuses) rmcp.Status { return s.UnknownUser }, nil},
		{"a user that has no key, with the null password", ipmiclient.Login{Suite: suite(17), Role: 0x14, User: "keyless"}, "",
			rakp2, func(s view.Statuses) rmcp.Status { return s.UnknownUser }, nil},
		{"a name looked up with a level not its user's", asking(0x04, as("oper")), "", rakp2,
			func(s view.Statuses) rmcp.Status { return s.UnknownUser }, nil},
		{"a name looked up with a level below its user's", asking(0x03, as("root")), "", rakp2,
			func(s view.Statuses) rmcp.Status { return s.UnknownUser }, nil},
		{"a name padded past its length", as("root"), "\x04root\x00\x00", rakp2,
			func(s view.Statuses) rmcp.Status { return s.NameLength }, nil},
		{"a name of 17 bytes", as("root"), "\x11root-------------", rakp2,
			func(s view.Statuses) rmcp.Status { return s.NameLength }, nil},
		{"a user of no access", as("none"), "", rakp2, func(s view.Statuses) rmcp.Status { return s.Privilege }, nil},
		{"a level over any there is", asking(0x16, as("root")), "", rakp2,
			func(s view.Statuses) rmcp.Status { return s.Privilege }, nil},
		{"no level", asking(0x10, as("root")), "", rakp2, func(s view.Statuses) rmcp.Status { return s.Privilege }, nil},
		{"a wrong password", ipmiclient.Login{Suite: suite(3), Role: 0x14, User: "root", Password: "guess"}, "", rakp4,
			func(s view.Statuses) rmcp.Status { return s.Integrity }, []string{"root false"}},
	} {
		for name, s := range map[string]view.Statuses{"default": {}, "stated": stated} {
			t.Run(c.name+" "+name, func(t *testing.T) {
				r := serving(t, view.Config{Statuses: s})
				if s == (view.Statuses{}) {
					s = defaults
				}
				con := r.console(1)
				if c.field != "" {
					named(con, c.field)
				}
				l := c.login
				open := l
				if l.Role.Privilege() == 0 || l.Role.Privilege() > oem {
					open.Role = 0x14 // the Open Session Request is judged on its own
				}
				u := r.begun(con, open, 1)
				u.Hand.Role = l.Role
				_, err := u.RAKP1(r.ctx)
				unfinished := 1
				if c.answer == rakp4 {
					wantErr(t, "RAKP Message 2", err, rmcp.ErrIntegrity)
					_, err = u.RAKP3(r.ctx)
					unfinished = 0
				}
				wantErr(t, c.name, err, status(c.answer, c.status(s)))
				r.holds(0, unfinished)
				r.told(c.told...)
				con.Outgoing = nil
				r.works(r.login(con, as("root")))
				r.dropped(view.Dropped{})
			})
		}
	}
}

// The limits of the suites are for a console to read, and no login is held to them, unless the config says so.
func TestSuiteLimitsNotHeld(t *testing.T) {
	r := serving(t, view.Config{Suites: []view.Suite{{ID: 8, Limit: user}, {ID: 17, Limit: user}}})
	over := proposing(17)
	over.Privilege = administrator
	for want, m := range map[uint8]rmcp.OpenRequest{17: over, 8: {Tag: 9, ConsoleID: 1}} {
		got := r.opens(1, m)
		if got.Status != 0 || got.Privilege != administrator || got.Authentication != suite(want).Authentication {
			t.Errorf("a request of level %d is answered %+v, want suite %d at the administrator's", m.Privilege, got, want)
		}
	}
}

// What an Open Session Request is answered with. Each login is held to the limit of its suite.
func TestOpenSession(t *testing.T) {
	type authentications = []ipmi.Authentication
	type integrities = []ipmi.Integrity
	type confidentialities = []ipmi.Confidentiality
	for _, c := range []struct {
		name   string
		suites []view.Suite
		limit  ipmi.Privilege          // of the channel
		alter  func(*rmcp.OpenRequest) // of a request that proposes suite 17 and no level
		suite  uint8                   // of the answer, where its status is zero
		level  ipmi.Privilege
		status rmcp.Status
	}{
		{"the highest level, of a suite that has no limit", nil, 0, func(*rmcp.OpenRequest) {}, 17, administrator, 0},
		{"the highest level, of a suite limited to one", []view.Suite{{ID: 17, Limit: operator}}, 0, func(*rmcp.OpenRequest) {},
			17, operator, 0},
		{"the highest level, of the channel where it is lower", []view.Suite{{ID: 17}}, operator, func(*rmcp.OpenRequest) {},
			17, operator, 0},
		{"the highest level, of the suite that has it", []view.Suite{{ID: 8, Limit: user}, {ID: 17}, {ID: 3}}, 0,
			func(m *rmcp.OpenRequest) { *m = rmcp.OpenRequest{Tag: 9, ConsoleID: 1} }, 17, administrator, 0},
		{"the highest level, of the first suite the channel has it for", []view.Suite{{ID: 8, Limit: operator}, {ID: 17}},
			operator, func(m *rmcp.OpenRequest) { *m = rmcp.OpenRequest{Tag: 9, ConsoleID: 1} }, 8, operator, 0},
		{"the highest level, of the suites proposed", []view.Suite{{ID: 8}, {ID: 17, Limit: user}}, 0, func(*rmcp.OpenRequest) {},
			17, user, 0},
		{"the top level, of a suite that has no limit", nil, ipmi.PrivilegeOEM,
			func(m *rmcp.OpenRequest) { m.Privilege = ipmi.PrivilegeOEM }, 17, ipmi.PrivilegeOEM, 0},
		{"a level", nil, 0, func(m *rmcp.OpenRequest) { m.Privilege = user }, 17, user, 0},
		{"a level over the channel's", nil, operator, func(m *rmcp.OpenRequest) { m.Privilege = administrator }, 17, operator, 0},
		{"a level the suite is limited to", []view.Suite{{ID: 17, Limit: operator}}, 0,
			func(m *rmcp.OpenRequest) { m.Privilege = operator }, 17, operator, 0},
		{"a level over the suite's", []view.Suite{{ID: 17, Limit: operator}}, 0,
			func(m *rmcp.OpenRequest) { m.Privilege = administrator }, 0, 0, stated.NoSuite},
		{"a level only a later suite allows", []view.Suite{{ID: 17, Limit: operator}, {ID: 3}}, 0, func(m *rmcp.OpenRequest) {
			*m = rmcp.OpenRequest{Tag: 9, ConsoleID: 1, Privilege: administrator}
		}, 3, administrator, 0},
		{"every algorithm left to the system", []view.Suite{{ID: 8}, {ID: 17}}, 0,
			func(m *rmcp.OpenRequest) { *m = rmcp.OpenRequest{Tag: 9, ConsoleID: 1} }, 8, administrator, 0},
		{"every algorithm left to a system that offers suite 0", []view.Suite{{ID: 0}, {ID: 3}}, 0,
			func(m *rmcp.OpenRequest) { *m = rmcp.OpenRequest{Tag: 9, ConsoleID: 1} }, 3, administrator, 0},
		{"suite 0 by name", []view.Suite{{ID: 3}, {ID: 0}}, 0, func(m *rmcp.OpenRequest) { *m = proposing(0) }, 0,
			administrator, 0},
		{"suite 0 but for the authentication", []view.Suite{{ID: 0}}, 0,
			func(m *rmcp.OpenRequest) { *m = proposing(0); m.Authentication = nil }, 0, 0, stated.NoSuite},
		{"suite 0 but for the integrity", []view.Suite{{ID: 0}}, 0,
			func(m *rmcp.OpenRequest) { *m = proposing(0); m.Integrity = nil }, 0, 0, stated.NoSuite},
		{"suite 0 but for the confidentiality", []view.Suite{{ID: 0}}, 0,
			func(m *rmcp.OpenRequest) { *m = proposing(0); m.Confidentiality = nil }, 0, 0, stated.NoSuite},
		{"one algorithm left to the system", nil, 0, func(m *rmcp.OpenRequest) { m.Integrity = nil }, 17, administrator, 0},
		{"several, the first offered last", []view.Suite{{ID: 3}, {ID: 17}}, 0, func(m *rmcp.OpenRequest) {
			m.Authentication = authentications{ipmi.AuthenticationHMACSHA256, ipmi.AuthenticationHMACSHA1}
			m.Integrity = integrities{ipmi.IntegrityHMACSHA256, ipmi.IntegrityHMACSHA1}
		}, 3, administrator, 0},
		{"algorithms of two suites", nil, 0, func(m *rmcp.OpenRequest) { m.Integrity = integrities{ipmi.IntegrityHMACSHA1} },
			0, 0, stated.NoSuite},
		{"no encryption where it is offered", nil, 0,
			func(m *rmcp.OpenRequest) { m.Confidentiality = confidentialities{ipmi.ConfidentialityNone} }, 0, 0, stated.NoSuite},
		{"an algorithm no suite has", nil, 0, func(m *rmcp.OpenRequest) { m.Authentication = authentications{0x3f} }, 0, 0,
			stated.NoSuite},
		{"a level over any there is", nil, 0, func(m *rmcp.OpenRequest) { m.Privilege = 6 }, 0, 0, stated.Level},
		// Nothing can be sent to a console under the id of no session.
		{"no console id", nil, 0, func(m *rmcp.OpenRequest) { m.ConsoleID = 0 }, 0, 0, rmcp.StatusInvalidSessionID},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := serving(t, view.Config{Suites: c.suites, SuiteLimits: true, Limit: c.limit, Statuses: stated})
			m := proposing(17)
			c.alter(&m)
			got := r.opens(1, m)
			want := rmcp.OpenResponse{Tag: m.Tag, Status: c.status, ConsoleID: m.ConsoleID}
			setups := 0
			if c.status == 0 {
				s := suite(c.suite)
				want.Privilege, want.SystemID, setups = c.level, got.SystemID, 1
				want.Authentication, want.Integrity, want.Confidentiality = s.Authentication, s.Integrity, s.Confidentiality
			}
			if got != want {
				t.Errorf("answered %+v, want %+v", got, want)
			}
			r.holds(0, setups)
		})
	}
}

// A surface that hides its users answers every login that cannot succeed as one with a wrong password.
func TestHiddenUsers(t *testing.T) {
	for _, l := range []ipmiclient.Login{as(""), {Role: 0x14, User: "nobody"}, as("none"), as("barred"),
		{Role: 0x14, User: "keyless"},
		asking(0x04, as("oper")), {Role: 0x14, User: "root", Password: "guess"}} {
		for _, id := range []uint8{17, 8, 0} {
			if id == 0 && l.User == "root" {
				continue // it asks for no password
			}
			t.Run(fmt.Sprintf("%q role %#x suite %d", l.User, l.Role, id), func(t *testing.T) {
				r := serving(t, view.Config{HideUsers: true, Suites: []view.Suite{{ID: 17}, {ID: 8}, {ID: 0}}, Statuses: stated})
				u := r.begun(r.console(1), under(id, l), 1)
				a, err := u.RAKP1(r.ctx)
				if id != 0 {
					wantErr(t, "RAKP Message 2", err, rmcp.ErrIntegrity)
					wantErr(t, "RAKP Message 2 under no password", u.Hand.VerifyRAKP2(a.Code, rmcp.Key{}), rmcp.ErrIntegrity)
					want, _ := u.Hand.RAKP2Code(rmcp.Key{})
					if len(a.Code) != len(want) {
						t.Errorf("a code of %d bytes, want %d", len(a.Code), len(want))
					}
				} else if err != nil || len(a.Code) != 0 {
					t.Errorf("RAKP Message 2 under no authentication: %+v, %v", a, err)
				}
				if a.SystemGUID != guid || a.SystemRandom == [16]byte{} {
					t.Errorf("RAKP Message 2 is not whole: %+v", a)
				}
				_, err = u.RAKP3(r.ctx)
				wantErr(t, "RAKP Message 4", err, status(rmcp.PayloadRAKP4, stated.Integrity))
				r.holds(0, 0)
				// Nor does what follows tell them apart.
				_, err = u.RAKP3(r.ctx)
				wantErr(t, "another RAKP Message 3", err, status(rmcp.PayloadRAKP4, rmcp.StatusInvalidSessionID))
				_, err = u.RAKP1(r.ctx)
				wantErr(t, "another RAKP Message 1", err, status(rmcp.PayloadRAKP2, rmcp.StatusInvalidSessionID))
				if l.User == "root" {
					r.told("root false")
				} else {
					r.told()
				}
			})
		}
	}
	t.Run("a user who may log in does, after one who may not", func(t *testing.T) {
		r := serving(t, view.Config{HideUsers: true})
		u := r.begun(r.console(1), as("root"), 1)
		u.Hand.User = "nobody"
		_, err := u.RAKP1(r.ctx)
		wantErr(t, "RAKP Message 2 for an unknown user", err, rmcp.ErrIntegrity)
		u.Hand.User = "root"
		if _, err := u.RAKP1(r.ctx); err != nil {
			t.Fatal(err)
		}
		r.works(r.finished(u))
		r.told("root true")
	})
	// What is wrong with the message itself says nothing of a user.
	for _, c := range []struct {
		name  string
		role  rmcp.Role
		field string
		want  rmcp.Status
	}{
		{"a padded name", 0x14, "\x04root\x00", stated.NameLength},
		{"a name of 17 bytes", 0x14, "\x11root-------------", stated.NameLength},
		{"no level", 0x10, "\x06nobody", stated.Privilege},
		{"a level there is not", 0x16, "\x04root", stated.Privilege},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := serving(t, view.Config{HideUsers: true, Statuses: stated})
			con := r.console(1)
			u := r.begun(con, as("root"), 1)
			named(con, c.field)
			u.Hand.Role = c.role
			_, err := u.RAKP1(r.ctx)
			wantErr(t, "RAKP Message 2", err, status(rmcp.PayloadRAKP2, c.want))
		})
	}
}

// Suite 0 asks for no password, so a console gets in with any, and the accounts are told of neither kind.
func TestNoAuthentication(t *testing.T) {
	for _, password := range []string{passwordOf("root"), "guess"} {
		r := serving(t, view.Config{Suites: []view.Suite{{ID: 0}}})
		r.works(r.login(r.console(1), ipmiclient.Login{Suite: suite(0), Role: 0x14, User: "root", Password: password}))
		r.told()
	}
}

// RAKP Message 3 is judged by the account as it is then.
func TestAccountChangesDuringLogin(t *testing.T) {
	change := func(alter func(*view.User)) func(*roster) {
		return func(a *roster) {
			u := a.users["root"]
			alter(&u)
			a.users["root"] = u
		}
	}
	for _, c := range []struct {
		name         string
		change       func(*roster)
		role         rmcp.Role
		want, hidden rmcp.Status
		told         []string
	}{
		{"gone", func(a *roster) { delete(a.users, "root") }, 0x14, stated.UnknownUser, stated.Integrity, nil},
		{"locked out", func(a *roster) { a.access["root"] = view.AccessDisabled }, 0x14, stated.Disabled, stated.Integrity, nil},
		{"of no key", change(func(u *view.User) { u.Key = rmcp.Key{} }), 0x14, stated.UnknownUser, stated.Integrity, nil},
		{"of no login to tell", func(a *roster) { a.untold = true }, 0x14, stated.UnknownUser, stated.Integrity, nil},
		{"of no standing to ask for", func(a *roster) { a.unstood = true }, 0x14, stated.UnknownUser, stated.Integrity, nil},
		{"of no access", change(func(u *view.User) { u.Limit = 0 }), 0x14, stated.Privilege, stated.Integrity, nil},
		{"of another level than it was looked up with", change(func(u *view.User) { u.Limit = operator }), 0x04,
			stated.UnknownUser, stated.Integrity, nil},
		{"of another password", change(func(u *view.User) { u.Key = mustKey(t, "new") }), 0x14, stated.Integrity,
			stated.Integrity, []string{"root false"}},
	} {
		for _, hide := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s hidden %v", c.name, hide), func(t *testing.T) {
				r := serving(t, view.Config{Statuses: stated, HideUsers: hide})
				u := r.begun(r.console(1), asking(c.role, as("root")), 2)
				c.change(r.users)
				want := c.want
				if hide {
					want = c.hidden
				}
				_, err := u.RAKP3(r.ctx)
				wantErr(t, "RAKP Message 4", err, status(rmcp.PayloadRAKP4, want))
				r.holds(0, 0)
				r.told(c.told...)
			})
		}
	}
	for _, c := range []struct {
		hide bool
		want rmcp.Status
	}{{false, stated.Disabled}, {true, stated.Integrity}} {
		t.Run(fmt.Sprintf("shut as the login is told of, hidden %v", c.hide), func(t *testing.T) {
			r := serving(t, view.Config{Statuses: stated, HideUsers: c.hide})
			u := r.begun(r.console(1), as("root"), 2)
			r.users.shut = true
			_, err := u.RAKP3(r.ctx)
			wantErr(t, "RAKP Message 4", err, status(rmcp.PayloadRAKP4, c.want))
			r.holds(0, 0)
			r.told("root true")
		})
	}
	t.Run("enabled, where hidden", func(t *testing.T) {
		r := serving(t, view.Config{HideUsers: true})
		u := r.begun(r.console(1), as("barred"), 1)
		_, err := u.RAKP1(r.ctx)
		wantErr(t, "RAKP Message 2", err, rmcp.ErrIntegrity)
		delete(r.users.access, "barred")
		_, err = u.RAKP3(r.ctx)
		wantErr(t, "RAKP Message 4", err, status(rmcp.PayloadRAKP4, rmcp.StatusInvalidCheckValue))
		r.holds(0, 0)
		r.told()
	})
	t.Run("of a lower level", func(t *testing.T) {
		r := serving(t, view.Config{})
		u := r.begun(r.console(1), as("root"), 2)
		change(func(u *view.User) { u.Limit = operator })(r.users)
		s := r.finished(u)
		if _, err := s.SetPrivilege(r.ctx, operator); err != nil {
			t.Error(err)
		}
		_, err := s.SetPrivilege(r.ctx, administrator)
		wantErr(t, "the level it had", err, code(0x81))
	})
}

// A console proves that it holds the password in the order of the messages or not at all. Under suite 0, whose codes are all
// empty, the order is all there is to prove.
func TestStepsOutOfOrder(t *testing.T) {
	cfg := view.Config{Suites: []view.Suite{{ID: 17}, {ID: 0}}, Statuses: stated}
	refused := func(r *rig, what string, u *ipmiclient.Setup) {
		r.t.Helper()
		code, err := u.Hand.RAKP3Code(mustKey(r.t, passwordOf("root")))
		if err != nil {
			r.t.Fatal(err)
		}
		b := r.engine.Handle(address(1), packet(rmcp.PayloadRAKP3, rmcp.RAKP3{Tag: 5, SystemID: u.Hand.SystemID, Code: code}))
		a, err := rmcp.ParseRAKP4(payloadOf(r.t, rmcp.PayloadRAKP4, b))
		if err != nil || a.Tag != 5 || a.Status != stated.Integrity || a.ConsoleID != u.Hand.ConsoleID {
			r.t.Errorf("%s: %+v, %v, want status %#x for console %#x", what, a, err, uint8(stated.Integrity), u.Hand.ConsoleID)
		}
		r.holds(0, 1)
		r.told()
	}
	for _, id := range []uint8{17, 0} {
		t.Run(fmt.Sprintf("RAKP Message 3 first, suite %d", id), func(t *testing.T) {
			r := serving(t, cfg)
			u := r.begun(r.console(1), under(id, as("root")), 1)
			refused(r, "RAKP Message 3 before 1", u)
			if _, err := u.RAKP1(r.ctx); err != nil {
				t.Fatal(err)
			}
			r.works(r.finished(u))
		})
	}
	for name, spoil := range map[string]func(*ipmiclient.Client, *ipmiclient.Setup){
		"of an unknown user": func(_ *ipmiclient.Client, u *ipmiclient.Setup) { u.Hand.User = "nobody" },
		"of no level":        func(_ *ipmiclient.Client, u *ipmiclient.Setup) { u.Hand.Role = 0x10 },
		"of a padded name":   func(c *ipmiclient.Client, _ *ipmiclient.Setup) { named(c, "\x04root\x00") },
	} {
		t.Run("a RAKP Message 1 "+name+" after a good one", func(t *testing.T) {
			r := serving(t, cfg)
			con := r.console(1)
			u := r.begun(con, under(0, as("root")), 2)
			good := u.Hand
			spoil(con, u)
			if _, err := u.RAKP1(r.ctx); !errors.As(err, new(ipmiclient.StatusError)) {
				t.Errorf("RAKP Message 1 is not refused: %v", err)
			}
			u.Hand = good
			refused(r, "RAKP Message 3 of the first", u)
		})
	}
}

// A console that finds the system's code wrong says so in RAKP Message 3, of 8 bytes as ipmitool sends it or with a code all
// the same. That ends the setup, and is a wrong password where there was a user to have one.
func TestConsoleRefusesSystem(t *testing.T) {
	for _, c := range []struct {
		name  string
		suite uint8
		login ipmiclient.Login
		steps int
		code  bool
		told  []string
	}{
		{"with no code", 17, as("root"), 2, false, []string{"root false"}},
		{"with the right code", 17, as("root"), 2, true, []string{"root false"}},
		{"under suite 0, which has no password to be wrong", 0, as("root"), 2, false, nil},
		{"before RAKP Message 1", 17, as("root"), 1, false, nil},
		{"for a hidden user", 17, as("nobody"), 2, false, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := serving(t, view.Config{Suites: []view.Suite{{ID: 17}, {ID: 0}}, HideUsers: true})
			u := r.begun(r.console(1), under(c.suite, c.login), 1)
			if c.steps > 1 {
				if _, err := u.RAKP1(r.ctx); err != nil && !errors.Is(err, rmcp.ErrIntegrity) {
					t.Fatal(err)
				}
			}
			refusal := append([]byte{7, byte(rmcp.StatusInvalidCheckValue), 0, 0}, le32(u.Hand.SystemID)...)
			if c.code {
				right, err := u.Hand.RAKP3Code(mustKey(t, passwordOf("root")))
				if err != nil {
					t.Fatal(err)
				}
				refusal = append(refusal, right...)
			}
			for range 2 {
				b := r.engine.Handle(address(1), sealed(rmcp.Encode(rmcp.Packet{Type: rmcp.PayloadRAKP3, Payload: refusal})))
				if b != nil {
					t.Errorf("it is answered with %d bytes", len(b))
				}
				r.holds(0, 0)
				r.told(c.told...)
			}
			r.dropped(view.Dropped{})
			_, err := u.RAKP3(r.ctx)
			wantErr(t, "the right RAKP Message 3 after it", err, status(rmcp.PayloadRAKP4, rmcp.StatusInvalidSessionID))
			_, err = u.RAKP1(r.ctx)
			wantErr(t, "RAKP Message 1 after it", err, status(rmcp.PayloadRAKP2, rmcp.StatusInvalidSessionID))
		})
	}
}

// again plays a datagram from a port, and checks that it is answered as it was.
func (r *rig) again(what string, port uint16, datagram, answer []byte) {
	r.t.Helper()
	got := r.engine.Handle(address(port), datagram)
	if got == nil || !bytes.Equal(got, answer) {
		r.t.Errorf("%s again is answered with %d bytes, want the %d it was given", what, len(got), len(answer))
	}
	clear(got) // it is the listener's to write over
}

func TestRepeatedMessages(t *testing.T) {
	steps := []string{"Open Session Request", "RAKP Message 1", "RAKP Message 3"}
	t.Run("a login", func(t *testing.T) {
		r := serving(t, view.Config{})
		con := r.console(1)
		sent := taped(con)
		u := r.begun(con, as("root"), 0)
		for i, step := range []func() error{
			func() error { _, err := u.Open(r.ctx); return err },
			func() error { _, err := u.RAKP1(r.ctx); return err },
			func() error { _, err := u.RAKP3(r.ctx); return err },
		} {
			if err := step(); err != nil {
				t.Fatalf("%s: %v", steps[i], err)
			}
			for range 3 {
				for j := range i + 1 {
					if i == 2 && j == 0 {
						continue // the login is over, so it begins another
					}
					r.again(steps[j], 1, sent.out[j], sent.in[j])
				}
			}
		}
		r.told("root true")
		r.holds(1, 0)
		s, err := u.Session()
		if err != nil {
			t.Fatal(err)
		}
		r.works(s)
	})
	t.Run("a refused login", func(t *testing.T) {
		r := serving(t, view.Config{})
		con := r.console(1)
		sent := taped(con)
		wrong := as("root")
		wrong.Password = "guess"
		u := r.begun(con, wrong, 1)
		_, err := u.RAKP1(r.ctx)
		wantErr(t, "RAKP Message 2", err, rmcp.ErrIntegrity)
		_, err = u.RAKP3(r.ctx)
		wantErr(t, "RAKP Message 4", err, status(rmcp.PayloadRAKP4, rmcp.StatusInvalidCheckValue))
		r.again(steps[2], 1, sent.out[2], sent.in[2])
		r.told("root false")
		// The setup is over, so the next guess takes another.
		good, err := u.Hand.RAKP3Code(mustKey(t, passwordOf("root")))
		if err != nil {
			t.Fatal(err)
		}
		b := r.engine.Handle(address(1), packet(rmcp.PayloadRAKP3, rmcp.RAKP3{Tag: 7, SystemID: u.Hand.SystemID, Code: good}))
		a, err := rmcp.ParseRAKP4(payloadOf(t, rmcp.PayloadRAKP4, b))
		if want := (rmcp.RAKP4{Tag: 7, Status: rmcp.StatusInvalidSessionID}); err != nil || a.Status != want.Status ||
			a.Tag != want.Tag || a.ConsoleID != 0 {
			t.Errorf("the right code after a wrong one is answered with %+v, %v", a, err)
		}
		_, err = u.RAKP1(r.ctx)
		wantErr(t, "RAKP Message 1 after a wrong code", err, status(rmcp.PayloadRAKP2, rmcp.StatusInvalidSessionID))
		r.told("root false")
		r.holds(0, 0)
	})
	t.Run("an unknown user's", func(t *testing.T) {
		r := serving(t, view.Config{})
		con := r.console(1)
		sent := taped(con)
		u := r.begun(con, as("nobody"), 1)
		_, err := u.RAKP1(r.ctx)
		wantErr(t, "RAKP Message 1", err, status(rmcp.PayloadRAKP2, rmcp.StatusUnauthorizedName))
		r.users.users["nobody"] = r.users.users["root"]
		r.again(steps[1], 1, sent.out[1], sent.in[1])
	})
}

// A console that misses an answer begins again with the same Open Session Request, as ipmitool does: its ids and tags are
// always the same, and only the random number of its RAKP Message 1 is new.
func TestLoginBegunAgain(t *testing.T) {
	t.Run("before its end", func(t *testing.T) {
		r := serving(t, view.Config{})
		con := r.console(1)
		sent := taped(con)
		u := r.begun(con, as("root"), 2)
		r.again("Open Session Request", 1, sent.out[0], sent.in[0])
		// The console's random number starts 8 bytes into the payload, which starts at 16.
		other := r.engine.Handle(address(1), altered(sent.out[1], 24, 1))
		a, err := rmcp.ParseRAKP2(payloadOf(t, rmcp.PayloadRAKP2, other))
		if err != nil || a.Status != rmcp.StatusOK || a.SystemRandom == u.Hand.SystemRandom {
			t.Errorf("another RAKP Message 1 under the same tag is answered with %+v, %v", a, err)
		}
		u.Hand.ConsoleRandom[0] ^= 1
		before := u.Hand.SystemRandom
		if _, err := u.RAKP1(r.ctx); err != nil {
			t.Fatal(err)
		}
		if u.Hand.SystemRandom == before {
			t.Error("two logins have one random number of the system")
		}
		r.works(r.finished(u))
		r.holds(1, 0)
	})
	t.Run("with its session open", func(t *testing.T) {
		r := serving(t, view.Config{})
		con := r.console(1)
		sent := taped(con)
		first := r.login(con, as("root"))
		b := r.engine.Handle(address(1), sent.out[0])
		a, err := rmcp.ParseOpenResponse(payloadOf(t, rmcp.PayloadOpenResponse, b))
		if err != nil || a.Status != rmcp.StatusOK || a.SystemID == first.ID {
			t.Errorf("it is answered with %+v, %v, want another id than %#x", a, err, first.ID)
		}
		r.holds(1, 1)
		r.works(first)
	})
}

// Consoles of one program give themselves the same ids, so a setup belongs to the address it came from.
func TestConsolesAlike(t *testing.T) {
	r := serving(t, view.Config{})
	var setups []*ipmiclient.Setup
	for port := range uint16(2) {
		setups = append(setups, r.begun(r.console(port+1), as("root"), 1))
	}
	if a, b := setups[0].Hand, setups[1].Hand; a.ConsoleID != b.ConsoleID || a.SystemID == b.SystemID {
		t.Errorf("ids %#x and %#x of consoles %#x and %#x", a.SystemID, b.SystemID, a.ConsoleID, b.ConsoleID)
	}
	var sessions []*ipmiclient.Session
	for _, u := range setups {
		if _, err := u.RAKP1(r.ctx); err != nil {
			t.Fatal(err)
		}
	}
	// Their random numbers are alike too, so the system's alone make the one's login no other's.
	if a, b := setups[0].Hand, setups[1].Hand; a.ConsoleRandom != b.ConsoleRandom || a.SystemRandom == b.SystemRandom {
		t.Errorf("random numbers %x and %x for consoles of %x and %x", a.SystemRandom, b.SystemRandom, a.ConsoleRandom,
			b.ConsoleRandom)
	}
	for _, u := range setups {
		sessions = append(sessions, r.finished(u))
	}
	for _, s := range sessions {
		r.works(s)
	}
	r.holds(2, 0)
}

// No message reaches a setup from an address that did not begin it, and none reaches a session that is open.
func TestSetupsOfOthers(t *testing.T) {
	gone := func(answer uint8) error { return status(answer, rmcp.StatusInvalidSessionID) }
	t.Run("from another address", func(t *testing.T) {
		r := serving(t, view.Config{})
		u, other := r.begun(r.console(1), as("root"), 2), r.begun(r.console(2), as("root"), 0)
		mine := u.Hand
		other.Hand = mine
		_, err := other.RAKP3(r.ctx)
		wantErr(t, "RAKP Message 3", err, gone(rmcp.PayloadRAKP4))
		_, err = other.RAKP1(r.ctx)
		wantErr(t, "RAKP Message 1", err, gone(rmcp.PayloadRAKP2))
		r.works(r.finished(u))
		r.told("root true")
	})
	t.Run("of an open session", func(t *testing.T) {
		r := serving(t, view.Config{})
		con := r.console(1)
		u := r.begun(con, as("root"), 2)
		s := r.finished(u)
		_, err := u.RAKP3(r.ctx) // under another tag than the one that opened it
		wantErr(t, "RAKP Message 3", err, gone(rmcp.PayloadRAKP4))
		_, err = u.RAKP1(r.ctx)
		wantErr(t, "RAKP Message 1", err, gone(rmcp.PayloadRAKP2))
		r.works(s)
		r.told("root true")
		r.holds(1, 0)
	})
	t.Run("of no setup", func(t *testing.T) {
		r := serving(t, view.Config{})
		u := r.begun(r.console(1), as("root"), 1)
		u.Hand.SystemID ^= 1
		_, err := u.RAKP1(r.ctx)
		wantErr(t, "RAKP Message 1", err, gone(rmcp.PayloadRAKP2))
		_, err = u.RAKP3(r.ctx)
		wantErr(t, "RAKP Message 3", err, gone(rmcp.PayloadRAKP4))
	})
}

// What was recorded of a login opens nothing, and what was recorded of a session runs nothing, once its time is past.
func TestReplays(t *testing.T) {
	t.Run("a login from another address", func(t *testing.T) {
		r := serving(t, view.Config{Suites: []view.Suite{{ID: 1}}})
		con := r.console(1)
		sent := taped(con)
		r.works(r.login(con, under(1, as("root"))))
		a, err := rmcp.ParseOpenResponse(payloadOf(t, rmcp.PayloadOpenResponse, r.engine.Handle(address(2), sent.out[0])))
		if err != nil || a.Status != rmcp.StatusOK {
			t.Fatalf("Open Session Response %+v, %v", a, err)
		}
		// Both messages have the system's id 4 bytes into the payload, which starts at 16.
		var last []byte
		for _, b := range sent.out[1:3] {
			b = slices.Clone(b)
			copy(b[20:], le32(a.SystemID))
			last = r.engine.Handle(address(2), b)
		}
		four, err := rmcp.ParseRAKP4(payloadOf(t, rmcp.PayloadRAKP4, last))
		if err != nil || four.Status != rmcp.StatusInvalidCheckValue {
			t.Errorf("RAKP Message 4 %+v, %v", four, err)
		}
		r.holds(1, 0)
		r.told("root true", "root false")
	})
	for name, over := range map[string]func(*rig, *ipmiclient.Session) error{
		"Close Session": func(r *rig, s *ipmiclient.Session) error { return s.Close(r.ctx) },
		"the timeout":   func(r *rig, _ *ipmiclient.Session) error { r.clk.Advance(time.Minute); return nil },
		"End":           func(r *rig, _ *ipmiclient.Session) error { r.engine.End(); return nil },
	} {
		t.Run("a session after "+name, func(t *testing.T) {
			r := serving(t, view.Config{})
			con := r.console(1)
			sent := taped(con)
			s := r.login(con, as("root"))
			r.works(s)
			if err := over(r, s); err != nil {
				t.Fatal(err)
			}
			r.holds(0, 0)
			r.engine.Handle(address(1), sent.out[2])
			if b := r.engine.Handle(address(1), sent.out[3]); b != nil {
				t.Errorf("the command runs again: %d bytes", len(b))
			}
			r.dropped(view.Dropped{Session: 1})
			r.holds(0, 0)
			r.told("root true")
		})
	}
}

// Logins that are never finished are bounded in number and in time, and hold no session's place.
func TestUnfinishedLogins(t *testing.T) {
	const most = 64
	t.Run("in number", func(t *testing.T) {
		r := serving(t, view.Config{Sessions: 2})
		first := r.begun(r.console(1), as("root"), 1)
		done := r.login(r.console(2), as("root"))
		open := func(port uint16) {
			t.Helper()
			if a := r.opens(port, proposing(17)); a.Status != rmcp.StatusOK {
				t.Fatalf("the setup from port %d is refused with %#x", port, uint8(a.Status))
			}
		}
		for i := range uint16(most - 1) {
			open(100 + i)
		}
		r.holds(1, most)
		if _, err := first.RAKP1(r.ctx); err != nil {
			t.Errorf("the oldest of %d setups, with one that is over beside them: %v", most, err)
		}
		open(1000)
		_, err := first.RAKP3(r.ctx)
		wantErr(t, "the oldest setup, once there is another", err, status(rmcp.PayloadRAKP4, rmcp.StatusInvalidSessionID))
		r.holds(1, most)
		r.works(done)
		r.works(r.login(r.console(3), as("root")))
	})
	t.Run("in time", func(t *testing.T) {
		r := serving(t, view.Config{Timeout: 10 * time.Second})
		kept, lost := r.begun(r.console(1), as("root"), 1), r.begun(r.console(2), as("root"), 1)
		r.clk.Advance(10*time.Second - 1)
		for _, u := range []*ipmiclient.Setup{kept, lost} {
			if _, err := u.RAKP1(r.ctx); err != nil {
				t.Errorf("a setup just before the timeout: %v", err)
			}
		}
		r.works(r.finished(kept))
		r.clk.Advance(1)
		r.holds(1, 0)
		_, err := lost.RAKP3(r.ctx)
		wantErr(t, "a setup at the timeout", err, status(rmcp.PayloadRAKP4, rmcp.StatusInvalidSessionID))
	})
}

// Each login that opens a session is told of with how many there are, and is answered only where that says so, though its
// session is open either way.
func TestOpened(t *testing.T) {
	var told []int
	answered := true
	var r *rig
	r = serving(t, view.Config{Opened: func(n int) bool {
		if got := r.engine.Counts().Sessions; got != n { // it holds no lock of the engine's
			t.Errorf("told of %d sessions with %d open", n, got)
		}
		told = append(told, n)
		return answered
	}})
	c := r.console(1)
	r.login(c, as("root"))
	if _, err := c.Login(r.ctx, wrong(as("root"))); err == nil {
		t.Error("a login without the password holds")
	}
	answered = false
	_, err := c.Login(r.ctx, as("oper"))
	wantErr(t, "a login not to be answered", err, ipmiclient.ErrSilent)
	if !slices.Equal(told, []int{1, 2}) {
		t.Errorf("told of %v sessions, want 1 and then 2", told)
	}
	r.holds(2, 0)
}

func wrong(l ipmiclient.Login) ipmiclient.Login {
	l.Password = "not it"
	return l
}
