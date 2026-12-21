// SPDX-License-Identifier: BSD-3-Clause

package replica

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/internal/identity"
	"github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/platform/answerer"
	"github.com/sineferro/tyto/testing/local"
)

// plantedValues are identity values of every class a replica serves its own of, in the spellings a capture holds them.
func plantedValues() found {
	id := func(c identity.Class, v string) identity.Original { return identity.Original{Class: c, Value: v} }
	return valuesOf(
		id(identity.Serial, "SN-004217"), id(identity.Serial, "SN-004218"),
		id(identity.UUID, "3F2A7C1E-5B4D-4E8A-9C61-7D20E4B5A332"),
		id(identity.MAC, "02:00:00:A1:B2:C3"), id(identity.MAC, "020000A1B2C3"),
		id(identity.IP, "10.20.30.40"), id(identity.IP, "10.20.30.41/24"), id(identity.IP, "2001:db8::7"),
		id(identity.Name, "relay-bmc-1"), id(identity.Name, "relay-bmc-1.lab.invalid"))
}

// valuesOf are values found nowhere in particular.
func valuesOf(values ...identity.Original) found {
	return found{values: values, members: map[string]bool{}}
}

func drawnFor(t *testing.T, f found, deployment string, n int) []*replica {
	t.Helper()
	rs, err := replicas(f, deployment, n)
	if err != nil {
		t.Fatalf("replicas(%q, %d): %v", deployment, n, err)
	}
	if len(rs) != n {
		t.Fatalf("replicas(%q, %d) drew %d", deployment, n, len(rs))
	}
	return rs
}

// apartIn fails unless a and b serve something else in place of every value either swaps.
func apartIn(t *testing.T, what string, f found, a, b *replica) {
	t.Helper()
	if len(f.values) < 10 || len(a.swaps) < len(f.values) || len(b.swaps) < len(f.values) {
		t.Fatalf("%s: %d and %d values swapped of %d found, want every identity value's notations", what, len(a.swaps),
			len(b.swaps), len(f.values))
	}
	for from, to := range a.swaps {
		if strings.EqualFold(b.swaps[from], to) {
			t.Errorf("%s: both serve %s for %s", what, to, from)
		}
	}
}

