// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/roost/clock"
	proto "github.com/sineferro/roost/ipmi"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/ipmitable"
	"github.com/sineferro/tyto/internal/rfbody"
	"github.com/sineferro/tyto/operator"
	"github.com/sineferro/tyto/testing/ipmiclient"
)

const (
	setLAN = 0x01
	getLAN = 0x02

	theManager   = "/redfish/v1/Managers/1"
	theOnlyLAN   = theManager + "/EthernetInterfaces/1"
	firstAddress = theOnlyLAN + "#/IPv4Addresses/0"
)

// everySettable has each parameter that the interface shows be settable there.
const everySettable = `address: {at: "` + firstAddress + `/Address", settable: true}, ` +
	`mask: {at: "` + firstAddress + `/SubnetMask", settable: true}, ` +
	`gateway: {at: "` + firstAddress + `/Gateway", settable: true}, ` +
	`source: {at: "` + firstAddress + `/AddressOrigin", settable: true}, ` +
	`mac: {at: "` + theOnlyLAN + `#/MACAddress", settable: true}, ` +
	`vlan: {at: "` + theOnlyLAN + `#/VLAN/VLANId", enabledAt: "` + theOnlyLAN + `#/VLAN/VLANEnable", settable: true}`

// portBody is what the manager's interface shows.
const portBody = `{Name: Port, MACAddress: "02:00:5E:00:00:11", VLAN: {VLANEnable: true, VLANId: 42}, MTUSize: 1500, ` +
	`IPv4Addresses: [{Address: 192.0.2.10, SubnetMask: 255.255.255.0, AddressOrigin: Static, Gateway: 192.0.2.1}, ` +
	`{Address: 198.51.100.7}]}`

// wired is the surface machine with a manager of one interface of the body, the LAN parameters that its set states, and
// storage for the interface.
func wired(lan, body string, more ...machines.Change) []machines.Change {
	stored := "  stored-settings: {resources: [" + theOnlyLAN + "], pointers: [{pointer: /VLAN/VLANId, kind: number}, " +
		"{pointer: /VLAN/VLANEnable, kind: boolean}]}\n"
	return append([]machines.Change{
		machines.Replace(surfaceSet, "ipmi: {}", "ipmi: {lan: {"+lan+"}}"),
		machines.Replace(surfaceSet, "  surface-life:", stored+"  surface-life:"),
		machines.Replace(surfaceMachine, "      Systems: {\"@odata.id\": /redfish/v1/Systems}\n",
			"      Systems: {\"@odata.id\": /redfish/v1/Systems}\n      Managers: {\"@odata.id\": /redfish/v1/Managers}\n"),
		machines.Replace(surfaceMachine, "      Name: System\n",
			"      Name: System\n      Links: {ManagedBy: [{\"@odata.id\": "+theManager+"}]}\n"),
		machines.Replace(surfaceMachine, "\nresources:\n", "\nresources:\n"+
			"  - path: /redfish/v1/Managers\n    style: bmc\n    allow: GET\n"+
			"    collection: {type: ManagerCollection, name: Managers, members: ["+theManager+"]}\n"+
			"  - path: "+theManager+"\n    style: bmc\n    allow: GET\n    build: Manager\n    version: v1_25_0\n"+
			"    body: {Name: Manager, EthernetInterfaces: {\"@odata.id\": "+theManager+"/EthernetInterfaces}}\n"+
			"  - path: "+theManager+"/EthernetInterfaces\n    style: bmc\n    allow: GET\n"+
			"    collection: {type: EthernetInterfaceCollection, name: Ports, members: ["+theOnlyLAN+"]}\n"+
			"  - path: "+theOnlyLAN+"\n    style: bmc\n    allow: GET, PATCH\n    build: EthernetInterface\n"+
			"    version: v1_12_4\n    body: "+body+"\n"),
	}, more...)
}

func wiredServed(t *testing.T, lan string, more ...machines.Change) (*replay, *lan) {
	t.Helper()
	r := modelServed(t, levelRig(t, "surface", wired(lan, portBody, more...)...))
	return r, lanOf(t, r)
}

// sets has the administrator's session set a parameter, which must be answered with the completion code.
func (l *lan) sets(what string, s *ipmiclient.Session, code, number uint8, data ...byte) {
	l.t.Helper()
	l.answers(what, s, code, ipmitable.NetFnTransport, setLAN, append([]byte{0x0e, number}, data...)...)
}

// wantLAN checks parameters of the LAN configuration, each by its number.
func (l *lan) wantLAN(what string, s *ipmiclient.Session, want map[uint8][]byte) {
	l.t.Helper()
	for number, data := range want {
		got := l.answers(fmt.Sprintf("%s: parameter %d", what, number), s, 0, ipmitable.NetFnTransport, getLAN, 0x0e,
			number, 0, 0)
		if !bytes.Equal(got, append([]byte{0x11}, data...)) {
			l.t.Errorf("%s: parameter %d is % x, want 11 % x", what, number, got, data)
		}
	}
}

