// SPDX-License-Identifier: BSD-3-Clause

package ipmi_test

import (
	"bytes"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/internal/rmcp"
	"github.com/sineferro/tyto/testing/ipmiclient"
	view "github.com/sineferro/tyto/view/ipmi"
)

// infoOf is the answer to Get Session Info asked in a session.
func (r *rig) infoOf(s *ipmiclient.Session, data ...byte) []byte {
	r.t.Helper()
	m, err := s.Command(r.ctx, app, getSessionInfo, data...)
	if err != nil {
		r.t.Errorf("Get Session Info of %x: %v", data, err)
	}
	return m.Data
}

// handleOf is the handle of a session, which its own Get Session Info starts with.
func (r *rig) handleOf(s *ipmiclient.Session) byte {
	r.t.Helper()
	got := r.infoOf(s, 0)
	if len(got) != 18 || got[0] == 0 || got[0] > got[1] {
		r.t.Fatalf("Get Session Info is %x", got)
	}
	return got[0]
}

func TestSessions(t *testing.T) {
	t.Run("T-IPMI-005", func(t *testing.T) {
		for _, c := range []struct {
			name   string
			cfg    view.Config
			most   int
			status rmcp.Status
		}{
			{"default", view.Config{}, 15, rmcp.StatusNoResources},
			{"stated", view.Config{Sessions: 2, Statuses: stated}, 2, stated.NoResources},
		} {
			t.Run(c.name, func(t *testing.T) {
				r := serving(t, c.cfg)
				con := r.console(1)
				var all []*ipmiclient.Session
				// Get Session Info starts with a handle, the places there are and the sessions open.
				counts := func(open int) {
					t.Helper()
					if got := r.infoOf(all[0], 0); len(got) < 3 || got[0] == 0 || int(got[1]) != c.most || int(got[2]) != open {
						t.Errorf("Get Session Info is %x, want %d of %d sessions", got, open, c.most)
					}
				}
				for i := range c.most {
					all = append(all, r.login(con, as("root")))
					counts(i + 1)
				}
				_, err := con.Login(r.ctx, as("root"))
				wantErr(t, "one session more", err, status(rmcp.PayloadOpenResponse, c.status))
				counts(c.most)
				if err := all[1].Close(r.ctx); err != nil {
					t.Error(err)
				}
				counts(c.most - 1)
				_, err = all[1].Command(r.ctx, probes, 1)
				wantErr(t, "a command in the closed session", err, ipmiclient.ErrSilent)
				r.works(r.login(con, as("root")))
				counts(c.most)
			})
		}
	})
	t.Run("T-IPMI-006", func(t *testing.T) {
		for _, c := range []struct {
			name string
			cfg  view.Config
			idle time.Duration
		}{
			{"default", view.Config{Sessions: 2}, time.Minute},
			{"stated", view.Config{Sessions: 2, Timeout: 5 * time.Minute}, 5 * time.Minute},
		} {
			t.Run(c.name, func(t *testing.T) {
				r := serving(t, c.cfg)
				con := r.console(1)
				idle, kept := r.login(con, as("root")), r.login(con, as("root"))
				open := func(want byte) {
					t.Helper()
					if got := r.infoOf(kept, 0); len(got) < 3 || got[2] != want {
						t.Errorf("Get Session Info is %x, want %d sessions open", got, want)
					}
				}
				r.clk.Advance(c.idle - 1)
				open(2)
				r.clk.Advance(1)
				r.holds(1, 0)
				open(1)
				_, err := idle.Command(r.ctx, probes, 1)
				wantErr(t, "a command in the idle session", err, ipmiclient.ErrSilent)
				r.dropped(view.Dropped{Session: 1})
				r.works(r.login(con, as("root")))
				open(2)
			})
		}
	})
}

