// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/tyto/admission"
	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/ingest/answerer"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/operator"
	"github.com/sineferro/tyto/platform/profile"
	"github.com/sineferro/tyto/testing/fixtures"
	"github.com/sineferro/tyto/testing/machines"
	"github.com/sineferro/tyto/testing/testkit"
)

// A defect at a path the relayed controller answers is that controller's row of run validity.
func TestCapturedDefectRelayed(t *testing.T) {
	t.Parallel()
	const at = "/redfish/v1/Systems/Board_0/Processors/Accel_6/Oem/Dup"
	const anchor = "  - when: [\"!early\"]\n    path: /redfish/v1/Systems/Board_0/Processors/Accel_6\n"
	dir := machines.Crafted(t, machines.Replace("machines/relay.yaml", anchor, "  - path: "+at+
		"\n    style: relay\n    allow: GET\n    contentType: application/json\n    text: '"+dupText+"'\n"+anchor),
		machines.Replace(relaySet, "captures: [{machine: relay,", "captures: [{machine: relay, defects: ["+
			defect(at, "duplicate-name")+"],"))
	res, err := resolved(t, dir, "relay")
	if err != nil {
		t.Fatalf("Resolve = %v", err)
	}
	if got := rowsOf(servedOf(t, res, 1)[0]); !slices.Equal(got, []string{"satellite: " + at + " duplicate-name from capture"}) {
		t.Errorf("run validity lists %q, want the relayed controller's row", got)
	}
}

func TestRelayETag(t *testing.T) {
	t.Parallel()
	t.Run("T-REPLAY-043", func(t *testing.T) {
		machines.Each(t, []string{"relay"}, func(t *testing.T, m *machines.M) {
			p := m.Behind("Processor", 0)
			name := m.DeclaredMember(t, p, "Name")
			dump := rewritten(t, m.Crawl(t, fixtures.CrawlDir), map[string]func([]byte) []byte{
				p: func(b []byte) []byte {
					return bytes.Replace(b, []byte(`"Name":`+strconv.Quote(name)), []byte(`"Name":"`+name+`, changed"`), 1)
				},
			})
			table := m.Families(t)
			r := replaying(t, importedAs(t, dump, m.Machine.Family, table), table)
			want, _ := r.store.Resource(p)
			got := r.fetch(t, "GET", p)
			asCaptured(t, "GET "+p, got, want)
			etag, n := value(got.Headers, "ETag")
			if !bytes.Contains(got.Body, []byte(name+", changed")) || n != 1 {
				t.Fatalf("GET %s = %q with %d ETags, want the changed body and its one recorded ETag", p, got.Body, n)
			}
			style := m.Machine.Styles[relayName(t, m)].ETag
			if style == nil || style.Digits == 0 || style.Digits > 2*sha256.Size {
				t.Fatalf("the relayed controller's style %+v gives no ETag hashed from its bodies", style)
			}
			salt := ""
			if style.WithPath {
				salt = p + "\x00"
			}
			tagOf := func(salt string, body []byte) string {
				sum := sha256.Sum256(append([]byte(salt), body...))
				digits := hex.EncodeToString(sum[:])[:style.Digits]
				if style.Upper {
					return strings.ToUpper(digits)
				}
				return digits
			}
			captured := bytes.Replace(got.Body, []byte(name+", changed"), []byte(name), 1)
			tag := strings.Trim(etag, `"`)
			if tag != tagOf(salt, captured) {
				t.Errorf("GET %s: ETag %s, want the recorded hash of the captured body, salted %q", p, etag, salt)
			}
			if tag == tagOf(salt, got.Body) {
				t.Errorf("GET %s: ETag %s matches the served body, want the recorded one that does not", p, etag)
			}
		})
	})
}

