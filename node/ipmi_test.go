// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/clock"
	proto "github.com/sineferro/roost/ipmi"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/ipmitable"
	"github.com/sineferro/tyto/internal/rmcp"
	"github.com/sineferro/tyto/operator"
	"go.yaml.in/yaml/v3"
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

// The status has the channel's limit that is in force, and says whether a client set it.
func TestIPMILimitInValidity(t *testing.T) {
	t.Parallel()
	for name, stated := range map[string]string{"surface": "administrator from provisional", "counted": "operator from manual"} {
		n, err := levelRig(t, name).New(t, clock.NewDriven(time.Unix(0, 0)))
		testkit.Must(t, err)
		shows := func(what, want string) {
			t.Helper()
			var got []string
			for _, s := range n.Validity().Source {
				if s.Name == "IPMI channel limit" {
					got = append(got, s.Value.(string)+" from "+s.From)
				}
			}
			if !slices.Equal(got, []string{want}) {
				t.Errorf("%s, %s: %q, want %q", name, what, got, want)
			}
		}
		set := func(level proto.Privilege) {
			testkit.Must(t, n.current().IPMITable(t.Context(), func() error { return nil }).SetChannel(
				func(active, kept *ipmitable.ChannelAccess) bool {
					active.Limit, kept.Limit = level, proto.PrivilegeCallback
					return true
				}))
		}
		_, before := n.current().IPMITable(t.Context(), nil).Channel()
		shows("as stated", stated)
		set(proto.PrivilegeUser)
		shows("set", "user from client")
		set(before.Limit)
		shows("set as stated", stated)
	}
}

func TestSOLSettings(t *testing.T) {
	for keys, want := range map[string]ipmitable.SOLSettings{
		"{}": {Enabled: true, Level: proto.PrivilegeUser, Accumulate: 20, Threshold: 1, Retries: 7, RetryInterval: 10},
		"{enabled: false, level: operator, accumulate: 50ms, sendThreshold: 96, retries: 2, retryInterval: 500ms, " +
			"bitRate: 115200}": {Level: proto.PrivilegeOperator, Accumulate: 10, Threshold: 96, Retries: 2, RetryInterval: 50},
	} {
		var s platform.IPMISOL
		if err := yaml.Unmarshal([]byte(keys), &s); err != nil {
			t.Fatalf("%s: %v", keys, err)
		}
		if got := solSettings(&s); got != want {
			t.Errorf("%s is read as %+v, want %+v", keys, got, want)
		}
	}
}

func TestConsoleOf(t *testing.T) {
	p := &platform.Platform{Hardware: platform.Hardware{Computers: map[string]platform.Computer{"host": {}, "other": {}},
		Wiring: map[string]platform.Wiring{"bmc": {Power: "host"}}}}
	other := "other"
	for name, c := range map[string]struct {
		set  *platform.IPMI
		want string
	}{
		"no set":                   {nil, ""},
		"a set with no serial":     {&platform.IPMI{}, ""},
		"the computer it powers":   {&platform.IPMI{SOL: &platform.IPMISOL{}}, "host"},
		"a computer that it names": {&platform.IPMI{SOL: &platform.IPMISOL{Computer: &other}}, "other"},
	} {
		if got := consoleOf(p, "bmc", c.set); got != c.want {
			t.Errorf("%s: the console is %q, want %q", name, got, c.want)
		}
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
	l.wantRefused("an unknown user", controller.Account{UserName: "stranger", Password: "stranger-pw-01"}, unknown, nil)
	wrong := withPassword(ipmiOperator, "not-the-password")
	for range 3 {
		l.wantRefused("a wrong password", wrong, rmcp.ErrIntegrity, rakpRefused(rmcp.PayloadRAKP4, rmcp.StatusInvalidCheckValue))
	}
	if got := r.redfish(t, ipmiOperator); got != 200 {
		t.Errorf("wrong passwords over IPMI leave Redfish answering %d, want 200", got)
	}
	for range 3 {
		r.redfish(t, wrong)
	}
	l.wantRefused("an account that Redfish locked", ipmiOperator, unknown, nil)

	s := l.as(replayAccount, proto.PrivilegeAdministrator)
	l.answers("the threshold of bad passwords", s, 0x80, ipmitable.NetFnTransport, getLAN, 0x0e, 26, 0, 0)
	l.setsFlags("PXE once", s, onceUEFI, toPXE)
	l.chassis("what clears the flags", s, 0, setBootOptions, bootClearing, 0)
	clockAdvanced(t, r.n, "2m")
	r.n.current().Reset()
	bmcBooted(t, r.n)
	operated(t, r.n, "ac-cycle", `{"computer":"host"}`)
	bmcBooted(t, r.n)
	l.wantFlags("after two minutes, a reset and a loss of AC", l.operates(), bootSpent, toNone)
	if got := consumed(t, r); got != "Pxe" {
		t.Errorf("the boot after them took %q, want Pxe", got)
	}
}
