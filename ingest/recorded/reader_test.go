// SPDX-License-Identifier: BSD-3-Clause

package recorded

import (
	"bytes"
	"path"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/roost/characterize/importer"
	"github.com/sineferro/roost/format/capdir"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/testing/fixtures"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/controller"
)

// extra is a store with more query answers and probes than it imported.
type extra struct {
	*importer.Store
	queries []importer.Resource
	probes  []importer.Probe
}

func (e extra) Queries() []importer.Resource { return append(e.Store.Queries(), e.queries...) }

func (e extra) Probes() []importer.Probe { return append(e.Store.Probes(), e.probes...) }

func answered(path, query string, status int) importer.Resource {
	return importer.Resource{Path: path, Query: query, Status: status, Body: []byte(`{"Id":"x"}`)}
}

// Each controller reads what it answered; the BMC, which inlines the relayed controller's answers, reads those too.
func TestReaderOwners(t *testing.T) {
	machines.Each(t, []string{"relay"}, readerOwners)
}

// notReadyID is a not-ready error whose MessageId a family may tell its relay's answer by.
var notReadyID = []byte(`{"error":{"code":"x","message":"not ready",` +
	`"@Message.ExtendedInfo":[{"MessageId":"Synthetic.NotReady"}]}}`)

func readerOwners(t *testing.T, m *machines.M) {
	native, relayed, relayedRes := m.System(), m.Relayed(0), m.Behind("Processor", 0)
	ports, bmcColl := path.Dir(m.Ports(0)), path.Dir(m.Path("Sensor", 0))
	famBody := notReadyOf(t, m)
	bareBody := []byte(`{"error":{"code":"x"}}`)
	scriptedBody := []byte(`{"error": {"code": "Base.1.12.ServiceNotReady", "message": "The service is not ready."}}`)
	planted := map[string]struct {
		status int
		body   []byte
		html   bool
	}{
		native + "/TytoNotReady": {503, notReadyID, false}, relayed + "/TytoNotReady": {503, notReadyID, false},
		native + "/TytoEmpty": {503, nil, false}, relayed + "/TytoEmpty": {503, nil, false},
		relayed + "/TytoFamily": {503, famBody, false}, relayed + "/TytoBlank": {503, []byte("\r\n"), false},
		relayed + "/TytoPage": {503, notReadyID, true}, relayed + "/TytoHTML": {503, []byte("<html></html>"), true},
		relayed + "/TytoUnmarked": {503, notFoundBody, false}, relayed + "/TytoOther": {500, notReadyID, false},
		relayed + "/TytoOtherEmpty": {500, nil, false}, relayed + "/TytoBare": {503, bareBody, false},
		relayed + "/TytoScripted": {503, scriptedBody, false},
	}
	s := importedAs(t, redumped(t, m.Capture(t, fixtures.CrawlDir, m.Tree(t)), func(recs []answerer.Record) []answerer.Record {
		for p, f := range planted {
			// Each failure bears the head of the controller whose tree it is under.
			head := slices.Clone(recs[recordAt(t, recs, native)].Headers)
			if strings.HasPrefix(p, relayed) {
				head = slices.Clone(recs[recordAt(t, recs, relayedRes)].Headers)
			}
			for i, h := range head {
				if f.html && strings.EqualFold(h.Name, "Content-Type") {
					head[i].Value = "text/html"
				}
			}
			recs = append(recs, answerer.Record{Path: p, Status: f.status, Headers: head, Body: f.body})
		}
		return recs
	}), m.Machine.Family, m.Families(t))
	notModified := importer.Resource{Path: "/redfish/v1/", Status: 304}
	tr := New(extra{
		Store: s,
		queries: []importer.Resource{answered(native, "$select=Id", 200), answered(relayedRes, "$select=Id", 200),
			answered(ports, levelsTwo, 200), answered(bmcColl, levelsOne, 200),
			answered(ports, levelsTwo+"&$top=1", 200), answered(ports, levelsTwo+"&tyto=1", 200)},
		probes: []importer.Probe{
			{ID: "root-if-none-match", Target: "/redfish/v1/", Outcome: "sent", Tag: `"t1"`, Answer: &notModified},
			{ID: "only", Target: "/redfish/v1/", Outcome: "sent", Tag: `"t2"`, Answer: &notModified},
		},
	})
	relayID := relayIDOf(t, m)
	fam, _ := m.Families(t).Select(profile.Key{Family: m.Machine.Family})
	famMatch := fam.Relays[string(relayID)].NotReadyMatch.V
	forms := formOf(relayID, notReadyID, profile.ByMessageID)
	bmc, rel := tr.Reader(answerer.BMC, forms), tr.Reader(relayID, forms)

	t.Run("resources", func(t *testing.T) {
		if _, ok := bmc.Resource(native); !ok {
			t.Error("the BMC does not read its own resource")
		}
		if _, ok := bmc.Resource(relayedRes); !ok {
			t.Error("the BMC does not read a relayed resource")
		}
		if _, ok := rel.Resource(relayedRes); !ok {
			t.Error("the relay does not read its own resource")
		}
		if _, ok := rel.Resource(native); ok {
			t.Error("the relay reads a BMC resource")
		}
	})
	// What each reader reads as the relay's not-ready answer, of the BMC's and the relay's, by each way of telling it.
	t.Run("the relay's not-ready answer", func(t *testing.T) {
		type reads struct{ bmc, rel bool }
		for _, c := range []struct {
			name, path     string
			byID, byStatus reads
		}{
			{"the BMC's own, bearing the MessageId", native + "/TytoNotReady", reads{true, false}, reads{false, false}},
			{"the relay's, bearing the MessageId", relayed + "/TytoNotReady", reads{true, true}, reads{false, false}},
			{"the relay's, with no body", relayed + "/TytoEmpty", reads{false, false}, reads{true, true}},
			{"the BMC's own, with no body", native + "/TytoEmpty", reads{false, false}, reads{false, false}},
			{"with a body of blank space", relayed + "/TytoBlank", reads{false, false}, reads{false, false}},
			{"in a page bearing the MessageId", relayed + "/TytoPage", reads{false, false}, reads{false, false}},
			{"in a page with a body", relayed + "/TytoHTML", reads{false, false}, reads{false, false}},
			{"another 503 error", relayed + "/TytoUnmarked", reads{false, false}, reads{false, false}},
			{"not a 503, bearing the MessageId", relayed + "/TytoOther", reads{false, false}, reads{false, false}},
			{"not a 503, with no body", relayed + "/TytoOtherEmpty", reads{false, false}, reads{false, false}},
			{"a resource", relayedRes, reads{false, false}, reads{false, false}},
			{"a 503 with no MessageId", relayed + "/TytoBare", reads{false, false}, reads{false, false}},
			{"a 503 of the service-not-ready code with no MessageId", relayed + "/TytoScripted", reads{false, false},
				reads{false, false}},
		} {
			for _, mode := range []struct {
				name  string
				match profile.Match
				mark  []byte
				want  reads
			}{{"by MessageId", profile.ByMessageID, notReadyID, c.byID}, {"by status", profile.ByStatus, famBody, c.byStatus}} {
				for who, r := range map[string]struct {
					id   answerer.ID
					want bool
				}{"BMC": {answerer.BMC, mode.want.bmc}, "relay": {relayID, mode.want.rel}} {
					got, ok := tr.Reader(r.id, formOf(relayID, mode.mark, mode.match)).NotReady(c.path)
					if ok != r.want {
						t.Errorf("%s, %s: the %s reads it %v, want %v", mode.name, c.name, who, ok, r.want)
					}
					if ok && len(got) == 0 && mode.match == profile.ByStatus {
						t.Errorf("%s, %s: the %s reads it as no body", mode.name, c.name, who)
					}
				}
			}
		}
	})
	t.Run("by status, the answer is the family's body, and a family with none has no such answer", func(t *testing.T) {
		for name, c := range map[string]struct {
			mark []byte
			ok   bool
		}{"the family's body": {famBody, true}, "another error": {notFoundBody, true}, "no body": {nil, false}} {
			got, ok := tr.Reader(relayID, formOf(relayID, c.mark, profile.ByStatus)).NotReady(relayed + "/TytoEmpty")
			if ok != c.ok || ok && !bytes.Equal(got, c.mark) {
				t.Errorf("%s: an empty 503 is read as the relay's not-ready answer %v, as %q; want %v", name, ok, got, c.ok)
			}
		}
	})
	t.Run("the family's own way of telling its not-ready answer reads it", func(t *testing.T) {
		if famMatch == profile.ByStatus {
			got, ok := tr.Reader(relayID, formOf(relayID, famBody, famMatch)).NotReady(relayed + "/TytoEmpty")
			if !ok || !bytes.Equal(got, famBody) {
				t.Errorf("the family tells it by status, and its relay's empty 503 is read %v, as %q", ok, got)
			}
			return
		}
		if messageID(famBody) == "" {
			t.Fatal("the family tells it by MessageId, and its not-ready body names none")
		}
		if _, ok := tr.Reader(relayID, formOf(relayID, famBody, famMatch)).NotReady(relayed + "/TytoFamily"); !ok {
			t.Error("the family's own not-ready body is not read as its relay's not-ready answer")
		}
	})
	t.Run("by MessageId, the answer is the one bearing the family's MessageId", func(t *testing.T) {
		id := messageID(notReadyID)
		withID := func(text, extra string) []byte {
			return []byte(`{"error":{"code":"x","message":` + strconv.Quote(text) + extra +
				`,"@Message.ExtendedInfo":[{"MessageId":` + strconv.Quote(id) + `}]}}`)
		}
		for name, mark := range map[string][]byte{"the same text": notReadyID, "another message": withID("else", ""),
			"extra fields": withID("else", `,"extra":1`)} {
			if _, ok := tr.Reader(relayID, formOf(relayID, mark, profile.ByMessageID)).NotReady(relayed + "/TytoNotReady"); !ok {
				t.Errorf("%s: a family body with the captured MessageId is not read as the relay's not-ready error", name)
			}
		}
		// A family giving its relay no body, one without a MessageId, or another MessageId, reads none as one.
		other := bytes.ReplaceAll(notReadyID, []byte(id), []byte(id+"Other"))
		for name, mark := range map[string][]byte{"no body": nil, "no MessageId": bareBody,
			"another MessageId": other, "another error": notFoundBody} {
			for _, c := range []answerer.ID{answerer.BMC, relayID} {
				for _, p := range []string{relayed + "/TytoNotReady", relayed + "/TytoBare"} {
					if _, ok := tr.Reader(c, formOf(relayID, mark, profile.ByMessageID)).NotReady(p); ok {
						t.Errorf("%s: the %s's reader reads %s as the relay's not-ready error", name, c, p)
					}
				}
			}
		}
	})
	t.Run("captured answers to a query", func(t *testing.T) {
		for _, c := range []struct {
			path, raw string
			bmc, rel  bool
		}{
			{native, "$select=Id", true, false}, {relayedRes, "$select=Id", true, true},
			{relayedRes, "%24select=Id", true, true}, {relayedRes, "$select=Name", false, false},
		} {
			if _, ok := bmc.Asked(c.path, c.raw); ok != c.bmc {
				t.Errorf("%s?%s: the BMC reads it %v, want %v", c.path, c.raw, ok, c.bmc)
			}
			if _, ok := rel.Asked(c.path, c.raw); ok != c.rel {
				t.Errorf("%s?%s: the relay reads it %v, want %v", c.path, c.raw, ok, c.rel)
			}
		}
	})
	t.Run("captured expands are each controller's own", func(t *testing.T) {
		paths := func(qs []controller.QueryAnswer) []string {
			var out []string
			for _, q := range qs {
				out = append(out, q.Path+"?"+q.Query)
			}
			return out
		}
		if got := paths(rel.Expands()); !slices.Equal(got, []string{ports + "?" + levelsTwo}) {
			t.Errorf("the relay's captured expands are %q", got)
		}
		if got := paths(bmc.Expands()); !slices.Equal(got, []string{bmcColl + "?" + levelsOne}) {
			t.Errorf("the BMC's captured expands are %q", got)
		}
	})
	t.Run("the conditional probe", func(t *testing.T) {
		for _, c := range []struct {
			path, tag string
			bmc, rel  bool
		}{
			{"/redfish/v1", `"t1"`, true, false}, {"/redfish/v1/", `"t1"`, true, false},
			{"/redfish/v1", `"t2"`, false, false}, {"/redfish/v1", "", false, false}, {native, `"t1"`, false, false},
		} {
			if _, ok := bmc.Conditional(c.path, c.tag); ok != c.bmc {
				t.Errorf("%s with %q: the BMC answers it %v, want %v", c.path, c.tag, ok, c.bmc)
			}
			if _, ok := rel.Conditional(c.path, c.tag); ok != c.rel {
				t.Errorf("%s with %q: the relay answers it %v, want %v", c.path, c.tag, ok, c.rel)
			}
		}
	})
}

