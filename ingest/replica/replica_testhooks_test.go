// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package replica

import (
	"fmt"
	"slices"
	"strconv"
	"testing"

	"github.com/sineferro/roost/characterize/importer"
	"github.com/sineferro/roost/identity"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/testing/admitted"
)

// A node draws no address its capture's text holds where no draw swaps it, such as one in free text: serving that
// address for another would make one address of two.
func TestReplicaPresentAddresses(t *testing.T) {
	storeOf := func(note string) *importer.Store {
		rec := func(path, body string) answerer.Record {
			return answerer.Record{Path: path, Status: 200, Body: []byte(body), Headers: []answerer.Header{
				{Name: "Content-Type", Value: "application/json"}, {Name: "Content-Length", Value: strconv.Itoa(len(body))}}}
		}
		recs := []answerer.Record{rec("/redfish/v1/Managers/1/NetworkProtocol",
			`{"@odata.id":"/redfish/v1/Managers/1/NetworkProtocol","NTP":{"NTPServers":["10.20.30.40"]}}`)}
		if note != "" {
			recs = append(recs, rec("/redfish/v1/Managers/1/VirtualMedia/1",
				`{"@odata.id":"/redfish/v1/Managers/1/VirtualMedia/1","Note":"`+note+`"}`))
		}
		return importedFrom(t, admitted.Dumped(t, recs))
	}
	// The draw takes the first candidate the options leave free, as the real one redraws.
	candidates := []string{"192.0.2.84", "192.0.2.85"}
	draw = func(_ []byte, values []identity.Original, o identity.Options) ([]string, error) {
		out := make([]string, len(values))
		for k := range values {
			for _, c := range candidates {
				if o.Taken == nil || !o.Taken(identity.IP, c) {
					out[k] = c
					break
				}
			}
		}
		return out, nil
	}
	defer func() { draw = identity.Pseudonyms }()
	for _, c := range []struct {
		name, note, want string
		candidates       []string
	}{
		{"an address the text holds is not drawn", "mirrored from 192.0.2.84 nightly", "192.0.2.85", nil},
		{"an address the text does not hold is drawn", "", "192.0.2.84", nil},
		{"an IPv6 address the text holds in another spelling is not drawn", "mirrored from 2001:DB8:0:0:0:0:0:54 nightly",
			"2001:db8::55", []string{"2001:db8::54", "2001:db8::55"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			candidates = []string{"192.0.2.84", "192.0.2.85"}
			if c.candidates != nil {
				candidates = c.candidates
			}
			f := identities(storeOf(c.note))
			if len(f.values) != 1 || f.values[0].Value != "10.20.30.40" {
				t.Fatalf("found %d values, want the NTP server's alone", len(f.values))
			}
			if got := drawnFor(t, f, "present", 1)[0].swaps["10.20.30.40"]; got != c.want {
				t.Errorf("the node serves %q for the NTP server, want %q", got, c.want)
			}
		})
	}
}

func TestReplicaRedraw(t *testing.T) {
	t.Run("a draw that slips past the check against earlier nodes is drawn again under the next key",
		func(t *testing.T) {
			var tries []string
			draw = func(key []byte, values []identity.Original, o identity.Options) ([]string, error) {
				tries = append(tries, string(key))
				if len(tries) == 2 {
					return []string{"QX-0001"}, nil // node 2's first draw: node 1's
				}
				return []string{fmt.Sprintf("QX-%04d", len(tries))}, nil
			}
			defer func() { draw = identity.Pseudonyms }()
			rs := drawnFor(t, valuesOf(identity.Original{Class: identity.Serial, Value: "SN-0042"}), "slip", 2)
			if len(tries) != 3 || rs[1].swaps["sn-0042"] != "QX-0003" || tries[2] != string(replicaKey("slip", 2, 1)) {
				t.Errorf("node 2 serves %q after %d draws, want QX-0003 from its second key", rs[1].swaps["sn-0042"],
					len(tries))
			}
		})
}

