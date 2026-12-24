// SPDX-License-Identifier: BSD-3-Clause

package ipmi_test

import (
	"bytes"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/internal/rmcp"
	"github.com/sineferro/tyto/testing/ipmiclient"
	view "github.com/sineferro/tyto/view/ipmi"
)

// message is a request as a console writes it.
func message(netFn, command uint8, data ...byte) []byte {
	return sealed(rmcp.Message{To: 0x20, From: 0x81, NetFn: netFn, Sequence: 5, Command: command, Data: data}.MarshalBinary())
}

// raised is a session of the login at a level, or at the level it starts with where that is lower still.
func (r *rig) raised(c *ipmiclient.Client, l ipmiclient.Login, level ipmi.Privilege) *ipmiclient.Session {
	r.t.Helper()
	s := r.login(c, l)
	if level > user {
		if got, err := s.SetPrivilege(r.ctx, level); err != nil || got != level {
			r.t.Errorf("level %d: %d, %v", level, got, err)
		}
	}
	return s
}

// A session runs the commands of its level and those below, at whatever level up to its user's it is set to.
func TestPrivilege(t *testing.T) {
	for limit := callback; limit <= oem; limit++ {
		t.Run(fmt.Sprintf("a user of level %d", limit), func(t *testing.T) {
			r := serving(t, view.Config{Limit: oem, Codes: view.Codes{Privilege: 0xe4}})
			r.users.users["root"] = view.User{ID: 2, Key: mustKey(t, passwordOf("root")), Limit: limit}
			s := r.login(r.console(1), asking(0x15, as("root")))
			runs := func(level ipmi.Privilege) {
				t.Helper()
				for need := callback; need <= oem; need++ {
					m, err := s.Command(r.ctx, probes, uint8(need))
					if need <= level {
						if err != nil || !bytes.Equal(m.Data, []byte{byte(need)}) {
							t.Errorf("at level %d a command of level %d: %x, %v", level, need, m.Data, err)
						}
					} else if !errors.Is(err, code(0xe4)) || len(m.Data) != 0 {
						t.Errorf("at level %d a command of level %d: %x, %v, want 0xe4", level, need, m.Data, err)
					}
				}
			}
			runs(min(limit, user)) // a session starts no higher
			if limit == callback {
				return
			}
			for level := user; level <= oem; level++ {
				got, err := s.SetPrivilege(r.ctx, level)
				if level > limit {
					wantErr(t, "a level over the user's", err, code(0x81))
				} else if err != nil || got != level {
					t.Errorf("level %d: %d, %v", level, got, err)
				}
				runs(min(level, limit))
			}
			if _, err := s.SetPrivilege(r.ctx, user); err != nil {
				t.Error(err)
			}
			runs(user)
		})
	}
	t.Run("of one session alone", func(t *testing.T) {
		r := serving(t, view.Config{})
		con := r.console(1)
		low, high := r.login(con, as("root")), r.raised(con, as("root"), administrator)
		for s, want := range map[*ipmiclient.Session]ipmi.Privilege{low: user, high: administrator} {
			if got, err := s.SetPrivilege(r.ctx, 0); err != nil || got != want {
				t.Errorf("a session of two is at level %d, %v, want %d", got, err, want)
			}
		}
	})
	t.Run("the channel's limit", func(t *testing.T) {
		r := serving(t, view.Config{Limit: operator})
		s := r.raised(r.console(1), as("root"), operator)
		_, err := s.SetPrivilege(r.ctx, administrator)
		wantErr(t, "a level over the channel's", err, code(0x81))
	})
	t.Run("a level overridden", func(t *testing.T) {
		r := serving(t, view.Config{Levels: map[view.Command]ipmi.Privilege{{NetFn: probes, Number: 4}: user,
			{NetFn: probes, Number: 1}: operator, {NetFn: app, Number: getSessionInfo}: operator,
			{NetFn: 0x2c, Number: 1}: user}})
		s := r.login(r.console(1), as("root"))
		if _, err := s.Command(r.ctx, probes, 4); err != nil {
			t.Errorf("a command lowered to the session's level: %v", err)
		}
		raised := []view.Command{{NetFn: probes, Number: 1}, {NetFn: app, Number: getSessionInfo}}
		for _, c := range raised {
			_, err := s.Command(r.ctx, c.NetFn, c.Number, 0)
			wantErr(t, "a command raised over it", err, code(0xd4))
		}
		if _, err := s.SetPrivilege(r.ctx, operator); err != nil {
			t.Error(err)
		}
		for _, c := range raised {
			if _, err := s.Command(r.ctx, c.NetFn, c.Number, 0); err != nil {
				t.Errorf("a command at the level it is raised to: %v", err)
			}
		}
		_, err := s.Command(r.ctx, 0x2c, 1, 0x51)
		wantErr(t, "a command that has a level and is not served", err, code(0xc1))
	})
}

