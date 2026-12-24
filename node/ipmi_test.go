// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"testing"

	proto "github.com/sineferro/roost/ipmi"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/controller/ipmitable"
	"go.yaml.in/yaml/v3"
)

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
