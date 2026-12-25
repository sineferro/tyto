// SPDX-License-Identifier: BSD-3-Clause

package ipmi_test

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sineferro/roost/ipmi"
	"github.com/sineferro/tyto/controller/ipmitable"
	"github.com/sineferro/tyto/internal/rmcp"
	"github.com/sineferro/tyto/testing/ipmiclient"
	view "github.com/sineferro/tyto/view/ipmi"
)

const (
	activatePayload   = 0x48
	deactivatePayload = 0x49
	payloadStatus     = 0x4a
	payloadInstance   = 0x4b
	setUserPayloads   = 0x4c
	userPayloads      = 0x4d
	payloadSupport    = 0x4e
	payloadVersion    = 0x4f
	setSOLParameter   = 0x21
	getSOLParameter   = 0x22
)

func (d *desk) SOL() ipmitable.SOLSettings { return d.sol }

func (d *desk) SetSOL(change func(*ipmitable.SOLSettings) error) error {
	s := d.sol
	if err := change(&s); err != nil {
		return err
	}
	if err := d.ask("sol %+v", s); err != nil {
		return err
	}
	d.sol = s
	return nil
}

func (d *desk) SetSOLAccess(id uint8, on bool) error { return d.ask("sol access %d %v", id, on) }

// payloadCases are commands of an administrator at a desk with nothing activated.
var payloadCases = []struct {
	name           string
	netFn, command uint8
	data           []byte
	code           uint8
	out            []byte
	asked          string
}{
	{"activate", app, activatePayload, []byte{1, 1, 0xc0, 0, 0, 0}, 0,
		[]byte{0, 0, 0, 0, 255, 0, 255, 0, 0x34, 0x12, 0xff, 0xff}, ""},
	{"activate with alerts deferred and a handshake", app, activatePayload, []byte{1, 1, 0xc6, 0, 0, 0}, 0,
		[]byte{0, 0, 0, 0, 255, 0, 255, 0, 0x34, 0x12, 0xff, 0xff}, ""},
	{"activate in the test mode, which is not served", app, activatePayload, []byte{1, 1, 0xe0, 0, 0, 0}, 0,
		[]byte{0, 0, 0, 0, 255, 0, 255, 0, 0x34, 0x12, 0xff, 0xff}, ""},
	{"activate without encryption", app, activatePayload, []byte{1, 1, 0x40, 0, 0, 0}, 0x84, nil, ""},
	{"activate without authentication", app, activatePayload, []byte{1, 1, 0x80, 0, 0, 0}, 0xcc, nil, ""},
	{"activate another instance", app, activatePayload, []byte{1, 2, 0xc0, 0, 0, 0}, 0xcc, nil, ""},
	{"activate IPMI messages", app, activatePayload, []byte{0, 1, 0xc0, 0, 0, 0}, 0xcc, nil, ""},
	{"activate with reserved alerts", app, activatePayload, []byte{1, 1, 0xcc, 0, 0, 0}, 0xcc, nil, ""},
	{"activate with a reserved bit", app, activatePayload, []byte{1, 1, 0xc1, 0, 0, 0}, 0xcc, nil, ""},
	{"activate with a reserved byte", app, activatePayload, []byte{1, 1, 0xc0, 0, 0, 1}, 0xcc, nil, ""},
	{"activate, short", app, activatePayload, []byte{1, 1, 0xc0, 0, 0}, 0xc7, nil, ""},
	{"deactivate what is not", app, deactivatePayload, []byte{1, 1, 0, 0, 0, 0}, 0x80, nil, ""},
	{"deactivate another instance", app, deactivatePayload, []byte{1, 2, 0, 0, 0, 0}, 0xcc, nil, ""},
	{"deactivate, long", app, deactivatePayload, []byte{1, 1, 0, 0, 0, 0, 0}, 0xc7, nil, ""},
	{"the status", app, payloadStatus, []byte{1}, 0, []byte{1, 0, 0}, ""},
	{"the status of another", app, payloadStatus, []byte{2}, 0xcc, nil, ""},
	{"the status of nothing", app, payloadStatus, nil, 0xc7, nil, ""},
	{"the instance", app, payloadInstance, []byte{1, 1}, 0, make([]byte, 12), ""},
	{"another instance", app, payloadInstance, []byte{1, 2}, 0xcc, nil, ""},
	{"the instance, short", app, payloadInstance, []byte{1}, 0xc7, nil, ""},
	{"the support", app, payloadSupport, []byte{0x0e}, 0, []byte{3, 0, 0x3f, 0, 0, 0, 0, 0}, ""},
	{"the support of another channel", app, payloadSupport, []byte{2}, 0xcc, nil, ""},
	{"the support, long", app, payloadSupport, []byte{1, 0}, 0xc7, nil, ""},
	{"the version", app, payloadVersion, []byte{1, 1}, 0, []byte{0x10}, ""},
	{"the version of IPMI messages", app, payloadVersion, []byte{1, 0}, 0, []byte{0x10}, ""},
	{"the version of the last of a setup", app, payloadVersion, []byte{1, 0x15}, 0, []byte{0x10}, ""},
	{"the version of one there is not", app, payloadVersion, []byte{1, 2}, 0x80, nil, ""},
	{"the version of one past a setup", app, payloadVersion, []byte{1, 0x16}, 0x80, nil, ""},
	{"the version on another channel", app, payloadVersion, []byte{3, 1}, 0xcc, nil, ""},
	{"the version, short", app, payloadVersion, []byte{1}, 0xc7, nil, ""},
	{"the access of a user", app, userPayloads, []byte{0x0e, 2}, 0, []byte{2, 0, 0, 0}, ""},
	{"that of one without it", app, userPayloads, []byte{0x0e, 3}, 0, []byte{0, 0, 0, 0}, ""},
	{"that of an id without a user", app, userPayloads, []byte{0x0e, 4}, 0, []byte{0, 0, 0, 0}, ""},
	{"that of an id past the last", app, userPayloads, []byte{0x0e, 18}, 0xc9, nil, ""},
	{"that of an id with a reserved bit", app, userPayloads, []byte{0x0e, 0x42}, 0xcc, nil, ""},
	{"that on another channel", app, userPayloads, []byte{2, 2}, 0xcc, nil, ""},
	{"that, short", app, userPayloads, []byte{1}, 0xc7, nil, ""},
	{"give a user access", app, setUserPayloads, []byte{0x0e, 3, 2, 0, 0, 0}, 0, nil, "sol access 3 true"},
	{"take it away", app, setUserPayloads, []byte{1, 0x43, 2, 0, 0, 0}, 0, nil, "sol access 3 false"},
	{"change none", app, setUserPayloads, []byte{1, 3, 0, 0, 0, 0}, 0, nil, ""},
	{"change none of an id past the last", app, setUserPayloads, []byte{1, 18, 0, 0, 0, 0}, 0xc9, nil, ""},
	{"an operation there is not", app, setUserPayloads, []byte{1, 0x83, 2, 0, 0, 0}, 0xcc, nil, ""},
	{"access to a payload there is not", app, setUserPayloads, []byte{1, 3, 6, 0, 0, 0}, 0xcc, nil, ""},
	{"access to an OEM's payload", app, setUserPayloads, []byte{1, 3, 2, 0, 1, 0}, 0xcc, nil, ""},
	{"access on another channel", app, setUserPayloads, []byte{3, 3, 2, 0, 0, 0}, 0xcc, nil, ""},
	{"access, short", app, setUserPayloads, []byte{1, 3, 2, 0, 0}, 0xc7, nil, ""},

	{"the progress", transport, getSOLParameter, []byte{0x0e, 0, 0, 0}, 0, []byte{0x11, 0}, ""},
	{"whether it is enabled", transport, getSOLParameter, []byte{1, 1, 0, 0}, 0, []byte{0x11, 1}, ""},
	{"the level", transport, getSOLParameter, []byte{1, 2, 0, 0}, 0, []byte{0x11, 0xc2}, ""},
	{"the accumulation", transport, getSOLParameter, []byte{1, 3, 0, 0}, 0, []byte{0x11, 20, 10}, ""},
	{"the retries", transport, getSOLParameter, []byte{1, 4, 0, 0}, 0, []byte{0x11, 2, 5}, ""},
	{"the bit rate, which is not stated", transport, getSOLParameter, []byte{1, 5, 0, 0}, 0x80, nil, ""},
	{"the volatile bit rate either", transport, getSOLParameter, []byte{1, 6, 0, 0}, 0x80, nil, ""},
	{"the channel", transport, getSOLParameter, []byte{1, 7, 0, 0}, 0, []byte{0x11, 1}, ""},
	{"the port", transport, getSOLParameter, []byte{1, 8, 0, 0}, 0, []byte{0x11, 0x34, 0x12}, ""},
	{"one past the last", transport, getSOLParameter, []byte{1, 9, 0, 0}, 0x80, nil, ""},
	{"the revision alone", transport, getSOLParameter, []byte{0x81, 3, 0, 0}, 0, []byte{0x11}, ""},
	{"a set of one without sets", transport, getSOLParameter, []byte{1, 1, 1, 0}, 0xcc, nil, ""},
	{"a block of one without blocks", transport, getSOLParameter, []byte{1, 1, 0, 1}, 0xcc, nil, ""},
	{"one of another channel", transport, getSOLParameter, []byte{2, 1, 0, 0}, 0xcc, nil, ""},
	{"one with a reserved bit", transport, getSOLParameter, []byte{0x41, 1, 0, 0}, 0xcc, nil, ""},
	{"one, short", transport, getSOLParameter, []byte{1, 1, 0}, 0xc7, nil, ""},

	{"begin", transport, setSOLParameter, []byte{0x0e, 0, 1}, 0, nil,
		"sol {InProgress:true Enabled:true Level:2 Accumulate:20 Threshold:10 Retries:2 RetryInterval:5}"},
	{"commit", transport, setSOLParameter, []byte{1, 0, 2}, 0xcc, nil, ""},
	{"disable", transport, setSOLParameter, []byte{1, 1, 0}, 0, nil,
		"sol {InProgress:false Enabled:false Level:2 Accumulate:20 Threshold:10 Retries:2 RetryInterval:5}"},
	{"enable with a reserved bit", transport, setSOLParameter, []byte{1, 1, 3}, 0xcc, nil, ""},
	{"set the level", transport, setSOLParameter, []byte{1, 2, 0xc4}, 0, nil,
		"sol {InProgress:false Enabled:true Level:4 Accumulate:20 Threshold:10 Retries:2 RetryInterval:5}"},
	{"set one there is not", transport, setSOLParameter, []byte{1, 2, 0xc6}, 0xcc, nil, ""},
	{"let it go without encryption", transport, setSOLParameter, []byte{1, 2, 0x44}, 0xcc, nil, ""},
	{"let it go without authentication", transport, setSOLParameter, []byte{1, 2, 0x84}, 0xcc, nil, ""},
	{"set the accumulation", transport, setSOLParameter, []byte{1, 3, 7, 8}, 0, nil,
		"sol {InProgress:false Enabled:true Level:2 Accumulate:7 Threshold:8 Retries:2 RetryInterval:5}"},
	{"set none", transport, setSOLParameter, []byte{1, 3, 0, 8}, 0xcc, nil, ""},
	{"set half of it", transport, setSOLParameter, []byte{1, 3, 7}, 0xc7, nil, ""},
	{"set the retries", transport, setSOLParameter, []byte{1, 4, 7, 0}, 0, nil,
		"sol {InProgress:false Enabled:true Level:2 Accumulate:20 Threshold:10 Retries:7 RetryInterval:0}"},
	{"set too many", transport, setSOLParameter, []byte{1, 4, 8, 0}, 0xcc, nil, ""},
	{"set the bit rate", transport, setSOLParameter, []byte{1, 5, 9}, 0x80, nil, ""},
	{"set the channel", transport, setSOLParameter, []byte{1, 7, 1}, 0x82, nil, ""},
	{"set the port", transport, setSOLParameter, []byte{1, 8, 0x6f, 2}, 0x82, nil, ""},
	{"set one past the last", transport, setSOLParameter, []byte{1, 9, 0}, 0x80, nil, ""},
	{"set one of another channel", transport, setSOLParameter, []byte{2, 1, 1}, 0xcc, nil, ""},
	{"set nothing", transport, setSOLParameter, []byte{1, 1}, 0xc7, nil, ""},
	{"set no parameter", transport, setSOLParameter, []byte{1}, 0xc7, nil, ""},
}

