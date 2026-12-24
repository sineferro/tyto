// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/admission"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/internal/rfbody"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/view/https"
	"github.com/sineferro/tyto/view/ipmi"
)

// closing is a listener that notes its Close.
type closing struct {
	net.Listener
	closed bool
}

func (c *closing) Close() error {
	c.closed = true
	return c.Listener.Close()
}

func TestNew(t *testing.T) {
	t.Run("a node missing a setting or with an address it cannot use is refused", func(t *testing.T) {
		for name, edit := range map[string]func(*rig){
			"no admin token":          func(c *rig) { c.AdminToken = "" },
			"a short admin token":     func(c *rig) { c.AdminToken = adminSecret[1:] },
			"no admin address":        func(c *rig) { c.AdminAddr = "" },
			"no capture":              func(c *rig) { c.Capture = nil },
			"a bad Redfish address":   func(c *rig) { c.RedfishAddr = "127.0.0.1:http-ish" },
			"a bad admin address":     func(c *rig) { c.AdminAddr = "nonsense" },
			"no Redfish address":      func(c *rig) { c.RedfishAddr = "" },
			"a socket in no such dir": func(c *rig) { c.AdminAddr = "unix:" + filepath.Join(socketDir(t), "x", "a.sock") },
		} {
			cfg := rootCfg(t, testkit.Loopback())
			edit(&cfg)
			if n, err := cfg.New(t, clock.NewDriven(epoch)); err == nil || n != nil {
				t.Errorf("%s: New = %v, %v; want a refusal", name, n, err)
			}
		}
	})
	t.Run("a refused node closes what it bound", func(t *testing.T) {
		var bound []*closing
		kept := func(bind func(network, addr string) (net.Listener, error)) func(network, addr string) (net.Listener, error) {
			return func(network, addr string) (net.Listener, error) {
				ln, err := bind(network, addr)
				if err != nil {
					return nil, err
				}
				c := &closing{Listener: ln}
				bound = append(bound, c)
				return c, nil
			}
		}
		was, wasShared := listen, listenShared
		listen, listenShared = kept(was), kept(wasShared)
		t.Cleanup(func() { listen, listenShared = was, wasShared })
		if _, err := rootCfg(t, "nonsense").New(t, clock.NewDriven(epoch)); err == nil {
			t.Fatal("New with a bad admin address succeeded")
		}
		if len(bound) != 1 || !bound[0].closed {
			t.Errorf("New bound %d listeners and left them open, want the Redfish one bound and closed", len(bound))
		}
	})
}

// servedOf is res served on its own clock until the test ends, as one node or as replicas of one deployment.
func servedOf(t *testing.T, res *admission.Resolved, replicas int) []*replay {
	t.Helper()
	cfg := rig{RedfishAddr: testkit.Loopback(), AdminAddr: testkit.Loopback(), AdminToken: adminSecret,
		Accounts: []controller.Account{replayAccount}, Seed: []byte("modelled")}.config()
	nodes, err := Bind(res, cfg, Replicas{Count: replicas, Deployment: "deployment-defects", Deployed: true},
		clock.NewDriven(epoch))
	if err != nil {
		t.Fatal(err)
	}
	var out []*replay
	for _, n := range nodes {
		nodetest.Serving(t, n)
		out = append(out, &replay{n: n, client: wireClient(t, n.RedfishAddr().String()), account: replayAccount})
	}
	return out
}

// captured defects, by the row of run validity that names each.
func rowsOf(r *replay) (rows []string) {
	for _, s := range r.n.Validity().Source {
		if s.Name == "captured defect" {
			rows = append(rows, s.Controller+": "+s.Value.(string)+" from "+s.From)
		}
	}
	return rows
}