// wantPort checks what Redfish shows of the first address of the interface, and of its MAC and VLAN.
func wantPort(t *testing.T, r *replay, what, want string) {
	t.Helper()
	body := r.fetch(t, "GET", theOnlyLAN).Body
	var got []string
	for _, pointer := range []string{"/IPv4Addresses/0/Address", "/IPv4Addresses/0/SubnetMask", "/IPv4Addresses/0/Gateway",
		"/IPv4Addresses/0/AddressOrigin", "/MACAddress", "/VLAN/VLANId", "/VLAN/VLANEnable", "/IPv4Addresses/1/Address"} {
		at, err := rfbody.Locate(body, pointer)
		if err != nil {
			t.Fatalf("%s: Redfish shows nothing at %s", what, pointer)
		}
		got = append(got, strings.Trim(string(body[at.Start:at.End]), `"`))
	}
	if text := strings.Join(got, " "); text != want+" 198.51.100.7" {
		t.Errorf("%s: Redfish shows %s, want %s and the second address as it was", what, text, want)
	}
}

// portShown is the parameters that Redfish shows of the interface now, as the bytes that IPMI says them in.
func portShown(t *testing.T, r *replay) map[uint8][]byte {
	t.Helper()
	var port struct {
		MACAddress string
		VLAN       struct {
			VLANEnable bool
			VLANId     uint16
		}
		IPv4Addresses []struct{ Address, SubnetMask, AddressOrigin, Gateway string }
	}
	if err := json.Unmarshal(r.fetch(t, "GET", theOnlyLAN).Body, &port); err != nil || len(port.IPv4Addresses) == 0 {
		t.Fatalf("the interface shows no address: %v", err)
	}
	address := func(text string) []byte {
		if text == "" {
			return make([]byte, 4)
		}
		return net.ParseIP(text).To4()
	}
	mac, err := net.ParseMAC(port.MACAddress)
	testkit.Must(t, err)
	vlan := binary.LittleEndian.AppendUint16(nil, port.VLAN.VLANId)
	if port.VLAN.VLANEnable {
		vlan[1] |= 0x80
	}
	a := port.IPv4Addresses[0]
	return map[uint8][]byte{3: address(a.Address), 4: {map[string]byte{"Static": 1, "DHCP": 2}[a.AddressOrigin]}, 5: mac,
		6: address(a.SubnetMask), 12: address(a.Gateway), 20: vlan}
}

func wantPatched(t *testing.T, r *replay, path, body string) {
	t.Helper()
	if got := r.fetch(t, "PATCH", path, body); got.Status/100 != 2 {
		t.Fatalf("PATCH of %s = %d %s", path, got.Status, got.Body)
	}
}

func communityOf(text string) []byte { return append([]byte(text), make([]byte, 18-len(text))...) }

// askedByPrint are the parameters that the lan print of a common client asks for, which takes any code but success as the end,
// but for the last, 26, after which it asks for none.
var askedByPrint = []uint8{0, 1, 2, 4, 3, 6, 5, 16, 7, 10, 11, 12, 13, 14, 15, 20, 21, 22, 23, 24}

const capturedPort = "192.0.2.10 255.255.255.0 192.0.2.1 Static 02:00:5E:00:00:11 42 true"

