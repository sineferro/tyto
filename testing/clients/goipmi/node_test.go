// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"net/netip"
	"os"
	"testing"
	"time"

	"github.com/bougou/go-ipmi/pkg/client"
	"github.com/bougou/go-ipmi/pkg/command/app"
	"github.com/bougou/go-ipmi/pkg/types"
)

// TestNode has go-ipmi's own client log in once to a node that the tests of testing/clients serve, at GOIPMI_NODE as the
// user GOIPMI_USER of the password GOIPMI_PASSWORD, an administrator.
func TestNode(t *testing.T) {
	text, served := os.LookupEnv("GOIPMI_NODE")
	if !served {
		t.Skip("no node is served")
	}
	at, err := netip.ParseAddrPort(text)
	if err != nil {
		t.Fatal(err)
	}
	c, err := client.NewClient(at.Addr().String(), int(at.Port()), os.Getenv("GOIPMI_USER"), os.Getenv("GOIPMI_PASSWORD"))
	if err != nil {
		t.Fatal(err)
	}
	c = c.WithCipherSuiteID(17).WithTimeout(10 * time.Second).WithRetry(0)
	if err := c.Connect20(t.Context()); err != nil {
		t.Fatal(err)
	}
	if s, err := c.GetCurrentSessionInfo(t.Context()); err != nil || s.CurrentActiveSessions != 1 ||
		s.OperatingPrivilegeLevel != types.PrivilegeLevelAdministrator {
		t.Errorf("Get Session Info: %+v, %v", s, err)
	}
	walkTable(t, c)
	if err := c.Close(t.Context()); err != nil {
		t.Error(err)
	}
}

// walkTable makes an account, reads it back and deletes it, and sets the channel's limit, with the client's own commands.
func walkTable(t *testing.T, c *client.Client) {
	t.Helper()
	const channel, id, name, password = 1, 3, "walked", "walked-pw-01"
	ctx := t.Context()
	if i, err := c.GetChannelInfo(ctx, channel); err != nil || i.ActualChannelNumber != channel || i.ActiveSessionCount != 1 {
		t.Errorf("Get Channel Info: %+v, %v", i, err)
	}
	step := func(what string, err error) {
		t.Helper()
		if err != nil {
			t.Errorf("%s: %v", what, err)
		}
	}
	_, err := c.SetUsername(ctx, id, name)
	step("Set User Name", err)
	_, err = c.SetUserPassword(ctx, id, password, true)
	step("Set User Password", err)
	_, err = c.SetUserAccess(ctx, &app.SetUserAccessRequest{EnableChanging: true, EnableIPMIMessaging: true,
		ChannelNumber: channel, UserID: id, MaxPrivLevel: uint8(types.PrivilegeLevelOperator)})
	step("Set User Access", err)
	step("enabling the user", c.EnableUser(ctx, id))
	_, err = c.TestUserPassword(ctx, id, password, true)
	step("a test of the password", err)
	if _, err := c.TestUserPassword(ctx, id, "another-pw-01", true); err == nil {
		t.Error("a test of another password succeeds")
	}
	if n, err := c.GetUsername(ctx, id); err != nil || n.Username != name {
		t.Errorf("Get User Name: %+v, %v", n, err)
	}
	if a, err := c.GetUserAccess(ctx, channel, id); err != nil || a.EnabledUserIDsCount != 2 || !a.IPMIMessagingEnabled ||
		a.MaxPrivLevel != types.PrivilegeLevelOperator {
		t.Errorf("Get User Access: %+v, %v", a, err)
	}
	_, err = c.SetUsername(ctx, id, "")
	step("deleting the user", err)
	if n, err := c.GetUsername(ctx, id); err != nil || n.Username != "" {
		t.Errorf("Get User Name of the deleted user: %+v, %v", n, err)
	}

	kept := uint8(types.ChannelAccessOption_NonVolatile)
	_, err = c.SetChannelAccess(ctx, &app.SetChannelAccessRequest{ChannelNumber: channel, PrivilegeOption: kept,
		MaxPrivilegeLevel: uint8(types.PrivilegeLevelOperator)})
	step("Set Channel Access", err)
	for option, want := range map[types.ChannelAccessOption]types.PrivilegeLevel{
		types.ChannelAccessOption_NonVolatile: types.PrivilegeLevelOperator,
		types.ChannelAccessOption_Volatile:    types.PrivilegeLevelAdministrator,
	} {
		if a, err := c.GetChannelAccess(ctx, channel, option); err != nil || a.MaxPrivilegeLevel != want {
			t.Errorf("Get Channel Access of the setting %d: %+v, %v", option, a, err)
		}
	}
}
