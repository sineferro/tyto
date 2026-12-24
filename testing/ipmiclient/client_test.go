// SPDX-License-Identifier: BSD-3-Clause

package ipmiclient_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/internal/rmcp"
	"github.com/sineferro/tyto/testing/ipmiclient"
)

func wantErr(t *testing.T, what string, err, want error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Errorf("%s: %#v, want %#v", what, err, want)
	}
}

func TestErrorText(t *testing.T) {
	for err, want := range map[error][]string{
		ipmiclient.StatusError{Answer: 0x13, Status: 0x0d}: {"0x13", "0x0d"},
		ipmiclient.CompletionError(0xc1):                   {"0xc1"},
	} {
		for _, w := range want {
			if !strings.Contains(err.Error(), w) {
				t.Errorf("%q does not say %s", err, w)
			}
		}
	}
}

func decoded(t *testing.T, b []byte) rmcp.Datagram {
	t.Helper()
	d, err := rmcp.Decode(b, 1024)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func packetOf(t *testing.T, b []byte) rmcp.Packet {
	t.Helper()
	p, ok := decoded(t, b).(rmcp.Packet)
	if !ok {
		t.Fatal("not an RMCP+ packet")
	}
	return p
}

// loggedIn is a client with a session open, and the peer with nothing seen yet.
func loggedIn(t *testing.T) (*ipmiclient.Client, *ipmiclient.Session, *peer, *clock.Driven, context.Context) {
	t.Helper()
	c, p, clk, ctx := connected(t, rightLogin)
	s, err := c.Login(ctx, rightLogin)
	if err != nil {
		t.Fatal(err)
	}
	p.took(3)
	return c, s, p, clk, ctx
}

// unanswered runs call, which meets silence, and takes the clock past its wait.
func unanswered(t *testing.T, clk *clock.Driven, wait time.Duration, call func() error) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- call() }()
	if err := clk.BlockUntil(1, time.Minute); err != nil {
		t.Fatal(err)
	}
	clk.Advance(wait - 1)
	if clk.Waiters() != 1 {
		t.Error("the wait is over too soon")
	}
	clk.Advance(1)
	return <-done
}

// A console goes through every message of a session under each suite, the peer checking each of them.
func TestSession(t *testing.T) {
	for _, id := range []uint8{0, 1, 2, 3, 6, 7, 8, 15, 16, 17} {
		for _, bmcKey := range []string{"", "bmc"} {
			t.Run(fmt.Sprintf("suite %d bmc key %q", id, bmcKey), func(t *testing.T) {
				l := rightLogin
				l.Suite, l.BMCKey = suite(id), bmcKey
				c, p, clk, ctx := connected(t, l)
				s, err := c.Login(ctx, l)
				if err != nil {
					t.Fatal(err)
				}
				if s.ID != systemID || s.Sequence != 1 {
					t.Errorf("session %#x at sequence %d", s.ID, s.Sequence)
				}
				for _, step := range []struct{ ask, get ipmi.Privilege }{{0, 2}, {ipmi.PrivilegeAdministrator, 4}, {0, 4}} {
					if got, err := s.SetPrivilege(ctx, step.ask); err != nil || got != step.get {
						t.Errorf("level %d after asking for %d, %v, want %d", got, step.ask, err, step.get)
					}
				}
				_, err = s.SetPrivilege(ctx, ipmi.PrivilegeOEM)
				wantErr(t, "a level over the session's", err, ipmiclient.CompletionError(0x81))
				if m, err := s.Command(ctx, app, getDevice); err != nil || m.Completion != 0 ||
					!bytes.Equal(m.Data, []byte{0x2a}) {
					t.Errorf("a command answered with %+v, %v", m, err)
				}
				m, err := s.Command(ctx, 0x2e, 9, 1, 2, 3)
				wantErr(t, "a command that is not served", err, ipmiclient.CompletionError(0xc1))
				if m.Completion != 0xc1 || !bytes.Equal(m.Data, []byte{1, 2, 3}) {
					t.Errorf("its response is not given beside the error: %+v", m)
				}
				if err := s.Close(ctx); err != nil {
					t.Error(err)
				}
				if clk.Waiters() != 0 {
					t.Error("a timer is left armed")
				}
				all := p.took(3 + 7)
				for i, b := range all[3:] {
					if d := packetOf(t, b); d.Sequence != uint32(i)+1 {
						t.Errorf("packet %d of the session has sequence number %d", i+1, d.Sequence)
					}
				}
			})
		}
	}
}

