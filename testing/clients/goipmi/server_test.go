// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"testing"
	"time"

	"github.com/bougou/go-ipmi/pkg/bmc"
	"github.com/bougou/go-ipmi/pkg/hal/mock"
	"github.com/bougou/go-ipmi/pkg/server"
	"github.com/bougou/go-ipmi/pkg/transport/udp"
	"github.com/bougou/go-ipmi/pkg/types"
	"github.com/sineferro/tyto/internal/ipmi"
)

// console is a remote console's end of one session, spoken through internal/ipmi alone.
type console struct {
	t         *testing.T
	conn      net.Conn
	user, bmc ipmi.Key
	hand      ipmi.Handshake
	cipher    ipmi.Cipher
	window    ipmi.Window
	sent      uint32
}

// asks sends a datagram and reads the one that answers it.
func (c *console) asks(b []byte, err error) ipmi.Datagram {
	c.t.Helper()
	if err != nil {
		c.t.Fatal(err)
	}
	if err := c.conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		c.t.Fatal(err)
	}
	if _, err := c.conn.Write(b); err != nil {
		c.t.Fatal(err)
	}
	rsp := make([]byte, 2048)
	n, err := c.conn.Read(rsp)
	if err != nil {
		c.t.Fatal(err)
	}
	d, err := ipmi.Decode(rsp[:n], 1024)
	if err != nil {
		c.t.Fatal(err)
	}
	return d
}

// opens sends a message of the session setup and returns the payload of its answer, which must be of the type kind.
func (c *console) opens(m interface{ MarshalBinary() ([]byte, error) }, kind uint8) []byte {
	c.t.Helper()
	payload, err := m.MarshalBinary()
	if err != nil {
		c.t.Fatal(err)
	}
	p, ok := c.asks(ipmi.Encode(ipmi.Packet{Type: kind - 1, Payload: payload})).(ipmi.Packet)
	if !ok || p.Type != kind || p.SessionID != 0 {
		c.t.Fatalf("payload type %#x answered with %+v", kind-1, p)
	}
	return p.Payload
}

func (c *console) login() {
	c.t.Helper()
	suite := c.hand.Suite
	open, err := ipmi.ParseOpenResponse(c.opens(ipmi.OpenRequest{Tag: 1, Privilege: ipmi.PrivilegeAdministrator,
		ConsoleID: c.hand.ConsoleID, Authentication: []ipmi.Authentication{suite.Authentication},
		Integrity:       []ipmi.Integrity{suite.Integrity},
		Confidentiality: []ipmi.Confidentiality{suite.Confidentiality}}, ipmi.PayloadOpenResponse))
	want := ipmi.OpenResponse{Tag: 1, Privilege: ipmi.PrivilegeAdministrator, ConsoleID: c.hand.ConsoleID,
		SystemID: open.SystemID, Authentication: suite.Authentication, Integrity: suite.Integrity,
		Confidentiality: suite.Confidentiality}
	if err != nil || open != want {
		c.t.Fatalf("Open Session Response %+v, %v, want %+v", open, err, want)
	}
	c.hand.SystemID = open.SystemID

	two, err := ipmi.ParseRAKP2(c.opens(ipmi.RAKP1{Tag: 2, SystemID: open.SystemID, ConsoleRandom: c.hand.ConsoleRandom,
		Role: c.hand.Role, User: c.hand.User}, ipmi.PayloadRAKP2))
	if err != nil || two.Status != ipmi.StatusOK || two.Tag != 2 || two.ConsoleID != c.hand.ConsoleID {
		c.t.Fatalf("RAKP Message 2 %+v, %v", two, err)
	}
	c.hand.SystemRandom, c.hand.SystemGUID = two.SystemRandom, two.SystemGUID
	if err := c.hand.VerifyRAKP2(two.Code, c.user); err != nil {
		c.t.Fatalf("RAKP Message 2: %v", err)
	}

	code, err := c.hand.RAKP3Code(c.user)
	if err != nil {
		c.t.Fatal(err)
	}
	four, err := ipmi.ParseRAKP4(c.opens(ipmi.RAKP3{Tag: 3, SystemID: open.SystemID, Code: code}, ipmi.PayloadRAKP4))
	if err != nil || four.Status != ipmi.StatusOK || four.Tag != 3 || four.ConsoleID != c.hand.ConsoleID {
		c.t.Fatalf("RAKP Message 4 %+v, %v", four, err)
	}
	if err := c.hand.VerifyRAKP4(four.Code, c.user, c.bmc); err != nil {
		c.t.Fatalf("RAKP Message 4: %v", err)
	}
	if c.cipher, err = c.hand.Cipher(c.user, c.bmc); err != nil {
		c.t.Fatal(err)
	}
}

