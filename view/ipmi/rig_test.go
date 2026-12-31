// SPDX-License-Identifier: BSD-3-Clause

package ipmi_test

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/ipmi"
	"github.com/sineferro/libhootl/net/rmcp"
	"github.com/sineferro/libhootl/net/rmcp/rmcptest"
	view "github.com/sineferro/tyto/view/ipmi"
)

// The commands of the application function that the engine serves itself, and some it does not.
const (
	app             = 0x06
	getCapabilities = 0x38
	getChallenge    = 0x39
	activateSession = 0x3a
	setLevel        = 0x3b
	closeSession    = 0x3c
	getSessionInfo  = 0x3d
	getCipherSuites = 0x54
)

// probes is the function of the commands the tests register: the number of each is the level it needs.
const probes = 0x30

const (
	callback      = ipmi.PrivilegeCallback
	user          = ipmi.PrivilegeUser
	operator      = ipmi.PrivilegeOperator
	administrator = ipmi.PrivilegeAdministrator
	oem           = ipmi.PrivilegeOEM
)

// roster is the accounts of a rig, and what the engine told of them.
type roster struct {
	users  map[string]view.User
	access map[string]view.Access // of those of users that may not log in
	logins []string
	onUser func()
	// onLogin runs as a login is told of.
	onLogin func()
	shut    bool // it lets in none of the logins it is told of
	// onStanding runs as a user's standing is asked for.
	onStanding func()
	untold     bool // its users have no Login
	unstood    bool // its users have no Standing
}

// standing is the limit of the user of the name, and zero where there is none or it may not log in.
func (r *roster) standing(name string) ipmi.Privilege {
	if r.onStanding != nil {
		r.onStanding()
	}
	if _, barred := r.access[name]; barred {
		return 0
	}
	return r.users[name].Limit
}

// limit gives the user of the name another limit.
func (r *roster) limit(name string, level ipmi.Privilege) {
	u := r.users[name]
	u.Limit = level
	r.users[name] = u
}

func (r *roster) User(name string) (view.User, view.Access) {
	if r.onUser != nil {
		r.onUser()
	}
	u, ok := r.users[name]
	u.Login = func(right bool) bool { return r.login(name, right) }
	u.Standing = func() ipmi.Privilege { return r.standing(name) }
	if r.untold {
		u.Login = nil
	}
	if r.unstood {
		u.Standing = nil
	}
	if !ok {
		return r.users["root"], view.AccessUnknown // whose User nothing is to be made of
	}
	if access, ok := r.access[name]; ok {
		return u, access
	}
	return u, view.AccessGranted
}

func (r *roster) login(name string, right bool) bool {
	r.logins = append(r.logins, fmt.Sprintf("%s %v", name, right))
	if r.onLogin != nil {
		r.onLogin()
	}
	return right && !r.shut
}

// rig is an engine on a clock of its own, and the consoles that speak to it.
type rig struct {
	t      testing.TB
	ctx    context.Context
	engine *view.Engine
	clk    *clock.Driven
	users  *roster
	seen   []view.Request // what the probes were asked
	links  map[netip.AddrPort]*link
}

func mustKey(t testing.TB, secret string) rmcp.Key {
	t.Helper()
	k, err := rmcp.NewKey([]byte(secret))
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func suite(id uint8) rmcp.Suite {
	s, ok := rmcp.LookupSuite(id)
	if !ok {
		panic("no such suite")
	}
	return s
}

// passwordOf is the password of every user of a rig that has one.
func passwordOf(name string) string { return "secret of " + name }

var guid = [16]byte([]byte("the system's id."))

// serving is a rig of the config. One without a seed or handlers is given the seed "seed" and a probe at each level. A probe
// answers with its level.
func serving(t testing.TB, cfg view.Config) *rig {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	t.Cleanup(cancel)
	r := &rig{t: t, ctx: ctx, clk: clock.NewDriven(time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)), users: &roster{},
		links: map[netip.AddrPort]*link{}}
	r.users.users = map[string]view.User{
		"root":    {ID: 2, Key: mustKey(t, passwordOf("root")), Limit: administrator},
		"oper":    {ID: 3, Key: mustKey(t, passwordOf("oper")), Limit: operator},
		"viewer":  {ID: 4, Key: mustKey(t, passwordOf("viewer")), Limit: user},
		"none":    {ID: 5, Key: mustKey(t, passwordOf("none"))},
		"barred":  {ID: 6, Key: mustKey(t, passwordOf("barred")), Limit: administrator},
		"odd":     {ID: 8, Key: mustKey(t, passwordOf("odd")), Limit: administrator},
		"keyless": {ID: 7, Limit: administrator},
	}
	r.users.access = map[string]view.Access{"barred": view.AccessDisabled, "odd": view.AccessGranted + 1}
	if cfg.Seed == nil {
		cfg.Seed = []byte("seed")
	}
	cfg.GUID = guid
	if cfg.Handlers == nil {
		cfg.Handlers = map[ipmi.Command]view.Handler{}
		for level := range oem + 1 {
			cfg.Handlers[ipmi.Command{NetFn: probes, Number: uint8(level)}] = view.Handler{Level: level, Run: r.probe(level)}
		}
	}
	var err error
	if r.engine, err = view.New(cfg, r.users, r.clk); err != nil {
		t.Fatal(err)
	}
	return r
}