// What a login sends, field by field, since the peer takes more than one form of some of them.
func TestLoginMessages(t *testing.T) {
	l := rightLogin
	l.Role = 0x13
	c, p, _, ctx := connected(t, l)
	u, err := c.Setup(l)
	if err != nil {
		t.Fatal(err)
	}
	open, err := u.Open(ctx)
	if err != nil || open.SystemID != systemID || open.Privilege != ipmi.PrivilegeOperator {
		t.Errorf("Open Session Response %+v, %v", open, err)
	}
	two, err := u.RAKP1(ctx)
	if err != nil || string(two.SystemGUID[:]) != "the system's id." {
		t.Errorf("RAKP Message 2 %+v, %v", two, err)
	}
	if four, err := u.RAKP3(ctx); err != nil || len(four.Code) != 16 {
		t.Errorf("RAKP Message 4 %+v, %v", four, err)
	}
	all := p.took(3)
	request, err := rmcp.ParseOpenRequest(packetOf(t, all[0]).Payload)
	if err != nil || request.Privilege != ipmi.PrivilegeOperator || request.ConsoleID == 0 ||
		request.ConsoleID != u.Hand.ConsoleID {
		t.Errorf("Open Session Request %+v, %v", request, err)
	}
	one, err := rmcp.ParseRAKP1(packetOf(t, all[1]).Payload)
	if err != nil || one.Role != 0x13 || one.User != "console" || one.ConsoleRandom == [16]byte{} ||
		one.ConsoleRandom != u.Hand.ConsoleRandom || one.Tag == request.Tag ||
		binary.LittleEndian.Uint32(one.ConsoleRandom[:]) == request.ConsoleID {
		t.Errorf("RAKP Message 1 %+v, %v", one, err)
	}
	if other, err := c.Setup(l); err != nil || other.Hand.ConsoleID == u.Hand.ConsoleID ||
		other.Hand.ConsoleRandom == u.Hand.ConsoleRandom {
		t.Errorf("two setups of one client share an id or a random number, %v", err)
	}
}

func TestLongKeyRefused(t *testing.T) {
	c, _, _, ctx := connected(t, rightLogin)
	for _, l := range []ipmiclient.Login{{Password: strings.Repeat("p", 21)}, {BMCKey: strings.Repeat("k", 21)}} {
		_, err := c.Login(ctx, l)
		wantErr(t, "a key of 21 bytes", err, rmcp.ErrKeyLength)
	}
}

func TestOutsideSession(t *testing.T) {
	c, p, _, ctx := connected(t, rightLogin)
	if got, err := c.Capabilities(ctx, ipmi.PrivilegeOperator); err != nil || !bytes.Equal(got, capabilities) {
		t.Errorf("capabilities %x, %v", got, err)
	}
	if _, ok := decoded(t, p.took(1)[0]).(rmcp.Legacy); !ok {
		t.Error("the capabilities are not asked for in IPMI 1.5 framing")
	}
	_, err := c.Capabilities(ctx, ipmi.PrivilegeUser)
	wantErr(t, "capabilities at a level the peer refuses", err, ipmiclient.CompletionError(0xc1))
	p.took(1)
	legacy, err := c.LegacyCommand(ctx, app, 0x39, 4)
	wantErr(t, "a command in IPMI 1.5 framing that is not served", err, ipmiclient.CompletionError(0xc1))
	if legacy.Command != 0x39 || !bytes.Equal(legacy.Data, []byte{4}) {
		t.Errorf("its response is not given beside the error: %+v", legacy)
	}
	p.took(1)
	m, err := c.Command(ctx, 0x2c, 7, 5)
	wantErr(t, "a command outside a session that is not served", err, ipmiclient.CompletionError(0xc1))
	if m.NetFn != 0x2d || m.Command != 7 || m.To != 0x81 ||
		!bytes.Equal(m.Data, []byte{5}) {
		t.Errorf("a command outside a session answered with %+v, %v", m, err)
	}
	if d := packetOf(t, p.took(1)[0]); d.SessionID != 0 || d.Type != rmcp.PayloadIPMI {
		t.Errorf("a command outside a session sent as %+v", d)
	}
}