func TestIPMILAN(t *testing.T) {
	t.Run("T-IPMI-060", func(t *testing.T) {
		t.Run("a set that states none", func(t *testing.T) {
			t.Parallel()
			r, l := wiredServed(t, "")
			s := l.as(replayAccount, proto.PrivilegeOperator)
			want := map[uint8][]byte{0: {0}, 1: {0}, 2: make([]byte, 5), 3: {192, 0, 2, 10}, 4: {1},
				5: {2, 0, 0x5e, 0, 0, 0x11}, 6: {255, 255, 255, 0}, 7: {0x40, 0x40, 0x10}, 10: {2}, 11: {3}, 12: {192, 0, 2, 1},
				13: make([]byte, 6), 14: make([]byte, 4), 15: make([]byte, 6), 16: communityOf("public"), 20: {42, 0x80}, 21: {0},
				22: {2}, 23: {0, 3, 17}, 24: {0, 0x44, 0, 0, 0, 0, 0, 0, 0}}
			for _, number := range askedByPrint {
				if want[number] == nil {
					t.Errorf("parameter %d is not looked at", number)
				}
			}
			l.wantLAN("as captured", s, want)
			l.wantLAN("as Redfish shows it", s, portShown(t, r))
			wantPatched(t, r, theOnlyLAN, `{"MACAddress":"02-00-5e-00-00-22","VLAN":{"VLANEnable":false},"IPv4Addresses":`+
				`[{"Address":"198.51.100.9","SubnetMask":"255.255.0.0","AddressOrigin":"DHCP","Gateway":null}]}`)
			l.wantLAN("after a PATCH", s, map[uint8][]byte{3: {198, 51, 100, 9}, 4: {2}, 5: {2, 0, 0x5e, 0, 0, 0x22},
				6: {255, 255, 0, 0}, 12: make([]byte, 4), 20: {42, 0}})
			l.wantLAN("after a PATCH, as Redfish shows it", s, portShown(t, r))
			for _, number := range []uint8{8, 9, 17, 18, 19, 25, 26, 27, 50, 192} {
				l.answers(fmt.Sprintf("parameter %d", number), s, 0x80, ipmitable.NetFnTransport, getLAN, 0x0e, number, 0, 0)
			}
		})
		t.Run("a set that states constants and places", func(t *testing.T) {
			t.Parallel()
			_, l := wiredServed(t, `address: {value: 203.0.113.5}, source: {value: DHCP}, mac: {value: "02:00:5E:00:00:33"}, `+
				`mask: {value: ""}, header: {value: "804012"}, arpControl: {value: 1}, `+
				`arpInterval: {at: "`+theOnlyLAN+`#/MTUSize"}, `+
				`gateway: {at: "`+firstAddress+`/Address"}, gatewayMAC: {at: "`+theOnlyLAN+`#/MACAddress"}, `+
				`backupGateway: {at: "`+theOnlyLAN+`#/IPv4Addresses/1/Address"}, `+
				`backupGatewayMAC: {value: "02:00:5E:00:00:44"}, community: {value: made-up}, `+
				`vlan: {value: 7}, vlanPriority: {value: 5}`,
				machines.Replace(surfaceMachine, "MTUSize: 1500", "MTUSize: 150"))
			l.wantLAN("stated", l.as(replayAccount, proto.PrivilegeOperator), map[uint8][]byte{3: {203, 0, 113, 5}, 4: {2},
				5: {2, 0, 0x5e, 0, 0, 0x33}, 6: make([]byte, 4), 7: {0x80, 0x40, 0x12}, 10: {1}, 11: {150},
				12: {192, 0, 2, 10}, 13: {2, 0, 0x5e, 0, 0, 0x11}, 14: {198, 51, 100, 7}, 15: {2, 0, 0x5e, 0, 0, 0x44},
				16: communityOf("made-up"), 20: {7, 0x80}, 21: {5}})
		})
		t.Run("a mask that the set states, beside no address", func(t *testing.T) {
			t.Parallel()
			_, l := wiredServed(t, `address: {value: ""}, mask: {value: ""}`)
			l.wantLAN("stated", l.as(replayAccount, proto.PrivilegeOperator), map[uint8][]byte{3: make([]byte, 4),
				6: make([]byte, 4)})
		})
		t.Run("the machine of the roost, and the suites that its family offers", func(t *testing.T) {
			t.Parallel()
			l := lanOf(t, modelServed(t, levelRig(t, "counted")))
			l.wantLAN("offered", l.as(replayAccount, proto.PrivilegeOperator), map[uint8][]byte{3: {192, 0, 2, 8},
				4: {2}, 5: {2, 0, 0x5e, 0, 0, 8}, 14: {192, 0, 2, 254}, 16: communityOf("made-up"), 20: {8, 0}, 22: {3},
				23: {0, 17, 3, 8}, 24: {0, 0x34, 2, 0, 0, 0, 0, 0, 0}})
		})
	})
	t.Run("T-IPMI-061", lanSet)
}

