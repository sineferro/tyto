// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bytes"
	"cmp"
	"encoding/json"
	"maps"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/libhootl/hwid"
	"github.com/sineferro/roost/identity"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/start/importer"
	"github.com/sineferro/roost/testing/fixtures"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/node"
)

// The MAC the planted unit places in a system's attributes and its boot order, in the colon and bare forms they write it in.
// plantedMembers are the members the planted unit adds at the system, the manager and the relayed system: identity
// values whole, a MAC in each form, an address with a prefix length, an image URL and free text holding a serial in lower
// case and an address.
func plantedMembers(sys, mgr, board string) map[string]string {
	return map[string]string{
		sys: `"SerialNumber":"` + plantedSystemSerial + `","UUID":"` + plantedUUID + `","SKU":"` + plantedSKU + `",` +
			`"AssetNote":"spare of ` + strings.ToLower(plantedSystemSerial) + ` at ` + plantedNTP + `\n",` +
			`"NicNote":"MAC ` + plantedColon + `","BootOrder":["LAN-A ` + plantedBare + `"]`,
		mgr: `"HostName":"` + plantedHost + `","FQDN":"` + plantedFQDN + `","NTPServers":["` + plantedNTP + `","` +
			plantedNTPNet + `"],"Image":"http://` + plantedMediaHost + `:8080/boot.iso"`,
		board: `"SerialNumber":"` + plantedBoardSerial + `"`,
	}
}

// metadataAt is where a unit's $metadata, its one body that is not JSON, is served; the planted unit identity values
// stand in it, spelt as a comment would hold them.
const rootAt, metadataAt = "/redfish/v1", "/redfish/v1/$metadata"

const plantedMetadata = "<!-- " + plantedSystemSerial + " 10.20.30.41 -->"

// withMembers is body with the members, written as the inside of a JSON object, set over any it holds of the same names.
func withMembers(t *testing.T, body []byte, members string) []byte {
	t.Helper()
	var into, add map[string]json.RawMessage
	testkit.Must(t, json.Unmarshal(body, &into))
	testkit.Must(t, json.Unmarshal([]byte("{"+members+"}"), &add))
	maps.Copy(into, add)
	out, err := json.Marshal(into)
	testkit.Must(t, err)
	return out
}

// plantedDump is the records of m's capture with the planted members added at its system, manager and relayed system
// and a $metadata body beside them.
func plantedDump(t *testing.T, m *machines.M) string {
	t.Helper()
	return redumped(t, m.Crawl(t, fixtures.CrawlDir), func(recs []answerer.Record) []answerer.Record {
		for path, members := range plantedMembers(m.System(), m.Manager(), m.Relayed(0)) {
			i := recordAt(t, recs, path)
			recs[i].Body = withMembers(t, recs[i].Body, members)
		}
		size := strconv.Itoa(len(plantedMetadata))
		return append(recs, answerer.Record{Path: metadataAt, Status: 200, Body: []byte(plantedMetadata),
			Headers: []answerer.Header{{Name: "Content-Type", Value: "application/xml"}, {Name: "Content-Length", Value: size}}})
	})
}

// plantedStore is plantedDump imported as the family m is of.
func plantedStore(t *testing.T, m *machines.M) *importer.Store {
	t.Helper()
	return importedAs(t, plantedDump(t, m), m.Machine.Family, m.Families(t))
}

// member is the name of the member a pointer ends in, past any array index.
func member(pointer string) string {
	parts := strings.Split(pointer, "/")
	for i := len(parts) - 1; i >= 0; i-- {
		if _, err := strconv.Atoi(parts[i]); err != nil {
			return parts[i]
		}
	}
	return ""
}