// The records come 16 bytes to an answer, and the first shorter one ends them, be it empty.
func TestCipherSuites(t *testing.T) {
	for _, n := range []int{0, 5, 15, 16, 20, 32, 35, 1024, 2000} {
		c, p, _, ctx := connected(t, rightLogin)
		records := make([]byte, n)
		for i := range records {
			records[i] = byte(i % 251)
		}
		p.records = records
		got, err := c.CipherSuites(ctx)
		if want := records[:min(n, 1024)]; err != nil || !bytes.Equal(got, want) {
			t.Errorf("%d bytes of %d records, %v", len(got), n, err)
		}
		p.took(min(n/16+1, 64))
	}
}

func TestPing(t *testing.T) {
	c, p, _, ctx := connected(t, rightLogin)
	tags := map[uint8]bool{}
	for range 300 {
		pong, err := c.Ping(ctx)
		if err != nil || pong.Entities != rmcp.EntitiesIPMI {
			t.Fatalf("a ping answered with %+v, %v", pong, err)
		}
		ping, ok := decoded(t, p.took(1)[0]).(rmcp.Ping)
		if !ok || ping.Tag != pong.Tag {
			t.Fatalf("the answer to %+v is %+v", ping, pong)
		}
		tags[ping.Tag] = true
	}
	if len(tags) != 255 || tags[0xff] {
		t.Errorf("%d tags in turn, the one that asks for no answer among them: %v", len(tags), tags[0xff])
	}
}

func TestSeed(t *testing.T) {
	exchange := func(seed string) [][]byte {
		c, p, _, ctx := connectedOn(t, rightLogin, seed)
		var came, answers [][]byte
		c.Incoming = func(b []byte) { came = append(came, b) }
		p.alters(func(answer []byte) [][]byte { answers = append(answers, answer); return [][]byte{answer} })
		if _, err := c.Ping(ctx); err != nil {
			t.Fatal(err)
		}
		s, err := c.Login(ctx, rightLogin)
		if err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if _, err := s.Command(ctx, app, getDevice); err != nil {
				t.Fatal(err)
			}
		}
		p.alters(nil)
		if !slices.EqualFunc(came, answers, bytes.Equal) || len(came) != 6 {
			t.Errorf("Incoming is given %d datagrams of the %d that came", len(came), len(answers))
		}
		return p.took(6)
	}
	one, same, other := exchange("seed"), exchange("seed"), exchange("another")
	for i := range one {
		if !bytes.Equal(one[i], same[i]) {
			t.Errorf("datagram %d is not the same for the same seed", i)
		}
		if bytes.Equal(one[i], other[i]) {
			t.Errorf("datagram %d is the same for another seed", i)
		}
	}
	if bytes.Equal(packetOf(t, one[4]).Payload[:16], packetOf(t, one[5]).Payload[:16]) {
		t.Error("two packets share an initialization vector")
	}
}

// A login that the server refuses, or that the console finds wrong, ends at the message that says so.
func TestRefusedLogin(t *testing.T) {
	for _, c := range []struct {
		name  string
		with  func(*ipmiclient.Login)
		want  error
		after int // the datagrams sent by then
	}{
		{"suite", func(l *ipmiclient.Login) { l.Suite = suite(3) },
			ipmiclient.StatusError{Answer: rmcp.PayloadOpenResponse, Status: rmcp.StatusNoSuiteMatch}, 1},
		{"user name", func(l *ipmiclient.Login) { l.User = "nobody" },
			ipmiclient.StatusError{Answer: rmcp.PayloadRAKP2, Status: rmcp.StatusUnauthorizedName}, 2},
		{"password", func(l *ipmiclient.Login) { l.Password = "wrong" }, rmcp.ErrIntegrity, 3},
		{"BMC key", func(l *ipmiclient.Login) { l.BMCKey = "wrong" }, rmcp.ErrIntegrity, 3},
	} {
		t.Run(c.name, func(t *testing.T) {
			client, p, _, ctx := connected(t, rightLogin)
			l := rightLogin
			c.with(&l)
			_, err := client.Login(ctx, l)
			wantErr(t, "login", err, c.want)
			p.took(c.after)
		})
	}
}