// runs sends a request of the application function in the session and returns its response.
func (c *console) runs(command uint8, data ...byte) ipmi.Message {
	c.t.Helper()
	c.sent++
	req := ipmi.Message{To: 0x20, From: 0x81, NetFn: 0x06, Sequence: uint8(c.sent), Command: command, Data: data}
	payload, err := req.MarshalBinary()
	if err != nil {
		c.t.Fatal(err)
	}
	d := c.asks(c.cipher.Seal(ipmi.Packet{SessionID: c.hand.SystemID, Sequence: c.sent, Payload: payload},
		[16]byte{byte(c.sent)}))
	p, ok := d.(ipmi.Packet)
	if !ok || p.SessionID != c.hand.ConsoleID {
		c.t.Fatalf("command %#x answered with %+v", command, d)
	}
	opened, err := c.cipher.Open(p, &c.window)
	if err != nil {
		c.t.Fatalf("command %#x: %v", command, err)
	}
	m, err := ipmi.ParseMessage(opened)
	if err != nil || m.Completion != 0 || m.Command != command || m.Sequence != req.Sequence || m.NetFn != req.NetFn|1 {
		c.t.Fatalf("command %#x answered with %+v, %v", command, m, err)
	}
	return m
}

// TestServer logs in to go-ipmi's own managed system through internal/ipmi, runs commands and logs out, under each
// cipher suite it serves. It has no HMAC-MD5, so suites 6, 7 and 8 are checked as a console by the committed exchanges
// alone.
func TestServer(t *testing.T) {
	password, bmcKey, guid := fill("password", 20), fill("bmc key", 20), [16]byte(fill("guid", 16))
	unserved := []uint8{}
	for _, id := range []uint8{0, 1, 2, 3, 6, 7, 8, 15, 16, 17} {
		if !bmc.SupportedCipherSuite(types.CipherSuiteID(id)) {
			unserved = append(unserved, id)
			continue
		}
		for _, twoKey := range []bool{false, true} {
			t.Run(fmt.Sprintf("suite %d two-key %v", id, twoKey), func(t *testing.T) {
				suite, ok := ipmi.LookupSuite(id)
				if !ok {
					t.Fatal("no such suite")
				}
				c := &console{t: t, hand: ipmi.Handshake{Suite: suite, ConsoleID: 0x1a2b3c4d,
					ConsoleRandom: [16]byte(fill("console", 16)), Role: 0x14, User: "console-test"}}
				var options []bmc.Option
				var err error
				if c.user, err = ipmi.NewKey(password); err != nil {
					t.Fatal(err)
				}
				if twoKey {
					options = append(options, bmc.WithKG(bmcKey))
					if c.bmc, err = ipmi.NewKey(bmcKey); err != nil {
						t.Fatal(err)
					}
				}
				b := bmc.New(bmc.DeviceInfo{DeviceID: deviceID, IPMIVersion: 0x20}, guid, mock.New(), options...)
				user, err := b.Users.Add(2, c.hand.User)
				if err != nil {
					t.Fatal(err)
				}
				user.SetPassword(password)
				user.Enabled = true
				user.ChannelAccess[1] = bmc.UserChannelAccess{MaxPrivilege: bmc.PrivilegeLevelAdministrator, Enabled: true}

				conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
				if err != nil {
					t.Fatal(err)
				}
				s := server.NewServer(b, udp.Wrap(conn), server.WithCipherSuites([]types.CipherSuiteID{types.CipherSuiteID(id)}))
				served := make(chan error, 1)
				go func() { served <- s.Serve(context.Background()) }()
				defer func() {
					if err := errors.Join(s.Close(), <-served); err != nil {
						t.Error(err)
					}
				}()
				if c.conn, err = net.Dial("udp4", conn.LocalAddr().String()); err != nil {
					t.Fatal(err)
				}
				defer c.conn.Close()

				if d, ok := c.asks(ipmi.Encode(ipmi.Ping{Tag: 7})).(ipmi.Pong); !ok || d.Tag != 7 || d.Entities&0x80 == 0 {
					t.Errorf("a ping answered with %+v", d)
				}
				c.login()
				if c.hand.SystemGUID != guid {
					t.Errorf("GUID %x, want %x", c.hand.SystemGUID, guid)
				}
				for range 20 { // past the window's reach of where it started
					if m := c.runs(getDevice); len(m.Data) == 0 || m.Data[0] != deviceID {
						t.Fatalf("Get Device ID: %+v", m)
					}
				}
				id := c.hand.SystemID
				c.runs(closeIt, byte(id), byte(id>>8), byte(id>>16), byte(id>>24))
			})
		}
	}
	if want := []uint8{6, 7, 8}; !slices.Equal(unserved, want) {
		t.Errorf("go-ipmi's managed system does not serve suites %d, want %d", unserved, want)
	}
}