// A resource of the capture whose body holds a member the model binds is bound when it is strict, and bound by nothing
// when it is a declared defect.
func TestCapturedDefectModel(t *testing.T) {
	t.Parallel()
	const inlet = "/redfish/v1/Chassis/1/Sensors/Inlet"
	const block = "    build: Sensor\n    version: v1_14_0\n" +
		"    body: {Name: Inlet Temp, ReadingType: Temperature, Reading: 24.5, ReadingUnits: Cel,\n" +
		"      Chassis: {\"@odata.id\": /redfish/v1/Chassis/1}}\n"
	ms, err := machines.Of(machines.Own(t))
	testkit.Must(t, err)
	var strict string
	for _, m := range ms {
		if m.Name != "relay" {
			continue
		}
		x, err := m.Machine.Expand(nil)
		testkit.Must(t, err)
		for _, rec := range machines.Records(x) {
			if rec.Path == inlet {
				strict = string(rec.Body)
			}
		}
	}
	if strict == "" {
		t.Fatal("the relay machine serves no inlet sensor")
	}
	asText := func(text string) machines.Change {
		return machines.Replace("machines/relay.yaml", block, "    contentType: application/json\n    text: '"+text+"'\n")
	}
	const stated = "platforms/relay/controllers/bmc/L1.yaml"
	unstated := machines.Replace(stated,
		"  - {at: \"/redfish/v1/Chassis/1/Sensors/Inlet#/Reading\", source: \"q:chassis.inlet0\"}\n", "")
	declared := machines.Replace(relaySet, "captures: [{machine: relay,",
		"captures: [{machine: relay, defects: ["+defect(inlet, "duplicate-name")+"],")
	broken := strings.TrimSuffix(strict, "}") + `,"Name":"again"}`
	bound := func(t *testing.T, dir string) (rows []string, r *replay) {
		t.Helper()
		res, err := resolved(t, dir, "relay")
		if err != nil {
			t.Fatalf("Resolve = %v", err)
		}
		r = servedOf(t, res, 1)[0]
		for _, row := range r.n.model.b.Rows {
			if row.Path == inlet {
				rows = append(rows, row.Place())
			}
		}
		return rows, r
	}
	t.Run("T-MODEL-244", func(t *testing.T) {
		if control, _ := bound(t, machines.Crafted(t, asText(strict), unstated)); len(control) == 0 {
			t.Fatal("a strict body of the sensor binds no row: the case proves nothing")
		}
		t.Run("the model binds nothing at a defect's path, and run validity lists the row", func(t *testing.T) {
			rows, r := bound(t, machines.Crafted(t, asText(broken), unstated, declared))
			if len(rows) != 0 {
				t.Errorf("the model binds %v at the defect's path", rows)
			}
			if got := rowsOf(r); !slices.Equal(got, []string{"bmc: " + inlet + " duplicate-name from capture"}) {
				t.Errorf("run validity lists %q, want the defect once", got)
			}
			if got := r.fetch(t, "GET", inlet); got.Status != 200 || string(got.Body) != broken {
				t.Errorf("GET = %d %q, want the captured bytes", got.Status, got.Body)
			}
			// What the model derives from reads members leniently, so the defect is kept from it, not only refused by it.
			for _, in := range inputsOf(r.n.res, r.n.tree).Resources {
				if in.Path == inlet {
					t.Error("the model derives from the defect's body")
				}
			}
		})
		t.Run("a stated row at a defect's path refuses the reference that declares it", func(t *testing.T) {
			res, err := resolved(t, machines.Crafted(t, asText(broken), declared), "relay")
			var ref *admission.Refusal
			if !errors.As(err, &ref) || ref.Kind != admission.KindReference || ref.Where != relaySet || res != nil {
				t.Errorf("Resolve = %v (resolved %v), want the reference at %s refused", err, res != nil, relaySet)
			}
		})
	})
}

// expanding is a capture of one expand of the resource at /d, whose body is a Thing's, a declared defect where defect is
// set.
type expanding struct{ defect bool }