func lanSet(t *testing.T) {
	t.Parallel()
	r, l := wiredServed(t, strings.Replace(everySettable, `mask: {at: "`+firstAddress+`/SubnetMask", settable: true}`,
		`mask: {at: "`+firstAddress+`/SubnetMask"}`, 1))
	s := l.as(replayAccount, proto.PrivilegeAdministrator)
	shown := func(what string) {
		t.Helper()
		wantPort(t, r, what, "198.51.100.20 255.255.255.0 192.0.2.1 Static 02:00:5E:00:00:11 42 true")
		l.wantLAN(what, s, map[uint8][]byte{3: {198, 51, 100, 20}, 4: {1}, 5: {2, 0, 0x5e, 0, 0, 0x11}, 6: {255, 255, 255, 0},
			12: {192, 0, 2, 1}, 20: {42, 0x80}})
	}
	l.sets("an address", s, 0, 3, 198, 51, 100, 20)
	shown("after an address")
	l.sets("a mask, which is not settable", s, 0x82, 6, 255, 0, 0, 0)
	shown("after a mask")
	adminWant(t, r.n, 204, "POST", "/admin/v1/controller/lockdown", `{"controller":"bmc"}`)
	l.sets("in lockdown", s, 0xd5, 3, 198, 51, 100, 21)
	l.sets("progress in lockdown", s, 0xd5, 0, 1)
	shown("in lockdown")
	adminWant(t, r.n, 204, "POST", "/admin/v1/controller/unlock", `{"controller":"bmc"}`)
	adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`)
	booted(t, r.n)
	s = l.as(replayAccount, proto.PrivilegeAdministrator) // at the address that the node was dialled at
	shown("after a reset")
	snap := snapshotOf(t, r.n)
	l.sets("another address", s, 0, 3, 198, 51, 100, 22)
	adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snap)
	s = l.as(replayAccount, proto.PrivilegeAdministrator)
	shown("after a restore")
}

// A client sets the address, the mask, the gateway and more one after another, and reads each back as it set it: each is in
// force at once, and leaves the rest as they are.
func TestIPMILANStepByStep(t *testing.T) {
	t.Parallel()
	r, l := wiredServed(t, everySettable)
	s := l.as(replayAccount, proto.PrivilegeAdministrator)
	for _, step := range []struct {
		number uint8
		data   []byte
		want   string
	}{
		{4, []byte{2}, "192.0.2.10 255.255.255.0 192.0.2.1 DHCP 02:00:5E:00:00:11 42 true"},
		{4, []byte{1}, capturedPort},
		{3, []byte{198, 51, 100, 20}, "198.51.100.20 255.255.255.0 192.0.2.1 Static 02:00:5E:00:00:11 42 true"},
		{6, []byte{255, 255, 254, 0}, "198.51.100.20 255.255.254.0 192.0.2.1 Static 02:00:5E:00:00:11 42 true"},
		{12, []byte{198, 51, 100, 1}, "198.51.100.20 255.255.254.0 198.51.100.1 Static 02:00:5E:00:00:11 42 true"},
		{5, []byte{2, 0, 0x5e, 0, 0, 0xab}, "198.51.100.20 255.255.254.0 198.51.100.1 Static 02:00:5E:00:00:AB 42 true"},
		{20, []byte{42, 0}, "198.51.100.20 255.255.254.0 198.51.100.1 Static 02:00:5E:00:00:AB 42 false"},
		{20, []byte{0x12, 0x84}, "198.51.100.20 255.255.254.0 198.51.100.1 Static 02:00:5E:00:00:AB 1042 true"},
	} {
		what := fmt.Sprintf("parameter %d of % x", step.number, step.data)
		l.sets(what, s, 0, 0, 1)
		l.sets(what, s, 0, step.number, step.data...)
		l.wantLAN(what, s, map[uint8][]byte{step.number: step.data, 0: {1}})
		wantPort(t, r, what, step.want)
		l.sets(what, s, 0, 0, 2) // a commit, which changes nothing
		l.wantLAN(what+", committed", s, map[uint8][]byte{step.number: step.data, 0: {1}})
		l.sets(what, s, 0, 0, 0)
	}
	for number, data := range map[uint8][]byte{4: {3}, 6: {255, 0, 255, 0}, 20: {0, 0x80}} {
		l.sets("a value that is not taken", s, 0xcc, number, data...)
	}
	wantPort(t, r, "after the refusals", "198.51.100.20 255.255.254.0 198.51.100.1 Static 02:00:5E:00:00:AB 1042 true")
}

// A Set leaves the controller as the PATCH that says the same does.
func TestIPMILANAsPatch(t *testing.T) {
	t.Parallel()
	byIPMI, l := wiredServed(t, everySettable)
	s := l.as(replayAccount, proto.PrivilegeAdministrator)
	l.sets("an address", s, 0, 3, 198, 51, 100, 20)
	l.sets("a VLAN", s, 0, 20, 43, 0)
	byRedfish, _ := wiredServed(t, everySettable)
	first := servedLiteral(t, byRedfish, theOnlyLAN, "/IPv4Addresses")
	wantPatched(t, byRedfish, theOnlyLAN, `{"IPv4Addresses":`+strings.Replace(first, "192.0.2.10", "198.51.100.20", 1)+`}`)
	wantPatched(t, byRedfish, theOnlyLAN, `{"VLAN":{"VLANId":43,"VLANEnable":false}}`)
	a, b := byIPMI.n.current().Save(), byRedfish.n.current().Save()
	if len(a.Store) != 3 || !slices.EqualFunc(a.Store, b.Store, func(x, y controller.StoredValue) bool {
		return x.Place == y.Place && bytes.Equal(x.Value, y.Value)
	}) {
		t.Errorf("a Set leaves %s, want %s as a PATCH does", a.Store, b.Store)
	}
}

// Setting in progress is the controller's alone, and the machine's resets and the controller's end it.
func TestIPMILANProgress(t *testing.T) {
	t.Parallel()
	r, l := wiredServed(t, everySettable)
	s := l.as(replayAccount, proto.PrivilegeAdministrator)
	begun := func(what string) {
		t.Helper()
		l.sets(what, s, 0, 0, 1)
		l.sets(what+", again", s, 0x81, 0, 1)
		l.wantLAN(what, s, map[uint8][]byte{0: {1}})
	}
	ended := func(what string) {
		t.Helper()
		l.wantLAN(what, s, map[uint8][]byte{0: {0}})
	}
	begun("begun")
	l.sets("complete", s, 0, 0, 0)
	ended("complete")
	l.sets("complete again", s, 0, 0, 0)
	l.sets("a commit of nothing", s, 0xcc, 0, 2)
	l.sets("no state", s, 0xc7, 0)
	l.sets("a state and more", s, 0xc7, 0, 0, 0)
	begun("before states that are not taken")
	for _, state := range []byte{3, 5} {
		l.sets("a state that is not taken", s, 0xcc, 0, state)
	}
	l.sets("complete after them", s, 0, 0, 0)
	begun("before a reset of the system")
	powered(t, r, "ForceRestart")
	advanced(t, r.n, "30s")
	ended("after a reset of the system")
	begun("before the system is off")
	powered(t, r, "ForceOff")
	advanced(t, r.n, "30s")
	ended("after the system is off")
	begun("before a reset of the controller")
	adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`)
	booted(t, r.n)
	s = l.as(replayAccount, proto.PrivilegeAdministrator)
	ended("after a reset of the controller")
	begun("before a restore")
	adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snapshotOf(t, r.n))
	s = l.as(replayAccount, proto.PrivilegeAdministrator)
	ended("after a restore")
}