func TestReplicaDraws(t *testing.T) {
	values := plantedValues()
	t.Run("T-REPLAY-203", func(t *testing.T) {
		a, b := drawnFor(t, values, "deployment-a", 2), drawnFor(t, values, "deployment-b", 2)
		apartIn(t, "node 2 of two deployments", values, a[1], b[1])
		if again := drawnFor(t, values, "deployment-a", 2); !reflect.DeepEqual(a, again) {
			t.Error("one deployment id drew two identities for the same nodes")
		}
	})
	t.Run("nodes of one deployment differ, and a node's identity does not depend on how many are served",
		func(t *testing.T) {
			two, five := drawnFor(t, values, "deployment-a", 2), drawnFor(t, values, "deployment-a", 5)
			apartIn(t, "nodes 1 and 2", values, two[0], two[1])
			if !reflect.DeepEqual(two, five[:2]) {
				t.Error("nodes 1 and 2 drew other identities when five were served")
			}
		})
	t.Run("a node draws under the HMAC keyed by the deployment id over its number, MACs whole", func(t *testing.T) {
		h := hmac.New(sha256.New, []byte("deployment-a"))
		h.Write([]byte("7:replica1:21:0"))
		want, err := identity.Pseudonyms(h.Sum(nil), values.values, identity.Options{WholeMAC: true})
		if err != nil {
			t.Fatal(err)
		}
		got := drawnFor(t, values, "deployment-a", 2)[1]
		macs := 0
		for k, v := range values.values {
			if g := got.swaps[strings.ToLower(v.Value)]; !strings.EqualFold(g, want[k]) {
				t.Errorf("node 2 serves %s for %s, want %s", g, v.Value, want[k])
			}
			if v.Class == identity.MAC {
				macs++
			}
		}
		if macs == 0 {
			t.Error("the planted form drew no MAC")
		}
	})
	t.Run("the deployment id and the node's number are not run together", func(t *testing.T) {
		apartIn(t, `node 11 of "a" and node 1 of "a1"`, values, drawnFor(t, values, "a", 11)[10], drawnFor(t, values, "a1", 1)[0])
	})
	t.Run("a network address, which no node can draw apart, does not stop the draw", func(t *testing.T) {
		v := valuesOf(identity.Original{Class: identity.IP, Value: "10.1.2.0"},
			identity.Original{Class: identity.IP, Value: "10.1.2.7"})
		rs := drawnFor(t, v, "networks", 3)
		if a, b := rs[1].swaps["10.1.2.7"], rs[2].swaps["10.1.2.7"]; a == b || a == "" {
			t.Errorf("nodes 2 and 3 serve %q and %q for a host address, want each its own", a, b)
		}
		if p := rs[2].swaps["10.1.2.0"]; !strings.HasSuffix(p, ".0") {
			t.Errorf("node 3 serves %q for a network address, want a network address", p)
		}
	})
	t.Run("no address is drawn for two nodes, however it is spelt, and nodes too many for the reserved networks "+
		"are refused", func(t *testing.T) {
		var ips []identity.Original
		for i := 1; i <= 120; i++ {
			v := fmt.Sprintf("10.0.%d.%d", i%3, i)
			switch i % 3 {
			case 1:
				v += "/24"
			case 2:
				v = "::ffff:" + v
			}
			ips = append(ips, identity.Original{Class: identity.IP, Value: v})
		}
		rs := drawnFor(t, valuesOf(ips...), "dense", 4)
		seen := map[string]int{}
		for k, r := range rs {
			for _, v := range ips {
				p, _, _, ok := identity.ParseAddr(r.swaps[strings.ToLower(v.Value)])
				if !ok {
					t.Fatalf("node %d serves %q for %s, want an address", k+1, r.swaps[v.Value], v.Value)
				}
				if n, ok := seen[p.String()]; ok && n != k+1 {
					t.Errorf("node %d serves %s for %s, which node %d serves too", k+1, p, v.Value, n)
				}
				seen[p.String()] = k + 1
			}
		}
		if len(seen) != 480 {
			t.Errorf("four nodes serve %d addresses, want 480", len(seen))
		}
		if _, err := replicas(valuesOf(ips...), "dense", 5); err == nil {
			t.Error("600 addresses were drawn from the 508 the reserved networks hold")
		}
	})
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
		return importedFrom(t, nodetest.Dumped(t, recs))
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
	t.Run("an image's name keeps its shape and its extension", func(t *testing.T) {
		body := `{"@odata.type":"#VirtualMedia.v1_6_0.VirtualMedia","ImageName":"boot-image-07.iso"}`
		f := identities(stored(t, answers{mediaAt: captured200(body)}))
		rs := drawnFor(t, f, "images", 1)
		p := rs[0].swaps["boot-image-07.iso"]
		if len(f.values) != 1 || !f.values[0].Shaped || !f.values[0].Image || !strings.HasSuffix(p, ".iso") ||
			len(p) != len("boot-image-07.iso") {
			t.Errorf("found %+v, drawn as %q; want a shaped image name keeping .iso", f.values, p)
		}
	})
	for _, c := range []struct {
		member, text string
		want         []string
	}{
		{"Attr", "MAC:02:00:00:5E:71:A4)", []string{"02:00:00:5E:71:A4"}},
		{"Attr", "a-b 02-00-00-5e-71-a4", []string{"02-00-00-5e-71-a4"}},
		{"Attr", "Synthetic NIC MAC 0200005E71A4", []string{"0200005E71A4"}},
		{"BootOrder", "LAN-A 0200005E71A4", []string{"0200005E71A4"}},
		{"Attr", "LAN-A 0200005E71A4", nil},                                // bare, with no MAC named
		{"Attr", "mac 020000010203", nil},                                  // bare with no hex letter
		{"Attr", "MAC 02:00:00:5E:71:A4:0D", nil},                          // seven pairs
		{"Attr", "MAC 12:02:00:00:5E:71:A4", nil},                          // the tail of seven pairs
		{"Attr", "MAC x02:00:00:5E:71:A4", nil},                            // a letter before it
		{"Attr", "mac 3F2A7C1E-5B4D-4E8A-9C61-7D20E4B5A332", nil},          // a GUID's last group
		{"Attr", "mac 0200005E71A41", nil},                                 // thirteen digits
		{"Attr", "MAC FF:FF:FF:FF:FF:FF and 00-00-00-00-00-00", nil},       // no device's
		{"Attr", "mac 02:00:00:5E:71:A4-x", []string{"02:00:00:5E:71:A4"}}, // a hyphen after a colon form
	} {
		if got := macs(c.member, c.text); !slices.Equal(got, c.want) {
			t.Errorf("macs(%q, %q) = %q, want %q", c.member, c.text, got, c.want)
		}
	}
}