// A console that finds the code of RAKP Message 2 wrong says so in Message 3, and waits for no answer but the fence's.
func TestWrongPasswordTold(t *testing.T) {
	for fenced, n := range map[bool]int{false: 3, true: 6} { // the datagrams, each followed by its ping or by none
		c, p, _, ctx := connected(t, rightLogin)
		c.Fence = fenced
		out := 0
		c.Outgoing = func(b []byte) [][]byte { out++; return [][]byte{b} }
		l := rightLogin
		l.Password = "wrong"
		_, err := c.Login(ctx, l)
		wantErr(t, "login", err, rmcp.ErrIntegrity)
		if errors.Is(err, ipmiclient.ErrSilent) || out != 3 {
			t.Errorf("fenced %v: Outgoing saw %d messages, want 3, and the login gave %v", fenced, out, err)
		}
		m, err := rmcp.ParseRAKP3(packetOf(t, p.took(n)[2*n/3]).Payload)
		if err != nil || m.Status != rmcp.StatusInvalidCheckValue || m.SystemID != systemID || len(m.Code) != 0 {
			t.Errorf("fenced %v: RAKP Message 3 has status %#02x of session %#x, %v", fenced, m.Status, m.SystemID, err)
		}
	}
}

// A test drives the steps as it likes: on past a RAKP Message 2 that does not verify, over again, out of order, and with
// another handshake than the server's.
func TestSetupSteps(t *testing.T) {
	t.Run("wrong password carried on", func(t *testing.T) {
		c, _, _, ctx := connected(t, rightLogin)
		l := rightLogin
		l.Password = "wrong"
		u, err := c.Setup(l)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := u.Open(ctx); err != nil {
			t.Fatal(err)
		}
		two, err := u.RAKP1(ctx)
		wantErr(t, "RAKP Message 2", err, rmcp.ErrIntegrity)
		if two.Status != rmcp.StatusOK || len(two.Code) == 0 {
			t.Errorf("RAKP Message 2 is not given beside the error: %+v", two)
		}
		four, err := u.RAKP3(ctx)
		wantErr(t, "RAKP Message 4", err,
			ipmiclient.StatusError{Answer: rmcp.PayloadRAKP4, Status: rmcp.StatusInvalidCheckValue})
		if four.Status != rmcp.StatusInvalidCheckValue {
			t.Errorf("RAKP Message 4 is not given beside the error: %+v", four)
		}
	})
	t.Run("repeated", func(t *testing.T) {
		c, p, _, ctx := connected(t, rightLogin)
		u, err := c.Setup(rightLogin)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := u.Open(ctx); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if _, err := u.RAKP1(ctx); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := u.RAKP3(ctx); err != nil {
			t.Fatal(err)
		}
		p.took(4)
		s, err := u.Session()
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	t.Run("answers beside refusals", func(t *testing.T) {
		c, p, _, ctx := connected(t, rightLogin)
		l := rightLogin
		l.Suite = suite(3)
		u, err := c.Setup(l)
		if err != nil {
			t.Fatal(err)
		}
		open, err := u.Open(ctx)
		wantErr(t, "a suite that is not served", err,
			ipmiclient.StatusError{Answer: rmcp.PayloadOpenResponse, Status: rmcp.StatusNoSuiteMatch})
		if open.Status != rmcp.StatusNoSuiteMatch || open.ConsoleID != u.Hand.ConsoleID {
			t.Errorf("the Open Session Response is not given beside the error: %+v", open)
		}
		p.alters(func(answer []byte) [][]byte {
			m := rmcp.OpenResponse{Tag: answer[16], ConsoleID: u.Hand.ConsoleID, SystemID: 7, Authentication: 2}
			return [][]byte{p.packet(rmcp.PayloadOpenResponse, m)}
		})
		open, err = u.Open(ctx)
		wantErr(t, "algorithms not proposed", err, ipmiclient.ErrAnswer)
		if open.Authentication != 2 || open.SystemID != 7 {
			t.Errorf("the Open Session Response is not given beside the error: %+v", open)
		}
		p.alters(nil)
		two, err := u.RAKP1(ctx)
		wantErr(t, "a message 1 to no session", err,
			ipmiclient.StatusError{Answer: rmcp.PayloadRAKP2, Status: rmcp.StatusInvalidSessionID})
		if two.Status != rmcp.StatusInvalidSessionID {
			t.Errorf("RAKP Message 2 is not given beside the error: %+v", two)
		}
	})
	t.Run("unknown session", func(t *testing.T) {
		c, p, _, ctx := connected(t, rightLogin)
		u, err := c.Setup(rightLogin)
		if err != nil {
			t.Fatal(err)
		}
		u.Hand.SystemID = 0x01020304
		_, err = u.RAKP1(ctx)
		wantErr(t, "a message 1 to no session", err,
			ipmiclient.StatusError{Answer: rmcp.PayloadRAKP2, Status: rmcp.StatusInvalidSessionID})
		one, err := rmcp.ParseRAKP1(packetOf(t, p.took(1)[0]).Payload)
		if err != nil || one.SystemID != 0x01020304 {
			t.Errorf("RAKP Message 1 %+v, %v", one, err)
		}
		_, err = u.RAKP3(ctx)
		wantErr(t, "a message 3 to no session", err,
			ipmiclient.StatusError{Answer: rmcp.PayloadRAKP4, Status: rmcp.StatusInvalidCheckValue})
		three, err := rmcp.ParseRAKP3(packetOf(t, p.took(1)[0]).Payload)
		if err != nil || three.SystemID != 0x01020304 {
			t.Errorf("RAKP Message 3 %+v, %v", three, err)
		}
	})
}

func TestSilence(t *testing.T) {
	t.Run("clock", func(t *testing.T) {
		c, p, clk, ctx := connected(t, rightLogin)
		p.alters(func([]byte) [][]byte { return nil })
		ping := func() error { return second(c.Ping(ctx)) }
		wantErr(t, "the wait unset", unanswered(t, clk, 10*time.Second, ping), ipmiclient.ErrSilent)
		c.Wait = time.Second
		wantErr(t, "the wait set", unanswered(t, clk, time.Second, ping), ipmiclient.ErrSilent)
		p.took(2)
	})
	t.Run("context", func(t *testing.T) {
		c, _, clk, ctx := connected(t, rightLogin)
		ctx, cancel := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { done <- second(c.Receive(ctx)) }()
		if err := clk.BlockUntil(1, time.Minute); err != nil {
			t.Fatal(err)
		}
		cancel()
		wantErr(t, "a call whose context ends", <-done, context.Canceled)
		if clk.Waiters() != 0 {
			t.Error("a timer is left armed")
		}
		wantErr(t, "a call whose context has ended", second(c.Ping(ctx)), context.Canceled)
	})
	t.Run("close", func(t *testing.T) {
		c, _, clk, ctx := connected(t, rightLogin)
		done := make(chan error, 1)
		go func() { done <- second(c.Receive(ctx)) }()
		if err := clk.BlockUntil(1, time.Minute); err != nil {
			t.Fatal(err)
		}
		if err := c.Close(); err != nil {
			t.Error(err)
		}
		wantErr(t, "a call that Close ends", <-done, net.ErrClosed)
		wantErr(t, "a datagram sent after Close", c.Send([]byte("?")), io.ErrClosedPipe)
	})
}

// second is the error of a call that returns a value too.
func second[T any](_ T, err error) error { return err }

// Datagrams that answer something else are passed over, and told from silence when no answer follows.
func TestOtherAnswers(t *testing.T) {
	message := func(b []byte, change func(*rmcp.Message)) []byte {
		m, err := rmcp.ParseMessage(b)
		if err != nil {
			panic(err)
		}
		change(&m)
		if b, err = m.MarshalBinary(); err != nil {
			panic(err)
		}
		return b
	}
	setupOf := func(b []byte) []byte { // a message of the setup with another tag
		b = slices.Clone(b)
		b[16]++
		return b
	}
	console := func(b []byte) []byte { // and one for another console session
		b = slices.Clone(b)
		b[20]++
		return b
	}
	login := func(step int) func(context.Context, *ipmiclient.Client) error {
		return func(ctx context.Context, c *ipmiclient.Client) error {
			u, err := c.Setup(rightLogin)
			if err == nil && step > 0 {
				_, err = u.Open(ctx)
			}
			if err == nil && step > 1 {
				_, err = u.RAKP1(ctx)
			}
			if err != nil {
				return err
			}
			return []func() error{
				func() error { return second(u.Open(ctx)) },
				func() error { return second(u.RAKP1(ctx)) },
				func() error { return second(u.RAKP3(ctx)) },
			}[step]()
		}
	}
	legacy := func(change func(*rmcp.Message)) func(*peer, []byte) []byte {
		return func(p *peer, b []byte) []byte {
			d, _ := rmcp.Decode(b, 1024)
			return p.must(rmcp.Encode(rmcp.Legacy{Payload: message(d.(rmcp.Legacy).Payload, change)}))
		}
	}
	outside := func(ctx context.Context, c *ipmiclient.Client) error { return second(c.Command(ctx, app, getDevice)) }
	for _, tc := range []struct {
		name   string
		before int // answers that go out untouched
		other  func(*peer, []byte) []byte
		call   func(context.Context, *ipmiclient.Client) error
	}{
		{"pong tag", 0, func(_ *peer, b []byte) []byte { b = slices.Clone(b); b[9]++; return b },
			func(ctx context.Context, c *ipmiclient.Client) error { return second(c.Ping(ctx)) }},
		{"pong for a message", 0, func(p *peer, _ []byte) []byte { return p.must(rmcp.Encode(rmcp.Pong{})) }, login(0)},
		{"open tag", 0, func(_ *peer, b []byte) []byte { return setupOf(b) }, login(0)},
		{"open console", 0, func(_ *peer, b []byte) []byte { return console(b) }, login(0)},
		{"refusal to another console", 0, func(p *peer, b []byte) []byte {
			return p.packet(rmcp.PayloadOpenResponse, rmcp.OpenResponse{Tag: b[16], Status: rmcp.StatusNoResources, ConsoleID: 1})
		}, login(0)},
		{"session of no console", 0, func(_ *peer, b []byte) []byte {
			return slices.Concat(b[:20], []byte{0, 0, 0, 0}, b[24:])
		}, login(0)},
		{"RAKP 2 tag", 1, func(_ *peer, b []byte) []byte { return setupOf(b) }, login(1)},
		{"RAKP 2 console", 1, func(_ *peer, b []byte) []byte { return console(b) }, login(1)},
		{"RAKP 4 tag", 2, func(_ *peer, b []byte) []byte { return setupOf(b) }, login(2)},
		{"RAKP 4 console", 2, func(_ *peer, b []byte) []byte { return console(b) }, login(2)},
		{"setup type", 0, func(p *peer, b []byte) []byte {
			d, _ := rmcp.Decode(b, 1024)
			return p.must(rmcp.Encode(rmcp.Packet{Type: rmcp.PayloadRAKP4, Payload: d.(rmcp.Packet).Payload}))
		}, login(0)},
		{"command", 0, legacy(func(m *rmcp.Message) { m.Command++ }), capabilitiesOf},
		{"function", 0, legacy(func(m *rmcp.Message) { m.NetFn += 2 }), capabilitiesOf},
		{"message sequence", 0, legacy(func(m *rmcp.Message) { m.Sequence ^= 1 }), capabilitiesOf},
		{"framing", 0, func(p *peer, b []byte) []byte {
			d, _ := rmcp.Decode(b, 1024)
			return p.must(rmcp.Encode(rmcp.Packet{Payload: d.(rmcp.Legacy).Payload}))
		}, capabilitiesOf},
		{"session", 0, func(_ *peer, b []byte) []byte { b = slices.Clone(b); b[6]++; return b }, outside},
		{"payload type", 0, func(_ *peer, b []byte) []byte { b = slices.Clone(b); b[5] = rmcp.PayloadRAKP4; return b }, outside},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, follows := range []bool{true, false} {
				c, p, clk, ctx := connected(t, rightLogin)
				n := 0
				p.alters(func(answer []byte) [][]byte {
					if n++; n <= tc.before {
						return [][]byte{answer}
					}
					other := tc.other(p, answer)
					if follows {
						return [][]byte{other, answer}
					}
					return [][]byte{other, other} // the client has taken the first once the second is written
				})
				if follows {
					if err := tc.call(ctx, c); err != nil {
						t.Errorf("the answer that follows is not taken: %v", err)
					}
					continue
				}
				done := make(chan error, 1)
				go func() { done <- tc.call(ctx, c) }()
				for range tc.before + 1 {
					<-p.answered
				}
				clk.Advance(c.Wait)
				wantErr(t, "no answer but another's", <-done, ipmiclient.ErrAnswer)
			}
		})
	}
}