func (r *rig) probe(level ipmi.Privilege) func(view.Request) (uint8, []byte) {
	return func(q view.Request) (uint8, []byte) {
		q.Data = slices.Clone(q.Data)
		r.seen = append(r.seen, q)
		return 0, []byte{byte(level)}
	}
}

func address(port uint16) netip.AddrPort {
	return netip.AddrPortFrom(netip.AddrFrom4([4]byte{192, 0, 2, 7}), port)
}

var errFence = errors.New("the engine answers no ping, so nothing can be told from silence")

// link is the connection of one console to the engine, which takes each datagram on the goroutine that sends it.
type link struct {
	net.Conn // nil: a client calls no more than what follows
	engine   *view.Engine
	from     netip.AddrPort
	came     chan []byte
	closed   chan struct{}
}

func (l *link) Write(b []byte) (int, error) {
	// A listener reads the next datagram into the same memory.
	buffer := slices.Clone(b)
	out := l.engine.Handle(l.from, buffer)
	for i := range buffer {
		buffer[i] = 0xff
	}
	if out != nil {
		l.came <- slices.Clone(out)
		for i := range out {
			out[i] = 0xff // it is the listener's to write over
		}
	} else if d, err := rmcp.Decode(b, len(b)); err == nil {
		if p, ok := d.(rmcp.Ping); ok && p.Tag != 0xff {
			return 0, errFence
		}
	}
	return len(b), nil
}

func (l *link) Read(b []byte) (int, error) {
	select {
	case d := <-l.came:
		return copy(b, d), nil
	case <-l.closed:
		return 0, net.ErrClosed
	}
}

func (l *link) Close() error {
	close(l.closed)
	return nil
}

func (l *link) SetWriteDeadline(time.Time) error { return nil }

// console is a console at a port of the address the tests share. Two of one seed send the same bytes. Its clock stands still,
// since its fence tells silence.
func (r *rig) console(port uint16) *rmcptest.Client { return r.consoleAt(address(port), "console") }

func (r *rig) consoleAt(from netip.AddrPort, seed string) *rmcptest.Client {
	r.t.Helper()
	l := &link{engine: r.engine, from: from, came: make(chan []byte, 1024), closed: make(chan struct{})}
	r.links[from] = l
	c := rmcptest.New(l, clock.NewDriven(time.Unix(0, 0)), []byte(seed))
	c.Fence = true
	r.t.Cleanup(func() { c.Close() })
	return c
}

// as is the login of a user with its own password, under cipher suite 17, that asks for the level of an administrator.
func as(name string) rmcptest.Login {
	return rmcptest.Login{Suite: suite(17), Role: 0x14, User: name, Password: passwordOf(name)}
}

func under(id uint8, l rmcptest.Login) rmcptest.Login {
	l.Suite = suite(id)
	return l
}

func asking(role rmcp.Role, l rmcptest.Login) rmcptest.Login {
	l.Role = role
	return l
}

func (r *rig) login(c *rmcptest.Client, l rmcptest.Login) *rmcptest.Session {
	r.t.Helper()
	s, err := c.Login(r.ctx, l)
	if err != nil {
		r.t.Fatalf("the login of %s: %v", l.User, err)
	}
	return s
}

// begun is a setup with its first n messages answered.
func (r *rig) begun(c *rmcptest.Client, l rmcptest.Login, n int) *rmcptest.Setup {
	r.t.Helper()
	u, err := c.Setup(l)
	if err != nil {
		r.t.Fatal(err)
	}
	if n > 0 {
		if _, err := u.Open(r.ctx); err != nil {
			r.t.Fatalf("Open Session Request: %v", err)
		}
	}
	if n > 1 {
		if _, err := u.RAKP1(r.ctx); err != nil {
			r.t.Fatalf("RAKP Message 1: %v", err)
		}
	}
	return u
}

