// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"io"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/roost/characterize/importer"
	"github.com/sineferro/roost/clock"
	"github.com/sineferro/roost/format/capdir"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/redfish/rfbody"
	"github.com/sineferro/roost/testing/fixtures"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/roost/wire"
)

// A query answer captured for a path never captured plain is served to an authenticated GET of exactly that query as
// it was written; another spelling of it answers as a path never captured does. A query answer captured beside a
// plain path is served for the same parameters in any order or encoding.
func TestQueryAsCaptured(t *testing.T) {
	t.Parallel()
	const (
		ports  = "/redfish/v1/Systems/1/Processors/Accel_0/Ports"
		two    = "/redfish/v1/Systems/1/Processors/Accel_0/Metrics"
		query  = "?$expand=.($levels=2)"
		paired = "?$skip=1&$top=1"
		absent = "/redfish/v1/Systems/1/Processors/Accel_9/Ports"
	)
	expanded := `{"@odata.id":"` + ports + `","Members":[{"@odata.id":"` + ports + `/Link_0","Id":"Link_0"}]}`
	a := sessionCapture(300)
	a[ports+query] = captured200(expanded)
	a[two+paired] = captured200(`{"@odata.id":"` + two + `","Paired":true}`)
	a[two] = captured200(`{"@odata.id":"` + two + `","Id":"plain"}`)
	n := replayNode(t, a, clock.NewDriven(epoch), nil)
	auth := []string{"Authorization", basicOf(nodeAdmin)}
	if r := redfishDo(t, n, "GET", ports+query, "", auth...); r.Status != 200 || r.Body != expanded {
		t.Errorf("GET of the captured query = %d %q, want 200 with its bytes", r.Status, r.Body)
	}
	for _, c := range []struct{ target, like string }{
		{ports, absent}, {ports + "?%24expand=.($levels=2)", absent + "?%24expand=.($levels=2)"},
		{ports + "/" + query, absent + "/" + query},
	} {
		got, want := redfishDo(t, n, "GET", c.target, "", auth...), redfishDo(t, n, "GET", c.like, "", auth...)
		if got.Status != 404 || got.Status != want.Status || got.Body != want.Body {
			t.Errorf("GET %s = %d %q, want the not-found form %d %q", c.target, got.Status, got.Body, want.Status, want.Body)
		}
	}
	for _, target := range []string{two + "?$top=1&$skip=1", two + "?%24skip=1&$top=1"} {
		if r := redfishDo(t, n, "GET", target, "", auth...); r.Status != 200 || r.Body != string(a[two+paired].Body) {
			t.Errorf("GET %s = %d %q, want the captured answer of the pair", target, r.Status, r.Body)
		}
	}
	if r := redfishDo(t, n, "GET", ports+query, ""); !isUnauthorized(r) {
		t.Errorf("GET of the captured query with no credentials = %d %q, want the unauthorised form", r.Status, r.Body)
	}
}

const entriesType = "LogEntryCollection"

// followPages reads target, the collection at p paged at n, and each page its nextLink names, and fails unless
// each page is the captured body with its Members cut to that page, linking the next as ?$skip=<members so far>
// right after the count, the last linking none, in the head of c and with no ETag. It returns each page's answer.
func followPages(t *testing.T, r *replay, target, p string, n int, c answerer.ID) []*wire.Response {
	t.Helper()
	captured := resourceAt(t, r.store, p).Body
	members, total, _ := rawMembers(t, captured)
	if total <= n || len(members) != total {
		t.Fatalf("%s holds %d members (counting %d), too few to page at %d", p, len(members), total, n)
	}
	var answers []*wire.Response
	for from, next := 0, target; next != ""; {
		if len(answers) > total {
			t.Fatalf("%s pages on past its %d members", p, total)
		}
		to, link := min(from+n, total), ""
		if to < total {
			link = p + "?$skip=" + strconv.Itoa(to)
		}
		got := r.Fetch(t, "GET", next)
		answers = append(answers, got)
		if want := wantPage(t, captured, from, to, link); got.Status != 200 || !bytes.Equal(got.Body, want) {
			t.Errorf("GET %s = %d %.300q;\nwant 200 %.300q", next, got.Status, got.Body, want)
			return answers
		}
		answeredBy(t, r.Marks, "GET "+next, got, c)
		derived(t, "GET "+next, got)
		from, next = to, link
	}
	return answers
}