func (e expanding) Resource(path string) (controller.Resource, bool) {
	return controller.Resource{Status: 200, Defect: e.defect,
		Body: []byte(`{"@odata.type":"#Thing.v1_0_0.Thing","Name":"a","Name":"b"}`)}, path == "/d"
}
func (expanding) NotReady(string) ([]byte, bool) { return nil, false }
func (expanding) Relayed(string) bool            { return false }
func (expanding) Asked(string, string) (controller.Resource, bool) {
	return controller.Resource{}, false
}
func (expanding) Conditional(string, string) (controller.Resource, bool) {
	return controller.Resource{}, false
}
func (expanding) Expands() []controller.QueryAnswer {
	return []controller.QueryAnswer{{Path: "/d", Query: "$expand=.", Answer: controller.Resource{Status: 200}}}
}

// The depth a captured expand reaches is the capture's, unless the expanded resource is a defect, whose type is unread.
func TestCapturedDefectReached(t *testing.T) {
	t.Parallel()
	rules := map[string]profile.Value[profile.Expansion]{"Thing": {V: profile.Expansion{Levels: 1}, From: profile.Manual}}
	for defect, want := range map[bool]profile.From{false: profile.Capture, true: profile.Manual} {
		if got := reached(rules, expanding{defect}); got["Thing"].From != want {
			t.Errorf("defect %v: the depth is from %v, want %v", defect, got["Thing"].From, want)
		}
	}
}

// relayExpandRefusal is the refusal the relayed controller's profile gives an expand of kind it does not serve.
func relayExpandRefusal(p profile.Profile, kind string) profile.Refusal {
	if e, ok := relayOf(p).Queries.Expand[kind]; ok {
		return e.V.Refusal
	}
	return relayOf(p).Queries.Expand[""].V.Refusal
}

// synthesised fails unless the expand of ACC_n's Ports is built as any expand is, from the captured bodies.
func synthesised(t *testing.T, r *replay, n int) {
	t.Helper()
	ports := resourceAt(t, r.store, qryLinkSet(n)).Body
	expandsAs(t, r, qryLinkSet(n)+"?"+levelsTwo, wantInlined(t, r.store, ports, 2), relayedAs(r))
}

// notSynthesised fails unless the expand of ACC_n's Ports gets the profile's answer to an unsupported expand.
func notSynthesised(t *testing.T, what string, r *replay, n int) {
	t.Helper()
	refusedAs(t, what+": GET ACC_"+strconv.Itoa(n)+"'s Ports expand", r.fetch(t, "GET", qryLinkSet(n)+"?"+levelsTwo),
		relayOf(r.profile).Errors, relayExpandRefusal(r.profile, "PortCollection"))
}

// withExpands serves the reference records with a captured Ports expand per ACC_ expands names, each inlined from the
// captured bodies as the capture holds them, after edit has changed the records and the expands.
func withExpands(t *testing.T, edit func(recs []answerer.Record, expands map[int][]byte)) *replay {
	t.Helper()
	return expandsOn(t, nil, edit)
}

// qryChecked is qryServed with the relay's Ports expand served only where every captured one of its bodies is rebuilt.
func qryChecked(t *testing.T) profile.Table {
	relay := servedQueries(3)
	relay.Expand["PortCollection"] = manual(profile.Expansion{Levels: 3, Checked: true,
		Refusal: redfishRefusal(501, "QueryNotSupportedOnResource")})
	return qryQueries(t, servedQueries(3), relay)
}

// expandsOn is withExpands on the reference records as reshape leaves it, the first expand built after it.
func expandsOn(t *testing.T, reshape func([]answerer.Record) []answerer.Record,
	edit func(recs []answerer.Record, expands map[int][]byte)) *replay {
	t.Helper()
	path := qryDump(t)
	if reshape != nil {
		path = redumped(t, path, reshape)
	}
	ref := qryImport(t, path)
	expands := map[int][]byte{1: wantInlined(t, ref, resourceAt(t, ref, qryLinkSet(1)).Body, 2)}
	dump := redumped(t, path, func(recs []answerer.Record) []answerer.Record {
		head := recs[recordAt(t, recs, qryLinkSet(1))].Headers
		edit(recs, expands)
		for n, b := range expands {
			recs = append(recs, answerer.Record{Path: qryLinkSet(n) + "?" + levelsTwo, Status: 200, Headers: head, Body: b})
		}
		return recs
	})
	return replaying(t, qryImport(t, dump), qryChecked(t))
}

