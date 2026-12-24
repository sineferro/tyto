// SPDX-License-Identifier: BSD-3-Clause

package blueprint

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/tyto/operator"
)

func TestIPMIChannelRows(t *testing.T) {
	t.Parallel()
	number := uint8(8)
	for _, c := range []struct {
		name    string
		channel platform.IPMIChannel
		want    [2]string
	}{
		{"neither stated", platform.IPMIChannel{}, [2]string{"1 from provisional", "administrator from provisional"}},
		{"the number stated", platform.IPMIChannel{Number: &number},
			[2]string{"8 from manual", "administrator from provisional"}},
		{"the limit stated", platform.IPMIChannel{Limit: profile.User}, [2]string{"1 from provisional", "user from manual"}},
		{"a default stated", platform.IPMIChannel{Limit: profile.Administrator},
			[2]string{"1 from provisional", "administrator from manual"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			var got []string
			for _, r := range channelRows(c.channel) {
				got = append(got, fmt.Sprintf("%s: %s from %s", r.Name, r.Value, r.From))
			}
			want := []string{"IPMI channel number: " + c.want[0], "IPMI channel limit: " + c.want[1]}
			if !slices.Equal(got, want) {
				t.Errorf("rows %q, want %q", got, want)
			}
		})
	}
}

func TestIPMIChassisRows(t *testing.T) {
	t.Parallel()
	at, cycles := "/redfish/v1/Systems/1#/A", platform.ActACCycle
	var got []string
	for _, r := range chassisRows(&platform.IPMI{RestorePolicyAt: &at, Control: platform.IPMIControl{Cycle: &cycles},
		Identify: &platform.IPMIIdentify{At: at + "B", Lit: "true", Off: "false"}}, &platform.Hardware{}) {
		got = append(got, fmt.Sprintf("%s: %s from %s", r.Name, r.Value, r.From))
	}
	want := []string{"IPMI firmware revision: the manager's FirmwareVersion from provisional",
		"IPMI chassis control down: off from provisional", "IPMI chassis control up: on from provisional",
		"IPMI chassis control cycle: ac-cycle from manual", "IPMI chassis control hardReset: host-reset from provisional",
		"IPMI chassis control diagnostic: nmi from provisional", "IPMI chassis control soft: shutdown from provisional",
		"IPMI restore policy place: " + at + " from manual",
		"IPMI identify place: " + at + "B, lit true and off false from manual"}
	if !slices.Equal(got, want) {
		t.Errorf("the rows are\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestLimitInForce(t *testing.T) {
	t.Parallel()
	rows := []operator.Sourced{{Name: channelLimit, Value: "administrator", From: "manual"}}
	if LimitInForce(rows, platform.IPMIChannel{}, 0); rows[0].From != "manual" {
		t.Errorf("without a channel the row is %+v, want it left as it is", rows[0])
	}
}
