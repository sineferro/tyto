// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/libhootl/net/rmcp"
	"github.com/sineferro/tyto/controller"
)

// A crash keeps what was set, and nothing in progress. What the clients left at a place is no fault of the set, so that the
// controller starts again over it.
func TestIPMILANCrash(t *testing.T) {
	r, l := wiredServed(t, everySettable)
	s := l.As(replayAccount, rmcp.PrivilegeAdministrator)
	l.sets("begin", s, 0, 0, 1)
	l.sets("a VLAN", s, 0, 20, 43, 0x80)
	l.sets("levels of the suites", s, 0, 24, levelsOf(0x23, 0)...)
	wantPatched(t, r, theOnlyLAN, `{"IPv4Addresses":[]}`)
	nodeCrashed(t, r)
	l.WantLAN("after a crash", l.As(replayAccount, rmcp.PrivilegeOperator), map[uint8][]byte{0: {0}, 3: make([]byte, 4),
		20: {43, 0x80}, 24: levelsOf(0x23, 0)})
}

// A stale IPMI shows the parameters that it went stale with, and a Set reaches the controller, whose Redfish shows it. A stale
// Redfish shows no Set meanwhile, and one leaves what else a client has written since as it is.
func TestIPMILANStale(t *testing.T) {
	t.Parallel()
	r, l := wiredServed(t, everySettable, ipmiWithLife)
	s := l.As(replayAccount, rmcp.PrivilegeAdministrator)
	old := map[uint8][]byte{0: {0}, 3: {192, 0, 2, 10}, 6: {255, 255, 255, 0}, 20: {42, 0x80}, 24: levelsOf(0x44, 0)}
	ipmiSet(t, r.n, "stale", 204)
	l.sets("begin", s, 0, 0, 1)
	l.sets("an address", s, 0, 3, 198, 51, 100, 20)
	l.sets("levels of the suites", s, 0, 24, levelsOf(0x23, 0)...)
	wantPatched(t, r, theOnlyLAN, `{"VLAN":{"VLANId":43}}`)
	l.WantLAN("stale", s, old)
	wantPort(t, r, "over a stale IPMI", "198.51.100.20 255.255.255.0 192.0.2.1 Static 02:00:5E:00:00:11 43 true")
	ipmiSet(t, r.n, "up", 204)
	l.WantLAN("up again", s, map[uint8][]byte{0: {1}, 3: {198, 51, 100, 20}, 20: {43, 0x80}, 24: levelsOf(0x23, 0)})

	redfish := func(state string) {
		t.Helper()
		adminWant(t, r.n, 204, "POST", "/admin/v1/surface/set", `{"controller":"bmc","surface":"redfish","state":"`+state+`"}`)
	}
	redfish("stale")
	l.sets("a mask", s, 0, 6, 255, 255, 0, 0)
	l.sets("a gateway", s, 0, 12, 198, 51, 100, 1)
	wantPort(t, r, "a stale Redfish", "198.51.100.20 255.255.255.0 192.0.2.1 Static 02:00:5E:00:00:11 43 true")
	redfish("up")
	wantPort(t, r, "Redfish up again", "198.51.100.20 255.255.0.0 198.51.100.1 Static 02:00:5E:00:00:11 43 true")
}

// A Set leaves the controller as the PATCH that says the same does.
func TestIPMILANAsPatch(t *testing.T) {
	t.Parallel()
	byIPMI, l := wiredServed(t, everySettable)
	s := l.As(replayAccount, rmcp.PrivilegeAdministrator)
	l.sets("an address", s, 0, 3, 198, 51, 100, 20)
	l.sets("a VLAN", s, 0, 20, 43, 0)
	byRedfish, _ := wiredServed(t, everySettable)
	first := servedLiteral(t, byRedfish, theOnlyLAN, "/IPv4Addresses")
	wantPatched(t, byRedfish, theOnlyLAN, `{"IPv4Addresses":`+strings.Replace(first, "192.0.2.10", "198.51.100.20", 1)+`}`)
	wantPatched(t, byRedfish, theOnlyLAN, `{"VLAN":{"VLANId":43,"VLANEnable":false}}`)
	a, b := byIPMI.n.Sim().Save(), byRedfish.n.Sim().Save()
	if len(a.Store) != 3 || !slices.EqualFunc(a.Store, b.Store, func(x, y controller.StoredValue) bool {
		return x.Place == y.Place && bytes.Equal(x.Value, y.Value)
	}) {
		t.Errorf("a Set leaves %s, want %s as a PATCH does", a.Store, b.Store)
	}
}