const (
	mediaAt    = "/redfish/v1/Managers/1/VirtualMedia/CD1"
	metadataAt = "/redfish/v1/$metadata"
)

type answers = nodetest.Answers

var captured200 = nodetest.Captured200

// stored is the capture of a, imported under the plain family.
func stored(t *testing.T, a answers) *importer.Store {
	return importedFrom(t, nodetest.DumpedAnswers(t, a))
}

func importedFrom(t *testing.T, dir string) *importer.Store {
	t.Helper()
	s, _, err := importer.Import(dir, importer.Options{Family: "plain", Families: local.TestRoost(t)})
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	return s
}

// sweeper is the replica the sweep tests use: a serial, a MAC, two names, an address and a short name its member
// classes.
func sweeper() *replica {
	f := valuesOf(identity.Original{Class: identity.Serial, Value: "SN-004217"}, identity.Original{Class: identity.MAC,
		Value: "02:5A:3C:AA:BB:CC"}, identity.Original{Class: identity.Name, Value: "bmc-07.lab"},
		identity.Original{Class: identity.IP, Value: "10.1.2.3/24"}, identity.Original{Class: identity.Name,
			Value: "pacific"}, identity.Original{Class: identity.Serial, Value: "AbCdEf-99"},
		identity.Original{Class: identity.IP, Value: "9.8.7.6"})
	f.members["HostName"] = true
	return swapped(f, []string{"QX-778109", "02:5A:3C:5A:01:02", "host-2.dom-3.invalid", "192.0.2.9/24", "host-4",
		"XyZwVu-11", "198.51.100.6"})
}

