// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"fmt"
	"net"
	"slices"
	"testing"
	"time"

	"github.com/bougou/go-ipmi/pkg/client"
	"github.com/bougou/go-ipmi/pkg/types"
	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/internal/rmcp"
	view "github.com/sineferro/tyto/view/ipmi"
)

// one is the accounts of an engine that has one user.
type one struct {
	name string
	user view.User
}

func (o one) User(name string) (view.User, view.Access) {
	if name != o.name {
		return view.User{}, view.AccessUnknown
	}
	o.user.Login = func(right bool) bool { return right }
	o.user.Standing = func() ipmi.Privilege { return o.user.Limit }
	return o.user, view.AccessGranted
}

// TestEngine has go-ipmi's own client read the cipher suites view/ipmi offers, log in to it and run commands, under each one,
// and fail to log in with a wrong password.
func TestEngine(t *testing.T) {
	password := fill("password", 20)
	key, err := rmcp.NewKey(password)
	if err != nil {
		t.Fatal(err)
	}
	ids := []uint8{0, 1, 2, 3, 6, 7, 8, 15, 16, 17}
	cfg := view.Config{Seed: []byte("seed"), GUID: [16]byte(fill("guid", 16)), Handlers: map[view.Command]view.Handler{
		{NetFn: 0x06, Number: getDevice}: {Level: ipmi.PrivilegeAdministrator, Run: func(view.Request) (uint8, []byte) {
			return 0, []byte{deviceID, 1, 1, 0, 2, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}
		}},
	}}
	for _, id := range ids {
		cfg.Suites = append(cfg.Suites, view.Suite{ID: id})
	}
	e, err := view.New(cfg, one{"console-test", view.User{ID: 2, Key: key, Limit: ipmi.PrivilegeAdministrator}}, clock.Real())
	if err != nil {
		t.Fatal(err)
	}
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan struct{})
	go func() {
		defer close(served)
		b := make([]byte, 2048)
		for {
			n, from, err := conn.ReadFromUDPAddrPort(b)
			if err != nil {
				return
			}
			rsp := e.Handle(from, b[:n])
			if rsp == nil {
				t.Error("a datagram of go-ipmi's is not answered")
				conn.Close()
				return
			}
			_, _ = conn.WriteToUDPAddrPort(rsp, from)
		}
	}()
	defer func() {
		conn.Close()
		<-served
	}()
	dial := func(t *testing.T, id uint8, password string) *client.Client {
		t.Helper()
		c, err := client.NewClient("127.0.0.1", conn.LocalAddr().(*net.UDPAddr).Port, "console-test", password)
		if err != nil {
			t.Fatal(err)
		}
		return c.WithCipherSuiteID(types.CipherSuiteID(id)).WithTimeout(10 * time.Second).WithRetry(0)
	}
	for _, id := range ids {
		t.Run(fmt.Sprintf("suite %d", id), func(t *testing.T) {
			ctx := t.Context()
			c := dial(t, id, string(password))
			if err := c.Connect20(ctx); err != nil {
				t.Fatal(err)
			}
			if d, err := c.GetDeviceID(ctx); err != nil || d.DeviceID != deviceID {
				t.Errorf("Get Device ID: %+v, %v", d, err)
			}
			if s, err := c.GetCurrentSessionInfo(ctx); err != nil || s.CurrentActiveSessions != 1 ||
				s.PossibleActiveSessions != 15 || s.UserID != 2 ||
				s.OperatingPrivilegeLevel != types.PrivilegeLevelAdministrator {
				t.Errorf("Get Session Info: %+v, %v", s, err)
			}
			var got []uint8
			suites, err := c.GetAllChannelCipherSuites(ctx, types.ChannelNumberSelf)
			for _, s := range suites {
				got = append(got, uint8(s.CipherSuitID))
			}
			if err != nil || !slices.Equal(got, ids) {
				t.Errorf("cipher suites %d, %v, want %d", got, err, ids)
			}
			if err := c.Close(ctx); err != nil {
				t.Error(err)
			}
			if n := e.Counts().Sessions; n != 0 {
				t.Errorf("%d sessions are open after it closed its own", n)
			}
		})
	}
	t.Run("a wrong password", func(t *testing.T) {
		before := e.Counts().Setups
		err := dial(t, 17, "guess").Connect20(t.Context())
		if c := e.Counts(); err == nil || c.Setups != before+1 || c.Sessions != 0 {
			t.Errorf("it ends with %v, %d sessions and %d setups, want %d setups", err, c.Sessions, c.Setups, before+1)
		}
	})
}