// selectsAs fails unless the answer to a $select of names on p is the captured body kept to them and the @odata
// properties, in the captured order and bytes, a derived body in the head of c.
func selectsAs(t *testing.T, r *replay, p string, c answerer.ID, names ...string) {
	t.Helper()
	target := p + "?$select=" + strings.Join(names, ",")
	expandsAs(t, r, target, wantSelected(t, resourceAt(t, r.store, p).Body, names...), c)
}

// pagedAt are queries that page collections of type kind at n.
func pagedAt(q profile.Queries, kind string, n int) profile.Queries {
	q.PerPage = map[string]profile.Value[int]{kind: manual(n)}
	return q
}

// wantPage is the collection body with its Members cut to [from, to), as the captured bytes write them, and, when
// next is not empty, a Members@odata.nextLink naming it right after Members@odata.count, or after Members where
// the body has no count.
func wantPage(t *testing.T, body []byte, from, to int, next string) []byte {
	t.Helper()
	cut, ok := spliceMember(body, "Members", func(arr []byte) ([]byte, bool) {
		var spans [][2]int
		dec := jsontext.NewDecoder(bytes.NewReader(arr))
		if _, err := dec.ReadToken(); err != nil {
			return nil, false
		}
		for dec.PeekKind() != ']' {
			raw, err := dec.ReadValue()
			if err != nil {
				return nil, false
			}
			end := int(dec.InputOffset())
			spans = append(spans, [2]int{end - len(raw), end})
		}
		if len(spans) == 0 || to > len(spans) {
			return nil, false
		}
		head, tail := arr[:spans[0][0]], arr[spans[len(spans)-1][1]:]
		if from >= to {
			return slices.Concat(head, tail), true
		}
		return slices.Concat(head, arr[spans[from][0]:spans[to-1][1]], tail), true
	})
	if !ok {
		t.Fatalf("the collection %.100q has not %d members to cut", body, to)
	}
	if next == "" {
		return cut
	}
	link, _ := json.Marshal(next)
	after := "Members@odata.count"
	if names, _ := keyOrder(t, cut); !slices.Contains(names, after) {
		after = "Members"
	}
	withLink, _ := spliceMember(cut, after, func(v []byte) ([]byte, bool) {
		return slices.Concat(v, []byte(`,"Members@odata.nextLink":`), link), true
	})
	return withLink
}

// wantSelected is the object body kept to the members named and the @odata ones, in the captured order, each key
// and value as captured, written compactly.
func wantSelected(t *testing.T, body []byte, names ...string) []byte {
	t.Helper()
	dec := jsontext.NewDecoder(bytes.NewReader(body))
	if tok, err := dec.ReadToken(); err != nil || tok.Kind() != '{' {
		t.Fatalf("body %.100q is no object", body)
	}
	var kept [][]byte
	for dec.PeekKind() != '}' {
		start := int(dec.InputOffset())
		tok, err := dec.ReadToken()
		testkit.Must(t, err)
		key := tok.String()
		rawKey := bytes.TrimLeft(body[start:dec.InputOffset()], " \t\r\n,")
		raw, err := dec.ReadValue()
		testkit.Must(t, err)
		if strings.HasPrefix(key, "@odata.") || slices.Contains(names, key) {
			kept = append(kept, slices.Concat(rawKey, []byte(":"), raw))
		}
	}
	return slices.Concat([]byte("{"), bytes.Join(kept, []byte(",")), []byte("}"))
}

// rawMembers are a collection body's Members, each as its bytes, and its Members@odata.count and nextLink.
func rawMembers(t *testing.T, body []byte) (members []json.RawMessage, count int, next string) {
	t.Helper()
	var v struct {
		Members []json.RawMessage
		Count   int    `json:"Members@odata.count"`
		Next    string `json:"Members@odata.nextLink"`
	}
	if err := json.Unmarshal(body, &v); err != nil {
		t.Fatalf("collection %.200q: %v", body, err)
	}
	return v.Members, v.Count, v.Next
}

