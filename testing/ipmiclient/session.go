// SPDX-License-Identifier: BSD-3-Clause

package ipmiclient

import (
	"context"
	"encoding/binary"
	"errors"

	"github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/internal/rmcp"
)

// Login is what a session is opened with. Its zero Suite is suite 0, which protects nothing.
type Login struct {
	Suite ipmi.Suite
	// Role goes out as it is in RAKP Message 1, and the privilege level of it in the Open Session Request.
	Role rmcp.Role
	User string
	// BMCKey is empty for a server that has none.
	Password, BMCKey string
}

// Setup is a session setup under way. Its steps Open, RAKP1 and RAKP3 each send one message and give its answer, also
// beside the error when the answer is a refusal or does not verify.
type Setup struct {
	// Hand is what the messages say and their codes cover. Setup draws the console's id and random number, and the steps
	// fill in the server's. A test that changes it between steps sends what it holds.
	Hand rmcp.Handshake

	c         *Client
	user, bmc rmcp.Key
}

// Setup begins a session setup, and sends nothing.
func (c *Client) Setup(l Login) (*Setup, error) {
	user, err := rmcp.NewKey([]byte(l.Password))
	if err != nil {
		return nil, err
	}
	bmc, err := rmcp.NewKey([]byte(l.BMCKey))
	if err != nil {
		return nil, err
	}
	id := c.draw()
	return &Setup{c: c, user: user, bmc: bmc, Hand: rmcp.Handshake{Suite: l.Suite, Role: l.Role, User: l.User,
		ConsoleID: max(1, binary.LittleEndian.Uint32(id[:])), ConsoleRandom: c.draw()}}, nil
}

// Login opens a session by every step of a Setup, and stops at the first that fails. Where the server does not know the
// password it tells the server so, as a console does, which is how the server comes to count a login that failed.
func (c *Client) Login(ctx context.Context, l Login) (*Session, error) {
	u, err := c.Setup(l)
	if err != nil {
		return nil, err
	}
	if _, err := u.Open(ctx); err != nil {
		return nil, err
	}
	_, err = u.RAKP1(ctx)
	if errors.Is(err, rmcp.ErrIntegrity) {
		return nil, errors.Join(err, u.refuse(ctx))
	}
	if err != nil {
		return nil, err
	}
	if _, err := u.RAKP3(ctx); err != nil {
		return nil, err
	}
	return u.Session()
}

// head is what the answers of a setup have in common.
type head struct {
	tag    uint8
	status rmcp.Status
	id     uint32
}

// step sends a message of the setup and gives the answer of its tag, of the payload type that follows its own.
func step[T any](ctx context.Context, u *Setup, payloadType, tag uint8, m interface{ MarshalBinary() ([]byte, error) },
	parse func([]byte) (T, error), headOf func(T) head) (T, error) {
	var answer T
	payload, err := m.MarshalBinary()
	if err != nil {
		return answer, err
	}
	request, err := rmcp.Encode(rmcp.Packet{Type: payloadType, Payload: payload})
	if err != nil {
		return answer, err
	}
	err = u.c.exchange(ctx, request, func(d rmcp.Datagram) (bool, error) {
		p, ok := d.(rmcp.Packet)
		if !ok || p.Type != payloadType+1 {
			return false, nil
		}
		a, err := parse(p.Payload)
		if err != nil {
			return false, err
		}
		h := headOf(a)
		// A server that refuses a message since it knows no such session cannot tell the console's id, and gives none.
		if h.tag != tag || h.id != u.Hand.ConsoleID && (h.status == rmcp.StatusOK || h.id != 0) {
			return false, nil
		}
		answer = a
		if h.status != rmcp.StatusOK {
			return true, StatusError{Answer: p.Type, Status: h.status}
		}
		return true, nil
	})
	return answer, err
}

// Open sends the Open Session Request, which proposes the algorithms of the suite alone. An answer that names others is
// refused with ErrAnswer.
func (u *Setup) Open(ctx context.Context) (rmcp.OpenResponse, error) {
	s := u.Hand.Suite
	m := rmcp.OpenRequest{Tag: u.c.tag(), Privilege: u.Hand.Role.Privilege(), ConsoleID: u.Hand.ConsoleID,
		Authentication: []ipmi.Authentication{s.Authentication}, Integrity: []ipmi.Integrity{s.Integrity},
		Confidentiality: []ipmi.Confidentiality{s.Confidentiality}}
	a, err := step(ctx, u, rmcp.PayloadOpenRequest, m.Tag, m, rmcp.ParseOpenResponse,
		func(a rmcp.OpenResponse) head { return head{a.Tag, a.Status, a.ConsoleID} })
	if err != nil {
		return a, err
	}
	u.Hand.SystemID = a.SystemID
	if a.Authentication != s.Authentication || a.Integrity != s.Integrity || a.Confidentiality != s.Confidentiality {
		return a, ErrAnswer
	}
	return a, nil
}

