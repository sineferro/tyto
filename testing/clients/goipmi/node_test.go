// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"net/netip"
	"os"
	"testing"
	"time"

	"github.com/bougou/go-ipmi/pkg/client"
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
	if err := c.Close(t.Context()); err != nil {
		t.Error(err)
	}
}