func TestPayloadCommands(t *testing.T) {
	t.Parallel()
	for _, c := range payloadCases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := serialOf(t, view.Config{})
			r.desk.users.Users[1].NoSOL = true
			s := r.raised(r.console(1), as("root"), administrator)
			m, err := s.Command(r.ctx, c.netFn, c.command, c.data...)
			var want error
			if c.code != 0 {
				want = code(c.code)
			}
			wantErr(t, "the answer", err, want)
			if !slices.Equal(m.Data, c.out) {
				t.Errorf("the data is %x, want %x", m.Data, c.out)
			}
			var asked []string
			if c.asked != "" {
				asked = []string{c.asked}
			}
			if !slices.Equal(r.desk.asked, asked) {
				t.Errorf("the desk is asked %q, want %q", r.desk.asked, asked)
			}
		})
	}
}

// A console whose bit rate is stated tells of it, and takes no other.
func TestSOLBitRate(t *testing.T) {
	t.Parallel()
	r := serialOf(t, view.Config{SOL: &view.SOL{BitRate: 0x0a}})
	s := r.raised(r.console(1), as("root"), administrator)
	for _, parameter := range []uint8{5, 6} {
		if m, err := s.Command(r.ctx, transport, getSOLParameter, 1, parameter, 0, 0); err != nil ||
			!slices.Equal(m.Data, []byte{0x11, 0x0a}) {
			t.Errorf("parameter %d is %x, %v", parameter, m.Data, err)
		}
		_, err := s.Command(r.ctx, transport, setSOLParameter, 1, parameter, 0x0a)
		wantErr(t, fmt.Sprintf("a set of parameter %d", parameter), err, code(0x82))
	}
}

