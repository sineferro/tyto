// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/bougou/go-ipmi/pkg/client"
	"github.com/bougou/go-ipmi/pkg/types"
	"github.com/sineferro/libhootl/ipmi"
	"github.com/sineferro/libhootl/net/rmcp"
)

// TestCommittedExchanges holds the file that the tests of libhootl's rmcp read, at GOIPMI_EXCHANGES, to what this command prints.
func TestCommittedExchanges(t *testing.T) {
	path, named := os.LookupEnv("GOIPMI_EXCHANGES")
	if !named {
		t.Skip("no file is named")
	}
	var out bytes.Buffer
	if err := write(&out); err != nil {
		t.Fatal(err)
	}
	committed, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(out.Bytes(), committed) {
		t.Error("the committed exchanges are not the ones this command prints")
	}
}

// system is the managed system's end of one session, as little of it as go-ipmi's client asks for, spoken through
// rmcp alone.
type system struct {
	user, bmc rmcp.Key
	hand      rmcp.Handshake
	cipher    rmcp.Cipher
	window    rmcp.Window
	sent      uint32
	commands  []uint8
}

const (
	systemID   = 0x4d3c2b1a
	deviceID   = 0x2a
	getDevice  = 0x01
	getAuthCap = 0x38
	setLevel   = 0x3b
	closeIt    = 0x3c
)

// answer is the datagram that answers b.
func (s *system) answer(b []byte) ([]byte, error) {
	d, err := rmcp.Decode(b, 1024)
	if err != nil {
		return nil, err
	}
	switch d := d.(type) {
	case rmcp.Legacy:
		rsp, err := s.command(d.Payload)
		if err != nil {
			return nil, err
		}
		return rmcp.Encode(rmcp.Legacy{Payload: rsp})
	case rmcp.Packet:
		if d.SessionID == 0 {
			kind, rsp, err := s.setup(d)
			if err != nil {
				return nil, err
			}
			return rmcp.Encode(rmcp.Packet{Type: kind, Payload: rsp})
		}
		payload, err := s.cipher.Open(d, &s.window)
		if err != nil {
			return nil, err
		}
		rsp, err := s.command(payload)
		if err != nil {
			return nil, err
		}
		s.sent++
		return s.cipher.Seal(rmcp.Packet{Type: d.Type, SessionID: s.hand.ConsoleID, Sequence: s.sent, Payload: rsp},
			[16]byte{byte(s.sent)})
	}
	return nil, fmt.Errorf("a %T", d)
}

func (s *system) command(b []byte) ([]byte, error) {
	m, err := rmcp.ParseMessage(b)
	if err != nil {
		return nil, err
	}
	s.commands = append(s.commands, m.Command)
	rsp := rmcp.Message{To: m.From, ToLUN: m.FromLUN, From: m.To, FromLUN: m.ToLUN, NetFn: m.NetFn | 1, Sequence: m.Sequence,
		Command: m.Command}
	switch m.Command {
	case getAuthCap:
		rsp.Data = []byte{1, 0x80, 0x04, 0x02, 0, 0, 0, 0} // RMCP+ alone
	case setLevel:
		rsp.Data = m.Data
	case getDevice:
		rsp.Data = []byte{deviceID, 1, 1, 0, 2, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}
	}
	return rsp.MarshalBinary()
}