// moved renames the records at paths, so the capture holds no body there.
func moved(recs []answerer.Record, paths ...string) {
	for i := range recs {
		if slices.Contains(paths, recs[i].Path) {
			recs[i].Path += "Gone"
		}
	}
}

var (
	rxBytes = regexp.MustCompile(`"RXBytes":([0-9]+)`)
	txBytes = regexp.MustCompile(`"TXBytes":([0-9]+)`)
	speed   = regexp.MustCompile(`"CurrentSpeedGbps":([0-9.]+)`)
)

// rewrite changes the first number re matches in b as change gives it.
func rewrite(t *testing.T, b []byte, re *regexp.Regexp, change func(string) string) []byte {
	t.Helper()
	m := re.FindSubmatchIndex(b)
	if m == nil {
		t.Fatalf("no match for %s in the expand", re)
	}
	return slices.Concat(b[:m[2]], []byte(change(string(b[m[2]:m[3]]))), b[m[3]:])
}

func counterPlus(t *testing.T, delta int64) func(string) string {
	return func(digits string) string {
		n, err := strconv.ParseInt(digits, 10, 64)
		testkit.Must(t, err)
		return strconv.FormatInt(n+delta, 10)
	}
}

// reshaped is the expand with its members as change leaves them, joined as the relay writes them.
func reshaped(t *testing.T, expand []byte, change func([]json.RawMessage) []json.RawMessage) []byte {
	t.Helper()
	out, ok := spliceMember(expand, "Members", func(arr []byte) ([]byte, bool) {
		var members []json.RawMessage
		if json.Unmarshal(arr, &members) != nil {
			return nil, false
		}
		parts := make([][]byte, 0, len(members))
		for _, m := range change(members) {
			parts = append(parts, m)
		}
		return slices.Concat([]byte("["), bytes.Join(parts, []byte(",")), []byte("]")), true
	})
	if !ok {
		t.Fatal("the expand has no Members")
	}
	return out
}

// failingAs is the record at p answering status with body, in the head of a record failing as kind does: "redfish"
// the BMC's error head, "html" its page head, "empty" its empty head.
func failingAs(t *testing.T, recs []answerer.Record, p string, status int, kind string, body []byte) {
	t.Helper()
	var head []answerer.Header
	for _, rec := range recs {
		ct := ""
		for _, h := range rec.Headers {
			if strings.EqualFold(h.Name, "Content-Type") {
				ct = h.Value
			}
		}
		if rec.Status/100 == 2 || head != nil {
			continue
		}
		switch {
		case kind == "redfish" && strings.HasPrefix(ct, "application/json"),
			kind == "html" && strings.HasPrefix(ct, "text/html"),
			kind == "empty" && ct == "" && len(rec.Body) == 0:
			head = rec.Headers
		}
	}
	if head == nil && kind == "html" {
		head = []answerer.Header{{Name: "Content-Type", Value: "text/html"}, {Name: "Content-Length", Value: "0"}}
	}
	if head == nil {
		t.Fatalf("the dump holds no %s failure to take a head from", kind)
	}
	recs[recordAt(t, recs, p)] = answerer.Record{Path: p, Status: status, Headers: head, Body: body}
}

// notFoundBody is a synthetic Redfish not-found error.
var notFoundBody = []byte(`{"error":{"code":"Base.1.4.0.GeneralError","message":"Synthetic.",` +
	`"@Message.ExtendedInfo":[{"MessageId":"Base.1.4.ResourceNotFound","Severity":"Critical","Resolution":"None.",` +
	`"Message":"Synthetic.","MessageArgs":[],"RelatedProperties":[]}]}}`)

func qryLink(n, l int) string { return fmt.Sprintf("%s/Link_%d", qryLinkSet(n), l) }