// A session's limit is the least of four, each of which is the least here once or more.
func TestSessionLimit(t *testing.T) {
	for _, c := range []struct {
		name           string
		channel, suite ipmi.Privilege
		login          ipmiclient.Login
		start, limit   ipmi.Privilege
		held           bool // to the limit of the suite
	}{
		{"none under an administrator", 0, 0, as("root"), user, administrator, false},
		{"asked for", 0, 0, asking(0x13, as("root")), user, operator, false},
		{"asked for as callback", 0, 0, asking(0x11, as("root")), callback, callback, false},
		{"the user's", 0, 0, as("oper"), user, operator, false},
		{"the user's, with which it was looked up", 0, 0, asking(0x03, as("oper")), user, operator, false},
		{"the channel's", user, 0, as("root"), user, user, false},
		{"the channel's, as callback", callback, 0, as("root"), callback, callback, false},
		{"the cipher suite's", 0, operator, as("root"), user, operator, true},
		{"over the cipher suite's, to which none is held", 0, operator, as("root"), user, administrator, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := serving(t, view.Config{Limit: c.channel, Suites: []view.Suite{{ID: 17, Limit: c.suite}}, SuiteLimits: c.held,
				Levels: map[view.Command]ipmi.Privilege{{NetFn: app, Number: setLevel}: callback}})
			open := c.login
			open.Role = 0x12 // low enough for any suite, and asked for again in RAKP Message 1
			u := r.begun(r.console(1), open, 1)
			u.Hand.Role = c.login.Role
			if _, err := u.RAKP1(r.ctx); err != nil {
				t.Fatal(err)
			}
			s := r.finished(u)
			if got, err := s.SetPrivilege(r.ctx, 0); err != nil || got != c.start {
				t.Errorf("it starts at level %d, %v, want %d", got, err, c.start)
			}
			if c.limit > callback {
				if got, err := s.SetPrivilege(r.ctx, c.limit); err != nil || got != c.limit {
					t.Errorf("its limit: level %d, %v, want %d", got, err, c.limit)
				}
			}
			_, err := s.SetPrivilege(r.ctx, c.limit+1)
			wantErr(t, "a level over its limit", err, code(0x81))
			if got, err := s.SetPrivilege(r.ctx, 0); err != nil || got != max(c.start, c.limit) {
				t.Errorf("after a refusal it is at level %d, %v, want %d", got, err, max(c.start, c.limit))
			}
		})
	}
}

// The session setup's commands, whose refusals are of their data.
func TestCommandData(t *testing.T) {
	cfg := view.Config{Channel: 6, Suites: []view.Suite{{ID: 17}, {ID: 3}, {ID: 2}, {ID: 8}},
		Capabilities: &view.Capabilities{Types: 0x15, Login: 0x12}, Codes: view.Codes{Length: 0xe7, Field: 0xec}}
	var records []byte
	for _, s := range cfg.Suites {
		records = suite(s.ID).AppendRecord(records)
	}
	capabilities := []byte{6, 0x95, 0x12, 2, 0, 0, 0, 0}
	for _, c := range []struct {
		name    string
		command uint8
		data    []byte
		code    uint8
		want    []byte
	}{
		{"capabilities of this channel", getCapabilities, []byte{0x8e, 4}, 0, capabilities},
		{"capabilities as IPMI 1.5 has them", getCapabilities, []byte{0x0e, 4}, 0, []byte{6, 0x15, 0x12, 0, 0, 0, 0, 0}},
		{"capabilities of the channel by number", getCapabilities, []byte{0x86, 1}, 0, capabilities},
		{"capabilities of another channel", getCapabilities, []byte{0x81, 4}, 0xec, nil},
		{"capabilities at no level", getCapabilities, []byte{0x8e, 0}, 0xec, nil},
		{"capabilities at a level there is not", getCapabilities, []byte{0x8e, 6}, 0xec, nil},
		{"capabilities, short", getCapabilities, []byte{0x8e}, 0xe7, nil},
		{"capabilities, long", getCapabilities, []byte{0x8e, 4, 0}, 0xe7, nil},
		{"the first suites", getCipherSuites, []byte{0x0e, 0, 0x80}, 0, append([]byte{6}, records[:16]...)},
		{"the first suites, of Serial over LAN", getCipherSuites, []byte{0x0e, 1, 0x80}, 0, append([]byte{6}, records[:16]...)},
		{"the rest of the suites", getCipherSuites, []byte{6, 0, 0x81}, 0, append([]byte{6}, records[16:]...)},
		{"past the suites", getCipherSuites, []byte{0x0e, 0, 0x82}, 0, []byte{6}},
		{"far past the suites", getCipherSuites, []byte{0x0e, 0, 0xbf}, 0, []byte{6}},
		{"the algorithms", getCipherSuites, []byte{0x0e, 0, 0}, 0, []byte{6, 1, 2, 3, 0x41, 0x42, 0x44, 0x80, 0x81}},
		{"past the algorithms", getCipherSuites, []byte{0x0e, 0, 1}, 0, []byte{6}},
		{"the suites of another channel", getCipherSuites, []byte{1, 0, 0x80}, 0xec, nil},
		{"the suites of another payload", getCipherSuites, []byte{0x0e, 2, 0x80}, 0x80, nil},
		{"the suites, short", getCipherSuites, []byte{0x0e, 0}, 0xe7, nil},
		{"the suites, long", getCipherSuites, []byte{0x0e, 0, 0x80, 0}, 0xe7, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := serving(t, cfg)
			con := r.console(1)
			s := r.login(con, as("root"))
			legacy, _ := con.LegacyCommand(r.ctx, app, c.command, c.data...)
			outside, _ := con.Command(r.ctx, app, c.command, c.data...)
			inside, _ := s.Command(r.ctx, app, c.command, c.data...)
			for i, m := range []rmcp.Message{legacy, outside, inside} {
				if m.Completion != c.code || !bytes.Equal(m.Data, c.want) {
					t.Errorf("framing %d: %#x %x, want %#x %x", i, m.Completion, m.Data, c.code, c.want)
				}
			}
		})
	}
}