func capabilitiesOf(ctx context.Context, c *ipmiclient.Client) error {
	return second(c.Capabilities(ctx, ipmi.PrivilegeOperator))
}

// Two sessions on one connection each take their own packets alone.
func TestSessionAnswers(t *testing.T) {
	_, s, p, _, ctx := loggedIn(t)
	run := func() error { return second(s.Command(ctx, app, getDevice)) }
	p.alters(func(answer []byte) [][]byte {
		other := slices.Clone(answer)
		other[6]++ // the session id
		outside := p.must(rmcp.Encode(rmcp.Packet{Payload: []byte{1}}))
		console := p.must(p.cipher.Seal(rmcp.Packet{Type: rmcp.PayloadSOL, SessionID: p.hand.ConsoleID, Sequence: 9,
			Payload: []byte{1}}, [16]byte{}))
		return [][]byte{other, outside, console, answer}
	})
	if err := run(); err != nil {
		t.Errorf("the answer after another session's: %v", err)
	}
	var last []byte
	p.alters(func(answer []byte) [][]byte {
		last = answer
		forged := slices.Clone(answer)
		forged[len(forged)-1]++
		return [][]byte{forged}
	})
	wantErr(t, "a forged answer", run(), rmcp.ErrIntegrity)
	// The forged answer used up no sequence number, so its original is let in once, as a late answer, then refused.
	p.alters(func(answer []byte) [][]byte { return [][]byte{last, answer} })
	if err := run(); err != nil {
		t.Errorf("the answer after a late one: %v", err)
	}
	p.alters(func([]byte) [][]byte { return [][]byte{last} })
	wantErr(t, "a repeated answer", run(), rmcp.ErrSequence)
}

