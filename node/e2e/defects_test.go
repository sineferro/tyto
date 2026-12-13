// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/admission"
	"github.com/sineferro/tyto/capture"
	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/ingest/answerer"
	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/internal/format/capdir"
	rf "github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/node"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/platform/profile"
	"github.com/sineferro/tyto/testing/admitted"
	"github.com/sineferro/tyto/testing/fixtures"
	"github.com/sineferro/tyto/testing/local"
	"github.com/sineferro/tyto/testing/machines"
	"github.com/sineferro/tyto/testing/testkit"
)

// A start with no roost selects from tyto's own baselines, and serves a capture only of a family its profiles hold.
func TestDefaultProfiles(t *testing.T) {
	t.Parallel()
	serve := func(t *testing.T, family string, own bool) error {
		t.Helper()
		dir := fixtures.SanitizedTree(t, fixtures.CaptureDir, machines.Named(t, "plain").Tree(t),
			fixtures.Tree{Seed: 7, Now: machines.Crawled}).Dir
		req := admission.Request{Capture: &admission.Capture{Dir: dir}, Family: family}
		var res *admission.Resolved
		var err error
		if own {
			res, err = admitted.Resolved("", req)
		} else {
			res, err = admission.Resolve(nil, req)
		}
		if err != nil {
			return err
		}
		return node.Check(res)
	}
	t.Run("a capture of a baseline family is served", func(t *testing.T) {
		if err := serve(t, profile.DMTF, false); err != nil {
			t.Errorf("a capture of %s with no roost: %v", profile.DMTF, err)
		}
	})
	t.Run("a capture of a roost's family is refused, and served on the roost's table", func(t *testing.T) {
		if err := serve(t, "plain", false); refusalKind(err) == "" {
			t.Errorf("a capture of a roost's family with no roost: %v, want it refused", err)
		}
		if err := serve(t, "plain", true); err != nil {
			t.Errorf("the same capture on the roost's table: %v", err)
		}
	})
	t.Run("a capture of no family is refused", func(t *testing.T) {
		for _, own := range []bool{false, true} {
			if err := serve(t, "", own); refusalKind(err) != admission.KindFamily {
				t.Errorf("a capture of no family, with a roost %v: %v, want the family refused", own, err)
			}
		}
	})
}

const stageMachine = "machines/stage.yaml"

const stageRef = "platforms/stage/controllers/bmc/L1.yaml"

const defectAt = "/redfish/v1/Oem/Dup"

const notJSONAt = "/redfish/v1/Oem/Html"

const notJSON = "not json at all"

// asking is the stage family with query rules that refuse an unknown or malformed parameter and an expand of a Thing,
// and expand any other type a level, and the stage machine with a body at notJSONAt that is not JSON.
func asking() []machines.Change {
	refusal := "{status: 400, form: redfish, messageId: GeneralError}"
	return []machines.Change{
		machines.Replace("families/plain.yaml", "defaults:\n", "defaults:\n  queries:\n"+
			"    unknown: {value: "+refusal+", from: manual}\n    malformed: {value: "+refusal+", from: manual}\n"+
			"    expand:\n      Thing: {value: {levels: 0, refusal: "+refusal+"}, from: manual}\n"+
			"      \"\": {value: {levels: 1}, from: manual}\n"),
		machines.Replace(stageMachine, "  - path: /redfish/v1/Systems\n", "  - path: "+notJSONAt+
			"\n    style: bmc\n    allow: GET\n    contentType: text/html\n    text: '"+notJSON+"'\n"+
			"  - path: /redfish/v1/Systems\n"),
	}
}

// declaring is the stage tree's reference with the defects declared on it, and the stage machine with a resource of the
// text at path that is the body of a defect.
func declaring(path, text, defects string) []machines.Change {
	resource := "  - path: " + path + "\n    style: bmc\n    allow: GET\n    contentType: application/json\n    text: '" + text +
		"'\n"
	changes := []machines.Change{machines.Replace(stageMachine, "  - path: /redfish/v1/Systems\n",
		resource+"  - path: /redfish/v1/Systems\n")}
	if defects != "" {
		changes = append(changes, machines.Replace(stageRef, "captures: [{machine: stage}]",
			"captures: [{machine: stage, defects: ["+defects+"]}]"))
	}
	return changes
}