// The place of a login is free when it begins and may be taken when it ends, whose password was right all the same.
func TestLastPlaceTaken(t *testing.T) {
	r := serving(t, view.Config{Sessions: 1, Statuses: stated})
	con := r.console(1)
	first, second := r.begun(con, as("root"), 2), r.begun(con, as("oper"), 2)
	guess := as("viewer")
	guess.Password = "guess"
	wrong := r.begun(con, guess, 1)
	_, err := wrong.RAKP1(r.ctx)
	wantErr(t, "RAKP Message 2", err, rmcp.ErrIntegrity)
	s := r.finished(first)
	_, err = second.RAKP3(r.ctx)
	wantErr(t, "the second login", err, status(rmcp.PayloadRAKP4, stated.NoResources))
	r.holds(1, 1)
	r.told("root true", "oper true")
	r.works(s)
	// A wrong password is told of as one, a place or none.
	_, err = wrong.RAKP3(r.ctx)
	wantErr(t, "a login with a wrong password", err, status(rmcp.PayloadRAKP4, stated.Integrity))
	r.told("root true", "oper true", "viewer false")
}

// Nothing but a packet that passes its checks keeps a session open: not one that fails them, nor one of a payload type that is
// not served, nor what comes from its address outside a session.
func TestIdleUnderNoise(t *testing.T) {
	r := serving(t, view.Config{})
	s := r.login(r.console(1), as("root"))
	r.works(s)
	good := sealed(s.Seal(rmcp.PayloadIPMI, message(probes, 1)))
	ask := message(app, getCapabilities, 0x8e, 4)
	r.clk.Advance(time.Minute - 1)
	for _, c := range []struct {
		name     string
		datagram []byte
		answered bool
	}{
		{"a packet of a wrong code", altered(good, -1, 1), false},
		{"a packet of Serial over LAN", sealed(s.Seal(rmcp.PayloadSOL, []byte{1, 0, 0, 0})), false},
		{"a ping", sealed(rmcp.Encode(rmcp.Ping{Tag: 1})), true},
		{"a 1.5 command outside a session", sealed(rmcp.Encode(rmcp.Legacy{Payload: ask})), true},
		{"a command outside a session", sealed(rmcp.Encode(rmcp.Packet{Payload: ask})), true},
		{"an Open Session Request", packet(rmcp.PayloadOpenRequest, proposing(17)), true},
	} {
		if got := r.engine.Handle(address(1), c.datagram); (got != nil) != c.answered {
			t.Errorf("%s is given %d bytes", c.name, len(got))
		}
	}
	r.holds(1, 1)
	r.clk.Advance(1)
	r.holds(0, 1)
	r.dropped(view.Dropped{Integrity: 1, Unserved: 1})
}

// A packet that passes its session's checks is its console's, whatever the message in it is: it keeps the session open, moves
// it to the address it came from and takes its number.
func TestOwnPacketsOfBadMessages(t *testing.T) {
	for name, payload := range map[string][]byte{
		"a wrong checksum":                altered(message(probes, 1), -1, 1),
		"a response":                      message(probes|1, 1, 0),
		"a message for another responder": elsewhere(probes, 1),
	} {
		t.Run(name, func(t *testing.T) {
			r := serving(t, view.Config{})
			s := r.login(r.console(1), as("root"))
			r.clk.Advance(time.Minute - 1)
			other := r.login(r.console(9), as("root"))
			b := sealed(s.Seal(rmcp.PayloadIPMI, payload))
			for range 2 {
				if got := r.engine.Handle(address(2), b); got != nil {
					t.Errorf("it is answered with %d bytes", len(got))
				}
			}
			if d := r.engine.Counts().Dropped; d.Sequence != 1 || d.Malformed+d.Unserved != 1 {
				t.Errorf("sent twice, it is dropped as %+v, want its number refused the second time", d)
			}
			r.clk.Advance(1)
			r.holds(2, 0)
			got := r.infoOf(other, append([]byte{0xff}, le32(s.ID)...)...)
			if len(got) != 18 || !bytes.Equal(got[16:], []byte{2, 0}) {
				t.Errorf("Get Session Info is %x, want port 2", got)
			}
		})
	}
}