// A draw is asked of a GUID by its digits, whatever notation the nodes before were given theirs in.
func TestReplicaTakenGUID(t *testing.T) {
	var asked []bool
	draw = func(_ []byte, _ []identity.Original, o identity.Options) ([]string, error) {
		asked = append(asked, o.Taken(identity.Serial, "02005e030000a001"), o.Taken(identity.Serial, "02005e030000a002"))
		return []string{"0x0200:5E03:0000:A00" + strconv.Itoa(len(asked)/2)}, nil
	}
	defer func() { draw = identity.Pseudonyms }()
	drawnFor(t, valuesOf(identity.Original{Class: identity.Serial, Value: "0x9C63:C003:004F:1A2B"}), "groups", 2)
	if !slices.Equal(asked, []bool{false, false, true, false}) {
		t.Errorf("the two GUIDs are held as two nodes draw: %v, want the first alone once a node has it", asked)
	}
}

func TestReplicaFinder(t *testing.T) {
	t.Run("identity values are found in classed members and MACs in text, each spelling once, and nothing else",
		func(t *testing.T) {
			body := `{"@odata.id":"/redfish/v1/Systems/SN-9","Id":"SN-9","SerialNumber":"SN-0042","UUID":` +
				`"3F2A7C1E-5B4D-4E8A-9C61-7D20E4B5A332","Model":"SYS-1","PartNumber":"PN-77","Description":` +
				`"NIC MAC 02:5A:3C:AA:BB:CC and 025A3CAABBCD","Note":"025A3CAABBCE","Other":"zero 00:00:00:00:00:00",` +
				`"BootOrder":["LAN-A 025A3CAABBCF"],"Again":{"SerialNumber":"sn-0042"},` +
				`"Image":{"ImageName":"boot-image-07.iso","@odata.type":"#VirtualMedia.v1_6_0.VirtualMedia"},` +
				`"Escaped":"MAC 02:5A:3C:AA:BB:D\u0030"}`
			s := stored(t, answers{"/redfish/v1/Systems/1": captured200(body),
				metadataAt: {Status: 200, Body: []byte("<x>MAC 02:5a:3c:aa:bb:ce</x>")}})
			f := identities(s)
			var got []string
			for _, v := range f.values {
				got = append(got, string(v.Class)+" "+v.Value)
			}
			want := []string{"mac 02:5a:3c:aa:bb:ce", "serial SN-0042", "uuid 3F2A7C1E-5B4D-4E8A-9C61-7D20E4B5A332",
				"mac 02:5A:3C:AA:BB:CC", "mac 025A3CAABBCD", "mac 025A3CAABBCF", "mac 02:5A:3C:AA:BB:D0"}
			if !slices.Equal(got, want) {
				t.Errorf("found %q, want %q", got, want)
			}
			if !f.members["SerialNumber"] || !f.members["UUID"] || f.members["Description"] || f.members["Model"] {
				t.Errorf("classed members %v, want SerialNumber and UUID and no other", f.members)
			}
		})
	t.Run("an address is found at the host of a URL-valued string, and nowhere else in one", func(t *testing.T) {
		body := `{"Image":"http://9.8.7.6:8080/media/boot.iso","Share":"192.0.2.7/share/x.iso",` +
			`"Remote":"https://user@[2001:db8::7]/x","Link":"http://example.com/9.8.7.5/x","Note":"build 9.8.7.4 ok",` +
			`"Path":"/redfish/v1/Systems/9.8.7.3","Bare":"9.8.7.2:443","Port":"http://9.8.7.1x/x",` +
			`"Glued":"http://[2001:db8::8]x/y","Unbracketed":"http://2001:db8::9/y"}`
		f := identities(stored(t, answers{mediaAt: captured200(body)}))
		var got []string
		for _, v := range f.values {
			got = append(got, string(v.Class)+" "+v.Value)
		}
		if want := []string{"ip 9.8.7.6", "ip 192.0.2.7", "ip 2001:db8::7"}; !slices.Equal(got, want) {
			t.Errorf("found %q, want %q", got, want)
		}
	})
}