// Parameters that are being set are not begun again by another, and end only by the one that says so.
func TestSOLSetInProgress(t *testing.T) {
	t.Parallel()
	r := serialOf(t, view.Config{})
	s := r.raised(r.console(1), as("root"), administrator)
	for _, c := range []struct {
		what string
		data []byte
		code uint8
	}{{"begin", []byte{1, 0, 1}, 0}, {"begin again", []byte{1, 0, 1}, 0x81}, {"set one", []byte{1, 1, 1}, 0},
		{"begin once more", []byte{1, 0, 1}, 0x81}, {"complete", []byte{1, 0, 0}, 0}, {"begin anew", []byte{1, 0, 1}, 0}} {
		_, err := s.Command(r.ctx, transport, setSOLParameter, c.data...)
		var want error
		if c.code != 0 {
			want = code(c.code)
		}
		wantErr(t, c.what, err, want)
	}
}

// Who may activate it and what it answers where something is in the way.
func TestActivateRefused(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		given func(r *serial)
		login string
		suite uint8
		aux   byte
		code  uint8
	}{
		"a level under that of the parameter": {func(r *serial) { r.desk.sol.Level = operator }, "viewer", 17, 0xc0, 0xd4},
		"it is disabled":                      {func(r *serial) { r.desk.sol.Enabled = false }, "viewer", 17, 0xc0, 0x81},
		"the user has no access to it": {func(r *serial) {
			r.desk.users.Users = append(r.desk.users.Users, ipmitable.UserEntry{ID: 4, NoSOL: true})
		}, "viewer", 17, 0xc0, 0x81},
		"the channel takes no messages": {func(r *serial) { r.desk.active.Mode = 0x20 }, "viewer", 17, 0xc0, 0x81},
		"another session has it":        {func(r *serial) { r.active(2) }, "viewer", 17, 0xc0, 0x80},
		"a session without encryption":  {func(*serial) {}, "viewer", 2, 0x40, 0},
		"one that asks for it there":    {func(*serial) {}, "viewer", 2, 0xc0, 0},
		"a session without either":      {func(*serial) {}, "viewer", 0, 0, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := serialOf(t, view.Config{Suites: []view.Suite{{ID: 17}, {ID: 2}, {ID: 0}}})
			s := r.login(r.console(1), under(c.suite, as(c.login)))
			c.given(r)
			_, err := s.Command(r.ctx, app, activatePayload, 1, 1, c.aux, 0, 0, 0)
			var want error
			if c.code != 0 {
				want = code(c.code)
			}
			wantErr(t, "Activate Payload", err, want)
		})
	}
}