func TestSessionInfo(t *testing.T) {
	r := serving(t, view.Config{Channel: 5, Sessions: 4, Codes: view.Codes{Length: 0xe7, Field: 0xec}})
	first := r.login(r.consoleAt(address(0x1234), "one"), as("oper"))
	second := r.login(r.consoleAt(netip.MustParseAddrPort("[::ffff:198.51.100.9]:623"), "two"), as("root"))
	third := r.login(r.consoleAt(netip.MustParseAddrPort("[2001:db8::1]:40000"), "three"), as("viewer"))
	if _, err := first.SetPrivilege(r.ctx, operator); err != nil {
		t.Fatal(err)
	}
	h1, h2, h3 := r.handleOf(first), r.handleOf(second), r.handleOf(third)
	free := 1 + 2 + 3 + 4 - h1 - h2 - h3 // of the 4 handles there are
	// Handle, places, sessions, user id, level, RMCP+ and channel, then the console's address, MAC address and port.
	one := []byte{h1, 4, 3, 3, 3, 0x15, 192, 0, 2, 7, 0, 0, 0, 0, 0, 0, 0x34, 0x12}
	two := []byte{h2, 4, 3, 2, 2, 0x15, 198, 51, 100, 9, 0, 0, 0, 0, 0, 0, 0x6f, 0x02}
	three := []byte{h3, 4, 3, 4, 2, 0x15, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0x40, 0x9c}
	for _, c := range []struct {
		name string
		in   *ipmiclient.Session
		ask  []byte
		want []byte
		code uint8
	}{
		{"its own", first, []byte{0}, one, 0},
		{"its own, over IPv4 mapped in IPv6", second, []byte{0}, two, 0},
		{"its own, over IPv6", third, []byte{0}, three, 0},
		{"a place that is free", first, []byte{4}, []byte{0, 4, 3}, 0},
		{"past the last place", first, []byte{5}, nil, 0xec},
		{"by handle", first, []byte{0xfe, h2}, two, 0},
		{"by a handle of none", first, []byte{0xfe, free}, nil, 0xec},
		{"by the null handle", first, []byte{0xfe, 0}, nil, 0x88},
		{"by a handle past the last place", first, []byte{0xfe, 5}, nil, 0x88},
		{"by id", first, append([]byte{0xff}, le32(second.ID)...), two, 0},
		{"by an id of none", first, append([]byte{0xff}, le32(second.ID^1)...), nil, 0xec},
		{"by the null id", first, append([]byte{0xff}, le32(0)...), nil, 0x87},
		{"nothing", first, nil, nil, 0xe7},
		{"its own and more", first, []byte{0, 0}, nil, 0xe7},
		{"by handle without one", first, []byte{0xfe}, nil, 0xe7},
		{"by half an id", first, []byte{0xff, 1, 2}, nil, 0xe7},
	} {
		m, err := c.in.Command(r.ctx, app, getSessionInfo, c.ask...)
		if m.Completion != c.code || !bytes.Equal(m.Data, c.want) || (err == nil) != (c.code == 0) {
			t.Errorf("%s: %#x %x, %v, want %#x %x", c.name, m.Completion, m.Data, err, c.code, c.want)
		}
	}
	// A console walks the sessions by number until it has seen as many as there may be, in no order it can rely on.
	walk := func(want ...byte) {
		t.Helper()
		var got []byte
		for n := range want {
			got = append(got, r.infoOf(first, byte(n+1))[0])
		}
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("the sessions by number have the handles %d, want %d", got, want)
		}
	}
	walk(h1, h2, h3)
	if err := second.Close(r.ctx); err != nil {
		t.Error(err)
	}
	walk(h1, h3)
	next := r.login(r.console(1), as("root"))
	walk(h1, h3, r.handleOf(next))
}

// A session is its id's and its keys', not its address's: what comes from another is answered there. But nothing moves it
// that is not its own console's, and new.
func TestConsoleMoves(t *testing.T) {
	r := serving(t, view.Config{})
	s, other := r.login(r.console(1), as("root")), r.login(r.console(9), as("root"))
	at := func(port byte) {
		t.Helper()
		got := r.infoOf(other, append([]byte{0xff}, le32(s.ID)...)...)
		if len(got) != 18 || !bytes.Equal(got[16:], []byte{port, 0}) {
			t.Errorf("Get Session Info is %x, want port %d", got, port)
		}
	}
	good := sealed(s.Seal(rmcp.PayloadIPMI, message(probes, 1)))
	if got := r.engine.Handle(address(3), altered(good, -1, 1)); got != nil {
		t.Errorf("a packet of a wrong code is given %d bytes", len(got))
	}
	at(1)
	if r.engine.Handle(address(2), good) == nil {
		t.Error("no answer at the new address")
	}
	at(2)
	if got := r.engine.Handle(address(3), good); got != nil {
		t.Errorf("a packet that came before is given %d bytes", len(got))
	}
	at(2)
}

