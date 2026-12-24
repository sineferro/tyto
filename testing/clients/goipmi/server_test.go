// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"testing"

	"github.com/bougou/go-ipmi/pkg/bmc"
	"github.com/bougou/go-ipmi/pkg/hal/mock"
	"github.com/bougou/go-ipmi/pkg/server"
	"github.com/bougou/go-ipmi/pkg/transport/udp"
	"github.com/bougou/go-ipmi/pkg/types"
	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/internal/rmcp"
	"github.com/sineferro/tyto/testing/ipmiclient"
)

// TestServer has testing/ipmiclient, and through it internal/rmcp, go through every message of a session with go-ipmi's own
// managed system, under each cipher suite that serves. It has no HMAC-MD5, so suites 6, 7 and 8 are checked as a console
// by the committed exchanges alone.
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
				l := ipmiclient.Login{Suite: suite, Role: 0x14, User: "console-test", Password: string(password)}
				var options []bmc.Option
				if twoKey {
					options = append(options, bmc.WithKG(bmcKey))
					l.BMCKey = string(bmcKey)
				}
				b := bmc.New(bmc.DeviceInfo{DeviceID: deviceID, IPMIVersion: 0x20}, guid, mock.New(), options...)
				user, err := b.Users.Add(2, l.User)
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
				dialed, err := net.Dial("udp4", conn.LocalAddr().String())
				if err != nil {
					t.Fatal(err)
				}
				c := ipmiclient.New(dialed, clock.Real(), []byte("seed"))
				defer c.Close()
				ctx := t.Context()

				if pong, err := c.Ping(ctx); err != nil || pong.Entities&0x80 == 0 {
					t.Errorf("a ping answered with %+v, %v", pong, err)
				}
				// The second byte says that RMCP+ data follows, and the fourth that the channel speaks RMCP+.
				if d, err := c.Capabilities(ctx, ipmi.PrivilegeAdministrator); err != nil || len(d) != 8 || d[1]&0x80 == 0 ||
					d[3]&0x02 == 0 {
					t.Errorf("capabilities %x, %v", d, err)
				}
				// It leaves an algorithm of none out of a record, so only the id and the authentication are sure to be there.
				if d, err := c.CipherSuites(ctx); err != nil || !bytes.HasPrefix(d, suite.AppendRecord(nil)[:3]) {
					t.Errorf("cipher suites %x, %v", d, err)
				}

				if suite.Authentication != ipmi.AuthenticationNone {
					wrong := l
					wrong.Password = "wrong"
					u, err := c.Setup(wrong)
					if err != nil {
						t.Fatal(err)
					}
					if _, err := u.Open(ctx); err != nil {
						t.Fatal(err)
					}
					if _, err := u.RAKP1(ctx); !errors.Is(err, rmcp.ErrIntegrity) {
						t.Errorf("RAKP Message 2 under a wrong password: %v", err)
					}
					if a, err := u.RAKP3(ctx); !errors.As(err, new(ipmiclient.StatusError)) {
						t.Errorf("RAKP Message 4 under a wrong password: %+v, %v", a, err)
					}
				}

				u, err := c.Setup(l)
				if err != nil {
					t.Fatal(err)
				}
				if a, err := u.Open(ctx); err != nil || a.Privilege != ipmi.PrivilegeAdministrator {
					t.Fatalf("Open Session Response %+v, %v", a, err)
				}
				if a, err := u.RAKP1(ctx); err != nil || a.SystemGUID != guid {
					t.Fatalf("RAKP Message 2 %+v, %v", a, err)
				}
				if a, err := u.RAKP3(ctx); err != nil {
					t.Fatalf("RAKP Message 4 %+v, %v", a, err)
				}
				session, err := u.Session()
				if err != nil {
					t.Fatal(err)
				}
				const most = ipmi.PrivilegeAdministrator
				if level, err := session.SetPrivilege(ctx, most); err != nil || level != most {
					t.Errorf("privilege level %d, %v", level, err)
				}
				for range 70 { // past the window's reach of where it started, and past the last message sequence number
					if m, err := session.Command(ctx, 0x06, getDevice); err != nil || m.Completion != 0 || len(m.Data) == 0 ||
						m.Data[0] != deviceID {
						t.Fatalf("Get Device ID: %+v, %v", m, err)
					}
				}
				if _, err := b.Sessions.Get(session.ID); err != nil {
					t.Errorf("the open session: %v", err)
				}
				if err := session.Close(ctx); err != nil {
					t.Error(err)
				}
				if _, err := b.Sessions.Get(session.ID); err == nil {
					t.Error("the session is still there once it is closed")
				}
			})
		}
	}
	if want := []uint8{6, 7, 8}; !slices.Equal(unserved, want) {
		t.Errorf("go-ipmi's managed system does not serve suites %d, want %d", unserved, want)
	}
}