// keyOrder is a JSON object's member names in the order written, and each member's bytes.
func keyOrder(t *testing.T, body []byte) ([]string, map[string][]byte) {
	t.Helper()
	dec := jsontext.NewDecoder(bytes.NewReader(body))
	if tok, err := dec.ReadToken(); err != nil || tok.Kind() != '{' {
		t.Fatalf("body %.200q is no object", body)
	}
	var names []string
	vals := map[string][]byte{}
	for dec.PeekKind() != '}' {
		tok, err := dec.ReadToken()
		if err != nil {
			t.Fatalf("body %.200q: %v", body, err)
		}
		name := tok.String()
		raw, err := dec.ReadValue()
		if err != nil {
			t.Fatalf("body %.200q: %v", body, err)
		}
		names = append(names, name)
		vals[name] = slices.Clone(raw)
	}
	return names, vals
}

// qryReplay serves s on the machine's family with the queries bmc and relay.
func qryReplay(t *testing.T, s *importer.Store, bmc, relay profile.Queries) *replay {
	t.Helper()
	return replaying(t, s, qryQueries(t, bmc, relay))
}

// The query rules are the controller's, tested there. These cases serve one of each parameter through the whole node,
// to prove that each controller is given its own profile, its capture and its pins.
func TestQueriesServed(t *testing.T) {
	t.Parallel()
	s := qryRaw(t)
	served := replaying(t, s, qryQueries(t, servedQueries(2), servedQueries(2)))
	entries := resourceAt(t, s, qryEntries).Body
	t.Run("$select, for the BMC and for the relayed controller", func(t *testing.T) {
		selectsAs(t, served, qrySystem, answerer.BMC, "Id", "Name")
		selectsAs(t, served, qryAccel(2), relayedAs(served), "Name")
	})
	t.Run("$top and $skip", func(t *testing.T) {
		expandsAs(t, served, qryEntries+"?$top=2&$skip=1", wantPage(t, entries, 1, 3, ""), answerer.BMC)
	})
	t.Run("only", func(t *testing.T) {
		asCaptured(t, "GET "+qryCPUs+"?only", served.Fetch(t, "GET", qryCPUs+"?only"), resourceAt(t, s, qryCPUs+"/1"))
	})
	t.Run("$expand, each controller under its own profile", func(t *testing.T) {
		expandsAs(t, served, qryCPUs+"?"+levelsTwo, wantInlined(t, s, resourceAt(t, s, qryCPUs).Body, 2), answerer.BMC)
		target := qryLinkSet(2) + "?" + levelsTwo
		relayServes := replaying(t, s, qryQueries(t, refusedQueries(), servedQueries(2)))
		expandsAs(t, relayServes, target, wantInlined(t, s, resourceAt(t, s, qryLinkSet(2)).Body, 2), relayedAs(relayServes))
		relayRefuses := replaying(t, s, qryQueries(t, servedQueries(2), refusedQueries()))
		refusedAs(t, "GET "+target+" where the relay serves no expand", relayRefuses.Fetch(t, "GET", target),
			relayOf(relayRefuses.Profile).Errors, relayOf(relayRefuses.Profile).Queries.Expand[""].V.Refusal)
	})
	t.Run("paging, each controller under its own profile", func(t *testing.T) {
		paged := qryReplay(t, s, pagedAt(servedQueries(2), entriesType, 3), pagedAt(servedQueries(2), "PortCollection", 2))
		followPages(t, paged, qryEntries, qryEntries, 3, answerer.BMC)
		followPages(t, paged, qryLinkSet(2), qryLinkSet(2), 2, relayedAs(paged))
		bmcOnly := qryReplay(t, s, pagedAt(servedQueries(2), "PortCollection", 2), servedQueries(2))
		asCaptured(t, "GET the ports paged by the BMC alone", bmcOnly.Fetch(t, "GET", qryLinkSet(2)),
			resourceAt(t, s, qryLinkSet(2)))
	})
	t.Run("a parameter the profile refuses is refused with its own refusal", func(t *testing.T) {
		off := replaying(t, s, qryQueries(t, refusedQueries(), refusedQueries()))
		q := off.Profile.Queries
		for target, want := range map[string]profile.Refusal{qrySystem + "?$select=Id": q.Select.V.Refusal,
			qryEntries + "?$top=1": q.TopSkip.V.Refusal, qryCPUs + "?only": q.Only.V.Refusal} {
			refusedAs(t, "GET "+target, off.Fetch(t, "GET", target), off.Profile.Errors, want)
		}
	})
}