func TestReplicaSweep(t *testing.T) {
	r := sweeper()
	for _, c := range []struct{ in, want string }{
		{`{"SerialNumber":"SN-004217"}`, `{"SerialNumber":"QX-778109"}`},
		{`{"A":"x SN-004217, y","B":["SN-004217"]}`, `{"A":"x QX-778109, y","B":["QX-778109"]}`},
		{`{"A":"MAC:02:5a:3c:aa:bb:cc 025A3CAABBCC 025a.3caa.bbcc"}`,
			`{"A":"MAC:02:5a:3c:5a:01:02 025A3C5A0102 025a.3c5a.0102"}`},
		{`{"FQDN":"bmc-07.lab","D":"at BMC-07.LAB"}`, `{"FQDN":"host-2.dom-3.invalid","D":"at HOST-2.DOM-3.INVALID"}`},
		{`{"A":"sn-004217 Sn-004217"}`, `{"A":"qx-778109 QX-778109"}`},                     // each spelling, its case
		{`{"A":"abcdef-99 ABCDEF-99 AbCdEf-99"}`, `{"A":"xyzwvu-11 XYZWVU-11 XyZwVu-11"}`}, // mixed case as drawn
		{`{"A":"10.1.2.3/24 10.1.2.3 ::ffff:10.1.2.3","B":"10.1.2.3\/24"}`,
			`{"A":"192.0.2.9/24 192.0.2.9 ::ffff:192.0.2.9","B":"192.0.2.9\/24"}`},
		{`{"A":"SN-004217\nSN-004217\tx\u000aSN-004217"}`, `{"A":"QX-778109\nQX-778109\tx\u000aQX-778109"}`}, // escapes part
		// an escaped spelling is a spelling
		{`{"A":"\u0053N-004217"}`, `{"A":"QX-778109"}`},
		{`{"A":"SN\u002d004217 SN\/004217"}`, `{"A":"QX\u002d778109 SN\/004217"}`}, // kept escapes
		{`{"A":"nSN-004217 \\SN-004217"}`, `{"A":"nSN-004217 \\QX-778109"}`},
		{`{"HostName":"pacific","D":"pacific","E":"Pacific Standard Time"}`,
			`{"HostName":"host-4","D":"host-4","E":"Pacific Standard Time"}`}, // short: whole, or classed
		{`{"Zone":["(GMT-08:00) Pacific Time"],"HostName":"at pacific"}`,
			`{"Zone":["(GMT-08:00) Pacific Time"],"HostName":"at host-4"}`},
		{`{"SN-004217":"SN-004217"}`, `{"SN-004217":"QX-778109"}`},                                         // a name is kept
		{`{"Id":"SN-004217","@odata.id":"/x/SN-004217"}`, `{"Id":"SN-004217","@odata.id":"/x/SN-004217"}`}, // links resolve
		{`{"A@Redfish.AllowableValues":["SN-004217"]}`, `{"A@Redfish.AllowableValues":["QX-778109"]}`},
		{`{"@odata.etag":"SN-004217","A@odata.type":"SN-004217"}`, `{"@odata.etag":"SN-004217","A@odata.type":"SN-004217"}`},
		{`{"Link":"/redfish/v1/SN-004217","Esc":"\/a\/SN-004217"}`, `{"Link":"/redfish/v1/SN-004217","Esc":"\/a\/SN-004217"}`},
		{`{"A":"SN-0042171 XSN-004217 SN-004217x"}`, `{"A":"SN-0042171 XSN-004217 SN-004217x"}`}, // standing apart only
		{`{"N":12,"B":true,"Z":null}`, `{"N":12,"B":true,"Z":null}`},
		// a short address is swapped at a URL's host, and where it stands elsewhere only as any short value is
		{`{"Image":"http://9.8.7.6:80/a.iso","S":"9.8.7.6/a.iso","V":"[9.8.7.6]"}`,
			`{"Image":"http://198.51.100.6:80/a.iso","S":"198.51.100.6/a.iso","V":"[9.8.7.6]"}`},
		{`{"A":"at 9.8.7.6 now","L":"http://h/9.8.7.6/x","W":"9.8.7.6"}`,
			`{"A":"at 9.8.7.6 now","L":"http://h/9.8.7.6/x","W":"198.51.100.6"}`},
		{`<html>SN-004217 at 10.1.2.3; pacific</html>`, `<html>QX-778109 at 192.0.2.9; pacific</html>`}, // one text
		{`{"A":"SN-004217",`, `{"A":"QX-778109",`},                                                      // not whole, so one text
		// a bad escape deep in, so one text
		{`{"B":{"C":"x \uZZZZ SN-004217"}}`, `{"B":{"C":"x \uZZZZ QX-778109"}}`},
		// a MAC spelt in mixed case, in a text that is no JSON nor UTF-8, is swapped as drawn
		{"!025A3CAABBcC", "!025A3C5A0102"},
		{"\x1d\x1d\x1d0000000000\":A\xd9000\xc200000000000000000000\xac 02:5a:3c:aa:bb:cC",
			"\x1d\x1d\x1d0000000000\":A\xd9000\xc200000000000000000000\xac 02:5A:3C:5A:01:02"},
	} {
		if got := string(r.sweep([]byte(c.in))); got != c.want {
			t.Errorf("sweep(%s) = %s, want %s", c.in, got, c.want)
		}
	}
	body := []byte(`{"A":"nothing here"}`)
	if got := r.sweep(body); &got[0] != &body[0] {
		t.Error("a body with nothing to swap was copied")
	}
}

// everywhere is a store that answers every lookup with a body holding a serial the sweeper swaps, a declared defect
// where defect is set.
type everywhere struct{ defect redfish.Fault }