func (s *system) setup(p rmcp.Packet) (uint8, []byte, error) {
	suite := s.hand.Suite
	switch p.Type {
	case rmcp.PayloadOpenRequest:
		m, err := rmcp.ParseOpenRequest(p.Payload)
		if err != nil {
			return 0, nil, err
		}
		if !slices.Equal(m.Authentication, []rmcp.Authentication{suite.Authentication}) ||
			!slices.Equal(m.Integrity, []rmcp.Integrity{suite.Integrity}) ||
			!slices.Equal(m.Confidentiality, []rmcp.Confidentiality{suite.Confidentiality}) {
			return 0, nil, fmt.Errorf("proposed %+v", m)
		}
		s.hand.ConsoleID = m.ConsoleID
		b, err := rmcp.OpenResponse{Tag: m.Tag, Privilege: ipmi.PrivilegeAdministrator, ConsoleID: m.ConsoleID,
			SystemID: systemID, Authentication: suite.Authentication, Integrity: suite.Integrity,
			Confidentiality: suite.Confidentiality}.MarshalBinary()
		return rmcp.PayloadOpenResponse, b, err
	case rmcp.PayloadRAKP1:
		m, err := rmcp.ParseRAKP1(p.Payload)
		if err != nil {
			return 0, nil, err
		}
		s.hand.ConsoleRandom, s.hand.Role, s.hand.User = m.ConsoleRandom, m.Role, m.User
		code, err := s.hand.RAKP2Code(s.user)
		if err != nil {
			return 0, nil, err
		}
		b, err := rmcp.RAKP2{Tag: m.Tag, ConsoleID: s.hand.ConsoleID, SystemRandom: s.hand.SystemRandom,
			SystemGUID: s.hand.SystemGUID, Code: code}.MarshalBinary()
		return rmcp.PayloadRAKP2, b, err
	case rmcp.PayloadRAKP3:
		m, err := rmcp.ParseRAKP3(p.Payload)
		if err != nil {
			return 0, nil, err
		}
		if err := s.hand.VerifyRAKP3(m.Code, s.user); err != nil {
			return 0, nil, err
		}
		code, err := s.hand.RAKP4Code(s.user, s.bmc)
		if err != nil {
			return 0, nil, err
		}
		if s.cipher, err = s.hand.Cipher(s.user, s.bmc); err != nil {
			return 0, nil, err
		}
		b, err := rmcp.RAKP4{Tag: m.Tag, ConsoleID: s.hand.ConsoleID, Code: code}.MarshalBinary()
		return rmcp.PayloadRAKP4, b, err
	}
	return 0, nil, fmt.Errorf("payload type %#x", p.Type)
}

// TestClient has go-ipmi's own client log in, run a command and log out, under each cipher suite.
func TestClient(t *testing.T) {
	password, bmcKey := fill("password", 20), fill("bmc key", 20)
	for id := range uint8(0xff) {
		suite, ok := rmcp.LookupSuite(id)
		if !ok || !rmcp.Serves(suite) {
			if slices.Contains([]uint8{0, 1, 2, 3, 6, 7, 8, 15, 16, 17}, id) {
				t.Errorf("no cipher suite %d", id)
			}
			continue
		}
		for _, twoKey := range []bool{false, true} {
			t.Run(fmt.Sprintf("suite %d two-key %v", id, twoKey), func(t *testing.T) {
				s := &system{hand: rmcp.Handshake{Suite: suite, SystemID: systemID, SystemRandom: [16]byte(fill("system", 16)),
					SystemGUID: [16]byte(fill("guid", 16))}}
				var err error
				if s.user, err = rmcp.NewKey(password); err != nil {
					t.Fatal(err)
				}
				if twoKey {
					if s.bmc, err = rmcp.NewKey(bmcKey); err != nil {
						t.Fatal(err)
					}
				}
				conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
				if err != nil {
					t.Fatal(err)
				}
				served := make(chan error, 1)
				go func() {
					b := make([]byte, 2048)
					for {
						n, from, err := conn.ReadFromUDP(b)
						if err != nil {
							served <- nil
							return
						}
						rsp, err := s.answer(b[:n])
						if err != nil {
							served <- err
							return
						}
						_, _ = conn.WriteToUDP(rsp, from)
					}
				}()
				c, err := client.NewClient("127.0.0.1", conn.LocalAddr().(*net.UDPAddr).Port, "console-test", string(password))
				if err != nil {
					t.Fatal(err)
				}
				c.WithCipherSuiteID(types.CipherSuiteID(id)).WithTimeout(10 * time.Second).WithRetry(0)
				if twoKey {
					c.WithBMCKey(bmcKey)
				}
				ctx := context.Background()
				if err := c.Connect20(ctx); err != nil {
					t.Error(err)
				} else if d, err := c.GetDeviceID(ctx); err != nil || d.DeviceID != deviceID {
					t.Errorf("Get Device ID: %+v, %v", d, err)
				}
				if err := c.Close(ctx); err != nil {
					t.Error(err)
				}
				conn.Close()
				if err := <-served; err != nil {
					t.Error(err)
				}
				if want := []uint8{getAuthCap, setLevel, getDevice, closeIt}; !slices.Equal(s.commands, want) {
					t.Errorf("commands %#x, want %#x", s.commands, want)
				}
			})
		}
	}
}