func TestCapturedDefectServed(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-243", func(t *testing.T) {
		dir := machines.Crafted(t, append(declaring(defectAt, dupText, defect(defectAt, "duplicate-name")), asking()...)...)
		res, err := resolved(t, dir, "stage")
		if err != nil {
			t.Fatalf("Resolve = %v", err)
		}
		r := servedOf(t, res, 1)[0]
		t.Run("a GET answers the captured bytes, and a query answers as for a body that is not JSON", func(t *testing.T) {
			if got := r.fetch(t, "GET", defectAt); got.Status != 200 || string(got.Body) != dupText {
				t.Errorf("GET = %d %q, want 200 and %q", got.Status, got.Body, dupText)
			}
			refused := 0
			for _, q := range []string{"$select=Name", "$top=1", "$expand=.", "$foo=1", "$top=x"} {
				got, plain := r.fetch(t, "GET", defectAt+"?"+q), r.fetch(t, "GET", notJSONAt+"?"+q)
				want := string(plain.Body)
				if want == notJSON {
					want = dupText
				} else {
					refused++
				}
				if got.Status != plain.Status || string(got.Body) != want {
					t.Errorf("GET ?%s = %d %q; of the body that is not JSON %d %q", q, got.Status, got.Body, plain.Status,
						plain.Body)
				}
			}
			if refused == 0 || refused == 5 {
				t.Errorf("%d of 5 queries refused of the body that is not JSON: the case proves nothing", refused)
			}
			if got := rowsOf(r); !slices.Equal(got, []string{"bmc: " + defectAt + " duplicate-name from capture"}) {
				t.Errorf("run validity lists %q, want the defect once", got)
			}
		})
		refused := func(t *testing.T, dir string, want error) {
			t.Helper()
			res, err := resolved(t, dir, "stage")
			var ref *admission.Refusal
			if !errors.As(err, &ref) || ref.Kind != admission.KindCapture || res != nil || want != nil && !errors.Is(err, want) {
				t.Errorf("Resolve = %v (resolved %v), want a refusal of the capture, %v", err, res != nil, want)
			}
			if err != nil && strings.Contains(err.Error(), defectAt) {
				t.Errorf("the refusal quotes the path: %q", err)
			}
		}
		t.Run("a body that is not strict, undeclared, refuses the capture", func(t *testing.T) {
			refused(t, machines.Crafted(t, declaring(defectAt, dupText, "")...), importer.ErrMalformed)
		})
		t.Run("a body kept as a replay of the machine, with no reference, is refused alike", func(t *testing.T) {
			_, err := admitted.Resolved(dir, admission.Request{Capture: &admission.Capture{Machine: "stage"}})
			if !errors.Is(err, importer.ErrMalformed) {
				t.Errorf("Resolve = %v, want the body refused", err)
			}
		})
		for _, c := range []struct{ name, text, declared string }{
			{"a declaration of a path the capture lacks", dupText, defect("/redfish/v1/Oem/Gone", "duplicate-name")},
			{"a declaration of a body that is strict", `{"Name":"first"}`, defect(defectAt, "duplicate-name")},
			{"a declaration of the wrong way to break", dupText, defect(defectAt, "invalid-text")},
			{"a declaration of a body that is no JSON", `<html>no</html>`, defect(defectAt, "duplicate-name")},
			{"a declaration of a query the capture lacks", dupText, defect(defectAt+"?a=1", "duplicate-name")},
			{"a declaration of a path with an empty query", dupText, defect(defectAt+"?", "duplicate-name")},
			{"a declaration of a path with two queries", dupText, defect(defectAt+"?a=1?b=2", "duplicate-name")},
			{"a declaration of a path with a fragment", dupText, defect(defectAt+"#/Name", "duplicate-name")},
			{"a declaration of a path with a trailing slash", dupText, defect(defectAt+"/", "duplicate-name")},
			{"a declaration of a path outside the service", dupText, defect("/etc/passwd", "duplicate-name")},
			{"a declaration of a path with a dot segment", dupText, defect("/redfish/v1/Oem/../Dup", "duplicate-name")},
		} {
			t.Run(c.name+" refuses the capture", func(t *testing.T) {
				refused(t, machines.Crafted(t, declaring(defectAt, c.text, c.declared)...), nil)
			})
		}
	})
}

// A replica serves its own identity values in place of the capture's, but not in a body that is a declared defect, which
// it serves as captured, and no value is read out of the defect to replace elsewhere: run validity says which.
func TestCapturedDefectReplicas(t *testing.T) {
	t.Parallel()
	const plain, mac, serial = "/redfish/v1/Oem/Plain", "52:54:00:AA:BB:01", "DEFECTSERIAL01"
	const plainMAC, note = "52:54:00:AA:BB:02", "board " + serial + " fitted"
	text := `{"Name":"a","Name":"b","MACAddress":"` + mac + `","SerialNumber":"` + serial + `"}`
	changes := append(declaring(defectAt, text, defect(defectAt, "duplicate-name")),
		machines.Replace(stageMachine, "  - path: /redfish/v1/Systems\n", "  - path: "+plain+"\n    style: bmc\n    allow: GET\n"+
			"    body: {Name: Plain, MACAddress: \""+plainMAC+"\", SerialNumber: PLAINSERIAL01, Description: '"+note+"'}\n"+
			"  - path: /redfish/v1/Systems\n"))
	t.Run("T-MODEL-245", func(t *testing.T) {
		res, err := resolved(t, machines.Crafted(t, changes...), "stage")
		if err != nil {
			t.Fatalf("Resolve = %v", err)
		}
		rs := servedOf(t, res, 2)
		t.Run("two replicas serve the defect's captured identity, and run validity says so", func(t *testing.T) {
			for i, r := range rs {
				if got := r.fetch(t, "GET", defectAt); got.Status != 200 || string(got.Body) != text {
					t.Errorf("replica %d: GET = %d %q, want the captured bytes", i+1, got.Status, got.Body)
				}
				if got := rowsOf(r); !slices.Equal(got, []string{"bmc: " + defectAt + " duplicate-name from capture"}) {
					t.Errorf("replica %d: run validity lists %q, want the defect once", i+1, got)
				}
			}
		})
		t.Run("a body that is not a defect, in the same capture, is planted per replica", func(t *testing.T) {
			var macs, serials []string
			for i, r := range rs {
				macs = append(macs, servedLiteral(t, r, plain, "/MACAddress"))
				serials = append(serials, servedLiteral(t, r, plain, "/SerialNumber"))
				if got := servedLiteral(t, r, plain, "/Description"); got != `"`+note+`"` {
					t.Errorf("replica %d serves the description %s, want %s: only the defect holds that serial", i+1, got, note)
				}
			}
			if macs[0] == macs[1] || serials[0] == serials[1] || slices.Contains(macs, `"`+plainMAC+`"`) ||
				slices.Contains(serials, `"PLAINSERIAL01"`) {
				t.Errorf("the replicas serve MACs %v and serials %v, want each its own", macs, serials)
			}
		})
	})
}