// A query the capture answers is served as captured, before the profile's rules, as the probes of a second crawl pass
// leave it.
func TestQueriesProbed(t *testing.T) {
	t.Parallel()
	probed := replaying(t, qryProbed(t), qryServed(t))
	probes := probeAnswers(t, probed.store)
	for id, query := range map[capdir.ProbeID]string{"select-id": "$select=Id", "ports-expand-2": levelsTwo} {
		p, ok := probes[id]
		if !ok {
			t.Fatalf("the capture holds no %s probe", id)
		}
		asCaptured(t, "GET "+p.Target+"?"+query, probed.Fetch(t, "GET", p.Target+"?"+query), *p.Answer)
	}
	p := probes["ports-expand-2"]
	derived(t, "the captured query with another parameter", probed.Fetch(t, "GET", p.Target+"?"+levelsTwo+"&tyto=1"))
}

// Whole machines of the test roost answer an expand as the capture builds it, with the relay's levels capping its members.
func TestExpandMachines(t *testing.T) {
	t.Parallel()
	machines.Each(t, []string{"relay"}, func(t *testing.T, m *machines.M) {
		systems := path.Dir(m.System())
		machineExpanded(t, m, servedQueries(3), servedQueries(1), systems+"?$expand=.($levels=3)",
			func(s *importer.Store) []byte { return cappedExpansion(t, m, s, resourceAt(t, s, systems).Body, 3, 1) },
			answerer.BMC)
		ports := path.Dir(m.Ports(0))
		machineExpanded(t, m, refusedQueries(), servedQueries(2), ports+"?"+levelsTwo, func(s *importer.Store) []byte {
			return wantInlined(t, s, resourceAt(t, s, ports).Body, 2)
		}, m.RelayAnswerer(t))
	})
}

var litLED = regexp.MustCompile(`"IndicatorLED":\s*"Lit"`)

var offLED = regexp.MustCompile(`"IndicatorLED":\s*"Off"`)

// readMarked is the body a GET of target answers with, and whether the log marks it.
func readMarked(t *testing.T, r *replay, target string, h ...wire.Header) (int, []byte, bool) {
	t.Helper()
	got := fetchWith(t, r, "GET", target, h...)
	path, query, _ := strings.Cut(target, "?")
	rows := requestsAt(t, r.n)
	last := rows[len(rows)-1]
	if last.Path != path || last.Query != query {
		t.Fatalf("the newest log entry is %+v, want the GET of %s", last, target)
	}
	return got.Status, got.Body, last.Pinned
}

// A pinned member reads pinned inlined by an expand, and the answer is marked.
func TestPinsInExpand(t *testing.T) {
	t.Parallel()
	served := replaying(t, qryRaw(t), qryQueries(t, servedQueries(3), servedQueries(3)))
	if code := pinAt(t, served.n, "set", pinJSON("bmc", qrySystem, "/IndicatorLED", "", "", `"Lit"`)); code != 204 {
		t.Fatalf("pin = %d, want 204", code)
	}
	status, body, marked := readMarked(t, served, qrySystems+"?"+levelsOne)
	if status != 200 || !litLED.Match(body) || offLED.Match(body) || !marked {
		t.Errorf("GET %s?%s = %d, pinned %t, captured %t, marked %t; want the pin inlined, marked", qrySystems, levelsOne,
			status, litLED.Match(body), offLED.Match(body), marked)
	}
}