// While it is active the commands tell of its session, which alone takes no second activation, and whose end is an
// administrator's or its own to ask for.
func TestPayloadActive(t *testing.T) {
	t.Parallel()
	r := serialOf(t, view.Config{})
	r.active(2) // of another session, so that the ids differ
	s, p := r.raised(r.console(1), as("root"), administrator), (*ipmiclient.SOL)(nil)
	if _, err := s.Command(r.ctx, app, deactivatePayload, 1, 1, 0, 0, 0, 0); err != nil {
		t.Fatal(err)
	}
	p, err := s.Activate(r.ctx)
	if err != nil || p.Inbound != 255 || p.Outbound != 255 || p.Port != 0x1234 {
		t.Fatalf("activated as %+v, %v", p, err)
	}
	if m, err := s.Command(r.ctx, app, payloadStatus, 1); err != nil || !slices.Equal(m.Data, []byte{1, 1, 0}) {
		t.Errorf("the status is %x, %v", m.Data, err)
	}
	if m, err := s.Command(r.ctx, app, payloadInstance, 1, 1); err != nil ||
		!slices.Equal(m.Data, append(le32(s.ID), make([]byte, 8)...)) {
		t.Errorf("the instance is %x, %v, want the session %x", m.Data, err, s.ID)
	}
	_, err = s.Activate(r.ctx)
	wantErr(t, "a second activation of one session", err, code(0x80))
	r.desk.sol.Enabled = false // which is of the next activation alone
	r.host.writes("0123456789")
	r.streamed(p, "its output", 0, chars(1, "0123456789"))
	if err := p.Deactivate(r.ctx); err != nil {
		t.Error(err)
	}
}