// A write to a defect finds no JSON there to write, so a capability over it takes none.
func TestCapturedDefectWritten(t *testing.T) {
	t.Parallel()
	const at = "/redfish/v1/Systems/1/Oem/Synthetic/BootOrder"
	const block = "    build: SyntheticBootOrder\n    version: v1_0_0\n" +
		"    body: {Name: Boot Order, Mode: UEFI, Order: [Device 1, Device 2]}\n"
	text := `{"@odata.id":"` + at + `","Name":"Boot Order","Name":"again","Mode":"UEFI","Order":["Device 1","Device 2"]}`
	for _, broken := range []bool{false, true} {
		changes := []machines.Change{}
		if broken {
			changes = append(changes,
				machines.Replace("machines/boot.yaml", block, "    contentType: application/json\n    text: '"+text+"'\n"),
				machines.Replace("platforms/boot/controllers/bmc/L1.yaml", "captures: [{machine: boot}]",
					"captures: [{machine: boot, defects: ["+defect(at, "duplicate-name")+"]}]"))
		}
		res, err := resolved(t, machines.Crafted(t, changes...), "boot")
		if err != nil {
			t.Fatalf("broken %v: Resolve = %v", broken, err)
		}
		r := servedOf(t, res, 1)[0]
		got := r.fetch(t, "PATCH", at, `{"Mode":"Legacy"}`)
		if took := got.Status/100 == 2; took == broken {
			t.Errorf("broken %v: PATCH = %d %q", broken, got.Status, got.Body)
		}
		if broken && string(r.fetch(t, "GET", at).Body) != text {
			t.Error("the defect is no longer served as captured")
		}
	}
}

// drawnStatuses are the statuses n answers count GETs of the systems collection with.
func drawnStatuses(t *testing.T, n *node.Node, count int) []int {
	t.Helper()
	c, br := raw(t, n)
	client := onWire{C: c, Br: br}
	out := make([]int, count)
	for i := range out {
		out[i] = client.Get(t, systemsAt, "Authorization", basicOf(nodeAdmin))
	}
	return out
}

// seededNode serves sessionCapture as node index of a deployment seeded seed, on a driven clock, with a fault drawn half
// the time on the systems collection.
func seededNode(t *testing.T, seed string, index int) *node.Node {
	t.Helper()
	cfg := rootCfg(t, "127.0.0.1:0")
	cfg.Capture, cfg.Seed, cfg.Profiles, cfg.Index = sessionStore(t, sessionCapture(300)), []byte(seed), withRules(t, nil), index
	cfg.Accounts = []controller.Account{nodeAdmin}
	n := servingOn(t, cfg, clock.NewDriven(epoch))
	armed(t, n, `{"kind":"status","path":"`+systemsAt+`","status":503,"body":"empty","probability":0.5}`)
	return n
}

func TestFaultSeeds(t *testing.T) {
	t.Parallel()
	t.Run("nodes of one seed and index draw alike; another index or seed draws otherwise", func(t *testing.T) {
		first := drawnStatuses(t, seededNode(t, "deploy-a", 1), 48)
		if !slices.Contains(first, 503) || !slices.Contains(first, 200) {
			t.Fatalf("statuses %v, want some of each", first)
		}
		if again := drawnStatuses(t, seededNode(t, "deploy-a", 1), 48); !slices.Equal(first, again) {
			t.Error("two nodes of one seed and index drew differently")
		}
		if other := drawnStatuses(t, seededNode(t, "deploy-a", 2), 48); slices.Equal(first, other) {
			t.Error("two indexes of one seed drew alike")
		}
		if other := drawnStatuses(t, seededNode(t, "deploy-b", 1), 48); slices.Equal(first, other) {
			t.Error("two seeds drew alike")
		}
	})
}

// crawlProbing captures the node as crawl does, with the probe catalogue sent once the crawl is done, and returns
// the capture.
func crawlProbing(t *testing.T, r *replay) *capdir.Dir {
	t.Helper()
	return crawlRun(t, r.n.RedfishAddr().String(), capture.Auth{User: r.account.UserName, Password: r.account.Password},
		true)
}

// queriedProbes are the probes whose target carries a query.
var queriedProbes = []capdir.ProbeID{"select-id", "top-skip", "only", "sensors-expand-1", "ports-expand-2", "processor-expand-3"}

// steady are the resources a replay serves as the capture holds them: all but the session collection, which lists
// the sessions live now.
func steady(s *importer.Store) []importer.Resource {
	return slices.DeleteFunc(s.Resources(), func(r importer.Resource) bool {
		return strings.TrimSuffix(r.Path, "/") == sessionsAt
	})
}

// crawl captures the node with tyto capture, probes and the second pass off, Basic auth on every request, and
// returns the reads it recorded: the crawl's, and the service root and the host reads around it.
func crawl(t *testing.T, r *replay) (*capdir.Dir, []capdir.Request) {
	t.Helper()
	return crawlAt(t, r.n.RedfishAddr().String(), r.account)
}