func TestSetLevelData(t *testing.T) {
	r := serving(t, view.Config{Codes: view.Codes{Length: 0xe7, Field: 0xec}})
	s := r.raised(r.console(1), as("root"), operator)
	for _, c := range []struct {
		name string
		data []byte
		code uint8
	}{
		{"callback, which no session is set to", []byte{1}, 0xec},
		{"a level there is not", []byte{6}, 0xec},
		{"a level beside reserved bits", []byte{0x14}, 0xec},
		{"none", nil, 0xe7},
		{"two", []byte{2, 2}, 0xe7},
	} {
		_, err := s.Command(r.ctx, app, setLevel, c.data...)
		wantErr(t, c.name, err, code(c.code))
	}
	if got, err := s.SetPrivilege(r.ctx, 0); err != nil || got != operator {
		t.Errorf("level %d, %v after refusals, want %d", got, err, operator)
	}
}

// A handler is told the channel and the session, and what it gives is the answer, data beside a refusal included.
func TestHandlers(t *testing.T) {
	var seen []view.Request
	run := func(code uint8, data ...byte) func(view.Request) (uint8, []byte) {
		return func(q view.Request) (uint8, []byte) {
			q.Data = slices.Clone(q.Data)
			seen = append(seen, q)
			return code, data
		}
	}
	r := serving(t, view.Config{Channel: 4, Handlers: map[view.Command]view.Handler{
		{NetFn: 0x04, Number: 0x2d}: {Level: user, Run: run(0, 1, 2)},
		{NetFn: 0x06, Number: 0x2d}: {Run: run(0xcb, 3)},
	}})
	con := r.console(1)
	s := r.raised(con, as("root"), operator)
	within := view.Session{ID: s.ID, User: "root", Level: operator}
	for _, c := range []struct {
		name  string
		send  func(netFn uint8) (rmcp.Message, error)
		netFn uint8
		code  uint8
		data  []byte
		seen  []view.Request
	}{
		{"in a session", func(n uint8) (rmcp.Message, error) { return s.Command(r.ctx, n, 0x2d, 7, 8) }, 0x04, 0, []byte{1, 2},
			[]view.Request{{Channel: 4, Session: within, Data: []byte{7, 8}}}},
		{"the number in another function", func(n uint8) (rmcp.Message, error) { return s.Command(r.ctx, n, 0x2d) }, 0x06, 0xcb,
			[]byte{3}, []view.Request{{Channel: 4, Session: within}}},
		{"outside a session", func(n uint8) (rmcp.Message, error) { return con.Command(r.ctx, n, 0x2d) }, 0x06, 0xcb, []byte{3},
			[]view.Request{{Channel: 4}}},
		{"outside a session, in 1.5 framing", func(n uint8) (rmcp.Message, error) { return con.LegacyCommand(r.ctx, n, 0x2d) },
			0x06, 0xcb, []byte{3}, []view.Request{{Channel: 4}}},
		{"a command for a session outside one", func(n uint8) (rmcp.Message, error) { return con.Command(r.ctx, n, 0x2d) },
			0x04, 0xd4, nil, nil},
		{"one not served, in a session", func(n uint8) (rmcp.Message, error) { return s.Command(r.ctx, n, 0x2d) }, 0x0a, 0xc1,
			nil, nil},
		{"one not served, outside a session", func(n uint8) (rmcp.Message, error) { return con.Command(r.ctx, n, 0x2d, 7, 8, 9) },
			0x2e, 0xc1, []byte{7, 8, 9}, nil},
	} {
		seen = nil
		m, err := c.send(c.netFn)
		if m.Completion != c.code || !bytes.Equal(m.Data, c.data) || err == nil && (m.To != 0x81 || m.From != 0x20) {
			t.Errorf("%s: %+v, %v, want %#x %x", c.name, m, err, c.code, c.data)
		}
		if !slices.EqualFunc(seen, c.seen, func(a, b view.Request) bool {
			return a.Channel == b.Channel && a.Session == b.Session && bytes.Equal(a.Data, b.Data)
		}) {
			t.Errorf("%s: the handler saw %+v, want %+v", c.name, seen, c.seen)
		}
	}
}