// While the address comes from DHCP a Set of it, of its mask or of its gateway is refused, whatever it gives, and one of any
// other parameter is not. Redfish takes the first three then, and a mask that no Set does.
func TestIPMILANUnderDHCP(t *testing.T) {
	t.Parallel()
	spare := theOnlyLAN + "#/IPv4Addresses/1"
	body := strings.Replace(portBody, "{Address: 198.51.100.7}", `{Address: 198.51.100.7, Oem: {MAC: "02:00:5E:00:00:44"}}`, 1)
	r := modelServed(t, levelRig(t, "surface", wired(everySettable+`, backupGateway: {at: "`+spare+`/Address", settable: true}, `+
		`gatewayMAC: {at: "`+spare+`/Oem/MAC", settable: true}`, body)...))
	l := lanOf(t, r)
	s := l.as(replayAccount, proto.PrivilegeAdministrator)
	l.sets("DHCP", s, 0, 4, 2)
	for number, data := range map[uint8][]byte{3: {198, 51, 100, 20}, 6: {255, 0, 255, 0}, 12: {198, 51, 100, 1}} {
		l.sets(fmt.Sprintf("parameter %d under DHCP", number), s, 0xd5, number, data...)
	}
	l.sets("a short address under DHCP", s, 0xd5, 3, 198)
	l.sets("a short MAC under DHCP", s, 0xc7, 5, 2)
	l.sets("a MAC under DHCP", s, 0, 5, 2, 0, 0x5e, 0, 0, 0x12)
	l.sets("a VLAN under DHCP", s, 0, 20, 43, 0x80)
	wantPort(t, r, "under DHCP", "192.0.2.10 255.255.255.0 192.0.2.1 DHCP 02:00:5E:00:00:12 43 true")
	l.sets("the gateway's MAC under DHCP", s, 0, 13, 2, 0, 0x5e, 0, 0, 0x45)
	l.sets("a backup gateway under DHCP", s, 0, 14, 198, 51, 100, 8)
	l.wantLAN("of the gateways", s, map[uint8][]byte{13: {2, 0, 0x5e, 0, 0, 0x45}, 14: {198, 51, 100, 8}})
	wantPatched(t, r, theOnlyLAN, `{"IPv4Addresses":[{"Address":"192.0.2.10","SubnetMask":"255.0.255.0",`+
		`"AddressOrigin":"DHCP"}]}`)
	l.wantLAN("a mask of Redfish's", s, map[uint8][]byte{4: {2}, 6: {255, 0, 255, 0}})
	l.sets("a source that is not told", s, 0, 4, 0)
	l.sets("a short address", s, 0xc7, 3, 198)
	l.sets("a long address", s, 0xc7, 3, 198, 51, 100, 20, 0)
	l.sets("a mask", s, 0, 6, 255, 255, 0, 0)
	l.wantLAN("fixed again", s, map[uint8][]byte{4: {1}, 6: {255, 255, 0, 0}})
}

// A place that Redfish has since emptied reads as zeros, but for the mask of no address, and takes a Set where its object is
// still there.
func TestIPMILANEmptied(t *testing.T) {
	t.Parallel()
	r, l := wiredServed(t, everySettable+`, header: {value: "804012"}, arpInterval: {at: "`+theOnlyLAN+`#/MTUSize"}`,
		machines.Replace(surfaceMachine, "MTUSize: 1500", "MTUSize: 150"))
	s := l.as(replayAccount, proto.PrivilegeAdministrator)
	none, whole := make([]byte, 4), []byte{255, 255, 255, 255}
	wantPatched(t, r, theOnlyLAN, `{"MTUSize":1500}`)
	l.wantLAN("a number past a byte", s, map[uint8][]byte{11: {0}})
	wantPatched(t, r, theOnlyLAN, `{"IPv4Addresses":[{"Address":null,"SubnetMask":"a mask"}]}`)
	l.wantLAN("a null, a text of no mask and no gateway", s, map[uint8][]byte{3: none, 6: whole, 12: none, 4: {0}})
	wantPatched(t, r, theOnlyLAN, `{"IPv4Addresses":[{"Address":null,"SubnetMask":"255.255.255.0"}]}`)
	l.wantLAN("a mask beside a null", s, map[uint8][]byte{3: none, 6: {255, 255, 255, 0}})
	wantPatched(t, r, theOnlyLAN, `{"IPv4Addresses":[{"Address":null,"SubnetMask":"a mask"}]}`)
	l.sets("an address", s, 0, 3, 192, 0, 2, 30)
	l.wantLAN("set again", s, map[uint8][]byte{3: {192, 0, 2, 30}, 6: none, 12: none})
	l.sets("a gateway, which the address is without", s, 0, 12, 192, 0, 2, 1)
	l.wantLAN("put in", s, map[uint8][]byte{3: {192, 0, 2, 30}, 12: {192, 0, 2, 1}})
	if got := servedLiteral(t, r, theOnlyLAN, "/IPv4Addresses/0/Gateway"); got != `"192.0.2.1"` {
		t.Errorf("Redfish shows the gateway %s, want 192.0.2.1", got)
	}
	wantPatched(t, r, theOnlyLAN, `{"IPv4Addresses":[]}`)
	l.wantLAN("no address at all", s, map[uint8][]byte{3: none, 6: whole})
	l.sets("an address of nothing", s, 0xff, 3, 192, 0, 2, 30)
	l.sets("a mask of no address", s, 0xff, 6, 255, 255, 255, 0)
	if got := servedLiteral(t, r, theOnlyLAN, "/IPv4Addresses"); got != "[]" {
		t.Errorf("the addresses are %s, want none", got)
	}
	wantPatched(t, r, theOnlyLAN, `{"VLAN":{},"MTUSize":1400}`)
	l.sets("a VLAN after a PATCH of none of its members", s, 0, 20, 43, 0x80)
	l.wantLAN("the VLAN then", s, map[uint8][]byte{20: {43, 0x80}})
}

