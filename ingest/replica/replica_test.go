// SPDX-License-Identifier: BSD-3-Clause

package replica

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"iter"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/libhootl/files/jsondoc"
	"github.com/sineferro/roost/identity"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/start/importer"
	"github.com/sineferro/tyto/ingest/recorded"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/node/nodetest"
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
	rs, err := replicas(f, Nodes{Deployment: deployment, Drawn: true, First: 1, Count: n})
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
		want, err := identity.Pseudonyms(h.Sum(nil), values.values,
			identity.Options{WholeMAC: true, KeepDistances: true})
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
		if _, err := replicas(valuesOf(ips...), Nodes{Deployment: "dense", Drawn: true, First: 1, Count: 5}); err == nil {
			t.Error("600 addresses were drawn from the 508 the reserved networks hold")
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

// sweeper is the replica the sweep tests use: a serial, a MAC, two names, an address, a short name its member classes, and
// a serial that is a number.
func sweeper() *replica {
	f := valuesOf(identity.Original{Class: identity.Serial, Value: "SN-004217"}, identity.Original{Class: identity.MAC,
		Value: "02:5A:3C:AA:BB:CC"}, identity.Original{Class: identity.Name, Value: "bmc-07.lab"},
		identity.Original{Class: identity.IP, Value: "10.1.2.3/24"}, identity.Original{Class: identity.Name,
			Value: "pacific"}, identity.Original{Class: identity.Serial, Value: "AbCdEf-99"},
		identity.Original{Class: identity.IP, Value: "9.8.7.6"},
		identity.Original{Class: identity.Serial, Value: "400718", Number: true})
	f.members["HostName"], f.members["SerialNumber"] = true, true
	return swapped(f, []string{"QX-778109", "02:5A:3C:5A:01:02", "host-2.dom-3.invalid", "192.0.2.9/24", "host-4",
		"XyZwVu-11", "198.51.100.6", "935526"}, machine.Parts{}.Renames(nil))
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
		{`{"@odata.etag":"W/\"SN-004217\"","A@odata.type":"SN-004217"}`, // the tag its ETag header repeats
			`{"@odata.etag":"W/\"QX-778109\"","A@odata.type":"SN-004217"}`},
		{`{"Link":"/redfish/v1/SN-004217","Esc":"\/a\/SN-004217"}`, `{"Link":"/redfish/v1/SN-004217","Esc":"\/a\/SN-004217"}`},
		{`{"A":"SN-0042171 XSN-004217 SN-004217x"}`, `{"A":"SN-0042171 XSN-004217 SN-004217x"}`}, // standing apart only
		{`{"N":12,"B":true,"Z":null}`, `{"N":12,"B":true,"Z":null}`},
		// a number is swapped whole, where its member classes it, and as the string of the same digits is
		{`{"SerialNumber": 400718 ,"P":{"SerialNumber":[400718,"400718"]}}`,
			`{"SerialNumber": 935526 ,"P":{"SerialNumber":[935526,"935526"]}}`},
		{`{"Hours":400718,"SerialNumber":4007181,"Id":400718}`, `{"Hours":400718,"SerialNumber":4007181,"Id":400718}`},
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
	if _, off := decoded([]byte("not escaped"), true); off != nil {
		t.Errorf("a string with nothing escaped has offsets %v made for it, want none", off)
	}
	body := []byte(`{"A":"nothing here"}`)
	if got := r.sweep(body); &got[0] != &body[0] {
		t.Error("a body with nothing to swap was copied")
	}
}

// A header is swept as a body's string is, but for the path of a URL, which finds a resource, and for a header whose value is
// of HTTP's own vocabulary.
func TestReplicaHeaders(t *testing.T) {
	r := sweeper()
	for _, c := range []struct{ name, in, want string }{
		{"X-Unit", "SN-004217", "QX-778109"},
		{"X-Unit", "pacific", "host-4"},
		{"X-Unit", "at pacific", "at pacific"}, // short, in a member no rule classes
		{"X-Nodes", "<SN-004217>, <SN-004218>, <SN-004217>", "<QX-778109>, <SN-004218>, <QX-778109>"},
		{"ETag", `W/"SN-004217"`, `W/"QX-778109"`},
		{"ETag", `"3f2a7c1e"`, `"3f2a7c1e"`},
		{"WWW-Authenticate", `Basic realm="bmc-07.lab"`, `Basic realm="host-2.dom-3.invalid"`},
		{"Location", "/redfish/v1/Chassis/SN-004217", "/redfish/v1/Chassis/SN-004217"},
		{"Location", "https://9.8.7.6/redfish/v1/Chassis/SN-004217", "https://198.51.100.6/redfish/v1/Chassis/SN-004217"},
		{"Location", "https://bmc-07.lab:8443?next=/x", "https://host-2.dom-3.invalid:8443?next=/x"},
		{"Link", `</redfish/v1/SN-004217>; rel=up; title="SN-004217", <https://bmc-07.lab/SN-004217>; rel=self`,
			`</redfish/v1/SN-004217>; rel=up; title="QX-778109", <https://host-2.dom-3.invalid/SN-004217>; rel=self`},
		{"Refresh", "0; url=https://bmc-07.lab/ui/SN-004217", "0; url=https://host-2.dom-3.invalid/ui/SN-004217"},
		{"X-See", `at="/ui/SN-004217" /ui/SN-004217 SN-004217`, `at="/ui/SN-004217" /ui/SN-004217 QX-778109`},
		{"Content-Length", "400718", "400718"},
		{"X-Serial", "400718", "935526"},
	} {
		got := r.head([]importer.Header{{Name: c.name, Value: c.in}})
		if len(got) != 1 || got[0] != (importer.Header{Name: c.name, Value: c.want}) {
			t.Errorf("%s: %s is served as %+v, want %s", c.name, c.in, got, c.want)
		}
	}
	lent := []importer.Header{{Name: "Server", Value: "x"}, {Name: "X-Unit", Value: "SN-004217"}}
	if got := r.head(lent); got[1].Value != "QX-778109" || lent[1].Value != "SN-004217" {
		t.Errorf("served %+v and left the store %+v, want the store's headers as they were", got, lent)
	}
	if got := r.head(lent[:1]); &got[0] != &lent[0] {
		t.Error("headers with nothing to swap were copied")
	}
}

// everywhere is a store that answers every lookup with a body and a header holding a serial the sweeper swaps, a declared
// defect where defect is set.
type everywhere struct{ defect jsondoc.Fault }

func (e everywhere) one() importer.Resource {
	return importer.Resource{Path: "/p", Status: 200, Body: []byte(`{"A":"SN-004217","MACAddress":"02:5A:3C:AA:BB:CC"}`),
		Headers: []importer.Header{{Name: "Content-Type", Value: "application/json"}, {Name: "X-Unit", Value: "SN-004217"}},
		Defect:  e.defect}
}
func (everywhere) Defects() map[string]jsondoc.Fault                { return nil }
func (e everywhere) Resources() []importer.Resource                 { return []importer.Resource{e.one()} }
func (e everywhere) Lent() iter.Seq[importer.Resource]              { return slices.Values(e.Resources()) }
func (e everywhere) Resource(string) (importer.Resource, bool)      { return e.one(), true }
func (e everywhere) Failures() []importer.Resource                  { return []importer.Resource{e.one()} }
func (e everywhere) Failure(string) (importer.Resource, bool)       { return e.one(), true }
func (everywhere) Alias(string) (string, bool)                      { return "", false }
func (e everywhere) Query(string, string) (importer.Resource, bool) { return e.one(), true }
func (e everywhere) Probes() []importer.Probe {
	a := e.one()
	return []importer.Probe{{ID: "p", Tag: `"SN-004217"`, Answer: &a}, {ID: "unanswered"}}
}
func (e everywhere) Queries() []importer.Resource { return []importer.Resource{e.one()} }

func TestReplicaServed(t *testing.T) {
	s := served{everywhere{}, sweeper()}
	want := `{"A":"QX-778109","MACAddress":"02:5A:3C:5A:01:02"}`
	check := func(what string, r importer.Resource) {
		if string(r.Body) != want || r.Headers[1].Value != "QX-778109" {
			t.Errorf("%s serves %s under %+v, want %s and its serial", what, r.Body, r.Headers, want)
		}
	}
	check("Resources", s.Resources()[0])
	for r := range s.Lent() {
		check("Lent", r)
	}
	check("Failures", s.Failures()[0])
	check("Queries", s.Queries()[0])
	check("Probes", *s.Probes()[0].Answer)
	if s.Probes()[1].Answer != nil {
		t.Error("an unanswered probe gained an answer")
	}
	if got := s.Probes()[0].Tag; got != `"QX-778109"` {
		t.Errorf("the probe sent %s, want the tag as the replica gives it", got)
	}
	head := recorded.New(everywhere{}).Under(s).Source(answerer.BMC).Head()
	if len(head) != 2 || head[1].Value != "QX-778109" {
		t.Errorf("answers no capture holds are headed %+v, want the replica's own serial", head)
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
	broken := everywhere{defect: jsondoc.DuplicateName}
	s := served{broken, sweeper()}
	for what, r := range map[string]importer.Resource{"Resources": s.Resources()[0], "Failures": s.Failures()[0],
		"Queries": s.Queries()[0], "Probes": *s.Probes()[0].Answer} {
		if string(r.Body) != `{"A":"SN-004217","MACAddress":"02:5A:3C:AA:BB:CC"}` ||
			r.Headers[1].Value != "SN-004217" {
			t.Errorf("%s serves %s under %+v, want the defect as captured", what, r.Body, r.Headers)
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

// A GUID of 16 hex digits stays one, as a tool that parses it needs, and stays apart from node to node.
func TestReplicaGUID(t *testing.T) {
	const guid = "9c63c003004f1a2b"
	guids := found{values: []identity.Original{{Class: identity.Serial, Value: guid}}}
	seen := map[string]bool{guid: true}
	for i, r := range drawnFor(t, guids, "deployment-a", 8) {
		got := r.swaps[guid]
		if _, err := strconv.ParseUint(got, 16, 64); err != nil || len(got) != len(guid) || seen[got] {
			t.Errorf("node %d serves %q for the GUID %s, want another 16 hex digits of its own", i+1, got, guid)
		}
		seen[got] = true
	}
}

// Addresses that are near to each other are drawn with the rest of the capture's, and not in a row of their own.
func TestReplicaNear(t *testing.T) {
	parts := machine.PartsOf(&platform.Hardware{}, map[statekey.Key]machine.Value{
		statekey.MAC("nic1", "P1"): {Text: "02:00:5E:00:20:01"}, statekey.MAC("nic1", "P2"): {Text: "02:00:5E:00:20:05"}})
	views, err := Draw(everywhere{}, Nodes{Deployment: "near", Drawn: true, First: 1, Count: 1, Parts: parts})
	if err != nil || len(views[0].Numbers) > 0 {
		t.Errorf("the numbers %v are worked out by their keys, %v", views[0].Numbers, err)
	}
}

// The addresses of a card are as far apart on every node as in the capture, and no node has one of another's.
func TestReplicaCard(t *testing.T) {
	const body = `{"P1":{"MACAddress":"02:00:5E:FF:FF:FF"},"P2":{"MACAddress":"02:00:5e:00:00:00"},"Note":"MAC 02005E000001",` +
		`"InfiniBand":{"NodeGUID":"02005e0300fffffe","PortGUID":"0x0200:5e03:00ff:ffff"},"SerialNumber":"SN-004217"}`
	views, err := Draw(single{r: importer.Resource{Path: "/p", Status: 200, Body: []byte(body)}},
		Nodes{Deployment: "deployment-c", Drawn: true, First: 1, Count: 64})
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]int{}
	for i, v := range views {
		var got struct {
			P1, P2       struct{ MACAddress string }
			Note         string
			InfiniBand   struct{ NodeGUID, PortGUID string }
			SerialNumber string
		}
		if err := json.Unmarshal(v.Store.Resources()[0].Body, &got); err != nil {
			t.Fatal(err)
		}
		digits := identity.Digits(got.P1.MACAddress)
		first, _ := identity.CardAddressIn(digits, digits)
		at := func(n uint32) string { return first.Moved(identity.CardAddress{Maker: "02005e", Count: n}).String() }
		guid := func(mac string) string { return mac[:6] + "0300" + mac[6:] }
		if identity.Digits(got.P2.MACAddress) != at(1) || got.Note != "MAC "+strings.ToUpper(at(2)) ||
			got.InfiniBand.NodeGUID != guid(at(1<<24-1)) || identity.Digits(got.InfiniBand.PortGUID) != guid(at(0)) {
			t.Errorf("node %d serves %+v, want the addresses as far apart as in the capture", i+1, got)
		}
		for n := range uint32(4) {
			if was, twice := seen[at(n-1)]; twice {
				t.Errorf("nodes %d and %d both have %s", was, i+1, at(n-1))
			}
			seen[at(n-1)] = i + 1
		}
	}
}

// scattered are the parts of a machine with a card whose addresses a sanitizer drew each by itself, and the body that shows them.
func scattered() (machine.Parts, string) {
	state := map[statekey.Key]machine.Value{}
	for name, text := range map[string]string{"nic1.serial": "SN-004217", "nic1.mac.P1": "02:00:5E:5A:81:02",
		"nic1.mac.P2": "02:00:5E:5A:07:44", "nic1.guid": "02005e03005ac3d1", "nic1.part-number": "PN-1",
		"gpu1.part-number": "PN-1", "gpu1.serial": "SN-000001", "gpu2.serial": "SN-000001", "gpu3.serial": "40071899"} {
		state[statekey.Quantity(name)] = machine.Value{Text: text, Validity: machine.Valid}
	}
	return machine.PartsOf(&platform.Hardware{}, state), `{"P1":{"MACAddress":"02:00:5E:5A:81:02"},"P2":{"MACAddress":` +
		`"02:00:5E:5A:07:44"},"Note":"MAC 02005E5A0744","NodeGUID":"02005e03005ac3d1","PortGUID":"0x0200:5e03:005a:8102",` +
		`"Spare":"MAC 02:00:5E:5A:99:02","SerialNumber":"SN-004217","PartNumber":"PN-1",` +
		`"GPU":{"SerialNumber":"SN-000001"},"Third":{"SerialNumber":40071899}}`
}

type shownCard struct {
	P1, P2       struct{ MACAddress string }
	Note, Spare  string
	NodeGUID     string
	PortGUID     string
	SerialNumber string
	PartNumber   string
	GPU          struct{ SerialNumber string }
	Third        struct{ SerialNumber json.Number }
}

func cards(t *testing.T, d Nodes) ([]View, []shownCard) {
	t.Helper()
	parts, body := scattered()
	d.Parts = parts
	views, err := Draw(single{r: importer.Resource{Path: "/p", Status: 200, Body: []byte(body)}}, d)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]shownCard, len(views))
	for i, v := range views {
		if err := json.Unmarshal(v.Store.Resources()[0].Body, &out[i]); err != nil {
			t.Fatal(err)
		}
	}
	return views, out
}

func keyed(numbers map[string]string) map[statekey.Key]string {
	out := map[statekey.Key]string{}
	for name, text := range numbers {
		out[statekey.Quantity(name)] = text
	}
	return out
}

// Addresses that the capture has scattered are in a row on each node, at every place, and no two nodes share one.
func TestReplicaRow(t *testing.T) {
	views, shown := cards(t, Nodes{Deployment: "deployment-r", Drawn: true, First: 1, Count: 64})
	seen := map[string]int{}
	for i, c := range shown {
		digits := identity.Digits(c.P1.MACAddress)
		first, _ := identity.CardAddressIn(digits, digits)
		at := func(n uint32) string { return first.Moved(identity.CardAddress{Maker: "02005e", Count: n}).String() }
		guid := func(mac string) string { return mac[:6] + "0300" + mac[6:] }
		if identity.Digits(c.P2.MACAddress) != at(1) || c.Note != "MAC "+strings.ToUpper(at(1)) ||
			identity.Digits(c.PortGUID) != guid(at(0)) || c.NodeGUID != guid(at(2)) {
			t.Errorf("node %d shows %+v, want its addresses in a row", i+1, c)
		}
		for n := range uint32(3) {
			if was, twice := seen[at(n)]; twice {
				t.Errorf("nodes %d and %d both have %s", was, i+1, at(n))
			}
			seen[at(n)] = i + 1
		}
		if got := views[i].Numbers[statekey.MAC("nic1", "P2")]; got != c.P2.MACAddress {
			t.Errorf("node %d starts with P2 at %s and shows %s", i+1, got, c.P2.MACAddress)
		}
	}
	if _, alone := cards(t, Nodes{Deployment: "deployment-r", Drawn: true, First: 7, Count: 1}); alone[0] != shown[6] {
		t.Errorf("node 7 alone shows %+v, and in the run %+v", alone[0], shown[6])
	}
}

func TestReplicaStated(t *testing.T) {
	var captured [1]shownCard
	_, body := scattered()
	if err := json.Unmarshal([]byte(body), &captured[0]); err != nil {
		t.Fatal(err)
	}
	stated := func(d Nodes, numbers map[string]string) shownCard {
		t.Helper()
		d.First, d.Count, d.Stated = 1, 2, map[int]map[statekey.Key]string{1: keyed(numbers)}
		if !d.Drawn {
			d.Count = 1
		}
		_, shown := cards(t, d)
		return shown[0]
	}
	card := map[string]string{"nic1.serial": "Real-sn-9", "nic1.mac.P1": "3c:6d:66:00:30:01", "nic1.part-number": "PN-2",
		"gpu2.serial": "SN-7", "gpu3.serial": "REAL-3"}
	t.Run("alone it changes what is stated and what follows from it", func(t *testing.T) {
		want := captured[0]
		want.P1.MACAddress, want.P2.MACAddress, want.Note = "3C:6D:66:00:30:01", "3C:6D:66:00:30:02", "MAC 3C6D66003002"
		want.PortGUID, want.NodeGUID, want.SerialNumber = "0x3c6d:6603:0000:3001", "3c6d660300003003", "Real-sn-9"
		// A part number and a serial number of two parts name no part in a text, and a JSON number takes no letters.
		if got := stated(Nodes{}, card); got != want {
			t.Errorf("the node shows %+v, want %+v", got, want)
		}
	})
	t.Run("a serial number leads no address, and is shown in its own case", func(t *testing.T) {
		want := captured[0]
		want.SerialNumber = "sn-004217"
		if got := stated(Nodes{}, map[string]string{"nic1.serial": "sn-004217"}); got != want {
			t.Errorf("the node shows %+v, want %+v", got, want)
		}
	})
	t.Run("what follows is no address that a place without a row has", func(t *testing.T) {
		got := stated(Nodes{}, map[string]string{"nic1.mac.P1": "02:00:5e:5a:99:01"})
		if got.Spare != captured[0].Spare || got.P2.MACAddress == "02:00:5E:5A:99:02" || got.NodeGUID != "02005e03005a9903" {
			t.Errorf("the node shows %+v", got)
		}
	})
	t.Run("a serial number of digits is one where the capture writes a JSON number", func(t *testing.T) {
		if got := stated(Nodes{}, map[string]string{"gpu3.serial": "99887766"}); got.Third.SerialNumber != "99887766" {
			t.Errorf("the node shows %s", got.Third.SerialNumber)
		}
	})
	t.Run("of a deployment the rest is drawn as without it", func(t *testing.T) {
		d := Nodes{Deployment: "deployment-s", Drawn: true}
		want := stated(d, nil)
		want.P1.MACAddress = "02:00:5E:5A:81:02" // the capture's own number may be stated too
		want.P2.MACAddress, want.Note, want.PortGUID = "02:00:5E:5A:81:03", "MAC 02005E5A8103", "0x0200:5e03:005a:8102"
		want.NodeGUID, want.SerialNumber = "02005e03005a8104", "SN-004217"
		if got := stated(d, map[string]string{"nic1.mac.P1": "02:00:5e:5a:81:02", "nic1.serial": "SN-004217"}); got != want {
			t.Errorf("the node shows %+v, want %+v", got, want)
		}
	})
	t.Run("an address may move to where another of the part was", func(t *testing.T) {
		got := stated(Nodes{}, map[string]string{"nic1.mac.P1": "02:00:5e:5a:07:43"})
		if got.P2.MACAddress != "02:00:5E:5A:07:44" || got.NodeGUID != "02005e03005a0745" {
			t.Errorf("the node shows %+v", got)
		}
	})
	t.Run("no node is given an address that is stated of another", func(t *testing.T) {
		d := Nodes{Deployment: "deployment-r", Drawn: true, First: 1, Count: 2}
		_, before := cards(t, d)
		for _, second := range []string{before[0].P2.MACAddress, before[0].P1.MACAddress} {
			d.Stated = map[int]map[statekey.Key]string{2: keyed(map[string]string{"nic1.mac.P1": second})}
			_, after := cards(t, d)
			held := map[string]bool{after[0].P1.MACAddress: true, after[0].P2.MACAddress: true}
			if after[1].P1.MACAddress != second || held[after[1].P1.MACAddress] || held[after[1].P2.MACAddress] {
				t.Errorf("beside %+v node 2 has %+v", after[0], after[1])
			}
		}
		d.Stated = map[int]map[statekey.Key]string{2: keyed(map[string]string{"nic1.serial": before[0].SerialNumber})}
		if _, after := cards(t, d); after[0].SerialNumber == before[0].SerialNumber {
			t.Errorf("two nodes have the serial number %s", after[0].SerialNumber)
		}
	})
}

// What is not stated is the capture's to the byte: another part's number that begins with the one stated or holds it, and one in
// a case or a notation of its own.
func TestReplicaStays(t *testing.T) {
	const own = "2b0c7a51-6d3e-4f82-9a17-c45e08d1f36b"
	state := map[statekey.Key]machine.Value{}
	for name, text := range map[string]string{"nic1.serial": "SYN-NIC-0001", "nic2.serial": "SYN-NIC-0001-2", "gpu1.uuid": own,
		"gpu2.serial": "ACC-" + own + "-2", "nic1.mac.P1": "02:00:5E:00:20:01"} {
		state[statekey.Quantity(name)] = machine.Value{Text: text, Validity: machine.Valid}
	}
	served := func(t *testing.T, body string, numbers map[string]string) string {
		t.Helper()
		views, err := Draw(single{r: importer.Resource{Path: "/p", Status: 200, Body: []byte(body)}}, Nodes{First: 1, Count: 1,
			Parts: machine.PartsOf(&platform.Hardware{}, state), Stated: map[int]map[statekey.Key]string{1: keyed(numbers)}})
		if err != nil {
			t.Fatal(err)
		}
		return string(views[0].Store.Resources()[0].Body)
	}
	const others = `{"Second":{"SerialNumber":"SYN-NIC-0001-2"},"Chassis":{"SerialNumber":"SYN-NIC-0001-B"},` +
		`"Holds":{"SerialNumber":"ACC-` + own + `-2"},"Text":"syn-nic-0001-b, SYN-NIC-0001-2 and SYN-NIC-00012"`
	stated := map[string]string{"nic1.serial": "Real-7", "gpu1.uuid": "3b0c7a51-6d3e-4f82-9a17-c45e08d1f36b"}
	for _, c := range []struct {
		name, in, want string
		stated         map[string]string
	}{
		{"others that begin with a number stated", others + `,"SerialNumber":"SYN-NIC-0001","UUID":"` + own + `"}`,
			others + `,"SerialNumber":"Real-7","UUID":"3b0c7a51-6d3e-4f82-9a17-c45e08d1f36b"}`, stated},
		{"a longer word that is no number of the capture's has the number in it swapped",
			`{"SerialNumber":"SYN-NIC-0001","Text":"board SYN-NIC-0001-C, not SYN-NIC-0001C"}`,
			`{"SerialNumber":"Real-7","Text":"board Real-7-C, not SYN-NIC-0001C"}`, stated},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := served(t, c.in, c.stated); got != c.want {
				t.Errorf("the node serves %s, want %s", got, c.want)
			}
		})
	}
	t.Run("the numbers of the capture itself change no byte", func(t *testing.T) {
		const body = `{"SerialNumber":"syn-nic-0001","A":"Syn-Nic-0001 \u0053YN-NIC-0001","MACAddress":"02:00:5e:00:20:01",` +
			`"B":"mac 02005E002001 02-00-5e-00-20-01","UUID":"2B0C7A51-6d3e-4f82-9a17-c45e08d1f36b"}`
		same := map[string]string{"nic1.serial": "SYN-NIC-0001", "gpu1.uuid": own, "nic1.mac.P1": "02:00:5E:00:20:01"}
		if got := served(t, body, same); got != body {
			t.Errorf("the node serves %s, want %s", got, body)
		}
	})
}