// An answer that breaks the protocol ends the call at once.
func TestBadAnswers(t *testing.T) {
	payload := func(f func([]byte) []byte) func(*peer, []byte) []byte {
		return func(p *peer, b []byte) []byte {
			d, _ := rmcp.Decode(b, 1024)
			m, _ := rmcp.ParseMessage(d.(rmcp.Packet).Payload)
			m.Data = f(m.Data)
			return p.must(rmcp.Encode(rmcp.Packet{Payload: p.must(m.MarshalBinary())}))
		}
	}
	algorithm := func(at int) func(*peer, []byte) []byte {
		return func(_ *peer, b []byte) []byte { b = slices.Clone(b); b[at] = 2; return b }
	}
	suites := func(ctx context.Context, c *ipmiclient.Client) error { return second(c.CipherSuites(ctx)) }
	open := func(ctx context.Context, c *ipmiclient.Client) error { return second(c.Login(ctx, rightLogin)) }
	for _, tc := range []struct {
		name string
		bad  func(*peer, []byte) []byte
		call func(context.Context, *ipmiclient.Client) error
		want error
	}{
		{"truncated", func(_ *peer, b []byte) []byte { return b[:len(b)-1] }, capabilitiesOf, ipmi.ErrMalformed},
		{"checksum", func(_ *peer, b []byte) []byte { b = slices.Clone(b); b[len(b)-1]++; return b }, capabilitiesOf,
			ipmi.ErrMalformed},
		{"setup message", func(_ *peer, _ []byte) []byte {
			b, _ := rmcp.Encode(rmcp.Packet{Type: rmcp.PayloadOpenResponse, Payload: []byte{0}})
			return b
		}, open, ipmi.ErrMalformed},
		{"authentication not proposed", algorithm(32), open, ipmiclient.ErrAnswer},
		{"integrity not proposed", algorithm(40), open, ipmiclient.ErrAnswer},
		{"confidentiality not proposed", algorithm(48), open, ipmiclient.ErrAnswer},
		{"suites without a channel", payload(func([]byte) []byte { return nil }), suites, ipmiclient.ErrAnswer},
		{"suites over 16 bytes", payload(func([]byte) []byte { return make([]byte, 18) }), suites, ipmiclient.ErrAnswer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, p, _, ctx := connected(t, rightLogin)
			p.alters(func(answer []byte) [][]byte { return [][]byte{tc.bad(p, answer)} })
			wantErr(t, tc.name, tc.call(ctx, c), tc.want)
		})
	}
	t.Run("in a session", func(t *testing.T) {
		_, s, p, _, ctx := loggedIn(t)
		answers := func(completion uint8, data ...byte) {
			p.alters(func([]byte) [][]byte {
				m := p.last
				m.Completion, m.Data = completion, data
				p.sent++
				return [][]byte{p.seal(p.sent, p.must(m.MarshalBinary()))}
			})
		}
		answers(0)
		wantErr(t, "no level", second(s.SetPrivilege(ctx, 0)), ipmiclient.ErrAnswer)
		answers(0, 2, 2)
		wantErr(t, "two levels", second(s.SetPrivilege(ctx, 0)), ipmiclient.ErrAnswer)
		answers(0x87)
		wantErr(t, "a session that is not closed", s.Close(ctx), ipmiclient.CompletionError(0x87))
	})
}

