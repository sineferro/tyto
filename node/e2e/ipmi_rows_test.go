// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/clock"
	proto "github.com/sineferro/roost/ipmi"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/ipmitable"
	"github.com/sineferro/tyto/internal/rmcp"
	"github.com/sineferro/tyto/operator"
)

func TestIPMIInValidity(t *testing.T) {
	t.Parallel()
	rows := func(name string) (out []string) {
		n, err := levelRig(t, name).New(t, clock.NewDriven(time.Unix(0, 0)))
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range n.Validity().Source {
			if strings.HasPrefix(s.Name, "IPMI ") {
				out = append(out, s.Name+": "+s.Value.(string)+" from "+s.From)
			}
		}
		return out
	}
	for name, want := range map[string][]string{
		"counted": {"IPMI cipher suites: 17, 3 at operator, 8 at user from manual",
			"IPMI level of role Administrator: administrator from provisional", "IPMI channel number: 8 from manual",
			"IPMI users: split from manual",
			"IPMI channel limit: operator from manual"},
		"surface": {"IPMI authentication capabilities: no IPMI 1.5 type; login other-names from provisional",
			"IPMI cipher suites: 3, 17 from provisional", "IPMI session cap: 15 from provisional",
			"IPMI status of an unknown user: 0x0d from provisional", "IPMI code of a level too low: 0xd4 from provisional",
			"IPMI users: joined from provisional", "IPMI channel number: 1 from provisional",
			"IPMI channel limit: administrator from provisional"},
	} {
		got := rows(name)
		for _, row := range want {
			if !slices.Contains(got, row) {
				t.Errorf("%s lists %q, want %q among them", name, got, row)
			}
		}
	}
	if got := rows("levels"); len(got) != 0 {
		t.Errorf("a controller that serves none lists %q", got)
	}
}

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
	unknown := rakpRefused(rmcp.PayloadRAKP2, rmcp.StatusUnauthorizedName)
	l.WantRefused("an unknown user", controller.Account{UserName: "stranger", Password: "stranger-pw-01"}, unknown, nil)
	wrong := withPassword(ipmiOperator, "not-the-password")
	for range 3 {
		l.WantRefused("a wrong password", wrong, rmcp.ErrIntegrity, rakpRefused(rmcp.PayloadRAKP4, rmcp.StatusInvalidCheckValue))
	}
	if got := r.ReadsAs(t, ipmiOperator); got != 200 {
		t.Errorf("wrong passwords over IPMI leave Redfish answering %d, want 200", got)
	}
	for range 3 {
		r.ReadsAs(t, wrong)
	}
	l.WantRefused("an account that Redfish locked", ipmiOperator, unknown, nil)

	s := l.As(replayAccount, proto.PrivilegeAdministrator)
	l.Answers("the threshold of bad passwords", s, 0x80, ipmitable.NetFnTransport, getLAN, 0x0e, 26, 0, 0)
	l.setsFlags("PXE once", s, onceUEFI, toPXE)
	l.chassis("what clears the flags", s, 0, setBootOptions, bootClearing, 0)
	advancedBy(t, r.n, "2m")
	bmcReset(t, r.n)
	bmcBooted(t, r)
	operated(t, r.n, "ac-cycle", `{"computer":"host"}`)
	bmcBooted(t, r)
	l.wantFlags("after two minutes, a reset and a loss of AC", l.Operates(), bootSpent, toNone)
	if got := consumed(t, r); got != "Pxe" {
		t.Errorf("the boot after them took %q, want Pxe", got)
	}
}