// roundTrip crawls the node and diffs the crawl against the capture it serves, both ways: every answer the crawl
// read is the captured one, status, head and bytes, but for the Date, which is live; and every resource and
// failure the capture holds was read. A path the capture never held answers the not-found form, the same on every
// read. The session collection and its members are live state the capture does not keep.
func roundTrip(t *testing.T, r *replay) {
	t.Helper()
	d, reqs := crawl(t, r)
	reads := make([]crawlRead, 0, len(reqs))
	for _, q := range reqs {
		path := q.URL
		if u, err := url.Parse(q.URL); err == nil && u.Path != "" {
			path = u.Path
		}
		body := []byte{}
		if q.Body != nil {
			var err error
			if body, err = d.Body(q); err != nil {
				t.Fatal(err)
			}
		}
		var got []string
		for _, h := range q.RespHeaders {
			if !strings.EqualFold(h[0], "Date") {
				got = append(got, h[0]+": "+h[1])
			}
		}
		reads = append(reads, crawlRead{path, q.Status, got, body})
	}
	diffs, read := roundTripDiffs(r.store, reads, func(path string) crawlRead {
		a := r.fetch(t, "GET", path)
		return crawlRead{path, a.Status, head(a.Headers), a.Body}
	})
	for _, msg := range diffs {
		t.Error(msg)
	}
	if len(read) == 0 {
		t.Error("the crawl read none of the capture's answers")
	}
	for _, msg := range unreadDiffs(r.store, read, func(path string) crawlRead {
		a := r.fetch(t, "GET", path)
		return crawlRead{path, a.Status, head(a.Headers), a.Body}
	}) {
		t.Error(msg)
	}
	// Time passing changes no byte of a replay: a body is retagged only because a pin or the binding changed it.
	r.clk.Advance(90 * time.Second)
	for _, res := range steady(r.store) {
		got := r.fetch(t, "GET", res.Path)
		if got.Status != res.Status || !bytes.Equal(got.Body, res.Body) {
			t.Errorf("after 90 s: GET %s = %d, %d bytes; want the captured %d, %d bytes", res.Path, got.Status, len(got.Body),
				res.Status, len(res.Body))
		}
		if tag, _ := value(got.Headers, "ETag"); tag != capturedTag(res.Headers) {
			t.Errorf("after 90 s: %s tagged %s, want the captured %s", res.Path, tag, capturedTag(res.Headers))
		}
	}
}

// unreadDiffs is what is wrong with the answers s holds that read lacks. One that another held body links, or that a
// crawl seeds, should have been crawled. One that nothing links, such as a failure reached from a log entry the
// sanitizer dropped, is read by get, by its path, and must answer as captured.
func unreadDiffs(s *importer.Store, read map[string]bool, get func(path string) crawlRead) []string {
	all := append(s.Resources(), s.Failures()...)
	linked := map[string]bool{}
	for _, p := range rf.Seeds {
		linked[strings.TrimSuffix(p, "/")] = true
	}
	for _, res := range all {
		links, err := rf.Links(res.Body)
		if err != nil {
			continue
		}
		for _, l := range links {
			// A body's own @odata.id is no way in to it, and a link the crawl never follows is no way in at all.
			if ref := rf.ParseRef(l.Raw); l.Rule == "" && !ref.External && ref.Key != strings.TrimSuffix(res.Path, "/") {
				linked[ref.Key] = true
			}
		}
	}
	var diffs []string
	for _, res := range all {
		switch {
		case read[res.Path]:
		case linked[strings.TrimSuffix(res.Path, "/")]:
			diffs = append(diffs, fmt.Sprintf("the crawl never read %s, which the capture holds and links", res.Path))
		default:
			a := get(res.Path)
			if msg := mismatch("read the unlinked "+res.Path, a.status, a.head, a.body, res.Status,
				capturedHead(res.Headers), res.Body); msg != "" {
				diffs = append(diffs, msg)
			}
		}
	}
	return diffs
}

// crawlRead is one GET as read: the path, the status, the head less the Date, and the body.
type crawlRead struct {
	path   string
	status int
	head   []string
	body   []byte
}

// roundTripDiffs is what is wrong with reads of a replay of s, and the kept paths they reached. A path s holds, in
// either slash form, must answer as captured. A path it never held must answer 404, and alike each time: in every
// read of it and in again, a read of it after the crawl.
func roundTripDiffs(s *importer.Store, reads []crawlRead, again func(path string) crawlRead) ([]string, map[string]bool) {
	failures := map[string]importer.Resource{}
	for _, f := range s.Failures() {
		failures[f.Path] = f
	}
	var diffs []string
	reached := map[string]bool{}
	absent := map[string]crawlRead{}
	var order []string
	for _, q := range reads {
		var want importer.Resource
		ok := false
		kept := q.path
		if k, aliased := s.Alias(q.path); aliased {
			kept = k
		}
		for _, p := range []string{kept, strings.TrimSuffix(kept, "/"), kept + "/"} {
			if want, ok = s.Resource(p); !ok {
				want, ok = failures[p]
			}
			if ok {
				kept = want.Path
				break
			}
		}
		if !ok {
			if strings.HasPrefix(q.path, sessionsAt+"/") {
				continue
			}
			first, seen := absent[q.path]
			if !seen {
				absent[q.path], order = q, append(order, q.path)
				continue
			}
			if msg := mismatch("crawled "+q.path+" again", q.status, q.head, q.body, first.status, first.head,
				first.body); msg != "" {
				diffs = append(diffs, msg)
			}
			continue
		}
		reached[kept] = true
		if strings.TrimSuffix(kept, "/") == sessionsAt {
			continue // the session collection is live state too: it lists the sessions live now
		}
		if msg := mismatch("crawled "+q.path, q.status, q.head, q.body, want.Status, capturedHead(want.Headers),
			want.Body); msg != "" {
			diffs = append(diffs, msg)
		}
	}
	for _, p := range order {
		first := absent[p]
		if first.status != 404 {
			diffs = append(diffs, fmt.Sprintf("the crawl read %s, which the capture does not hold, and got %d, want 404",
				p, first.status))
			continue
		}
		a := again(p)
		if msg := mismatch("read "+p+" again", a.status, a.head, a.body, first.status, first.head, first.body); msg != "" {
			diffs = append(diffs, msg)
		}
	}
	return diffs, reached
}