// Outgoing drops, repeats and changes what is sent.
func TestOutgoing(t *testing.T) {
	c, s, p, clk, ctx := loggedIn(t)
	run := func() error { return second(s.Command(ctx, app, getDevice)) }
	var made [][]byte
	c.Outgoing = func(b []byte) [][]byte { made = append(made, b); return nil }
	wantErr(t, "a datagram dropped", unanswered(t, clk, c.Wait, run), ipmiclient.ErrSilent)
	p.took(0)
	c.Outgoing = func(b []byte) [][]byte { return [][]byte{b, b} }
	if err := run(); err != nil {
		t.Error(err)
	}
	if all := p.took(2); !bytes.Equal(all[0], all[1]) || bytes.Equal(all[0], made[0]) {
		t.Error("a datagram is not repeated")
	}
	c.Outgoing = func(b []byte) [][]byte { b[len(b)-1]++; return [][]byte{b} }
	wantErr(t, "a datagram corrupted", unanswered(t, clk, c.Wait, run), ipmiclient.ErrSilent)
	p.took(1)
	c.Outgoing = nil
	if err := run(); err != nil {
		t.Error(err)
	}
}

// What must be dropped is sealed or sent as it is, and the pong that comes next shows that it was.
func TestDropped(t *testing.T) {
	c, s, p, _, ctx := loggedIn(t)
	request, err := rmcp.Message{To: 0x20, From: 0x81, NetFn: app, Command: getDevice}.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	seal := func(id, sequence uint32, kind uint8) []byte {
		s.ID, s.Sequence = id, sequence
		b, err := s.Seal(kind, request)
		if err != nil {
			t.Fatal(err)
		}
		if d := packetOf(t, b); d.SessionID != id || d.Sequence != sequence || d.Type != kind {
			t.Errorf("sealed as %+v", d)
		}
		return b
	}
	answered := func(b []byte) rmcp.Datagram {
		ping, err := rmcp.Encode(rmcp.Ping{Tag: 5})
		if err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(c.Send(b), c.Send(ping)); err != nil {
			t.Fatal(err)
		}
		got, err := c.Receive(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return decoded(t, got)
	}
	pong := rmcp.Pong{Tag: 5, Enterprise: rmcp.ASFEnterprise, Entities: rmcp.EntitiesIPMI}
	c.Outgoing = func([]byte) [][]byte { t.Error("Outgoing is given what Send sends"); return nil }
	if d, ok := answered(seal(systemID, 20, rmcp.PayloadIPMI)).(rmcp.Packet); !ok || d.SessionID == 0 {
		t.Errorf("a request that is right is answered with %+v", d)
	}
	var taken []byte
	c.Incoming = func(b []byte) { taken = b }
	if b, err := c.Receive(ctx); err != nil || decoded(t, b) != rmcp.Datagram(pong) || !bytes.Equal(taken, b) {
		t.Errorf("then %x, %v", b, err)
	}
	for _, drop := range []struct {
		name     string
		datagram []byte
	}{
		{"a number used before", seal(systemID, 20, rmcp.PayloadIPMI)},
		{"a number out of the window", seal(systemID, 100, rmcp.PayloadIPMI)},
		{"an unknown session", seal(systemID+1, 21, rmcp.PayloadIPMI)},
		{"a payload that is not served", seal(systemID, 22, rmcp.PayloadSOL)},
		{"no datagram of RMCP", []byte("?")},
	} {
		if d := answered(drop.datagram); d != rmcp.Datagram(pong) {
			t.Errorf("%s is answered with %+v", drop.name, d)
		}
	}
	p.took(12)
	if seal(systemID, 0xffffffff, rmcp.PayloadIPMI); s.Sequence != 1 {
		t.Errorf("the number after the last is %d", s.Sequence)
	}
}

// Receive gives what came as it is, be it no datagram of RMCP.
func TestReceive(t *testing.T) {
	c, p, clk, ctx := connected(t, rightLogin)
	p.alters(func([]byte) [][]byte { return [][]byte{[]byte("?"), bytes.Repeat([]byte("x"), 65507)} })
	ping, err := rmcp.Encode(rmcp.Ping{})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Send(ping); err != nil {
		t.Fatal(err)
	}
	one, err := c.Receive(ctx)
	if err != nil {
		t.Fatal(err)
	}
	two, err := c.Receive(ctx)
	if err != nil || string(one) != "?" || !bytes.Equal(two, bytes.Repeat([]byte("x"), 65507)) {
		t.Errorf("%d bytes, then %d, %v", len(one), len(two), err)
	}
	wantErr(t, "nothing more", unanswered(t, clk, c.Wait, func() error { return second(c.Receive(ctx)) }),
		ipmiclient.ErrSilent)
}