func TestRelayDate(t *testing.T) {
	t.Parallel()
	t.Run("T-REPLAY-044", func(t *testing.T) {
		machines.Each(t, []string{"relay"}, func(t *testing.T, m *machines.M) {
			r := replayMachine(t, m, fixtures.CrawlDir)
			skew := m.Skew(t, relayName(t, m), string(m.RelayAnswerer(t)))
			if skew <= 0 {
				t.Fatalf("the machine skews %v, want the relayed controller behind", skew)
			}
			// A family's skew that no capture gave is listed as provisional in the run's validity; one a capture gave is not.
			given := family(t, m).Relays[string(m.RelayAnswerer(t))].Skew
			listed := slices.ContainsFunc(r.n.Validity().Source, func(s operator.Sourced) bool {
				return s.Name == "relay date skew" && s.From == string(given.From)
			})
			if want := given.From != profile.Capture; listed != want {
				t.Errorf("the validity lists the relay date skew from %s: %v, want %v", given.From, listed, want)
			}
			nat, rel := date(t, r.fetch(t, "GET", m.System())), date(t, r.fetch(t, "GET", m.Relayed(0)))
			if !nat.Equal(epoch) || !rel.Equal(epoch.Add(-skew)) {
				t.Errorf("at %v: native Date %v, relayed %v; want the instant and %v before it", epoch, nat, rel, skew)
			}
			// A path the relayed controller lacks is answered with its head and its Date.
			pr := replayMachine(t, m, fixtures.CaptureDirPasses)
			under := m.Relayed(0) + "/TytoAbsent"
			got := pr.fetch(t, "GET", under)
			if got.Status != 404 {
				t.Errorf("GET %s = %d, want 404", under, got.Status)
			}
			own := ownHeaders(m, relayName(t, m), m.Resource(t, m.System()).Style)
			if len(own) == 0 {
				t.Fatalf("the relayed controller writes no fixed header the BMC does not, so no head tells them apart")
			}
			for _, name := range own {
				if _, n := value(got.Headers, name); n != len(m.Header(relayName(t, m), name)) {
					t.Errorf("GET %s has %d %s, want the relayed controller's head", under, n, name)
				}
			}
			if d := date(t, got); !d.Equal(epoch.Add(-skew)) {
				t.Errorf("GET %s: Date %v, want the relay's, %v behind %v", under, d, skew, epoch)
			}
		})
	})
}

// An answer to HEAD for a relayed path carries no body and states the length of the body it has, while the relay is open
// and while it is shut, and the connection serves the next request.
func TestRelayHead(t *testing.T) {
	t.Parallel()
	machines.Each(t, []string{"relay"}, func(t *testing.T, m *machines.M) {
		r := surfaced(t, m)
		path := m.Relayed(0)
		length := func(t *testing.T, resp *wire.Response) string {
			t.Helper()
			v, n := value(resp.Headers, "Content-Length")
			if n != 1 {
				t.Fatalf("%d Content-Length headers, want 1", n)
			}
			return v
		}
		t.Run("open", func(t *testing.T) {
			head, got := r.fetch(t, "HEAD", path), r.fetch(t, "GET", path)
			if head.Status != 405 || len(head.Body) != 0 || length(t, head) != "0" || got.Status != 200 || len(got.Body) == 0 {
				t.Errorf("HEAD %s = %d with %d bytes, length %s; GET = %d with %d bytes; want 405 and no body, then the resource",
					path, head.Status, len(head.Body), length(t, head), got.Status, len(got.Body))
			}
		})
		t.Run("shut", func(t *testing.T) {
			pressed(t, r)
			head, got := r.fetch(t, "HEAD", path), r.fetch(t, "GET", path)
			if head.Status != 503 || got.Status != 503 || len(got.Body) == 0 || len(head.Body) != 0 ||
				length(t, head) != strconv.Itoa(len(got.Body)) {
				t.Errorf("HEAD %s = %d, %d bytes, length %s; GET = %d, %d bytes; want 503 both, HEAD stating the GET length",
					path, head.Status, len(head.Body), length(t, head), got.Status, len(got.Body))
			}
		})
	})
}