func TestProbeRoundTrip(t *testing.T) {
	t.Parallel()
	probed := probedQuery(t)
	t.Run("T-REPLAY-022", func(t *testing.T) {
		check := func(t *testing.T, ref reference) {
			r := replaying(t, ref.Store, ref.Table)
			// The crawl itself round-trips as it does without probes.
			roundTrip(t, r)
			held := probeAnswers(t, ref.Store)
			d := crawlProbing(t, r)
			sent := map[capdir.ProbeID]capdir.Probe{}
			for _, p := range d.Probes {
				sent[p.ID] = p
			}
			// Every probe the capture holds, with credentials or without, is sent again, to the same target, and
			// answered as captured: a faithful replay leaves the crawl nothing to pick otherwise.
			for _, id := range []capdir.ProbeID{"no-credentials", "invalid-token", "root-no-credentials"} {
				if _, ok := held[id]; !ok {
					t.Errorf("%s: the capture holds no answer to its %s probe", ref.Name, id)
				}
			}
			for id, c := range held {
				p, ok := sent[id]
				if !ok || p.Seq == nil || p.Target != c.Target {
					t.Errorf("%s: the recrawl sent the %s probe to %q, the capture to %q", ref.Name, id, p.Target, c.Target)
					return
				}
				i := slices.IndexFunc(d.Requests, func(q capdir.Request) bool { return q.Seq == *p.Seq })
				if i < 0 {
					t.Fatalf("%s: probe %s names no request line", ref.Name, id)
				}
				q := d.Requests[i]
				body := []byte{}
				if q.Body != nil {
					var err error
					if body, err = d.Body(q); err != nil {
						t.Fatal(err)
					}
				}
				var got []string
				for _, h := range q.RespHeaders {
					if !strings.EqualFold(h[0], "Date") {
						got = append(got, h[0]+": "+h[1])
					}
				}
				want := c.Answer
				if q.Status != want.Status || !slices.Equal(got, capturedHead(want.Headers)) || !bytes.Equal(body, want.Body) {
					t.Errorf("%s: probe %s on %s = %d %q %.200q;\nwant %d %q %.200q", ref.Name, id, p.Target, q.Status, got,
						body, want.Status, capturedHead(want.Headers), want.Body)
				}
			}
			if !slices.ContainsFunc(queriedProbes, func(id capdir.ProbeID) bool { _, ok := held[id]; return ok }) {
				t.Errorf("%s: the capture holds no probe with a query", ref.Name)
			}
		}
		machines.Each(t, []string{"relay"}, func(t *testing.T, m *machines.M) {
			ref := machineReference(t, m)
			check(t, ref)
			// What the machine says its BMC answers an unauthenticated read with is what the replay's crawl was given.
			held, want := probeAnswers(t, ref.Store)["no-credentials"], m.Machine.Answers.Unauthorized.Status
			if held.Answer.Status != want {
				t.Errorf("the unauthenticated probe was answered %d, the machine file says %d", held.Answer.Status, want)
			}
		})
		check(t, probed)
	})
}

// A capture holds an answer that only a link the crawl never follows names: the crawl is not at fault for leaving it
// unread, and a link it does follow still is.
func TestUnreadDiffsFollowedLinks(t *testing.T) {
	t.Parallel()
	const root = "/redfish/v1"
	record := func(path, body string) answerer.Record {
		return answerer.Record{Path: path, Status: 200, Body: []byte(body),
			Headers: []answerer.Header{{Name: "Content-Length", Value: "2"}}}
	}
	for _, c := range []struct {
		name, link string
		unread     bool
	}{
		{"a link the crawl follows", `"Peer": {"@odata.id": "/redfish/v1/Peer"}`, true},
		{"a link the crawl skips", `"DataSourceUri": "/redfish/v1/Peer"`, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, _, err := importer.ImportRecords([]answerer.Record{record(root, `{`+c.link+`}`), record(root+"/Peer", `{}`)},
				importer.Options{})
			if err != nil {
				t.Fatal(err)
			}
			asked := false
			diffs := unreadDiffs(s, map[string]bool{root: true}, func(path string) crawlRead {
				asked = true
				return crawlRead{path: path, status: 200, body: []byte(`{}`)}
			})
			never := slices.ContainsFunc(diffs, func(d string) bool { return strings.Contains(d, "never read") })
			if never != c.unread || asked == c.unread {
				t.Errorf("never-read finding %v, unlinked read %v; want %v and %v (%q)", never, asked, c.unread, !c.unread, diffs)
			}
		})
	}
}

