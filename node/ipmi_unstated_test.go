// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"testing"

	"github.com/sineferro/tyto/controller"
	proto "github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/internal/rmcp"
	"github.com/sineferro/tyto/operator"
)

// The desync machine, whose family and set state nothing of IPMI, has every default, which must not move unnoticed.
func TestIPMIUnstated(t *testing.T) {
	t.Parallel()
	cfg := levelRig(t, "desync")
	cfg.Accounts = append(cfg.Accounts, ipmiOperator)
	r := modelServed(t, cfg)
	for name, value := range map[string]string{"users": "joined", "unknown users hidden": "false",
		"failed logins count to lockout": "false", "logins held to suite limits": "false",
		"bad password threshold served": "false", "boot flags expire": "false", "boot store": "joined",
		"cipher suites": "3, 17"} {
		if !sourcedRow(r.n, operator.Sourced{Controller: "bmc", Name: "IPMI " + name, Value: value, From: "provisional"}) {
			t.Errorf("the status does not list %s as %s by default", name, value)
		}
	}
	l := lanOf(t, r)
	unknown := rakp(rmcp.PayloadRAKP2, rmcp.StatusUnauthorizedName)
	l.wantRefused("an unknown user", controller.Account{UserName: "stranger", Password: "stranger-pw-01"}, unknown, nil)
	wrong := named(ipmiOperator, "not-the-password")
	for range 3 {
		l.wantRefused("a wrong password", wrong, rmcp.ErrIntegrity, rakp(rmcp.PayloadRAKP4, rmcp.StatusInvalidCheckValue))
	}
	if got := r.redfish(t, ipmiOperator); got != 200 {
		t.Errorf("wrong passwords over IPMI leave Redfish answering %d, want 200", got)
	}
	for range 3 {
		r.redfish(t, wrong)
	}
	l.wantRefused("an account that Redfish locked", ipmiOperator, unknown, nil)

	s := l.as(replayAccount, proto.PrivilegeAdministrator)
	l.answers("the threshold of bad passwords", s, 0x80, proto.NetFnTransport, getLAN, 0x0e, 26, 0, 0)
	l.setsFlags("PXE once", s, onceUEFI, toPXE)
	l.chassis("what clears the flags", s, 0, setBootOptions, clearing, 0)
	advanced(t, r.n, "2m")
	r.n.current().Reset()
	booted(t, r.n)
	operated(t, r.n, "ac-cycle", `{"computer":"host"}`)
	booted(t, r.n)
	l.wantFlags("after two minutes, a reset and a loss of AC", l.operates(), spent, toNone)
	if got := consumed(t, r); got != "Pxe" {
		t.Errorf("the boot after them took %q, want Pxe", got)
	}
}