// ownHeaders are the names of the headers the style writes with a fixed value that the other style never writes.
func ownHeaders(m *machines.M, style, other string) []string {
	var out []string
	for _, h := range m.Machine.Styles[style].Headers {
		if len(h) > 1 && !strings.Contains(h[1], "${") && len(m.Header(other, h[0])) == 0 && !slices.Contains(out, h[0]) {
			out = append(out, h[0])
		}
	}
	return out
}

// relayedCfg serves the relay machine's capture on table.
func relayedCfg(t *testing.T, table profile.Table) rig {
	t.Helper()
	m := machines.Named(t, "relay")
	s, err := importedMachine(t, m, fixtures.CrawlDir, nil, m.Families(t))
	if err != nil {
		t.Fatal(err)
	}
	return rig{RedfishAddr: testkit.Loopback(), AdminAddr: testkit.Loopback(), AdminToken: adminSecret, Capture: s,
		Profiles: table, Accounts: nil}
}

// A node serves only the relays it composes: a profile that relays a controller it does not serve, or a relayed
// capture whose profile gives no relay for the controller it relays, is refused in fixed words.
func TestRelaysServed(t *testing.T) {
	t.Parallel()
	m := machines.Named(t, "relay")
	relayKey, table := m.RelayID(t), m.Families(t)
	for what, relays := range map[string]func(map[string]profile.Relay) map[string]profile.Relay{
		"a relay of a controller the node does not serve": func(r map[string]profile.Relay) map[string]profile.Relay {
			r["fpga"] = r[relayKey]
			return r
		},
		"no relay for the controller the capture relays": func(r map[string]profile.Relay) map[string]profile.Relay {
			delete(r, relayKey)
			return r
		},
	} {
		cfg := relayedCfg(t, relaying(table, relays))
		n, err := cfg.New(t, clock.NewDriven(epoch))
		if refusalKind(err) != admission.KindRelays || n != nil || strings.Contains(err.Error(), "fpga") {
			t.Errorf("%s: New = %v, %v; want refused in fixed words", what, n, err)
		}
	}
	cfg := relayedCfg(t, relaying(table, func(r map[string]profile.Relay) map[string]profile.Relay { return r }))
	n, err := cfg.New(t, clock.NewDriven(epoch))
	if err != nil {
		t.Fatalf("the family's relays: New = %v", err)
	}
	n.Close()
}

// A relayed controller with no stored settings lists no row for them: the scenarios have the one with them list its row.
func TestRelayedSourced(t *testing.T) {
	t.Parallel()
	m := machines.Named(t, "relay")
	plain := relayedCfg(t, m.Families(t))
	plain.Platform, plain.Bundle, plain.Seed = m.Machine.Platform, m.Bundles(t)[0], []byte("relayed")
	plain.roost = m.EditedRoost(t, func(tree string) {
		unswitched(t, filepath.Join(tree, "controllers", m.RelayID(t), "L1.yaml"))
	})
	if _, ok := listedRows(t, servingOn(t, plain, clock.NewDriven(epoch)))["SATELLITE settings stored"]; ok {
		t.Error("a relayed controller with no stored settings lists a row for them")
	}
}

// TestRelayNotReadyReported pins that the relay's not-ready form is listed as a value no capture supplied only where the
// platform relays: the relaying platforms' rows are the scenarios' to check.
func TestRelayNotReadyReported(t *testing.T) {
	t.Parallel()
	machines.Each(t, []string{machines.Platform}, func(t *testing.T, m *machines.M) {
		if len(m.RelayIDs(t)) > 0 {
			t.Skip("a relaying platform")
		}
		var rows []string
		for _, s := range firstModelled(t, m).n.Validity().Source {
			if s.Name == "relay not-ready form" {
				rows = append(rows, s.From)
			}
		}
		if len(rows) != 0 {
			t.Errorf("a platform with no relay lists the not-ready form %q, want none", rows)
		}
	})
}