// requestLineCap is the longest request line the listener reads, CRLF not counted.
const requestLineCap = 64 << 10

// An expand the node's bounds refuse is listed in run validity as a divergence, once.
func TestExpandBoundsListed(t *testing.T) {
	t.Parallel()
	// The system linking itself twenty times: six levels would inline it 64 million times.
	s := fanned(t, qrySystem, 20, 0, 0)
	r := replaying(t, s, qryQueries(t, servedQueries(6), servedQueries(6)))
	refusedAs(t, "GET the exploding expand", r.Fetch(t, "GET", qrySystem+"?$expand=.($levels=6)"), r.Profile.Errors,
		r.Profile.Queries.Expand[""].V.Refusal)
	if d := divergences(r.n); d != 1 {
		t.Errorf("the refused expand lists %d divergences, want 1", d)
	}
	if got := r.Fetch(t, "GET", qrySystem+"?"+levelsOne); got.Status != 200 || divergences(r.n) != 1 {
		t.Errorf("a served expand = %d with %d divergences listed, want 200 and the one", got.Status, divergences(r.n))
	}
}

// The listener reads a request line of at most requestLineCap, query included.
func TestQueryLineCap(t *testing.T) {
	t.Parallel()
	r := replaying(t, qryRaw(t), qryServed(t))
	prefix := qryEntries + "?$" + plantedMark + "="
	target := prefix + strings.Repeat("a", requestLineCap-len("GET  HTTP/1.1")-len(prefix))
	refusedAs(t, "GET at the cap", r.Fetch(t, "GET", target), r.Profile.Errors, r.Profile.Queries.Unknown.V)
	drain := func(_ *wire.Response, b io.Reader) error { _, err := io.Copy(io.Discard, b); return err }
	if resp, _, err := r.Client.Do(context.Background(), r.Request("GET", target+"a", nil), drain); err == nil {
		t.Errorf("a request line one byte over the cap was answered %d", resp.Status)
	}
}

// machineExpanded serves m with the queries bmc and relay and fails unless the answer to target is 200 with want, a
// derived body, in the head of c.
func machineExpanded(t *testing.T, m *machines.M, bmc, relay profile.Queries, target string, want func(*importer.Store) []byte,
	c answerer.ID) {
	t.Helper()
	table := m.Families(t)
	s, err := importedMachine(t, m, fixtures.CrawlDir, nil, table)
	if err != nil {
		t.Fatal(err)
	}
	r := replaying(t, s, queriedTable(table, bmc, relay))
	got := r.Fetch(t, "GET", target)
	if w := want(s); got.Status != 200 || !bytes.Equal(got.Body, w) {
		i := 0
		for i < len(w) && i < len(got.Body) && w[i] == got.Body[i] {
			i++
		}
		t.Errorf("GET %s = %d; differs at %d: %.200q;\nwant 200 %.200q", target, got.Status, i, got.Body[i:], w[i:])
	}
	if marks := table.Rules[s.Family()].Fingerprint; len(marks.Controllers) > 0 {
		if a := answerer.Answering(marks, fromWire(got.Headers)); a != c {
			t.Errorf("GET %s has the head of %q, want %q's", target, a, c)
		}
	}
	// A derived body keeps the head its controller writes, less the ETag of the body it replaces.
	owner := resourceAt(t, s, strings.SplitN(target, "?", 2)[0])
	var wantHead []string
	for _, h := range owner.Headers {
		if !strings.EqualFold(h.Name, "ETag") {
			wantHead = append(wantHead, strings.ToLower(h.Name))
		}
	}
	var gotHead []string
	for _, h := range got.Headers {
		gotHead = append(gotHead, strings.ToLower(h.Name))
	}
	if !slices.Equal(gotHead, wantHead) {
		t.Errorf("GET %s has the head %q, want the names of its controller's, %q", target, gotHead, wantHead)
	}
	derived(t, "GET "+target, got)
}