// Where the capture has no interface, or not all that a parameter needs of it, the parameter is the constant that it is by
// itself, and lan print still ends well.
func TestIPMILANUnplaced(t *testing.T) {
	t.Parallel()
	const every = "address, source, mac, mask, header, arpControl, arpInterval, gateway, gatewayMAC, backupGateway, " +
		"backupGatewayMAC, community, vlan, vlanPriority"
	none := map[uint8][]byte{3: make([]byte, 4), 4: {0}, 5: make([]byte, 6), 6: {255, 255, 255, 255},
		12: make([]byte, 4), 20: {0, 0}}
	for name, c := range map[string]struct {
		changes  []machines.Change
		want     map[uint8][]byte
		constant string
	}{
		"no manager": {nil, none, every},
		"no interface": {wired("", portBody, machines.Replace(surfaceMachine, "members: ["+theOnlyLAN+"]", "members: []"),
			machines.Replace(surfaceSet, "resources: ["+theOnlyLAN+"], ", "")), none, every},
		"an interface of little": {wired("", `{Name: Port, VLAN: {VLANId: 9}, IPv4Addresses: [{Address: 192.0.2.10}]}`),
			map[uint8][]byte{3: {192, 0, 2, 10}, 5: make([]byte, 6), 6: make([]byte, 4), 20: {0, 0}},
			strings.Replace(every, "address, ", "", 1)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := modelServed(t, levelRig(t, "surface", c.changes...))
			l := lanOf(t, r)
			s := l.as(replayAccount, proto.PrivilegeAdministrator)
			l.wantLAN(name, s, c.want)
			for _, number := range askedByPrint {
				l.answers(fmt.Sprintf("parameter %d", number), s, 0, ipmitable.NetFnTransport, getLAN, 0x0e, number, 0, 0)
			}
			l.sets("an address", s, 0x82, 3, 192, 0, 2, 1)
			row := operator.Sourced{Controller: "bmc", Name: "IPMI LAN constants", Value: c.constant, From: "provisional"}
			if !sourcedRow(r.n, row) {
				t.Errorf("the status does not list %+v", row)
			}
		})
	}
}

// The threshold of bad passwords, where the family has it served, is the policy that locks an account, and none where IPMI's
// failures count toward none.
func TestIPMILANBadPasswords(t *testing.T) {
	t.Parallel()
	const policy = "      AccountLockoutThreshold: 3\n      AccountLockoutDuration: 30\n" +
		"      AccountLockoutCounterResetAfter: 30\n"
	of := func(threshold, duration, reset int) machines.Change {
		return machines.Replace(surfaceMachine, policy, fmt.Sprintf("      AccountLockoutThreshold: %d\n"+
			"      AccountLockoutDuration: %d\n      AccountLockoutCounterResetAfter: %d\n", threshold, duration, reset))
	}
	for name, c := range map[string]struct {
		change machines.Change
		counts bool
		want   []byte
	}{
		"rounded up":                     {of(5, 2561, 11), true, []byte{0, 5, 2, 0, 1, 1}},
		"past what there is room for":    {of(300, 1000000, 0), true, []byte{0, 255, 0, 0, 0xff, 0xff}},
		"no threshold":                   {of(0, 30, 30), true, make([]byte, 6)},
		"no time":                        {of(3, 0, 30), true, make([]byte, 6)},
		"failures that count to nothing": {of(3, 30, 30), false, make([]byte, 6)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := lanOf(t, modelServed(t, levelRig(t, "surface", c.change, machines.Replace(plainFamily, "defaults:\n",
				fmt.Sprintf("defaults:\n  ipmi: {badPasswords: {value: true, from: manual}, "+
					"lockout: {value: %v, from: manual}}\n", c.counts)))))
			l.wantLAN(name, l.as(replayAccount, proto.PrivilegeOperator), map[uint8][]byte{26: c.want})
		})
	}
}