func TestSynthesis(t *testing.T) {
	t.Parallel()
	t.Run("T-REPLAY-215", func(t *testing.T) {
		// The probes hold the expand of one ACC_'s Ports; the others are built from their own bodies.
		r := replaying(t, qryProbed(t), qryChecked(t))
		p, ok := probeAnswers(t, r.store)["ports-expand-2"]
		if !ok {
			t.Fatal("the capture holds no Ports expand")
		}
		if want := wantInlined(t, r.store, resourceAt(t, r.store, p.Target).Body, 2); !bytes.Equal(want, p.Answer.Body) {
			t.Fatal("the captured expand is not its bodies inlined: the fixture and the rule disagree")
		}
		asCaptured(t, "GET the captured expand", r.fetch(t, "GET", p.Target+"?"+levelsTwo), *p.Answer)
		others := 0
		for n := 1; n <= qryAccels; n++ {
			if qryLinkSet(n) != p.Target {
				others++
				synthesised(t, r, n)
			}
		}
		if others != qryAccels-1 {
			t.Fatalf("the probe aims at %s, not one of the rig's accelerators", p.Target)
		}
		// Once the captured expand checks, a Ports expand is built at any level and of any kind the profile serves,
		// and refused past them; so is a sibling ACC_'s processor expand, which is never checked.
		other := 2
		if qryLinkSet(2) == p.Target {
			other = 3
		}
		coll := resourceAt(t, r.store, qryLinkSet(other)).Body
		for q, want := range map[string][]byte{
			levelsOne: wantInlined(t, r.store, coll, 1), "$expand=.($levels=3)": wantInlined(t, r.store, coll, 3),
			"$expand=*($levels=2)": wantExpanded(t, r.store, coll, rfbody.Expand{Kind: '*', Levels: 2}, 1<<10),
			"$expand=~($levels=2)": wantExpanded(t, r.store, coll, rfbody.Expand{Kind: '~', Levels: 2}, 1<<10),
		} {
			expandsAs(t, r, qryLinkSet(other)+"?"+q, want, relayedAs(r))
		}
		refusedAs(t, "GET a Ports expand past the profile's levels", r.fetch(t, "GET", qryLinkSet(other)+"?$expand=.($levels=4)"),
			relayOf(r.profile).Errors, relayExpandRefusal(r.profile, "PortCollection"))
		accel := resourceAt(t, r.store, qryAccel(other)).Body
		expandsAs(t, r, qryAccel(other)+"?$expand=.($levels=3)", wantInlined(t, r.store, accel, 3), relayedAs(r))

		// A tree with no captured expand synthesises none.
		notSynthesised(t, "no captured expand", replaying(t, qryRaw(t), qryChecked(t)), 2)

		// From here the records carry the captured expands, so their bodies can be changed.
		kept := withExpands(t, func([]answerer.Record, map[int][]byte) {})
		synthesised(t, kept, 2)
		// Another collection is expanded live, checked against nothing.
		memory := resourceAt(t, kept.store, qryRelayed+"/Memory").Body
		expandsAs(t, kept, qryRelayed+"/Memory?"+levelsTwo, wantInlined(t, kept.store, memory, 2), relayedAs(kept))
		held, ok := kept.store.Query(qryLinkSet(1), levelsTwo)
		if !ok {
			t.Fatal("the dump's expand was not imported as a query")
		}
		asCaptured(t, "GET the dump's captured expand", kept.fetch(t, "GET", qryLinkSet(1)+"?"+levelsTwo), held)

		// A body missing, captured as an error, or no object, stops that ACC_'s synthesis alone.
		broken := withExpands(t, func(recs []answerer.Record, _ map[int][]byte) {
			moved(recs, qryLink(2, 1), qryLink(3, 2)+"/Metrics")
			failingAs(t, recs, qryLink(5, 1), 404, "redfish", notFoundBody)
			failingAs(t, recs, qryLink(6, 2)+"/Metrics", 404, "html", []byte("<html>gone</html>"))
			recs[recordAt(t, recs, qryLink(7, 2))].Body = []byte(`{"Id":"Link_2",`)
		})
		for _, n := range []int{2, 3, 5, 6, 7} {
			notSynthesised(t, "a body missing or failed", broken, n)
		}
		synthesised(t, broken, 4)

		// Counters that advanced between crawl and probe still check; anything else that differs does not.
		advanced := withExpands(t, func(_ []answerer.Record, e map[int][]byte) {
			e[1] = rewrite(t, rewrite(t, e[1], rxBytes, counterPlus(t, 10)), txBytes, counterPlus(t, 10))
		})
		synthesised(t, advanced, 2)
		for name, change := range map[string]func([]byte) []byte{
			"a counter that went back": func(b []byte) []byte { return rewrite(t, b, rxBytes, counterPlus(t, -10)) },
			"a counter in another form": func(b []byte) []byte {
				return rewrite(t, b, txBytes, func(d string) string { return d + ".0" })
			},
			"a reading that grew": func(b []byte) []byte {
				return rewrite(t, b, speed, func(string) string { return "53.126" })
			},
			"a name that differs": func(b []byte) []byte {
				if !bytes.Contains(b, []byte(`"Name":"Link"`)) {
					t.Fatal("the expand holds no port Name of the form the fixture writes")
				}
				return bytes.Replace(b, []byte(`"Name":"Link"`), []byte(`"Name":"Link X"`), 1)
			},
			"a member dropped": func(b []byte) []byte {
				return reshaped(t, b, func(m []json.RawMessage) []json.RawMessage { return m[1:] })
			},
			"members reordered": func(b []byte) []byte {
				return reshaped(t, b, func(m []json.RawMessage) []json.RawMessage {
					m[0], m[1] = m[1], m[0]
					return m
				})
			},
			"members respaced": func(b []byte) []byte {
				if !bytes.Contains(b, []byte("},{")) {
					t.Fatal("the expand's members are not written compactly")
				}
				return bytes.Replace(b, []byte("},{"), []byte("}, {"), 1)
			},
		} {
			off := withExpands(t, func(_ []answerer.Record, e map[int][]byte) { e[1] = change(e[1]) })
			notSynthesised(t, name, off, 2)
			held, _ := off.store.Query(qryLinkSet(1), levelsTwo)
			asCaptured(t, name+": GET the captured expand", off.fetch(t, "GET", qryLinkSet(1)+"?"+levelsTwo), held)
		}

		// The captured ACC_'s own body missing leaves nothing to check against.
		unchecked := withExpands(t, func(recs []answerer.Record, _ map[int][]byte) { moved(recs, qryLink(1, 0)) })
		notSynthesised(t, "the captured ACC_'s body missing", unchecked, 2)

		// Every captured expand must check: one that fails stops synthesis for all.
		two := withExpands(t, func(_ []answerer.Record, e map[int][]byte) {
			ref := qryRaw(t)
			b := wantInlined(t, ref, resourceAt(t, ref, qryLinkSet(2)).Body, 2)
			e[2] = bytes.Replace(b, []byte(`"Name":"Link"`), []byte(`"Name":"Link X"`), 1)
		})
		notSynthesised(t, "one of two captured expands failing", two, 3)
		for _, n := range []int{1, 2} {
			held, ok := two.store.Query(qryLinkSet(n), levelsTwo)
			if !ok {
				t.Fatalf("ACC_%d's captured expand was not imported", n)
			}
			asCaptured(t, "GET a captured expand of two", two.fetch(t, "GET", qryLinkSet(n)+"?"+levelsTwo), held)
		}

		// Ports that link more than their Metrics, as some accelerators' do, have every such link inlined, and the
		// captured expand is checked as built so.
		assembled := func(recs []answerer.Record) []answerer.Record {
			for n := 1; n <= qryAccels; n++ {
				for l := 0; l < qryLinks; l++ {
					port := fmt.Sprintf("%s/Link_%d", qryLinkSet(n), l)
					i := recordAt(t, recs, port)
					recs[i].Body = slices.Concat([]byte(`{"Assembly":{"@odata.id":"`+port+`/Assembly"},`), recs[i].Body[1:])
					recs = append(recs, answerer.Record{Path: port + "/Assembly", Status: 200, Headers: recs[i].Headers,
						Body: []byte(`{"@odata.id":"` + port + `/Assembly","Id":"Assembly","Name":"Port Assembly"}`)})
				}
			}
			return recs
		}
		linked := expandsOn(t, assembled, func([]answerer.Record, map[int][]byte) {})
		if !bytes.Contains(linked.fetch(t, "GET", qryLinkSet(1)+"?"+levelsTwo).Body, []byte(`"Name":"Port Assembly"`)) {
			t.Fatal("the captured expand inlines no port's Assembly")
		}
		synthesised(t, linked, 2)
		// A link with no body captured stops the build.
		unlinked := expandsOn(t, func(recs []answerer.Record) []answerer.Record {
			recs = assembled(recs)
			moved(recs, qryLink(4, 1)+"/Assembly")
			return recs
		}, func([]answerer.Record, map[int][]byte) {})
		notSynthesised(t, "an Assembly missing", unlinked, 4)
		synthesised(t, unlinked, 5)

		// A captured expand too big to rebuild within the node's bounds checks nothing, and is listed as a divergence.
		padded := expandsOn(t, func(recs []answerer.Record) []answerer.Record {
			pad := []byte(`{"TytoPad":"` + strings.Repeat("p", expandBytes/2) + `",`)
			for l := 0; l < qryLinks; l++ {
				i := recordAt(t, recs, fmt.Sprintf("%s/Link_%d/Metrics", qryLinkSet(1), l))
				recs[i].Body = slices.Concat(pad, recs[i].Body[1:])
			}
			return recs
		}, func([]answerer.Record, map[int][]byte) {})
		notSynthesised(t, "a captured expand past the bounds", padded, 2)
		if d := divergences(padded); d != 1 {
			t.Errorf("a check refused at the bounds lists %d divergences, want 1", d)
		}
		if d := divergences(kept); d != 0 {
			t.Errorf("a check within the bounds lists %d divergences", d)
		}
	})
}