func (e everywhere) one() importer.Resource {
	return importer.Resource{Path: "/p", Status: 200, Body: []byte(`{"A":"SN-004217","MACAddress":"02:5A:3C:AA:BB:CC"}`),
		Defect: e.defect}
}
func (everywhere) Defects() map[string]redfish.Fault                { return nil }
func (e everywhere) Resources() []importer.Resource                 { return []importer.Resource{e.one()} }
func (e everywhere) Resource(string) (importer.Resource, bool)      { return e.one(), true }
func (e everywhere) Failures() []importer.Resource                  { return []importer.Resource{e.one()} }
func (e everywhere) Failure(string) (importer.Resource, bool)       { return e.one(), true }
func (everywhere) Alias(string) (string, bool)                      { return "", false }
func (e everywhere) Query(string, string) (importer.Resource, bool) { return e.one(), true }
func (e everywhere) Probes() []importer.Probe {
	a := e.one()
	return []importer.Probe{{ID: "p", Answer: &a}, {ID: "unanswered"}}
}
func (e everywhere) Queries() []importer.Resource { return []importer.Resource{e.one()} }

func TestReplicaServed(t *testing.T) {
	s := served{everywhere{}, sweeper()}
	want := `{"A":"QX-778109","MACAddress":"02:5A:3C:5A:01:02"}`
	check := func(what string, r importer.Resource) {
		if string(r.Body) != want {
			t.Errorf("%s serves %s, want %s", what, r.Body, want)
		}
	}
	check("Resources", s.Resources()[0])
	check("Failures", s.Failures()[0])
	check("Queries", s.Queries()[0])
	check("Probes", *s.Probes()[0].Answer)
	if s.Probes()[1].Answer != nil {
		t.Error("an unanswered probe gained an answer")
	}
	for what, get := range map[string]func() (importer.Resource, bool){
		"Resource": func() (importer.Resource, bool) { return s.Resource("/p") },
		"Failure":  func() (importer.Resource, bool) { return s.Failure("/p") },
		"Query":    func() (importer.Resource, bool) { return s.Query("/p", "q") },
	} {
		r, ok := get()
		if !ok {
			t.Errorf("%s lost its answer", what)
		}
		check(what, r)
	}
}

// A replica serves a declared defect as captured wherever the capture holds it, a probe's answer as much as a resource,
// and no identity is read out of one.
func TestReplicaDefect(t *testing.T) {
	broken := everywhere{defect: redfish.DuplicateName}
	s := served{broken, sweeper()}
	for what, r := range map[string]importer.Resource{"Resources": s.Resources()[0], "Failures": s.Failures()[0],
		"Queries": s.Queries()[0], "Probes": *s.Probes()[0].Answer} {
		if string(r.Body) != `{"A":"SN-004217","MACAddress":"02:5A:3C:AA:BB:CC"}` {
			t.Errorf("%s serves %s, want the defect as captured", what, r.Body)
		}
	}
	if got := identities(everywhere{}).values; len(got) == 0 {
		t.Fatal("no identity is read of the body that is no defect: the case proves nothing")
	}
	if got := identities(broken).values; len(got) != 0 {
		t.Errorf("identities %v read out of defects", got)
	}
}

// Every class has a rule for replicas and the table lists no other; asking after a class with none is no silent no.
func TestReplicatedClasses(t *testing.T) {
	if len(replicatedClasses) != len(identity.Classes()) {
		t.Errorf("%d rules for %d classes", len(replicatedClasses), len(identity.Classes()))
	}
	for _, c := range identity.Classes() {
		if _, ok := replicatedClasses[c]; !ok {
			t.Errorf("class %s has no rule for replicas", c)
		}
	}
	defer func() {
		if recover() == nil {
			t.Error("a class nobody decided on was answered")
		}
	}()
	replicated("unlisted")
}

func TestDraw(t *testing.T) {
	views, err := Draw(everywhere{}, "deployment-d", 3)
	if err != nil || len(views) != 3 {
		t.Fatalf("Draw = %d views, %v; want 3", len(views), err)
	}
	for i, r := range drawnFor(t, identities(everywhere{}), "deployment-d", 3) {
		want := served{everywhere{}, r}.Resources()[0].Body
		if got := views[i].Resources()[0].Body; !bytes.Equal(got, want) || bytes.Equal(got, everywhere{}.one().Body) {
			t.Errorf("view %d serves %s, want node %d's identity, %s", i, got, i+1, want)
		}
	}
}