// What no controller could have, by its capture, is refused by a check and by a start alike.
func TestIPMILANRefused(t *testing.T) {
	t.Parallel()
	address := func(at string) string { return `address: {at: "` + at + `"}` }
	settable := func(at string) string { return `address: {at: "` + at + `", settable: true}` }
	const vlans = `pointers: [{pointer: /VLAN/VLANId, kind: number}, `
	vlan := `vlan: {at: "` + theOnlyLAN + `#/VLAN/VLANId", enabledAt: "` + theOnlyLAN + `#/VLAN/VLANEnable", settable: true}`
	for _, c := range []struct {
		name, lan string
		key       string
		want      error
		more      []machines.Change
	}{
		{"no such resource", address(theManager + "/EthernetInterfaces/2#/MACAddress"), "address", controller.ErrLANPlace, nil},
		{"no such member", address(firstAddress + "/IPv4"), "address", controller.ErrLANPlace, nil},
		{"no such address", address(theOnlyLAN + "#/IPv4Addresses/2/Address"), "address", controller.ErrLANPlace, nil},
		{"a text that is no address", address(theOnlyLAN + "#/MACAddress"), "address", controller.ErrLANValue, nil},
		{"an object", address(theOnlyLAN + "#/VLAN"), "address", controller.ErrLANValue, nil},
		{"a number past the parameter's", `arpInterval: {at: "` + theOnlyLAN + `#/MTUSize"}`, "arpInterval",
			controller.ErrLANValue, nil},
		{"a place that may be set", settable(firstAddress + "/Address"), "", nil, nil},
		{"a null that may be set", settable(firstAddress + "/Address"), "", nil,
			[]machines.Change{machines.Replace(surfaceMachine, "Address: 192.0.2.10", "Address: ~")}},
		{"a resource of no PATCH", settable(firstAddress + "/Address"), "address", controller.ErrLANSettable,
			[]machines.Change{machines.Replace(surfaceMachine, "allow: GET, PATCH", "allow: GET")}},
		{"one that the set does not keep", settable(firstAddress + "/Address"), "address", controller.ErrLANSettable,
			[]machines.Change{machines.Replace(surfaceSet, "resources: ["+theOnlyLAN+"], ", "")}},
		{"a VLAN of which the set keeps one place", vlan, "vlan", controller.ErrLANSettable,
			[]machines.Change{machines.Replace(surfaceSet, vlans+"{pointer: /VLAN/VLANEnable, kind: boolean}]",
				"pointers: [{pointer: /VLAN/VLANId, kind: number}]")}},
		{"one that the schema has read-only", `community: {at: "` + theManager + `#/FirmwareVersion", settable: true}`,
			"community", controller.ErrLANSettable, []machines.Change{
				machines.Replace(surfaceMachine, "    allow: GET\n    build: Manager\n    version: v1_25_0",
					"    allow: GET, PATCH\n    build: Manager\n    version: v1_22_0"),
				machines.Replace(surfaceMachine, "{Name: Manager, ", "{Name: Manager, FirmwareVersion: \"3.21\", "),
				machines.Replace(surfaceSet, "resources: ["+theOnlyLAN+"]", "resources: ["+theOnlyLAN+", "+theManager+"]")}},
		{"one that a row shows the machine at", `community: {at: "` + theOnlyLAN + `#/FQDN", settable: true}`, "community",
			controller.ErrLANSettable, []machines.Change{machines.Replace(surfaceMachine, "MTUSize: 1500, ",
				"MTUSize: 1500, FQDN: \"On\", "), machines.Replace(surfaceSet, "stated:\n",
				"stated:\n  - {at: \""+theOnlyLAN+"#/FQDN\", source: host.power}\n")}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			cfg := levelRig(t, "surface", wired(c.lan, portBody, c.more...)...)
			fits := func(what string, err error) {
				t.Helper()
				var p *ParameterError
				if !errors.Is(err, c.want) || c.want != nil && (!errors.As(err, &p) || p.Set != "bmc/L1" || p.Key != c.key) {
					t.Errorf("%s: %v, want %v of %q", what, err, c.want, c.key)
				}
			}
			fits("a check", cfg.Check(t))
			n, err := cfg.New(t, clock.NewDriven(epoch))
			fits("a start", err)
			var u *ModelError
			if err == nil {
				n.Close()
			} else if !errors.As(err, &u) {
				t.Errorf("a start: %v, want it unmodelled", err)
			}
		})
	}
}

// A pin is of what Redfish shows alone: IPMI reads beneath it, and a Set under one stores none of it.
func TestIPMILANPinned(t *testing.T) {
	t.Parallel()
	r, l := wiredServed(t, everySettable)
	s := l.as(replayAccount, proto.PrivilegeAdministrator)
	pin := `{"controller":"bmc","path":"` + theOnlyLAN + `","pointer":"/IPv4Addresses/0/Gateway"`
	l.sets("an address", s, 0, 3, 198, 51, 100, 20)
	adminWant(t, r.n, 204, "POST", "/admin/v1/pins/set", pin+`,"value":"203.0.113.1"}`)
	if got := servedLiteral(t, r, theOnlyLAN, "/IPv4Addresses/0/Gateway"); got != `"203.0.113.1"` {
		t.Fatalf("Redfish shows the gateway %s, want the pin", got)
	}
	l.wantLAN("under the pin", s, map[uint8][]byte{3: {198, 51, 100, 20}, 12: {192, 0, 2, 1}})
	l.sets("a mask", s, 0, 6, 255, 255, 254, 0)
	l.wantLAN("set under the pin", s, map[uint8][]byte{3: {198, 51, 100, 20}, 6: {255, 255, 254, 0}, 12: {192, 0, 2, 1}})
	adminWant(t, r.n, 204, "POST", "/admin/v1/pins/clear", pin+`}`)
	wantPort(t, r, "without the pin", "198.51.100.20 255.255.254.0 192.0.2.1 Static 02:00:5E:00:00:11 42 true")
}

