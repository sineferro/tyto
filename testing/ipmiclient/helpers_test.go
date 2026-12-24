// SPDX-License-Identifier: BSD-3-Clause

package ipmiclient_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"net"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/internal/rmcp"
	"github.com/sineferro/tyto/testing/ipmiclient"
)

// The commands the peer knows, of the application function.
const (
	app          = 0x06
	getDevice    = 0x01
	getAuthCap   = 0x38
	setLevel     = 0x3b
	closeSession = 0x3c
	getSuites    = 0x54
)

const systemID = 0x5a6b7c8d

var capabilities = []byte{1, 0x80, 4, 2, 0, 0, 0, 0}

// peer is a managed system of one account, which keeps one session at a time and takes only what is right. It echoes the
// data of a command it does not know beside completion code 0xc1.
type peer struct {
	t         *testing.T
	conn      net.Conn
	suite     ipmi.Suite
	user, bmc rmcp.Key
	records   []byte // of its cipher suites

	hand   rmcp.Handshake
	level  ipmi.Privilege
	cipher rmcp.Cipher
	window rmcp.Window
	sent   uint32
	last   rmcp.Message // the response made last

	seen     chan []byte   // every datagram that came
	answered chan struct{} // one for each of them, once the client's side of the pipe has taken every answer to it

	mu    sync.Mutex
	alter func(answer []byte) [][]byte
}

var rightLogin = ipmiclient.Login{Suite: suite(17), Role: 0x14, User: "console", Password: "right", BMCKey: "bmc"}

func suite(id uint8) ipmi.Suite {
	s, ok := ipmi.LookupSuite(id)
	if !ok {
		panic("no such suite")
	}
	return s
}

func mustKey(t *testing.T, secret string) rmcp.Key {
	t.Helper()
	k, err := rmcp.NewKey([]byte(secret))
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// connected is a client and the peer it is connected to, which takes the login l. The client's clock is driven, and the
// context bounds what no one advances it for.
func connected(t *testing.T, l ipmiclient.Login) (*ipmiclient.Client, *peer, *clock.Driven, context.Context) {
	t.Helper()
	return connectedOn(t, l, "seed")
}

func connectedOn(t *testing.T, l ipmiclient.Login, seed string) (*ipmiclient.Client, *peer, *clock.Driven, context.Context) {
	t.Helper()
	near, far := net.Pipe()
	return connectedBy(t, near, far, l, seed)
}

func connectedBy(t *testing.T, near, far net.Conn, l ipmiclient.Login, seed string) (*ipmiclient.Client, *peer, *clock.Driven,
	context.Context) {
	t.Helper()
	p := &peer{t: t, conn: far, suite: l.Suite, user: mustKey(t, l.Password), bmc: mustKey(t, l.BMCKey),
		hand: rmcp.Handshake{User: l.User, SystemRandom: [16]byte([]byte("system's random.")),
			SystemGUID: [16]byte([]byte("the system's id."))},
		seen: make(chan []byte, 1024), answered: make(chan struct{}, 1024)}
	served := make(chan struct{})
	go func() {
		defer close(served)
		p.serve()
	}()
	clk := clock.NewDriven(time.Unix(0, 0))
	c := ipmiclient.New(near, clk, []byte(seed))
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	t.Cleanup(func() {
		cancel()
		c.Close()
		far.Close()
		<-served
	})
	return c, p, clk, ctx
}

// alters sets what the peer sends in place of each answer from now on.
func (p *peer) alters(f func(answer []byte) [][]byte) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.alter = f
}

func (p *peer) serve() {
	b := make([]byte, 1<<16)
	for {
		n, err := p.conn.Read(b)
		if err != nil {
			return
		}
		got := slices.Clone(b[:n])
		p.seen <- got
		var out [][]byte
		if a := p.answer(got); a != nil {
			out = [][]byte{a}
			p.mu.Lock()
			if p.alter != nil {
				out = p.alter(a)
			}
			p.mu.Unlock()
		}
		for _, a := range out {
			if _, err := p.conn.Write(a); err != nil {
				return
			}
		}
		p.answered <- struct{}{}
	}
}

// took is the n datagrams that have come since it was last called.
func (p *peer) took(n int) [][]byte {
	p.t.Helper()
	var all [][]byte
	for range n {
		select {
		case b := <-p.seen:
			all = append(all, b)
		case <-time.After(time.Minute):
			p.t.Fatalf("%d datagrams came, want %d", len(all), n)
		}
	}
	if len(p.seen) != 0 {
		p.t.Fatalf("more than %d datagrams came", n)
	}
	return all
}

// must is the bytes of a value that the peer has no reason to fail to write.
func (p *peer) must(b []byte, err error) []byte {
	if err != nil {
		p.t.Errorf("the peer cannot answer: %v", err)
	}
	return b
}

func (p *peer) packet(kind uint8, m interface{ MarshalBinary() ([]byte, error) }) []byte {
	return p.must(rmcp.Encode(rmcp.Packet{Type: kind, Payload: p.must(m.MarshalBinary())}))
}

// answer is the datagram that answers b, or nil for one to be dropped.
func (p *peer) answer(b []byte) []byte {
	d, err := rmcp.Decode(b, 1024)
	if err != nil {
		return nil
	}
	switch d := d.(type) {
	case rmcp.Ping:
		return p.must(rmcp.Encode(rmcp.Pong{Tag: d.Tag, Enterprise: rmcp.ASFEnterprise, Entities: rmcp.EntitiesIPMI}))
	case rmcp.Legacy:
		return p.must(rmcp.Encode(rmcp.Legacy{Payload: p.runs(d.Payload)}))
	case rmcp.Packet:
		switch {
		case d.SessionID == 0 && d.Type == rmcp.PayloadIPMI:
			return p.must(rmcp.Encode(rmcp.Packet{Payload: p.runs(d.Payload)}))
		case d.SessionID == 0:
			return p.sets(d)
		case d.SessionID == p.hand.SystemID:
			payload, err := p.cipher.Open(d, &p.window)
			if err != nil || d.Type != rmcp.PayloadIPMI {
				return nil
			}
			p.sent++
			return p.seal(p.sent, p.runs(payload))
		}
	}
	return nil
}