// single is a store of one answer.
type single struct {
	everywhere
	r importer.Resource
}

func (s single) Resources() []importer.Resource { return []importer.Resource{s.r} }
func (single) Failures() []importer.Resource    { return nil }
func (single) Queries() []importer.Resource     { return nil }
func (single) Probes() []importer.Probe         { return nil }

// A serial that is a number is drawn as a number of as many digits, each node's its own, and as a string of its digits is.
// The host of a header's URL and a MAC in one are drawn too, where no body holds them.
func TestReplicaOwnNumbersAndHeaders(t *testing.T) {
	s := single{r: importer.Resource{Path: "/p", Status: 200,
		Body: []byte(`{"SerialNumber":700300400500,"Label":"700300400500",` +
			`"Unclassed":700300400500}`),
		Headers: []importer.Header{{Name: "Location", Value: "https://10.20.30.40/p"},
			{Name: "X-Port", Value: "02:5A:3C:AA:BB:CC"}}}}
	views, err := Draw(s, Nodes{Deployment: "deployment-n", Drawn: true, First: 1, Count: 300})
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{"700300400500": true, "https://10.20.30.40/p": true, "02:5A:3C:AA:BB:CC": true}
	for i, v := range views {
		r := v.Store.Resources()[0]
		var got struct {
			SerialNumber, Unclassed json.Number
			Label                   string
		}
		if err := json.Unmarshal(r.Body, &got); err != nil {
			t.Fatalf("node %d serves %s: %v", i+1, r.Body, err)
		}
		if len(got.SerialNumber) != 12 || got.SerialNumber.String() != got.Label || got.Unclassed != got.SerialNumber {
			t.Errorf("node %d serves %s, want one number of 12 digits throughout", i+1, r.Body)
		}
		for _, value := range []string{got.Label, r.Headers[0].Value, r.Headers[1].Value} {
			if seen[value] {
				t.Errorf("node %d serves %s, which is the capture's or an earlier node's", i+1, value)
			}
			seen[value] = true
		}
	}
}