// Where a row shows the machine's value, so does IPMI, and a Set beside it leaves the row showing it.
func TestIPMILANBesideRow(t *testing.T) {
	t.Parallel()
	r, l := wiredServed(t, everySettable+`, community: {at: "`+theOnlyLAN+`#/IPv4Addresses/1/Address"}`,
		machines.Replace(surfaceMachine, "198.51.100.7", `"On"`), machines.Replace(surfaceSet, "stated:\n",
			"stated:\n  - {at: \""+theOnlyLAN+"#/IPv4Addresses/1/Address\", source: host.power}\n"))
	s := l.as(replayAccount, proto.PrivilegeAdministrator)
	shows := func(what, power string, address ...byte) {
		t.Helper()
		l.wantLAN(what, s, map[uint8][]byte{3: address, 16: communityOf(power)})
		if got := servedLiteral(t, r, theOnlyLAN, "/IPv4Addresses/1/Address"); got != `"`+power+`"` {
			t.Errorf("%s: Redfish shows %s in the row, want %s", what, got, power)
		}
	}
	shows("as captured", "On", 192, 0, 2, 10)
	l.sets("an address", s, 0, 3, 198, 51, 100, 20)
	shows("set beside the row", "On", 198, 51, 100, 20)
	powered(t, r, "ForceOff")
	advanced(t, r.n, "30s")
	shows("with the machine off", "Off", 198, 51, 100, 20)
}

// While Redfish does not find a resource, whose reading the controller cannot read, a parameter of it is gone too.
func TestIPMILANDropped(t *testing.T) {
	t.Parallel()
	const sensor = "/redfish/v1/Chassis/1/Sensors/CardTemp"
	r := modelServed(t, levelRig(t, "counted", machines.Replace(countedSet, "community: {value: made-up}",
		`community: {at: "`+sensor+`#/Name"}`)))
	l := lanOf(t, r)
	s := l.as(replayAccount, proto.PrivilegeOperator)
	l.wantLAN("with the card", s, map[uint8][]byte{16: communityOf(shownText(t, r, sensor, "/Name"))})
	operated(t, r.n, "remove", `{"component":"card1"}`)
	l.wantLAN("without it", s, map[uint8][]byte{16: make([]byte, 18)})
}

// A place that a relayed controller answers is none of the BMC's, whose store a Set writes.
func TestIPMILANRelayed(t *testing.T) {
	t.Parallel()
	for _, settable := range []string{"", ", settable: true"} {
		cfg := levelRig(t, "relay", machines.Replace("platforms/relay/controllers/bmc/L1.yaml", "stated:\n",
			`ipmi: {lan: {community: {at: "/redfish/v1/Systems/Board_0#/PowerState"`+settable+"}}}\nstated:\n"))
		_, started := cfg.New(t, clock.NewDriven(epoch))
		for what, err := range map[string]error{"a check": cfg.Check(t), "a start": started} {
			if !errors.Is(err, controller.ErrLANPlace) {
				t.Errorf("%s of a relayed place%s: %v, want %v", what, settable, err, controller.ErrLANPlace)
			}
		}
	}
}

// A move to a level whose parameters its capture cannot serve is refused, naming the file of that level, and the node goes on
// at the one that it is at.
func TestIPMILANMoveRefused(t *testing.T) {
	t.Parallel()
	const l2 = "platforms/counted/controllers/bmc/L2.yaml"
	r := modelServed(t, levelRig(t, "counted", append(countedApart(), machines.Replace(l2,
		"backupGateway: {value: 192.0.2.254}", `mac: {at: "`+theOnlyLAN+`#/Name"}`))...))
	l := lanOf(t, r)
	s := l.as(replayAccount, proto.PrivilegeOperator)
	var bad *ParameterError
	err := r.n.level("b2")
	if want := "controllers/bmc/L2.yaml: /ipmi/lan/mac: " + controller.ErrLANValue.Error(); !errors.As(err, &bad) ||
		bad.Error() != want {
		t.Errorf("the move: %v, want %q", err, want)
	}
	adminWant(t, r.n, 400, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
	l.wantLAN("after the refusal", s, map[uint8][]byte{14: {192, 0, 2, 254}})
}

func TestIPMILANInValidity(t *testing.T) {
	t.Parallel()
	r, _ := wiredServed(t, `address: {at: "`+firstAddress+`/Address", settable: true}, community: {value: canary}`)
	row := func(name, value, from string) operator.Sourced {
		return operator.Sourced{Controller: "bmc", Name: "IPMI LAN " + name, Value: value, From: from}
	}
	for _, want := range []operator.Sourced{row("address", firstAddress+"/Address, settable", "manual"),
		row("mask", firstAddress+"/SubnetMask", "provisional"), row("constants", "community", "manual"),
		row("constants", "header, arpControl, arpInterval, gatewayMAC, backupGateway, backupGatewayMAC, vlanPriority",
			"provisional"),
		row("vlan", theOnlyLAN+"#/VLAN/VLANId and "+theOnlyLAN+"#/VLAN/VLANEnable", "provisional")} {
		if !sourcedRow(r.n, want) {
			t.Errorf("the status does not list %+v", want)
		}
	}
	if text := fmt.Sprint(r.n.Validity()); strings.Contains(text, "canary") {
		t.Error("the status tells the community string")
	}
}
