// SPDX-License-Identifier: BSD-3-Clause

package platform_test

import (
	"bytes"
	"testing"

	"github.com/sineferro/tyto/internal/ipmi"
)

const (
	port    = "/redfish/v1/Managers/1/EthernetInterfaces/1"
	portLAN = `"` + port + `#/IPv4Addresses/0/Address"`

	saidOne   = ": neither a place nor a value, or both"
	saidNone  = "/at: no place, which is a path and the pointer of a member"
	saidVLAN  = "/ipmi/lan/vlan/enabledAt: for the place of a VLAN, and for that alone"
	saidValue = "/value: none that the parameter may have"
)

var lanCases = []struct {
	name, keys string
	said       string
}{
	{"no parameter", "{lan: {}}", ""},
	{"a place", "{lan: {address: {at: " + portLAN + "}}}", ""},
	{"a place that may be set", "{lan: {address: {at: " + portLAN + ", settable: true}}}", ""},
	{"a constant of each", `{lan: {address: {value: 192.0.2.1}, source: {value: Static}, mac: {value: "02:00:5e:00:00:01"},
		mask: {value: 255.255.255.0}, header: {value: "400010"}, arpControl: {value: 3}, arpInterval: {value: 0},
		gateway: {value: ""}, gatewayMAC: {value: "02:00:5e:00:00:02"}, backupGateway: {value: 192.0.2.3},
		backupGatewayMAC: {value: "02:00:5e:00:00:03"}, community: {value: made-up}, vlan: {value: 5},
		vlanPriority: {value: 7}}}`, ""},
	{"a VLAN's places", `{lan: {vlan: {at: "` + port + `#/VLAN/VLANId", enabledAt: "` + port + `#/VLAN/VLANEnable"}}}`, ""},
	{"a parameter of nothing", "{lan: {mask: {}}}", "/ipmi/lan/mask" + saidOne},
	{"a place and a value", "{lan: {address: {at: " + portLAN + ", value: 192.0.2.1}}}", "/ipmi/lan/address" + saidOne},
	{"a constant to be set", "{lan: {address: {value: 192.0.2.1, settable: true}}}",
		"/ipmi/lan/address/settable: a value that never changes"},
	{"a place without a pointer", "{lan: {gateway: {at: " + port + "}}}", "/ipmi/lan/gateway" + saidNone},
	{"a VLAN turned on nowhere", `{lan: {vlan: {at: "` + port + `#/VLAN/VLANId"}}}`, saidVLAN},
	{"a constant VLAN turned on", `{lan: {vlan: {value: 5, enabledAt: "` + port + `#/VLAN/VLANEnable"}}}`, saidVLAN},
	{"an address turned on", "{lan: {address: {at: " + portLAN + `, enabledAt: "` + port + `#/VLAN/VLANEnable"}}}`,
		"/ipmi/lan/address/enabledAt: for the place of a VLAN, and for that alone"},
	{"a VLAN turned on at no place", `{lan: {vlan: {at: "` + port + `#/VLAN/VLANId", enabledAt: here}}}`,
		"/ipmi/lan/vlan/enabledAt: no place, which is a path and the pointer of a member"},
	{"a VLAN turned on at another resource", `{lan: {vlan: {at: "` + port + `#/VLAN/VLANId", enabledAt: "/redfish/v1#/On"}}}`,
		"/ipmi/lan/vlan/enabledAt: a place of another resource"},
	{"a VLAN of one place", `{lan: {vlan: {at: "` + port + `#/VLAN", enabledAt: "` + port + `#/VLAN"}}}`,
		"/ipmi/lan/vlan/at: a place that is stated already"},
	{"two parameters of one place", "{lan: {address: {at: " + portLAN + "}, mask: {at: " + portLAN + "}}}",
		"/ipmi/lan/mask/at: a place that is stated already"},
	{"a value that is none of the parameter's", "{lan: {address: {value: zqcanary}}}", "/ipmi/lan/address" + saidValue},
	{"a number where a text is", "{lan: {header: {value: 404010}}}", "/ipmi/lan/header" + saidValue},
	{"a VLAN past the last", "{lan: {vlan: {value: 4095}}}", "/ipmi/lan/vlan" + saidValue},
	{"a value of a list", "{lan: {address: {value: [192.0.2.1]}}}", "/ipmi/lan/address/value: " + saidLAN},
	{"a value that is a truth", "{lan: {arpControl: {value: true}}}", "/ipmi/lan/arpControl/value: " + saidLAN},
	{"a null parameter", "{lan: {address: ~}}", "/ipmi: a null, which would read as left out"},
	{"a parameter there is not", "{lan: {suites: {value: 1}}}", "a value"},
}

func TestLANConstants(t *testing.T) {
	t.Parallel()
	i := load(t, tree(map[string]string{bmcSet: ipmiWith("{lan: {vlan: {value: 5}, mask: {value: 255.255.0.0}}}")}), b1).
		Sets["bmc"].IPMI
	off := load(t, tree(map[string]string{bmcSet: ipmiWith("{lan: {vlan: {value: 0}}}")}), b1).Sets["bmc"].IPMI
	got := map[uint8][]byte{}
	for _, r := range i.LAN.Rows() {
		if r.Stated != nil {
			got[r.Number], _ = r.Constant()
		}
	}
	if len(got) != 2 || !bytes.Equal(got[ipmi.LANVLAN], []byte{5, 0x80}) ||
		!bytes.Equal(got[ipmi.LANMask], []byte{255, 255, 0, 0}) {
		t.Errorf("the constants are % x", got)
	}
	for _, r := range off.LAN.Rows() {
		if r.Stated != nil {
			if data, ok := r.Constant(); !ok || !bytes.Equal(data, []byte{0, 0}) {
				t.Errorf("no VLAN is % x, %v", data, ok)
			}
		}
	}
}