func TestRoundTrip(t *testing.T) {
	t.Parallel()
	t.Run("T-REPLAY-020", func(t *testing.T) {
		machines.Each(t, nil, func(t *testing.T, m *machines.M) {
			roundTrip(t, replayMachine(t, m, fixtures.CaptureDir))
		})
	})
}

// members are the paths a collection body lists.
func members(t *testing.T, body []byte) []string {
	t.Helper()
	var v struct {
		Members []struct {
			ID string `json:"@odata.id"`
		}
	}
	if err := json.Unmarshal(body, &v); err != nil {
		t.Fatalf("collection %q: %v", body, err)
	}
	var out []string
	for _, m := range v.Members {
		out = append(out, m.ID)
	}
	return out
}

// eachReference runs run on every machine that has needs, as a subtest machine=<name> of the case calling it.
func eachReference(t *testing.T, needs []string, run func(t *testing.T, ref reference, m *machines.M)) {
	t.Helper()
	machines.Each(t, needs, func(t *testing.T, m *machines.M) {
		table := m.Families(t)
		s, err := importedMachine(t, m, fixtures.CrawlDir, nil, table)
		if err != nil {
			t.Fatalf("machine %s: %v", m.Name, err)
		}
		run(t, reference{Name: m.Name, Store: s, Table: table}, m)
	})
}

// kindsOf are the paths of the machine's resources built as kind, in order.
func kindsOf(m *machines.M, kind string) []string {
	var out []string
	for i := 0; m.Path(kind, i) != ""; i++ {
		out = append(out, m.Path(kind, i))
	}
	return out
}

func TestReference(t *testing.T) {
	t.Parallel()
	t.Run("T-REPLAY-021", func(t *testing.T) {
		eachReference(t, nil, func(t *testing.T, ref reference, m *machines.M) {
			roundTrip(t, replaying(t, ref.Store, ref.Table))
			if slices.Contains(m.Machine.Switches, "early") {
				t.Run("early", func(t *testing.T) { roundTrip(t, replayMachine(t, m, fixtures.CrawlDir, "early")) })
			}
		})
	})
	t.Run("T-REPLAY-024", func(t *testing.T) {
		c := newCraftedForms(t)
		got := members(t, c.r.fetch(t, "GET", c.members).Body)
		if !slices.Equal(got, []string{c.answered, c.failed}) {
			t.Fatalf("the collection lists %q, want its two members", got)
		}
		answered, _ := c.r.store.Resource(c.answered)
		asCaptured(t, "GET the answered "+c.answered, c.r.fetch(t, "GET", c.answered), answered)
		f := failureAt(t, c.r.store, c.failed)
		if f.Form != importer.FormRedfish {
			t.Fatalf("the failed member is held in form %q, want a Redfish error", f.Form)
		}
		failedGot := c.r.fetch(t, "GET", c.failed)
		asCaptured(t, "GET the failed "+c.failed, failedGot, f)
		if failedGot.Status != 404 || !bytes.Contains(failedGot.Body, []byte(craftedFailure)) {
			t.Errorf("GET %s = %d %q, want the captured 404 with its %s", c.failed, failedGot.Status, failedGot.Body,
				craftedFailure)
		}
	})
	t.Run("T-REPLAY-028", func(t *testing.T) {
		machines.Each(t, []string{"relay"}, func(t *testing.T, m *machines.M) {
			r := replayMachine(t, m, fixtures.CrawlDir)
			coll := path.Dir(m.Inventory())
			want := m.Members(t, coll)
			if listed := members(t, r.fetch(t, "GET", coll).Body); !slices.Equal(listed, want) {
				t.Errorf("the inventory lists %q, the machine lists %q", listed, want)
			}
			owners := map[answerer.ID]bool{}
			for _, p := range want {
				res, ok := r.store.Resource(p)
				if !ok {
					t.Errorf("%s is listed but was not captured", p)
					continue
				}
				got := r.fetch(t, "GET", p)
				asCaptured(t, "GET "+p, got, res)
				who := answerer.Answering(r.marks, fromWire(got.Headers))
				if owner := ownedBy(t, m, p); who != owner {
					t.Errorf("GET %s carries %q's head, the machine's controller is %q's", p, who, owner)
				}
				owners[who] = true
				var served struct {
					ID string `json:"Id"`
				}
				if err := json.Unmarshal(got.Body, &served); err != nil || served.ID != path.Base(p) {
					t.Errorf("%s serves Id %q, want %q", p, served.ID, path.Base(p))
				}
			}
			if len(owners) < 2 {
				t.Errorf("the inventory's members are answered by %v, want two controllers' beside each other", owners)
			}
		})
	})
	t.Run("T-REPLAY-029", func(t *testing.T) {
		machines.Each(t, []string{"relay", "metric-report"}, func(t *testing.T, m *machines.M) {
			r := replayMachine(t, m, fixtures.CrawlDir)
			var paths []string
			for _, coll := range []string{path.Dir(m.System()), path.Dir(m.Manager()),
				"/redfish/v1/TelemetryService/MetricReports"} {
				got := r.fetch(t, "GET", coll)
				listed := members(t, got.Body)
				if got.Status != 200 || !slices.Equal(listed, m.Members(t, coll)) || len(listed) == 0 {
					t.Fatalf("%s = %d listing %q, want the machine's members", coll, got.Status, listed)
				}
				paths = append(paths, listed...)
			}
			gpus := 0
			for _, p := range kindsOf(m, "Processor") {
				if m.Declared(t, p, "/ProcessorType") == `"GPU"` {
					paths = append(paths, p)
					gpus++
				}
			}
			if gpus == 0 {
				t.Fatalf("machine %s declares no GPU processor", m.Name)
			}
			for _, p := range paths {
				want, ok := r.store.Resource(p)
				if !ok {
					t.Errorf("%s is listed but was not captured", p)
					continue
				}
				asCaptured(t, "GET "+p, r.fetch(t, "GET", p), want)
			}
		})
	})
	t.Run("T-REPLAY-041", func(t *testing.T) {
		eachReference(t, nil, func(t *testing.T, ref reference, m *machines.M) {
			r := replaying(t, ref.Store, ref.Table)
			// A family with no marks cannot tell its controllers apart, so only one that has them is asked to.
			if marks := marksOf(ref.Table, ref.Store); len(marks.Controllers) > 0 {
				counted := 0
				for _, res := range ref.Store.Resources() {
					want := ownedBy(t, m, res.Path)
					got := r.fetch(t, "GET", res.Path)
					if c := answerer.Answering(marks, fromWire(got.Headers)); c != want {
						t.Errorf("%s is served with the fingerprint of %q, the controller owning it is %q", res.Path, c, want)
					}
					counted++
				}
				if counted == 0 {
					t.Fatal("the capture holds no resource")
				}
			}
			servedMarks(t, m, r)
		})
	})
}