// Any session may close itself, and none below administrator another, however low that one is.
func TestCloseSession(t *testing.T) {
	cfg := view.Config{Limit: oem, Codes: view.Codes{Privilege: 0xe4, Length: 0xe7, Field: 0xec}}
	closes := func(t *testing.T, r *rig, s *ipmiclient.Session, data []byte, want uint8) {
		t.Helper()
		before := r.engine.Counts().Sessions
		m, err := s.Command(r.ctx, app, closeSession, data...)
		if m.Completion != want || (err == nil) != (want == 0) || len(m.Data) != 0 {
			t.Errorf("%#x %x, %v, want %#x", m.Completion, m.Data, err, want)
		}
		if want == 0 {
			before--
		}
		if got := r.engine.Counts().Sessions; got != before {
			t.Errorf("%d sessions are left, want %d", got, before)
		}
	}
	for level := callback; level <= oem; level++ {
		for _, byHandle := range []bool{false, true} {
			t.Run(fmt.Sprintf("at level %d, by handle %v", level, byHandle), func(t *testing.T) {
				r := serving(t, cfg)
				r.users.users["root"] = view.User{ID: 2, Key: mustKey(t, passwordOf("root")), Limit: oem}
				con := r.console(1)
				// The other is at the far end from this one's level, so that the two are not merely compared.
				others, code := callback, uint8(0xe4)
				if level >= administrator {
					others, code = oem, 0
				}
				other := r.raised(con, asking(0x10|rmcp.Role(others), as("root")), others)
				s := r.raised(con, asking(0x10|rmcp.Role(level), as("root")), level)
				name := func(x *ipmiclient.Session) []byte { return le32(x.ID) }
				if byHandle {
					// Read by another, since a session at callback level may not ask.
					watch := r.login(con, as("viewer"))
					name = func(x *ipmiclient.Session) []byte {
						return []byte{0, 0, 0, 0, r.infoOf(watch, append([]byte{0xff}, le32(x.ID)...)...)[0]}
					}
				}
				closes(t, r, s, name(other), code)
				closes(t, r, s, name(s), 0)
			})
		}
	}
	for _, c := range []struct {
		name  string
		level ipmi.Privilege
		data  func(*ipmiclient.Session) []byte
		code  uint8
	}{
		{"an id of none", administrator, func(s *ipmiclient.Session) []byte { return le32(s.ID ^ 1) }, 0x87},
		{"the null id", administrator, func(*ipmiclient.Session) []byte { return le32(0) }, 0x87},
		{"a handle of none", administrator, func(*ipmiclient.Session) []byte { return []byte{0, 0, 0, 0, 200} }, 0x88},
		// One that may not close another is not told which there are.
		{"an id of none, from below", operator, func(s *ipmiclient.Session) []byte { return le32(s.ID ^ 1) }, 0xe4},
		{"a handle of none, from below", operator, func(*ipmiclient.Session) []byte { return []byte{0, 0, 0, 0, 200} }, 0xe4},
		{"an id and a handle", administrator, func(s *ipmiclient.Session) []byte { return append(le32(s.ID), 1) }, 0xec},
		{"half an id", administrator, func(*ipmiclient.Session) []byte { return []byte{1, 2} }, 0xe7},
		{"more than a handle", administrator, func(*ipmiclient.Session) []byte { return make([]byte, 6) }, 0xe7},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := serving(t, cfg)
			s := r.raised(r.console(1), as("root"), c.level)
			closes(t, r, s, c.data(s), c.code)
		})
	}
}