// The places of a number are where it is in another notation or among other text too, but not where no replica rewrites it, where
// JSON writes it as a number, or where it is a part of a longer word. A text that may be two numbers is both.
func TestPlaces(t *testing.T) {
	const uuid = "6f1c9d2e-3a4b-4c5d-8e7f-0a1b2c3d4e5f"
	s := stored(t, answers{"/redfish/v1": captured200(`{"@odata.id":"/redfish/v1","@odata.etag":"SN-004217","Id":"SN-004217",` +
		`"UUID":"` + uuid + `","SerialNumber":"SN-004217","A":["SN-004217"," SN-004217 ","xSN-004217"],"B":"SN-0042170",` +
		`"MACAddress":"02:5A:3C:AA:BB:CC","C":"025a3caabbcc","D":"if-02-5a-3c-aa-bb-cc","E":"02:5A:3C:AA:BB:CD",` +
		`"F":"urn:uuid:` + strings.ToUpper(uuid) + `","G":{"SerialNumber":"N/A"},"H":{"SerialNumber":400718},` +
		`"I":{"SerialNumber":"025A3CAABBCC"}}`)})
	var got []string
	for _, p := range Places(s) {
		got = append(got, p.Pointer+"="+p.Number)
	}
	bare := strings.ReplaceAll(uuid, "-", "")
	want := []string{"/UUID=" + bare, "/SerialNumber=SN-004217", "/A/0=SN-004217", "/A/1=SN-004217", "/MACAddress=025a3caabbcc",
		"/C=025a3caabbcc", "/D=025a3caabbcc", "/E=025a3caabbcd", "/F=" + bare,
		"/I/SerialNumber=025A3CAABBCC", "/I/SerialNumber=025a3caabbcc"}
	if !slices.Equal(got, want) {
		t.Errorf("the places are %q, want %q", got, want)
	}
}

func TestDraw(t *testing.T) {
	views, err := Draw(everywhere{}, Nodes{Deployment: "deployment-d", Drawn: true, First: 1, Count: 3})
	if err != nil || len(views) != 3 {
		t.Fatalf("Draw = %d views, %v; want 3", len(views), err)
	}
	for i, r := range drawnFor(t, identities(everywhere{}), "deployment-d", 3) {
		want := served{everywhere{}, r}.Resources()[0].Body
		if got := views[i].Store.Resources()[0].Body; !bytes.Equal(got, want) || bytes.Equal(got, everywhere{}.one().Body) {
			t.Errorf("view %d serves %s, want node %d's identity, %s", i, got, i+1, want)
		}
	}
}