// actless carries no write to the machine.
type actless struct{}

func (actless) Act(string, []controller.Property, machine.Instant) machine.Act { return nil }

// TestRequestsDroppedAcrossLives pins that a restart counts the log it empties as dropped.
func TestRequestsDroppedAcrossLives(t *testing.T) {
	t.Parallel()
	t.Run("a restart counts the log it empties", func(t *testing.T) {
		machines.Sample(t, []string{machines.Platform}, func(t *testing.T, m *machines.M) {
			r := firstModelled(t, m)
			for range 20 {
				r.fetch(t, "GET", "/redfish/v1/EvidenceOfAProbe")
			}
			before := accounted(t, r.n)
			if err := r.n.relive(); err != nil {
				t.Fatal(err)
			}
			if got := accounted(t, r.n); len(r.n.requests()) != 0 || got != before {
				t.Errorf("after a restart %d requests are logged or counted, %d logged; want the %d before, none logged",
					got, len(r.n.requests()), before)
			}
		})
	})
}

// TestConnectionCaps holds the caps that platform data is judged by to those the listeners keep.
func TestConnectionCaps(t *testing.T) {
	if https.DefaultConns != platform.DefaultConns || https.MaxConns != platform.MaxConns {
		t.Errorf("the listener keeps %d and %d, platform data states %d and %d", https.DefaultConns, https.MaxConns,
			platform.DefaultConns, platform.MaxConns)
	}
	if ipmi.DefaultSessions != platform.DefaultSessions {
		t.Errorf("the IPMI server keeps %d sessions, platform data states %d", ipmi.DefaultSessions, platform.DefaultSessions)
	}
}