// End is a restart of the surface: no session and no login outlives it, and new ones are not those that were.
func TestEnd(t *testing.T) {
	r := serving(t, view.Config{})
	con := r.console(1)
	old, half := r.login(con, as("root")), r.begun(con, as("root"), 2)
	if b := r.engine.Handle(address(1), []byte("noise")); b != nil {
		t.Errorf("noise is given %d bytes", len(b))
	}
	r.holds(1, 1)
	r.engine.End()
	r.holds(0, 0)
	_, err := old.Command(r.ctx, probes, 1)
	wantErr(t, "a command in a session that ended", err, ipmiclient.ErrSilent)
	_, err = half.RAKP3(r.ctx)
	wantErr(t, "a login that ended", err, status(rmcp.PayloadRAKP4, rmcp.StatusInvalidSessionID))
	r.dropped(view.Dropped{Malformed: 1, Session: 1})
	next := r.login(con, as("root"))
	r.works(next)
	if next.ID == old.ID {
		t.Error("the new session has the id of the old")
	}
}

// Ended ends what opened before it rose, whoever asks first, and nothing while it stands.
func TestEnded(t *testing.T) {
	var ended atomic.Uint64
	ended.Store(3)
	r := serving(t, view.Config{Ended: ended.Load})
	con := r.console(1)
	old, half := r.login(con, as("root")), r.begun(con, as("root"), 2)
	r.works(old)
	r.holds(1, 1)
	ended.Add(1)
	r.holds(0, 0)
	_, err := half.RAKP3(r.ctx)
	wantErr(t, "a login that ended", err, status(rmcp.PayloadRAKP4, rmcp.StatusInvalidSessionID))
	old = r.login(con, as("root"))
	ended.Add(2)
	_, err = old.Command(r.ctx, probes, 1)
	wantErr(t, "a command in a session that ended", err, ipmiclient.ErrSilent)
	r.login(con, as("root"))
	now := ended.Swap(3) // as one who asked before it rose has it later
	r.holds(1, 0)
	ended.Store(now)
	r.holds(1, 0)
	half = r.begun(con, as("root"), 2)
	r.users.onLogin = func() { ended.Add(1) }
	_, _ = half.RAKP3(r.ctx)
	r.holds(0, 0)
}

// What can take a session or a setup away while the engine has called out of itself. It is all one whether Counts came to see
// the time pass.
var meanwhile = map[string]func(*rig){
	"End":                         func(r *rig) { r.engine.End() },
	"the timeout":                 func(r *rig) { r.clk.Advance(time.Minute) },
	"the timeout, seen by Counts": func(r *rig) { r.clk.Advance(time.Minute); r.engine.Counts() },
}

// A command whose session goes while it runs is answered all the same.
func TestSessionGoesMeanwhile(t *testing.T) {
	for name, goes := range meanwhile {
		t.Run(name, func(t *testing.T) {
			var r *rig
			r = serving(t, view.Config{Handlers: map[view.Command]view.Handler{{NetFn: probes, Number: 1}: {Level: callback,
				Run: func(view.Request) (uint8, []byte) {
					goes(r)
					return 0, []byte{byte(r.engine.Counts().Sessions), 0x5a}
				}}}})
			s := r.login(r.console(1), as("root"))
			if m, err := s.Command(r.ctx, probes, 1); err != nil || !bytes.Equal(m.Data, []byte{0, 0x5a}) {
				t.Errorf("the command is answered with %x, %v", m.Data, err)
			}
			_, err := s.Command(r.ctx, probes, 1)
			wantErr(t, "the next command", err, ipmiclient.ErrSilent)
		})
	}
}