// A payload activated while another activation is outside the engine's lock is the one that stands.
func TestActivateOvertaken(t *testing.T) {
	t.Parallel()
	r := serialOf(t, view.Config{})
	first, second := r.raised(r.console(1), as("root"), administrator), r.raised(r.console(2), as("root"), administrator)
	r.host.read = func() {
		r.host.read = nil
		if _, err := second.Activate(r.ctx); err != nil {
			t.Errorf("the activation that overtakes: %v", err)
		}
	}
	_, err := first.Activate(r.ctx)
	wantErr(t, "the activation overtaken", err, code(0x80))
	if m, err := first.Command(r.ctx, app, payloadInstance, 1, 1); err != nil || !slices.Equal(m.Data[:4], le32(second.ID)) {
		t.Errorf("the instance is %x, %v, want the session %x", m.Data, err, second.ID)
	}
}

// A payload is its own session's to end, that of one of the same user, and an administrator's or a higher level's, whatever
// level activates it. Where none is active that is told whoever asks.
func TestDeactivateAnothers(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		holder, login string
		level         ipmi.Privilege
		code          uint8
	}{
		{"root", "root", user, 0}, {"root", "oper", operator, 0xd4}, {"oper", "root", administrator, 0},
		{"oper", "root", operator, 0xd4}, {"root", "oper", ipmi.PrivilegeOEM, 0}, {"", "viewer", user, 0x80},
	} {
		t.Run(fmt.Sprintf("%q by %s at %d", c.holder, c.login, c.level), func(t *testing.T) {
			t.Parallel()
			r := serialOf(t, view.Config{Limit: ipmi.PrivilegeOEM})
			r.desk.active.Limit = ipmi.PrivilegeOEM
			if c.holder != "" {
				r.desk.sol.Level = operator
				if _, err := r.raised(r.console(2), as(c.holder), operator).Activate(r.ctx); err != nil {
					t.Fatal(err)
				}
			}
			r.desk.sol.Level = administrator
			l := as(c.login)
			if c.level == ipmi.PrivilegeOEM {
				r.users.limit(c.login, c.level)
				l.Role = 0x15
			}
			_, err := r.raised(r.console(1), l, c.level).Command(r.ctx, app, deactivatePayload, 1, 1, 0, 0, 0, 0)
			var want error
			if c.code != 0 {
				want = code(c.code)
			}
			wantErr(t, "Deactivate Payload", err, want)
		})
	}
}