// Every row of run validity names the controller it describes: a relayed controller's own rows its id, and the rows
// of the node, which no controller owns, the exposing controller's; no two rows are one.
func TestSourceNamesItsController(t *testing.T) {
	t.Parallel()
	relaying := 0
	machines.Each(t, []string{machines.Platform}, func(t *testing.T, m *machines.M) {
		ids := m.RelayIDs(t)
		if len(ids) == 0 {
			t.Skip("no relayed controller")
		}
		relaying++
		for name, r := range map[string]*replay{
			"modelled": firstModelled(t, m),
			"replayed": replayMachine(t, m, fixtures.CrawlDir),
		} {
			var relayed, other int
			var skewed []string
			seen := map[[3]string]bool{}
			for _, s := range r.n.Validity().Source {
				key := [3]string{s.Name, fmt.Sprint(s.Value), s.Controller}
				if seen[key] {
					t.Errorf("%s: two rows are %v", name, key)
				}
				seen[key] = true
				if s.Name == "relay date skew" {
					skewed = append(skewed, s.Controller)
				}
				named := slices.IndexFunc(ids, func(id string) bool { return strings.HasPrefix(s.Name, strings.ToUpper(id)+" ") })
				if strings.HasPrefix(s.Name, "relay") || named >= 0 {
					relayed++
					if named >= 0 && s.Controller != ids[named] || !slices.Contains(ids, s.Controller) {
						t.Errorf("%s: the relay's row %q names controller %q, want the relay's", name, s.Name, s.Controller)
					}
					continue
				}
				other++
				if s.Controller != string(answerer.BMC) {
					t.Errorf("%s: row %q names controller %q, want %q", name, s.Name, s.Controller, answerer.BMC)
				}
			}
			slices.Sort(skewed)
			if relayed == 0 || other == 0 || !slices.Equal(skewed, ids) {
				t.Errorf("%s: %d relayed rows, %d of the node's and skews of %v, want both kinds and one skew for each of %v",
					name, relayed, other, skewed, ids)
			}
		}
	})
	if relaying == 0 {
		t.Error("no machine has a relayed controller")
	}
}