// A login whose setup goes while the accounts are called opens nothing.
func TestSetupGoesMeanwhile(t *testing.T) {
	rakp1 := func(r *rig, u *ipmiclient.Setup) error { _, err := u.RAKP1(r.ctx); return err }
	rakp3 := func(r *rig, u *ipmiclient.Setup) error { _, err := u.RAKP3(r.ctx); return err }
	for _, c := range []struct {
		name  string
		steps int // before the call
		hook  func(*roster) *func()
		step  func(*rig, *ipmiclient.Setup) error
		want  error
		told  []string
	}{
		{"User at RAKP Message 1", 1, func(a *roster) *func() { return &a.onUser }, rakp1,
			status(rmcp.PayloadRAKP2, rmcp.StatusInvalidSessionID), nil},
		{"User at RAKP Message 3", 2, func(a *roster) *func() { return &a.onUser }, rakp3,
			status(rmcp.PayloadRAKP4, rmcp.StatusInvalidSessionID), nil},
		{"Login at RAKP Message 3", 2, func(a *roster) *func() { return &a.onLogin }, rakp3,
			status(rmcp.PayloadRAKP4, rmcp.StatusInvalidSessionID), []string{"root true"}},
		{"Login at a console's refusal", 2, func(a *roster) *func() { return &a.onLogin },
			func(r *rig, u *ipmiclient.Setup) error {
				refusal := rmcp.RAKP3{Status: rmcp.StatusInvalidCheckValue, SystemID: u.Hand.SystemID}
				if b := r.engine.Handle(address(1), packet(rmcp.PayloadRAKP3, refusal)); b != nil {
					return fmt.Errorf("an answer of %d bytes", len(b))
				}
				return nil
			}, nil, []string{"root false"}},
	} {
		for name, goes := range meanwhile {
			t.Run(c.name+", "+name, func(t *testing.T) {
				r := serving(t, view.Config{})
				u := r.begun(r.console(1), as("root"), c.steps)
				*c.hook(r.users) = func() { goes(r) }
				wantErr(t, "the answer", c.step(r, u), c.want)
				r.holds(0, 0)
				r.told(c.told...)
			})
		}
	}
}

// A session is idle from when it opened, not from when the message that opened it came.
func TestSlowAccounts(t *testing.T) {
	r := serving(t, view.Config{})
	u := r.begun(r.console(1), as("root"), 2)
	r.users.onLogin = func() { r.clk.Advance(time.Minute / 2) }
	s := r.finished(u)
	r.clk.Advance(time.Minute - 1)
	r.holds(1, 0)
	r.works(s)
}

// One goroutine has the datagrams while others end the sessions and read the counts. The race detector judges it. Each round
// has End begin beside another step of a login and the commands after it.
func TestEndDuringDatagrams(t *testing.T) {
	r := serving(t, view.Config{Sessions: 3})
	con := r.console(1)
	end, ended, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var others sync.WaitGroup
	stop := sync.OnceFunc(func() {
		close(end)
		close(done)
		others.Wait()
	})
	defer stop()
	others.Go(func() {
		for range end {
			r.engine.End()
			ended <- struct{}{}
		}
	})
	others.Go(func() {
		for {
			if c := r.engine.Counts(); c.Sessions > 3 || c.Setups > 64 {
				t.Errorf("%+v", c)
			}
			select {
			case <-done:
				return
			default:
			}
		}
	})
	for round := range 400 {
		u := r.begun(con, as("root"), 0)
		var s *ipmiclient.Session
		// Where End begins beside the commands they go on until it has closed the session, so that it lands anywhere in one.
		commands := func() error {
			for {
				if _, err := s.SetPrivilege(r.ctx, administrator); err != nil || round%5 != 3 {
					return err
				}
			}
		}
		for i, step := range []func() error{
			func() error { _, err := u.Open(r.ctx); return err },
			func() error { _, err := u.RAKP1(r.ctx); return err },
			func() error {
				_, err := u.RAKP3(r.ctx)
				if err == nil {
					s, err = u.Session()
				}
				return err
			}, commands, func() error { return s.Close(r.ctx) },
		} {
			if i == round%5 {
				end <- struct{}{}
			}
			err := step()
			if err == nil {
				continue
			}
			if i < round%5 {
				t.Fatalf("step %d, with End to come at step %d: %v", i, round%5, err)
			}
			if !errors.As(err, new(ipmiclient.StatusError)) && !errors.Is(err, ipmiclient.ErrSilent) &&
				!errors.As(err, new(ipmiclient.CompletionError)) {
				t.Errorf("step %d, with End at step %d: %v", i, round%5, err)
			}
			break
		}
		<-ended
	}
	stop()
	r.holds(0, 0)
	r.works(r.login(con, as("root")))
}