// formOf is the not-ready form of relay id as a reader holds it.
func formOf[B string | []byte](id answerer.ID, body B, match profile.Match) map[answerer.ID]NotReady {
	return map[answerer.ID]NotReady{id: {[]byte(body), match}}
}

// counting is a store that counts how often its probes are asked for, each a copy of every one.
type counting struct {
	extra
	asked *int
}

func (c counting) Probes() []importer.Probe {
	*c.asked++
	return c.extra.Probes()
}

// A conditional request is answered from what the tree kept of the probes, however many it holds: a replica's store
// rewrites every one each time it is asked for them.
func TestConditionalAsksNoProbes(t *testing.T) {
	m := machines.Named(t, "plain")
	notModified := importer.Resource{Path: "/redfish/v1/", Status: 304}
	asked := 0
	s := counting{extra{Store: storeOf(t, m, fixtures.CaptureDir), probes: []importer.Probe{
		{ID: capdir.ProbeRootIfNoneMatch, Target: "/redfish/v1/", Tag: `"t1"`, Answer: &notModified}}}, &asked}
	for name, tr := range map[string]*Tree{"a capture's": New(s), "an identity's": New(s).Under(s)} {
		bmc := tr.Reader(answerer.BMC, nil)
		built := asked
		for range 3 {
			if r, ok := bmc.Conditional("/redfish/v1", `"t1"`); !ok || r.Status != 304 {
				t.Errorf("%s tree answers %v, %v; want the probe's 304", name, r.Status, ok)
			}
		}
		if asked != built {
			t.Errorf("%s tree asked its store for the probes %d times for 3 requests, want none", name, asked-built)
		}
	}
}