// servedBodies crawls the node at addr and returns the body of each resource of s it read, by its kept path; the
// session collection is live, so is not among them.
func servedBodies(t *testing.T, addr string, a controller.Account, s *importer.Store) map[string][]byte {
	t.Helper()
	d, reqs := crawlAt(t, addr, a)
	out := map[string][]byte{}
	for _, q := range reqs {
		u, err := url.Parse(q.URL)
		if err != nil || q.Status != 200 || q.Body == nil {
			continue
		}
		path := u.Path
		if k, ok := s.Alias(path); ok {
			path = k
		}
		// The capture tool reads the root in its slash form, which a crawl's store keys unslashed.
		if path == rootAt+"/" {
			path = rootAt
		}
		if _, ok := s.Resource(path); !ok || strings.TrimSuffix(path, "/") == sessionsAt {
			continue
		}
		if out[path], err = d.Body(q); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

var colonMAC = regexp.MustCompile(`\b[0-9A-Fa-f]{2}(:[0-9A-Fa-f]{2}){5}\b`)

// identityMembers are the members of the planted unit that hold an identity value whole.
var identityMembers = []string{"SerialNumber", "UUID", "SKU", "HostName", "FQDN", "NTPServers"}

func TestReplicaIdentity(t *testing.T) {
	t.Parallel()
	t.Run("T-REPLAY-202", func(t *testing.T) {
		machines.Each(t, []string{"relay"}, replicaIdentity)
	})
	t.Run("a lone node with no deployment id serves the capture's identity as captured", func(t *testing.T) {
		machines.Each(t, []string{"relay"}, func(t *testing.T, m *machines.M) {
			s := plantedStore(t, m)
			rfAddrs, _, _ := launchedNodes(t, rig{Capture: s, Profiles: m.Families(t),
				Accounts: []controller.Account{replayAccount}}, node.Replicas{Count: 1})
			got := servedBodies(t, rfAddrs[0], replayAccount, s)
			if want := len(s.Resources()) - 1; len(got) < want {
				t.Fatalf("the crawl read %d of the capture's %d resources", len(got), want)
			}
			for path, body := range got {
				if was, _ := s.Resource(path); !bytes.Equal(body, was.Body) {
					t.Errorf("%s served %q, want the captured bytes", path, body)
				}
			}
		})
	})
	t.Run("a lone node of a named deployment serves its own identity", func(t *testing.T) {
		machines.Each(t, []string{"relay"}, func(t *testing.T, m *machines.M) {
			s := plantedStore(t, m)
			rfAddrs, _, _ := launchedNodes(t, rig{Capture: s, Profiles: m.Families(t),
				Accounts: []controller.Account{replayAccount}},
				node.Replicas{Count: 1, Deployment: "solo", Deployed: true})
			was, _ := s.Resource(m.System())
			got := servedBodies(t, rfAddrs[0], replayAccount, s)[m.System()]
			if before, after := leaves(t, was.Body), leaves(t, got); after["/SerialNumber"] == before["/SerialNumber"] ||
				after["/Name"] != before["/Name"] || before["/SerialNumber"] != plantedSystemSerial {
				t.Errorf("%s serves serial %q and name %q, want its own serial and the captured name %q", m.System(),
					after["/SerialNumber"], after["/Name"], before["/Name"])
			}
		})
	})
}

// replicaIdentity checks m: two replicas crawled, each identity value swapped for the replica's own
// everywhere it stands, and nothing else changed.
func replicaIdentity(t *testing.T, m *machines.M) {
	s := plantedStore(t, m)
	declared := m.DeclaredMember(t, m.Behind("Processor", 0), "SerialNumber")
	table := m.Families(t)
	rfAddrs, _, _ := launchedNodes(t, rig{Capture: s, Profiles: table, Accounts: []controller.Account{replayAccount}},
		node.Replicas{Count: 2, Deployment: "deployment-202", Deployed: true})
	wantRead := len(s.Resources()) - 1 // all but the live session collection
	var ownMACs []string               // the machine file's own MACs, which every replica must swap wherever they stand
	for _, id := range m.Machine.Identity {
		if id.Class == identity.MAC {
			ownMACs = append(ownMACs, id.Value)
		}
	}
	if len(ownMACs) == 0 {
		t.Fatalf("machine %s names no MAC among its identity values", m.Name)
	}
	var swaps [2]map[string]string
	var macsOf [2]string
	for k, addr := range rfAddrs {
		got := servedBodies(t, addr, replayAccount, s)
		if len(got) < wantRead || got[metadataAt] == nil {
			t.Fatalf("replica %d: the crawl read %d of the capture's %d resources, $metadata %v", k+1, len(got), wantRead,
				got[metadataAt] != nil)
		}
		// What each identity value became, from the members that hold one whole; the MAC from where a string
		// holds it in colon form.
		swaps[k] = map[string]string{}
		learn := func(v, w string) {
			if prev, ok := swaps[k][v]; ok && prev != w {
				t.Errorf("replica %d: %s is %s in one place and %s in another", k+1, v, w, prev)
			}
			swaps[k][v] = w
		}
		for path, body := range got {
			was, _ := s.Resource(path)
			before, after := leaves(t, was.Body), leaves(t, body)
			for p, v := range before {
				w := after[p]
				if member(p) == "Image" {
					was, err1 := url.Parse(v)
					now, err2 := url.Parse(w)
					if err1 != nil || err2 != nil {
						t.Fatalf("replica %d: %s is no URL as served", k+1, p)
					}
					learn(was.Hostname(), now.Hostname())
				}
				if at := colonMAC.FindStringIndex(v); at != nil && len(w) >= at[1] && v != w {
					// A machine's own MAC is wherever its text holds it, in colon form and bare, in either case.
					for _, form := range []func(string) string{strings.ToUpper, strings.ToLower} {
						was, now := v[at[0]:at[1]], w[at[0]:at[1]]
						learn(form(was), form(now))
						learn(form(strings.ReplaceAll(was, ":", "")), form(strings.ReplaceAll(now, ":", "")))
					}
				}
				if slices.Contains(identityMembers, member(p)) {
					learn(v, w)
					if bare, _, ok := strings.Cut(v, "/"); ok {
						wbare, _, _ := strings.Cut(w, "/")
						learn(bare, wbare)
					}
				}
				if i := strings.Index(v, plantedColon); i >= 0 && len(w) >= i+len(plantedColon) {
					macsOf[k] = cmp.Or(macsOf[k], w[i:i+len(plantedColon)])
				}
			}
		}
		for _, id := range ownMACs {
			if w := swaps[k][id]; w == "" || w == id {
				t.Errorf("replica %d serves %q for the machine's own MAC, want another", k+1, w)
			}
		}
		mac := macsOf[k]
		if mac == "" || mac == plantedColon || len(hwid.Hex(mac)) != 12 || strings.Count(mac, ":") != 5 {
			t.Fatalf("replica %d serves %q where the planted MAC was, want another MAC in colon form", k+1, mac)
		}
		swaps[k][plantedColon], swaps[k][plantedBare] = mac, strings.ReplaceAll(mac, ":", "")
		// Every string is the captured one with each identity value in it replaced by the replica's own, in
		// its notation and case, the longest first: so each value is the same everywhere, and nothing else
		// changed. $metadata is one text.
		var pairs []string
		for _, from := range slices.SortedFunc(maps.Keys(swaps[k]), func(a, b string) int { return len(b) - len(a) }) {
			pairs = append(pairs, from, swaps[k][from])
			if low := strings.ToLower(from); low != from {
				pairs = append(pairs, low, strings.ToLower(swaps[k][from]))
			}
		}
		r := strings.NewReplacer(pairs...)
		macAt := map[string]int{}
		for path, body := range got {
			was, _ := s.Resource(path)
			before, after := leaves(t, was.Body), leaves(t, body)
			if before == nil {
				if want := r.Replace(string(was.Body)); string(body) != want || want == string(was.Body) {
					t.Errorf("replica %d: %s = %q, want %q, its identity values its own", k+1, path, body, want)
				}
				continue
			}
			if len(before) != len(after) {
				t.Errorf("replica %d: %s has %d strings, the capture %d", k+1, path, len(after), len(before))
			}
			for p, v := range before {
				if want := r.Replace(v); after[p] != want {
					t.Errorf("replica %d: %s%s = %q, want %q (captured %q)", k+1, path, p, after[p], want, v)
				}
				for _, form := range []string{plantedColon, plantedBare} {
					if strings.Contains(v, form) {
						macAt[form+" "+path[strings.LastIndex(path, "/")+1:]]++
					}
				}
			}
		}
		for _, where := range []string{plantedColon + " " + path.Base(m.System()), plantedBare + " " + path.Base(m.System())} {
			if macAt[where] == 0 {
				t.Errorf("replica %d: no MAC was planted as %s, so its rewriting there went untested: %v", k+1, where,
					macAt)
			}
		}
		if swaps[k][declared] == "" || swaps[k][declared] == declared {
			t.Errorf("replica %d serves %q where the machine file declares the accelerator serial", k+1, swaps[k][declared])
		}
		if note := leaves(t, got[m.System()])["/AssetNote"]; !strings.Contains(note,
			strings.ToLower(swaps[k][plantedSystemSerial])) || !strings.Contains(note, swaps[k][plantedNTP]) {
			t.Errorf("replica %d: the free text %q, want the serial's lower-case spelling and the address swapped",
				k+1, note)
		}
	}
	classes := map[string]int{}
	for v, w := range swaps[0] {
		if w == v || swaps[1][v] == w {
			t.Errorf("%s: replica 1 serves %s, replica 2 %s; want each its own, neither the captured", v, w,
				swaps[1][v])
		}
		switch {
		case strings.HasPrefix(v, "RELAY-"), v == declared:
			classes["serial"]++
		case v == plantedUUID:
			classes["uuid"]++
		case strings.HasPrefix(v, plantedHost):
			classes["name"]++
		case strings.HasPrefix(v, "10.20.30."), v == plantedMediaHost:
			classes["ip"]++
		case v == plantedColon || v == plantedBare:
			classes["mac"]++
		}
	}
	if classes["serial"] != 4 || classes["uuid"] != 1 || classes["name"] != 2 || classes["mac"] != 2 || classes["ip"] != 4 {
		t.Errorf("the replicas rewrote %v, want the four serials (the accelerator's from the machine file), the UUID, both "+
			"names, four address spellings and the MAC's two forms", classes)
	}

}

const plantedBoardSerial = "RELAY-SYS-0002"

const plantedSKU = "RELAY-SKU-0001"

const plantedHost = "relay-bmc-1"

const plantedFQDN = "relay-bmc-1.lab.invalid"

const plantedNTP = "10.20.30.40"

const plantedNTPNet = "10.20.30.41/24"

const plantedMediaHost = "9.8.7.6"