// exchanged has two consoles go through an exchange with an engine of the seed, and gives what it answered.
func exchanged(t *testing.T, seed string) [][]byte {
	t.Helper()
	r := serving(t, view.Config{Seed: []byte(seed), Timeout: 10 * time.Second, HideUsers: true})
	one, two := r.console(1), r.console(2)
	first, second := taped(one), taped(two)
	if _, err := one.Capabilities(r.ctx, administrator); err != nil {
		t.Error(err)
	}
	a := r.login(one, as("root"))
	b := r.login(two, under(3, as("oper")))
	for range 3 {
		r.clk.Advance(4 * time.Second)
		r.infoOf(a, 0)
	}
	_, err := b.Command(r.ctx, probes, 1)
	wantErr(t, "a command in the idle session", err, ipmiclient.ErrSilent)
	u := r.begun(two, as("nobody"), 1)
	_, err = u.RAKP1(r.ctx)
	wantErr(t, "an unknown user", err, rmcp.ErrIntegrity)
	r.works(r.login(two, as("root")))
	if err := a.Close(r.ctx); err != nil {
		t.Error(err)
	}
	return append(first.in, second.in...)
}

func TestDeterminism(t *testing.T) {
	t.Run("T-IPMI-081", func(t *testing.T) {
		one, same, other := exchanged(t, "one seed"), exchanged(t, "one seed"), exchanged(t, "one seed more")
		if len(one) < 2 || !slices.EqualFunc(one, same, bytes.Equal) {
			t.Errorf("%d answers and %d, want the same", len(one), len(same))
		}
		// The first answer is the capabilities, which hold nothing drawn.
		for i := 1; i < min(len(one), len(other)); i++ {
			if bytes.Equal(one[i], other[i]) {
				t.Errorf("answer %d does not depend on the seed", i)
			}
		}
	})
}

// No two packets share an initialization vector, whichever session they are of.
func TestInitializationVectors(t *testing.T) {
	r := serving(t, view.Config{})
	seen := map[string]bool{}
	for port := range uint16(2) {
		con := r.console(port + 1)
		s := r.login(con, as("root"))
		got := taped(con)
		for range 5 {
			r.works(s)
		}
		for _, b := range got.in {
			d, err := rmcp.Decode(b, len(b))
			if err != nil {
				t.Fatal(err)
			}
			seen[string(d.(rmcp.Packet).Payload[:16])] = true
		}
	}
	if len(seen) != 10 {
		t.Errorf("%d initialization vectors in 10 packets", len(seen))
	}
}

func TestNoSeed(t *testing.T) {
	var random [2][16]byte
	for i := range random {
		r := serving(t, view.Config{Seed: []byte{}})
		random[i] = r.begun(r.console(1), as("root"), 2).Hand.SystemRandom
	}
	if random[0] == random[1] {
		t.Error("two engines without a seed draw the same random number")
	}
}

// Neither what the engine sends nor what it and its users print as holds a password.
func TestPasswordsAreNotTold(t *testing.T) {
	r := serving(t, view.Config{Suites: []view.Suite{{ID: 0}, {ID: 1}, {ID: 17}}})
	con := r.console(1)
	got := taped(con)
	for _, id := range []uint8{0, 1, 17} {
		r.works(r.login(con, under(id, as("root"))))
	}
	printed := []string{fmt.Sprintf("%+v %#v", r.engine, r.engine), fmt.Sprintf("%+v %#v", r.users.users["root"], r.users)}
	for _, b := range got.in {
		printed = append(printed, string(b))
	}
	secret := passwordOf("root")
	_, literal, _ := strings.Cut(fmt.Sprintf("%#v", []byte(secret)), "{")
	forms := []string{secret, fmt.Sprintf("%x", secret), strings.Trim(fmt.Sprintf("%d", []byte(secret)), "[]"),
		strings.Trim(literal, "}")}
	for _, s := range printed {
		for _, form := range forms {
			if strings.Contains(s, form) {
				t.Error("a password is told")
			}
		}
	}
}