func (p *peer) seal(sequence uint32, payload []byte) []byte {
	return p.must(p.cipher.Seal(rmcp.Packet{SessionID: p.hand.ConsoleID, Sequence: sequence, Payload: payload},
		[16]byte{byte(sequence)}))
}

// sets answers a message of a session setup.
func (p *peer) sets(d rmcp.Packet) []byte {
	switch d.Type {
	case rmcp.PayloadOpenRequest:
		m, err := rmcp.ParseOpenRequest(d.Payload)
		rsp := rmcp.OpenResponse{Tag: m.Tag, ConsoleID: m.ConsoleID, Privilege: m.Privilege, SystemID: systemID,
			Authentication: p.suite.Authentication, Integrity: p.suite.Integrity, Confidentiality: p.suite.Confidentiality}
		if err != nil || !slices.Equal(m.Authentication, []ipmi.Authentication{p.suite.Authentication}) ||
			!slices.Equal(m.Integrity, []ipmi.Integrity{p.suite.Integrity}) ||
			!slices.Equal(m.Confidentiality, []ipmi.Confidentiality{p.suite.Confidentiality}) {
			rsp.Status = rmcp.StatusNoSuiteMatch
		} else {
			p.hand.Suite, p.hand.ConsoleID, p.hand.SystemID = p.suite, m.ConsoleID, systemID
		}
		return p.packet(rmcp.PayloadOpenResponse, rsp)
	case rmcp.PayloadRAKP1:
		m, err := rmcp.ParseRAKP1(d.Payload)
		rsp := rmcp.RAKP2{Tag: m.Tag, ConsoleID: p.hand.ConsoleID, SystemRandom: p.hand.SystemRandom,
			SystemGUID: p.hand.SystemGUID}
		switch {
		case err != nil:
			rsp.Status = rmcp.StatusIllegalParameter
		case m.SystemID != p.hand.SystemID:
			rsp.Status, rsp.ConsoleID = rmcp.StatusInvalidSessionID, 0 // whose session it was to be is not known
		case m.User != p.hand.User:
			rsp.Status = rmcp.StatusUnauthorizedName
		default:
			p.hand.ConsoleRandom, p.hand.Role = m.ConsoleRandom, m.Role
			rsp.Code = p.must(p.hand.RAKP2Code(p.user))
		}
		return p.packet(rmcp.PayloadRAKP2, rsp)
	case rmcp.PayloadRAKP3:
		m, err := rmcp.ParseRAKP3(d.Payload)
		if m.Status != rmcp.StatusOK {
			return nil
		}
		rsp := rmcp.RAKP4{Tag: m.Tag, ConsoleID: p.hand.ConsoleID}
		if err != nil || m.SystemID != p.hand.SystemID || p.hand.VerifyRAKP3(m.Code, p.user) != nil {
			rsp.Status = rmcp.StatusInvalidCheckValue
			return p.packet(rmcp.PayloadRAKP4, rsp)
		}
		rsp.Code = p.must(p.hand.RAKP4Code(p.user, p.bmc))
		if p.cipher, err = p.hand.Cipher(p.user, p.bmc); err != nil {
			p.t.Error(err)
		}
		p.window, p.sent, p.level = rmcp.Window{}, 0, ipmi.PrivilegeUser
		return p.packet(rmcp.PayloadRAKP4, rsp)
	}
	return nil
}

// runs is the response to a request.
func (p *peer) runs(payload []byte) []byte {
	m, err := rmcp.ParseMessage(payload)
	if err != nil || m.To != 0x20 || m.From != 0x81 {
		p.t.Errorf("a request from %#x to %#x: %v", m.From, m.To, err)
	}
	rsp := rmcp.Message{To: m.From, From: m.To, NetFn: m.NetFn | 1, Sequence: m.Sequence, Command: m.Command}
	switch {
	case m.NetFn != app:
		rsp.Completion, rsp.Data = 0xc1, m.Data
	case m.Command == getDevice:
		rsp.Data = []byte{0x2a}
	case m.Command == getAuthCap && bytes.Equal(m.Data, []byte{0x8e, byte(ipmi.PrivilegeOperator)}):
		rsp.Data = capabilities
	case m.Command == getSuites && len(m.Data) == 3 && m.Data[0] == 0x0e && m.Data[1] == 0 && m.Data[2]&0xc0 == 0x80:
		rest := p.records[min(16*int(m.Data[2]&0x3f), len(p.records)):]
		rsp.Data = append([]byte{1}, rest[:min(16, len(rest))]...)
	case m.Command == setLevel && len(m.Data) == 1:
		if level := ipmi.Privilege(m.Data[0]); level > p.hand.Role.Privilege() {
			rsp.Completion = 0x81
		} else if level != 0 {
			p.level = level
		}
		if rsp.Completion == 0 {
			rsp.Data = []byte{byte(p.level)}
		}
	case m.Command == closeSession && bytes.Equal(m.Data, binary.LittleEndian.AppendUint32(nil, systemID)):
	default:
		rsp.Completion, rsp.Data = 0xc1, m.Data
	}
	p.last = rsp
	return p.must(rsp.MarshalBinary())
}