// cappedExpansion is the answer to an expand of body, levels deep, where the relay serves relayCap levels: the
// uncapped answer when the machine has no relay, and else one that differs from it and from the level below, so that
// a relay's cap that is ignored fails.
func cappedExpansion(t *testing.T, m *machines.M, s *importer.Store, body []byte, levels, relayCap int) []byte {
	t.Helper()
	whole := wantInlined(t, s, body, levels)
	if m.Relayed(0) == "" {
		return whole
	}
	capped := wantExpanded(t, s, body, rfbody.Expand{Kind: '.', Levels: levels}, relayCap)
	if bytes.Equal(capped, whole) || bytes.Equal(whole, wantInlined(t, s, body, levels-1)) {
		t.Fatalf("machine %s: a relay serving %d levels at level %d is no different from one serving more", m.Name, relayCap,
			levels)
	}
	return capped
}

// A relayed member that failed with an empty 503 is inlined as the relay's not-ready answer where the family tells that
// answer by its status, and stays a reference where it tells it by its MessageId, which an empty answer bears none of.
func TestExpandNotReadyMatch(t *testing.T) {
	t.Parallel()
	m := machines.Named(t, "relay")
	notReady := m.NotReady(t)
	shut := qryEdited(t, func(recs []answerer.Record) []answerer.Record {
		i := recordAt(t, recs, qryRelayed)
		recs[i].Status, recs[i].Body = 503, nil // as the relay's own head says it answered
		return recs
	})
	matching := func(match profile.Match) profile.Table {
		id := string(m.RelayAnswerer(t))
		table := qryQueries(t, servedQueries(2), servedQueries(2))
		return relaying(table, func(r map[string]profile.Relay) map[string]profile.Relay {
			rl := r[id]
			rl.NotReadyMatch = profile.Value[profile.Match]{V: match, From: profile.Manual}
			r[id] = rl
			return r
		})
	}
	for name, c := range map[string]struct {
		match  profile.Match
		inline bool
	}{"by status": {profile.ByStatus, true}, "by MessageId": {profile.ByMessageID, false}} {
		t.Run(name, func(t *testing.T) {
			got := replaying(t, shut, matching(c.match)).Fetch(t, "GET", qrySystems+"?"+levelsOne)
			if inlined := bytes.Contains(got.Body, notReady); inlined != c.inline {
				t.Errorf("an empty 503 member is inlined as not ready: %v, want %v (%.300q)", inlined, c.inline, got.Body)
			}
		})
	}
}

// An expand depth the capture answers is no emulated value: a type's levels are listed only where no captured expand of
// that type reaches them.
func TestExpandLevelsListed(t *testing.T) {
	t.Parallel()
	machines.Each(t, []string{machines.Platform, "relay"}, func(t *testing.T, m *machines.M) {
		relay := servedQueries(3)
		relay.Expand = map[string]profile.Value[profile.Expansion]{"Processor": manual(profile.Expansion{Levels: 3,
			Refusal: redfishRefusal(501, "QueryNotSupportedOnResource")})}
		table := queriedTable(m.Families(t), servedQueries(3), relay)
		listed := func(form fixtures.Form) []string {
			cfg := modelledCfg(t, m, m.Bundles(t)[0])
			cfg.Profiles = table
			dir := m.Sanitized(t, form)
			cfg.Capture = importedAs(t, dir, m.Machine.Family, table)
			var out []string
			for _, s := range modelServed(t, cfg).n.Validity().Source {
				if strings.HasPrefix(s.Name, "relayed expand levels of ") {
					out = append(out, s.Name)
				}
			}
			return out
		}
		if got := listed(fixtures.CaptureDirPasses); len(got) != 0 {
			t.Errorf("the form with probes lists the relayed expand levels it answers as emulated: %v", got)
		}
		if got := listed(fixtures.CaptureDir); !slices.Contains(got, "relayed expand levels of Processor") {
			t.Errorf("the form without probes lists %v, want the relayed Processor expand levels", got)
		}
	})
}

const qrySystems = "/redfish/v1/Systems"

const qryEntries = "/redfish/v1/Managers/1/LogServices/Log/Entries"