// A session of callback level may ask for nothing of its own but its end, and outside a session there is none to end.
func TestLevelsOfSessionCommands(t *testing.T) {
	r := serving(t, view.Config{})
	con := r.console(1)
	s := r.login(con, asking(0x11, as("root")))
	for _, c := range []struct {
		command uint8
		data    []byte
	}{{setLevel, []byte{0}}, {getSessionInfo, []byte{0}}} {
		_, err := s.Command(r.ctx, app, c.command, c.data...)
		wantErr(t, fmt.Sprintf("command %#x at callback level", c.command), err, code(0xd4))
	}
	_, err := con.Command(r.ctx, app, closeSession, le32(s.ID^1)...)
	wantErr(t, "Close Session outside a session", err, code(0xd4))
	if err := s.Close(r.ctx); err != nil {
		t.Errorf("Close Session at callback level: %v", err)
	}
	r.holds(0, 0)
}

// An answer goes from the address and the logical unit asked to those that asked, under the number they gave.
func TestAnswerAddresses(t *testing.T) {
	r := serving(t, view.Config{})
	ask := rmcp.Message{To: 0x20, ToLUN: 1, From: 0x83, FromLUN: 2, NetFn: app, Sequence: 0x2a, Command: getCapabilities,
		Data: []byte{0x8e, 4}}
	b := r.engine.Handle(address(1), sealed(rmcp.Encode(rmcp.Legacy{Payload: sealed(ask.MarshalBinary())})))
	d, err := rmcp.Decode(b, len(b))
	answer, ok := d.(rmcp.Legacy)
	if err != nil || !ok {
		t.Fatalf("the answer is a %T, %v", d, err)
	}
	got, err := rmcp.ParseMessage(answer.Payload)
	got.Data = nil
	if want := (rmcp.Message{To: 0x83, ToLUN: 2, From: 0x20, FromLUN: 1, NetFn: app | 1, Sequence: 0x2a,
		Command: getCapabilities}); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("the answer is %+v, %v, want %+v", got, err, want)
	}
}

// What a handler gives and no answer can carry is answered with that, in every framing.
func TestLongAnswers(t *testing.T) {
	for n, want := range map[int]uint8{247: 0, 248: 0xca, 70000: 0xca} {
		r := serving(t, view.Config{Handlers: map[view.Command]view.Handler{{NetFn: probes, Number: 1}: {
			Run: func(view.Request) (uint8, []byte) { return 0, make([]byte, n) }}}})
		con := r.console(1)
		s := r.login(con, as("root"))
		for framing, send := range map[string]func() (rmcp.Message, error){
			"1.5":     func() (rmcp.Message, error) { return con.LegacyCommand(r.ctx, probes, 1) },
			"RMCP+":   func() (rmcp.Message, error) { return con.Command(r.ctx, probes, 1) },
			"session": func() (rmcp.Message, error) { return s.Command(r.ctx, probes, 1) },
		} {
			m, err := send()
			if want == 0 && (err != nil || len(m.Data) != n) || want != 0 && (!errors.Is(err, code(want)) || len(m.Data) != 0) {
				t.Errorf("%d bytes in %s framing: %d, %v, want completion code %#x", n, framing, len(m.Data), err, want)
			}
		}
	}
}