// finished is the session of a setup whose last message is to come.
func (r *rig) finished(u *rmcptest.Setup) *rmcptest.Session {
	r.t.Helper()
	if _, err := u.RAKP3(r.ctx); err != nil {
		r.t.Fatalf("RAKP Message 3: %v", err)
	}
	s, err := u.Session()
	if err != nil {
		r.t.Fatal(err)
	}
	return s
}

// works checks that a command runs in the session.
func (r *rig) works(s *rmcptest.Session) {
	r.t.Helper()
	if m, err := s.Command(r.ctx, probes, uint8(callback)); err != nil || !slices.Equal(m.Data, []byte{byte(callback)}) {
		r.t.Errorf("a command in the session: %x, %v", m.Data, err)
	}
}

func wantErr(t testing.TB, what string, err, want error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Errorf("%s: %v, want %v", what, err, want)
	}
}

func status(answer uint8, s rmcp.Status) error {
	return rmcptest.StatusError{Answer: answer, Status: s}
}

// code is the error of an answer with the completion code, nil for zero, which refuses nothing.
func code(c uint8) error {
	if c == 0 {
		return nil
	}
	return rmcptest.CompletionError(c)
}

// holds checks how many sessions and setups the engine has.
func (r *rig) holds(sessions, setups int) {
	r.t.Helper()
	if c := r.engine.Counts(); c.Sessions != sessions || c.Setups != setups {
		r.t.Errorf("%d sessions and %d setups, want %d and %d", c.Sessions, c.Setups, sessions, setups)
	}
}

func (r *rig) dropped(want view.Dropped) {
	r.t.Helper()
	if got := r.engine.Counts().Dropped; got != want {
		r.t.Errorf("dropped %+v, want %+v", got, want)
	}
}

func (r *rig) told(want ...string) {
	r.t.Helper()
	if !slices.Equal(r.users.logins, want) {
		r.t.Errorf("the accounts were told %q, want %q", r.users.logins, want)
	}
}

// sealed is the bytes of a value the tests have no reason to fail to write.
func sealed(b []byte, err error) []byte {
	if err != nil {
		panic(err)
	}
	return b
}

func packet(kind uint8, m interface{ MarshalBinary() ([]byte, error) }) []byte {
	return sealed(rmcp.Encode(rmcp.Packet{Type: kind, Payload: sealed(m.MarshalBinary())}))
}

// payloadOf is the payload of an answer outside a session, of the type.
func payloadOf(t testing.TB, kind uint8, b []byte) []byte {
	t.Helper()
	d, err := rmcp.Decode(b, len(b))
	p, ok := d.(rmcp.Packet)
	if err != nil || !ok || p.Type != kind || p.SessionID != 0 {
		t.Fatalf("%d bytes are no answer of payload type %#x: %v", len(b), kind, err)
	}
	return p.Payload
}

// opens sends an Open Session Request of any proposals from a port.
func (r *rig) opens(port uint16, m rmcp.OpenRequest) rmcp.OpenResponse {
	r.t.Helper()
	b := r.engine.Handle(address(port), packet(rmcp.PayloadOpenRequest, m))
	a, err := rmcp.ParseOpenResponse(payloadOf(r.t, rmcp.PayloadOpenResponse, b))
	if err != nil || a.Tag != m.Tag || a.ConsoleID != m.ConsoleID {
		r.t.Fatalf("Open Session Response %+v, %v", a, err)
	}
	return a
}

func proposing(id uint8) rmcp.OpenRequest {
	s := suite(id)
	return rmcp.OpenRequest{Tag: 9, ConsoleID: 0xa0a1a2a3, Authentication: []rmcp.Authentication{s.Authentication},
		Integrity: []rmcp.Integrity{s.Integrity}, Confidentiality: []rmcp.Confidentiality{s.Confidentiality}}
}

func le32(n uint32) []byte { return binary.LittleEndian.AppendUint32(nil, n) }

// tape is the datagrams a console sends and is sent. A test plays one again.
type tape struct{ out, in [][]byte }

func taped(c *rmcptest.Client) *tape {
	t := &tape{}
	c.Outgoing = func(b []byte) [][]byte {
		t.out = append(t.out, slices.Clone(b))
		return [][]byte{b}
	}
	c.Incoming = func(b []byte) {
		if d, err := rmcp.Decode(b, len(b)); err == nil {
			if _, ok := d.(rmcp.Pong); ok {
				return
			}
		}
		t.in = append(t.in, slices.Clone(b))
	}
	return t
}