// RAKP1 sends RAKP Message 1 and gives Message 2. One whose code is not of the user's password fails with
// rmcp.ErrIntegrity, and RAKP3 may be sent all the same.
func (u *Setup) RAKP1(ctx context.Context) (rmcp.RAKP2, error) {
	m := rmcp.RAKP1{Tag: u.c.tag(), SystemID: u.Hand.SystemID, ConsoleRandom: u.Hand.ConsoleRandom, Role: u.Hand.Role,
		User: u.Hand.User}
	a, err := step(ctx, u, rmcp.PayloadRAKP1, m.Tag, m, rmcp.ParseRAKP2,
		func(a rmcp.RAKP2) head { return head{a.Tag, a.Status, a.ConsoleID} })
	if err != nil {
		return a, err
	}
	u.Hand.SystemRandom, u.Hand.SystemGUID = a.SystemRandom, a.SystemGUID
	return a, u.Hand.VerifyRAKP2(a.Code, u.user)
}

// RAKP3 sends RAKP Message 3 and gives Message 4. One whose code is not of the session's keys fails with
// rmcp.ErrIntegrity.
func (u *Setup) RAKP3(ctx context.Context) (rmcp.RAKP4, error) {
	code, err := u.Hand.RAKP3Code(u.user)
	if err != nil {
		return rmcp.RAKP4{}, err
	}
	m := rmcp.RAKP3{Tag: u.c.tag(), SystemID: u.Hand.SystemID, Code: code}
	a, err := step(ctx, u, rmcp.PayloadRAKP3, m.Tag, m, rmcp.ParseRAKP4,
		func(a rmcp.RAKP4) head { return head{a.Tag, a.Status, a.ConsoleID} })
	if err != nil {
		return a, err
	}
	return a, u.Hand.VerifyRAKP4(a.Code, u.user, u.bmc)
}

// refuse ends the setup with a RAKP Message 3 that says the code of Message 2 is wrong, which no server answers. With a
// fence it returns once the server has had it.
func (u *Setup) refuse(ctx context.Context) error {
	m := rmcp.RAKP3{Tag: u.c.tag(), Status: rmcp.StatusInvalidCheckValue, SystemID: u.Hand.SystemID}
	payload, err := m.MarshalBinary()
	if err != nil {
		return err
	}
	b, err := rmcp.Encode(rmcp.Packet{Type: rmcp.PayloadRAKP3, Payload: payload})
	if err != nil {
		return err
	}
	if u.c.Fence {
		err = u.c.exchange(ctx, b, func(rmcp.Datagram) (bool, error) { return false, nil })
		if errors.Is(err, ErrSilent) {
			return nil
		}
		return err
	}
	for _, d := range u.c.outgoing(b) {
		if err := u.c.write(ctx, d); err != nil {
			return err
		}
	}
	return nil
}

// Session is the session that the steps opened. It sends nothing, so a test may have one that the server does not.
func (u *Setup) Session() (*Session, error) {
	cipher, err := u.Hand.Cipher(u.user, u.bmc)
	if err != nil {
		return nil, err
	}
	return &Session{ID: u.Hand.SystemID, Sequence: 1, c: u.c, console: u.Hand.ConsoleID, cipher: cipher}, nil
}

// Session is an RMCP+ session.
type Session struct {
	// ID is the server's id of the session, and Sequence the number that the next packet takes, which each packet moves
	// on. A test sets them to send others.
	ID, Sequence uint32

	c       *Client
	console uint32
	cipher  rmcp.Cipher
	window  rmcp.Window
}

// Seal makes the next packet of the session of a payload.
func (s *Session) Seal(payloadType uint8, payload []byte) ([]byte, error) {
	b, err := s.cipher.Seal(rmcp.Packet{Type: payloadType, SessionID: s.ID, Sequence: s.Sequence, Payload: payload},
		s.c.draw())
	s.Sequence = max(1, s.Sequence+1) // zero is no sequence number
	return b, err
}

// Command runs a command in the session.
func (s *Session) Command(ctx context.Context, netFn, command uint8, data ...byte) (rmcp.Message, error) {
	return s.c.command(ctx, netFn, command, data,
		func(b []byte) ([]byte, error) { return s.Seal(rmcp.PayloadIPMI, b) },
		func(d rmcp.Datagram) ([]byte, error) {
			p, ok := d.(rmcp.Packet)
			if !ok || p.SessionID != s.console || p.Type != rmcp.PayloadIPMI {
				return nil, nil
			}
			return s.cipher.Open(p, &s.window)
		})
}

// SetPrivilege asks for a privilege level and gives the one the session has then. Level zero asks for no change.
func (s *Session) SetPrivilege(ctx context.Context, level ipmi.Privilege) (ipmi.Privilege, error) {
	m, err := s.Command(ctx, netFnApp, setSessionPrivilegeLevel, byte(level))
	if err != nil {
		return 0, err
	}
	if len(m.Data) != 1 {
		return 0, ErrAnswer
	}
	return ipmi.Privilege(m.Data[0]), nil
}

// Close has the server close the session.
func (s *Session) Close(ctx context.Context) error {
	_, err := s.Command(ctx, netFnApp, closeSession, binary.LittleEndian.AppendUint32(nil, s.ID)...)
	return err
}