// servedMarks fails unless each JSON resource of the machine is served with the marks its controller writes in the
// machine file: the shape of its ETag, its Pragma headers and whether its content type has a charset. It needs at
// least one resource of each controller that has any.
func servedMarks(t *testing.T, m *machines.M, r *replay) {
	t.Helper()
	seen, unreached := map[string]int{}, m.Unreached(t)
	for _, res := range m.Expanded(t).Resources {
		if res.Text != "" || slices.Contains(unreached, res.Path) {
			continue
		}
		if strings.HasPrefix(res.Path, sessionsAt+"/") {
			continue // a session the machine holds is live state, which a replay does not have
		}
		c := m.Machine.Styles[res.Style]
		got := r.fetch(t, "GET", res.Path)
		if got.Status != 200 {
			t.Errorf("GET %s = %d, want 200", res.Path, got.Status)
			continue
		}
		if strings.TrimSuffix(res.Path, "/") == sessionsAt {
			continue // live state: its head is the captured one's without the ETag that named the captured body
		}
		seen[res.Style]++
		etag, n := value(got.Headers, "ETag")
		if _, pragma := value(got.Headers, "Pragma"); pragma != len(m.Header(res.Style, "Pragma")) {
			t.Errorf("%s (%s) has %d Pragma, the machine file writes %d", res.Path, res.Style, pragma,
				len(m.Header(res.Style, "Pragma")))
		}
		ct, _ := value(got.Headers, "Content-Type")
		if strings.Contains(ct, "charset") != strings.Contains(c.ContentType, "charset") {
			t.Errorf("%s (%s) has Content-Type %q, the machine file gives %q", res.Path, res.Style, ct, c.ContentType)
		}
		if c.ETag == nil {
			if n != 0 {
				t.Errorf("%s (%s) has an ETag %q, the machine file gives none", res.Path, res.Style, etag)
			}
			continue
		}
		if e := c.ETag; !etagLike(etag, e.Digits, e.Upper, e.Quoted, e.Weak) || n != 1 {
			t.Errorf("%s (%s) has %d ETags, %q; the machine file gives %+v", res.Path, res.Style, n, etag, *c.ETag)
		}
	}
	if len(seen) == 0 {
		t.Fatalf("machine %s has no resource served", m.Name)
	}
	if len(m.RelayIDs(t)) > 0 && len(seen) < 2 {
		t.Errorf("machine %s serves the resources of %v, want the BMC's and the relayed controller's", m.Name, seen)
	}
}

// etagLike says whether etag is written with the given weak prefix, quotes, count of hex digits and case.
func etagLike(etag string, digits int, upper, quoted, weak bool) bool {
	rest, got := strings.CutPrefix(etag, "W/")
	if got != weak {
		return false
	}
	if quoted {
		var ok bool
		if rest, ok = strings.CutPrefix(rest, `"`); !ok {
			return false
		}
		if rest, ok = strings.CutSuffix(rest, `"`); !ok {
			return false
		}
	}
	forbidden := "ABCDEF"
	if upper {
		forbidden = "abcdef"
	}
	return len(rest) == digits && strings.Trim(rest, "0123456789abcdefABCDEF") == "" &&
		!strings.ContainsAny(rest, forbidden)
}