// An engine that serves no console has none of it.
func TestNoSOL(t *testing.T) {
	t.Parallel()
	r := tabled(t, deskOf(), view.Config{})
	s := r.raised(r.console(1), as("root"), administrator)
	for _, c := range []view.Command{{NetFn: app, Number: activatePayload}, {NetFn: app, Number: payloadSupport},
		{NetFn: transport, Number: getSOLParameter}} {
		_, err := s.Command(r.ctx, c.NetFn, c.Number, 1, 1, 0xc0, 0, 0, 0)
		wantErr(t, "a command of it", err, code(0xc1))
	}
	if next, wakes := r.engine.Stream(); !next.IsZero() || wakes != [2]<-chan struct{}{} {
		t.Error("it has something to wait for")
	}
	if b := r.engine.Handle(address(1), sealed(s.Seal(rmcp.PayloadSOL, sealed(chars(1, "ab").MarshalBinary())))); b != nil {
		t.Errorf("a packet of it is answered with %d bytes", len(b))
	}
	r.dropped(view.Dropped{Unserved: 1})
}

// A request that a latency holds back activates nothing until it is over, so that no output comes before its answer.
func TestActivateDelayed(t *testing.T) {
	t.Parallel()
	var answer func(bool) []byte
	cfg := view.Config{Later: func(_ time.Duration, f func(bool) []byte) { answer = f },
		Came: func(c view.Command, _ bool) (view.Fault, bool) {
			if c.Number == activatePayload {
				return view.Fault{Kind: view.FaultLatency, Delay: time.Second}, true
			}
			return view.Fault{}, true
		}}
	r := serialOf(t, cfg)
	s := r.raised(r.console(1), as("root"), administrator)
	_, err := s.Activate(r.ctx)
	wantErr(t, "a request held back", err, ipmiclient.ErrSilent)
	r.host.writes("0123456789")
	if next, wakes := r.engine.Stream(); !next.IsZero() || wakes != [2]<-chan struct{}{} {
		t.Error("it is active before its answer")
	}
	if answer(true) == nil {
		t.Fatal("no answer once it is over")
	}
	if _, wakes := r.engine.Stream(); wakes[0] == nil {
		t.Error("it is not active after it")
	}
}