// A node takes its relayed controller's id from the family that relays it: its answers, its operator calls, its
// snapshot and its status all name that id, and no other.
func TestRelayedControllerID(t *testing.T) {
	t.Parallel()
	for _, id := range relayIDs {
		m := relayedAt(t, id)
		t.Run(id+" serves the relay's capture", func(t *testing.T) {
			r := firstModelled(t, m)
			got := r.fetch(t, "GET", m.Relayed(0))
			if got.Status != 200 {
				t.Fatalf("GET %s = %d %.200s", m.Relayed(0), got.Status, got.Body)
			}
			answeredBy(t, marksOf(m.Families(t), r.store), "GET "+m.Relayed(0), got, answerer.ID(id))
			if got := r.fetch(t, "GET", m.System()); got.Status != 200 {
				t.Errorf("GET %s = %d, want the BMC's own answer", m.System(), got.Status)
			}
		})
		t.Run(id+" is reset by the operator, and another id is no controller of the node", func(t *testing.T) {
			r := firstModelled(t, m)
			body := func(id string) string { return `{"controller":"` + id + `"}` }
			if code, msg := adminSend(t, r.n, "POST", "/admin/v1/controller/reset", body(id)); code != 204 {
				t.Errorf("reset of %s = %d %s, want 204", id, code, msg)
			}
			if code, _ := adminSend(t, r.n, "POST", "/admin/v1/controller/reset", body("satellite")); code != 400 {
				t.Errorf("reset of satellite = %d, want 400 as for any controller the node does not hold", code)
			}
			for _, c := range []string{"lockdown", "unlock"} {
				if code, _ := adminSend(t, r.n, "POST", "/admin/v1/controller/"+c, body(id)); code != 400 {
					t.Errorf("%s of %s = %d, want 400: only the BMC judges writes", c, id, code)
				}
			}
		})
		t.Run(id+" is a key of the snapshot, which a node of the same family restores", func(t *testing.T) {
			r := firstModelled(t, m)
			snap := snapshotOf(t, r.n)
			var top struct{ Controllers map[string]json.RawMessage }
			if err := json.Unmarshal([]byte(snap), &top); err != nil {
				t.Fatal(err)
			}
			if _, ok := top.Controllers[id]; !ok || len(top.Controllers) != 2 {
				t.Errorf("the snapshot holds controllers %v, want bmc and %s", top.Controllers, id)
			}
			fresh := firstModelled(t, m)
			if code, msg := adminSend(t, fresh.n, "POST", "/admin/v1/restore", snap); code != 204 {
				t.Errorf("restore = %d %s, want 204", code, msg)
			}
			stray := strings.Replace(snap, `"`+id+`":`, `"satellite":`, 1)
			if code, _ := adminSend(t, fresh.n, "POST", "/admin/v1/restore", stray); code != 400 {
				t.Errorf("restore of a snapshot holding satellite in its place = %d, want 400", code)
			}
		})
		t.Run(id+" names the relayed controller's settings in the status rows", func(t *testing.T) {
			cfg := modelledCfg(t, m, m.Bundles(t)[0])
			rows := listedRows(t, modelServed(t, cfg).n)
			if _, ok := rows[strings.ToUpper(id)+" settings stored"]; !ok {
				t.Errorf("the rows %v hold no row for the settings %s stores", rows, id)
			}
			if _, ok := rows["SATELLITE settings stored"]; ok {
				t.Error("the rows hold the settings of a controller the node does not have")
			}
		})
	}
}

// A profile that relays two controllers the fingerprint names, both resolved, is no more refused than one that relays one:
// the node's start and its check alike admit it, the relay no resource answers being dark. A relay no join reaches is
// refused in TestPairCheck.
func TestRelaysBeyondOne(t *testing.T) {
	t.Parallel()
	const entry = "{skew: {value: 3s, from: manual}, errors: {envelope: {value: direct, from: manual}, " +
		"code: {value: Base.1.6.2., from: manual}, messageId: {value: Base.1.6.2., from: manual}, " +
		"notAllowedMessageId: {value: GeneralError, from: manual}, notFound: {value: redfish, from: manual}}, " +
		"notReady: {value: '{}', from: manual}, bodies: {etag: {value: {digits: 9}, from: manual}}}"
	two := []machines.Change{
		machines.Replace("families/relayed.yaml", "    bmc: {etag: 16, pragma: false}\n", "    bmc: {etag: 16}\n"),
		machines.Replace("families/relayed.yaml", "    satellite: {etag: 10, pragma: true, nameContains: Board_}\n",
			"    satellite: {etag: 10, nameContains: Board_}\n    satellite2: {etag: 9}\n"),
		machines.Replace("families/relayed.yaml", "  relays:\n    satellite:", "  relays:\n    satellite2: "+entry+
			"\n    satellite:"),
	}
	for name, c := range map[string]struct {
		changes []machines.Change
		want    admission.Kind
	}{"two relays": {two, ""}, "one": {nil, ""}} {
		t.Run(name, func(t *testing.T) {
			ms, err := machines.Of(machines.Crafted(t, c.changes...))
			if err != nil {
				t.Fatal(err)
			}
			m := ms[slices.IndexFunc(ms, func(m *machines.M) bool { return m.Name == "relay" })]
			cfg := capturedCfg(t, m)
			n, started := cfg.New(t, clock.NewDriven(epoch))
			if started == nil {
				n.Close()
			}
			if checked := cfg.Check(t); refusalKind(started) != c.want || refusalKind(checked) != c.want {
				t.Errorf("New = %v, Check = %v, want %q", started, checked, c.want)
			}
		})
	}
}