func TestDefects(t *testing.T) {
	t.Parallel()
	t.Run("T-REPLAY-026", func(t *testing.T) {
		machines.Each(t, nil, func(t *testing.T, m *machines.M) {
			sys := m.System()
			name := `"Name":` + strconv.Quote(m.DeclaredMember(t, sys, "Name"))
			const dangling = `"TytoDangling":{"@odata.id":"/redfish/v1/Systems/TytoGone"},`
			const gone = "/redfish/v1/Systems/TytoGone"
			dump := rewritten(t, m.Crawl(t, fixtures.CrawlDir), map[string]func([]byte) []byte{
				sys: func(b []byte) []byte {
					if !bytes.Contains(b, []byte(name)) {
						t.Fatalf("the system body has no %s to retype", name)
					}
					b = bytes.Replace(b, []byte(name), []byte(`"Name":7`), 1)
					return append([]byte("{"+dangling), b[1:]...)
				},
			})
			table := m.Families(t)
			r := replaying(t, importedAs(t, dump, m.Machine.Family, table), table)
			want, _ := r.store.Resource(sys)
			got := r.fetch(t, "GET", sys)
			asCaptured(t, "GET "+sys, got, want)
			if !bytes.Contains(got.Body, []byte(dangling)) || !bytes.Contains(got.Body, []byte(`"Name":7`)) {
				t.Errorf("GET %s lost a defect: %q", sys, got.Body)
			}
			// A dangling link is no repaired one: its target answers as any other path the capture lacks.
			miss, other := r.fetch(t, "GET", gone), r.fetch(t, "GET", sys+"/TytoOther")
			missType, _ := value(miss.Headers, "Content-Type")
			otherType, _ := value(other.Headers, "Content-Type")
			if miss.Status != 404 || other.Status != 404 || missType != otherType {
				t.Errorf("GET the dangling %s = %d (%q), another absent path %d (%q), want alike 404s", gone, miss.Status,
					missType, other.Status, otherType)
			}
		})
		// A link whose target the capture holds as a failure answers with that failure.
		c := newCraftedForms(t)
		f := failureAt(t, c.r.store, c.failed)
		asCaptured(t, "GET the failing "+c.failed, c.r.fetch(t, "GET", c.failed), f)
	})
}

// levelsDump is the artificial unit whose active image is named image, imported as the levels family, which the test
// roost holds.
func levelsDump(t *testing.T, table profile.Table, image string) *importer.Store {
	t.Helper()
	s, _, err := importer.Import(nodetest.LevelsDump(t, image), importer.Options{Family: "levels", Families: table})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// Which profile a capture is served on is chosen by the key its family reads from the BMC image's name: the line, the
// channel and the level, each as text. A key the family lists is served on its row; any other is served on the
// family's defaults and listed unvalidated.
func TestProfileSelection(t *testing.T) {
	t.Parallel()
	t.Run("T-REPLAY-217", func(t *testing.T) {
		table := local.TestRoost(t)
		member := "/redfish/v1/Managers/TytoAbsent"
		for _, c := range []struct {
			name, image        string
			unvalidated, why   string
			memberForm, absent importer.BodyClass
			code               string
		}{
			{"reference", "IMG-ALPHA-STD-L1.bin", "", "", importer.FormEmpty, importer.FormHTML, "Base.1.1.GeneralError"},
			{"other channel", "IMG-ALPHA-OEM-L1.bin", "", "", importer.FormHTML, importer.FormRedfish, "Base.1.1.GeneralError"},
			{"other line", "IMG-BETA-STD-L1.bin", "", "", importer.FormRedfish, importer.FormHTML, "Base.1.1.0.GeneralError"},
			// The level is read as text: L01 is numerically a level the family lists, and textually none.
			{"unknown level", "IMG-ALPHA-STD-L01.bin", "levels ALPHA STD L01", "no profile", importer.FormHTML,
				importer.FormHTML, "Base.1.1.GeneralError"},
			{"no key", "IMG-unparsable.bin", "levels", "no BMC image", importer.FormHTML, importer.FormHTML,
				"Base.1.1.GeneralError"},
			{"a line the family does not list", "IMG-GAMMA-STD-L1.bin", "levels GAMMA STD L1", "no profile", importer.FormHTML,
				importer.FormHTML, "Base.1.1.GeneralError"},
		} {
			r := replaying(t, levelsDump(t, table, c.image), table)
			got := r.fetch(t, "GET", member)
			if form := servedForm(got); got.Status != 404 || form != c.memberForm {
				t.Errorf("%s: GET %s = %d in form %q, want 404 in %q", c.name, member, got.Status, form, c.memberForm)
			}
			if got := r.fetch(t, "GET", nodetest.LevelsSystem+"/TytoAbsent"); servedForm(got) != c.absent {
				t.Errorf("%s: an unknown path is answered in form %q, want %q", c.name, servedForm(got), c.absent)
			}
			if code, _ := errorObject(t, r.fetch(t, "PATCH", nodetest.LevelsSystem, "{}").Body); code != c.code {
				t.Errorf("%s: a refused write has code %q, want %q", c.name, code, c.code)
			}
			var rows []struct{ Controller, Key, Why string }
			testkit.Must(t, json.Unmarshal(statusBlock(t, r.n)["unvalidated"], &rows))
			switch {
			case c.unvalidated == "" && len(rows) != 0:
				t.Errorf("%s: unvalidated %+v, want none", c.name, rows)
			case c.unvalidated != "" && (len(rows) != 1 || rows[0].Key != c.unvalidated || rows[0].Controller != "bmc" ||
				!strings.Contains(rows[0].Why, c.why) || !strings.Contains(rows[0].Why, "family defaults")):
				t.Errorf("%s: unvalidated %+v, want the BMC's key %q, %s, on the family defaults", c.name, rows,
					c.unvalidated, c.why)
			}
		}
	})
}

// servedForm is the class of a served failure's body.
func servedForm(resp *wire.Response) importer.BodyClass {
	ct, _ := value(resp.Headers, "Content-Type")
	switch {
	case len(resp.Body) == 0:
		return importer.FormEmpty
	case strings.HasPrefix(ct, "text/html"):
		return importer.FormHTML
	case strings.HasPrefix(ct, "application/json"):
		return importer.FormRedfish
	}
	return importer.FormOther
}
