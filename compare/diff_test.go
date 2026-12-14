// SPDX-License-Identifier: BSD-3-Clause

package compare

import (
	"errors"
	"fmt"
	"iter"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/ingest/answerer"
	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/internal/format/capdir"
)

const (
	rootAt      = "/redfish/v1"
	systemsAt   = "/redfish/v1/Systems"
	peerAt      = "/redfish/v1/Peer"
	goneAt      = "/redfish/v1/Gone"
	sessionAt   = "/redfish/v1/SessionService/Sessions"
	accountAt   = "/redfish/v1/AccountService/Accounts"
	memberAt    = accountAt + "/1"
	reportsHeld = "/redfish/v1/TelemetryService/MetricReports"
	reportAt    = reportsHeld + "/R"
	siblingAt   = accountAt + "X"
)

// heldHead is the head every answer of the store is captured with.
var heldHead = []answerer.Header{{Name: "Content-Type", Value: "application/json"}, {Name: "ETag", Value: `"1"`},
	{Name: "Content-Length", Value: "1"}, {Name: "Date", Value: "Thu, 01 Jan 1970 00:00:00 GMT"}}

const (
	rootBody    = `{"Systems": {"@odata.id": "/redfish/v1/Systems"}, "Peer": {"DataSourceUri": "/redfish/v1/Peer"}}`
	systemsBody = `{"Name": "S", "Members": [1, 2], "Flag": true}`
	peerBody    = `{"Name": "P"}`
	sessionBody = `{"Members": []}`
	accountBody = `{"@odata.etag": "1", "Name": "A", "Members": [{"@odata.id": "` + memberAt + `"}], "Members@odata.count": 1}`
	memberBody  = `{"UserName": "u"}`
	reportBody  = `{"Timestamp": "t0", "MetricValues": [{"MetricValue": "1", "Timestamp": "t0", "X": {"Timestamp": "t0"}}]}`
	counted     = `{"Name": "C", "Members@odata.count": 1}`
)

// heldStore is a capture of a root that links its systems, holds a peer that only a link the crawl skips names, and
// holds the session and account collections, an account, a metric report and their collection, and a sibling of the
// account collection.
func heldStore(t *testing.T) *importer.Store {
	t.Helper()
	var recs []answerer.Record
	for _, r := range [][2]string{{rootAt, rootBody}, {systemsAt, systemsBody}, {peerAt, peerBody}, {sessionAt, sessionBody},
		{accountAt, accountBody}, {memberAt, memberBody}, {reportAt, reportBody}, {reportsHeld, counted}, {siblingAt, counted}} {
		recs = append(recs, answerer.Record{Path: r[0], Status: 200, Headers: heldHead, Body: []byte(r[1])})
	}
	s, _, err := importer.ImportRecords(recs, importer.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// asHeld is the read of path as the store holds it, served on another day.
func asHeld(path, body string) Read {
	return Read{Path: path, Status: 200, Head: []string{"Content-Type: application/json", `ETag: "1"`, "Content-Length: 1"},
		Body: []byte(body)}
}

// crawlOf is a crawl that reads rs in order.
func crawlOf(rs ...Read) iter.Seq2[Read, error] {
	return func(yield func(Read, error) bool) {
		for _, r := range rs {
			if !yield(r, nil) {
				return
			}
		}
	}
}

// fullCrawl is every answer of the store read as held, the peer aside, which no followed link names. The report is
// read too, as a crawl reaches it through the telemetry service the store leaves out.
func fullCrawl(edit func(*Read)) []Read {
	rs := []Read{asHeld(rootAt, rootBody), asHeld(systemsAt, systemsBody), asHeld(sessionAt, sessionBody),
		asHeld(accountAt, accountBody), asHeld(memberAt, memberBody), asHeld(reportAt, reportBody), asHeld(reportsHeld, counted),
		asHeld(siblingAt, counted)}
	for i := range rs {
		if edit != nil && rs[i].Path == systemsAt {
			edit(&rs[i])
		}
	}
	return rs
}

func TestDiff(t *testing.T) {
	t.Parallel()
	bodies := map[string]string{rootAt: rootBody, systemsAt: systemsBody, peerAt: peerBody, sessionAt: sessionBody,
		accountAt: accountBody, memberAt: memberBody, reportAt: reportBody, reportsHeld: counted, siblingAt: counted}
	// instead is the full crawl with the reads given in place of those at their paths.
	instead := func(given ...Read) []Read {
		rs := fullCrawl(nil)
		for i := range rs {
			if j := slices.IndexFunc(given, func(g Read) bool { return g.Path == rs[i].Path }); j >= 0 {
				rs[i] = given[j]
			}
		}
		return rs
	}
	at := func(path string, head []string, body string) []Read {
		return instead(Read{Path: path, Status: 200, Head: head, Body: []byte(body)})
	}
	tagged := []string{"Content-Type: application/json", `ETag: "9"`, "Content-Length: 1"}
	const twice = `{"Name": "C", "Members@odata.count": 2}`
	held := []string{"Content-Type: application/json", `ETag: "1"`, "Content-Length: 1"}
	without := func(path string) []Read {
		return slices.DeleteFunc(fullCrawl(nil), func(r Read) bool { return r.Path == path })
	}
	notFound := Read{Path: goneAt, Status: 404, Head: []string{"Content-Length: 0"}}
	for _, c := range []struct {
		name   string
		reads  []Read
		get    map[string]Read // what a read by path answers; a path not here is answered as the store holds it
		strict bool            // no live rules past the Date and the sessions
		want   []Difference
	}{
		{name: "every answer read as captured, but on another day, differs in nothing", reads: fullCrawl(nil)},
		{name: "a status", reads: fullCrawl(func(r *Read) { r.Status = 500 }),
			want: []Difference{{systemsAt, "", Status}}},
		{name: "a header's value, and one dropped, each by its name",
			reads: fullCrawl(func(r *Read) { r.Head = []string{`ETag: "2"`} }),
			want: []Difference{{systemsAt, "Content-Length", Header}, {systemsAt, "Content-Type", Header},
				{systemsAt, "ETag", Header}}},
		{name: "the same headers in another order",
			reads: fullCrawl(func(r *Read) {
				r.Head = []string{`ETag: "1"`, "Content-Type: application/json", "Content-Length: 1"}
			}),
			want: []Difference{{systemsAt, "", Header}}},
		{name: "a body's value, type, presence and length, each at its pointer",
			reads: fullCrawl(func(r *Read) { r.Body = []byte(`{"Name": "T", "Members": [1], "Flag": "true", "New": 1}`) }),
			want: []Difference{{systemsAt, "/Flag", Type}, {systemsAt, "/Members", Length}, {systemsAt, "/Name", Value},
				{systemsAt, "/New", Presence}}},
		{name: "the same JSON written otherwise",
			reads: fullCrawl(func(r *Read) { r.Body = []byte(`{"Flag":true,"Members":[1,2],"Name":"S"}`) }),
			want:  []Difference{{systemsAt, "", Form}}},
		{name: "a body that is no JSON", reads: fullCrawl(func(r *Read) { r.Body = []byte(`{"Name": `) }),
			want: []Difference{{systemsAt, "", Form}}},
		{name: "an answer another links that the crawl never read", reads: without(systemsAt),
			want: []Difference{{systemsAt, "", Missing}}},
		{name: "an answer nothing the crawl follows links, read by its path otherwise",
			reads: fullCrawl(nil), get: map[string]Read{peerAt: {Path: peerAt, Status: 503}},
			want: []Difference{{peerAt, "", Status}, {peerAt, "", Form}, {peerAt, "Content-Length", Header},
				{peerAt, "Content-Type", Header},
				{peerAt, "ETag", Header}}},
		{name: "a path never held, answered", reads: append(fullCrawl(nil), Read{Path: goneAt, Status: 200}),
			want: []Difference{{goneAt, "", Extra}}},
		{name: "a path never held, not found alike on every read", reads: append(fullCrawl(nil), notFound, notFound),
			get: map[string]Read{goneAt: notFound}},
		{name: "a path never held, not found otherwise when read again", reads: append(fullCrawl(nil), notFound),
			get:  map[string]Read{goneAt: {Path: goneAt, Status: 404, Head: []string{"Content-Length: 1"}, Body: []byte("x")}},
			want: []Difference{{goneAt, "", Unsteady}}},
		{name: "a path never held, not found otherwise in the crawl itself",
			reads: append(fullCrawl(nil), notFound, Read{Path: goneAt, Status: 404}), get: map[string]Read{goneAt: notFound},
			want: []Difference{{goneAt, "", Unsteady}}},
		{name: "the session collection and its members, which are live",
			reads: append(at(sessionAt, held, `{"Members": [{}]}`), Read{Path: sessionAt + "/1", Status: 200})},
		{name: "an answer read in its other slash form", reads: append(without(systemsAt), asHeld(systemsAt+"/", systemsBody))},
		{name: "the account collection's members, count, ETags and length, and its members, which are live",
			reads: append(without(memberAt)[:3], Read{Path: accountAt, Status: 200,
				Head: []string{"Content-Type: application/json", `ETag: "9"`, "Content-Length: 9"},
				Body: []byte(`{"@odata.etag": "9", "Name": "A", "Members": [{"@odata.id": "` + accountAt + `/2"}, {}], ` +
					`"Members@odata.count": 2}`)},
				Read{Path: accountAt + "/2", Status: 200, Body: []byte(`{"UserName": "v"}`)}, asHeld(reportAt, reportBody))},
		{name: "a held account read otherwise", reads: at(memberAt, nil, `{"UserName": "w"}`)},
		{name: "the account collection's other headers and members still compared",
			reads: at(accountAt, []string{"Content-Type: text/plain", `ETag: "1"`, "Content-Length: 1"},
				`{"@odata.etag": "1", "Name": "B", "Members": [{"@odata.id": "`+memberAt+`"}], "Members@odata.count": 1}`),
			want: []Difference{{accountAt, "/Name", Value}, {accountAt, "Content-Type", Header}}},
		{name: "the account collection, unread, still read by its path and compared", reads: without(accountAt),
			get:  map[string]Read{accountAt: asHeld(accountAt, strings.Replace(accountBody, `"A"`, `"B"`, 1))},
			want: []Difference{{accountAt, "/Name", Value}}},
		{name: "a metric report's times, ETag and length, which are live",
			reads: at(reportAt, []string{"Content-Type: application/json", `ETag: "9"`, "Content-Length: 9"},
				`{"Timestamp": "t1", "MetricValues": [{"MetricValue": "1", "Timestamp": "t1", "X": {"Timestamp": "t0"}}]}`)},
		{name: "a metric report's values, and times elsewhere, still compared",
			reads: at(reportAt, []string{"Content-Type: text/plain", `ETag: "1"`, "Content-Length: 1"},
				`{"Timestamp": "t0", "MetricValues": [{"MetricValue": "2", "Timestamp": "t0", "X": {"Timestamp": "t1"}}]}`),
			want: []Difference{{reportAt, "/MetricValues/0/MetricValue", Value},
				{reportAt, "/MetricValues/0/X/Timestamp", Value}, {reportAt, "Content-Type", Header}}},
		{name: "a metric report's times dropped",
			reads: at(reportAt, held, `{"MetricValues": [{"MetricValue": "1", "X": {"Timestamp": "t0"}}]}`),
			want:  []Difference{{reportAt, "/MetricValues/0/Timestamp", Presence}, {reportAt, "/Timestamp", Presence}}},
		{name: "a metric report's times of another type",
			reads: at(reportAt, held,
				`{"Timestamp": 1, "MetricValues": [{"MetricValue": "1", "Timestamp": null, "X": {"Timestamp": "t0"}}]}`),
			want: []Difference{{reportAt, "/MetricValues/0/Timestamp", Type}, {reportAt, "/Timestamp", Type}}},
		{name: "a metric report's ETag not given",
			reads: at(reportAt, []string{"Content-Type: application/json", "Content-Length: 1"}, reportBody),
			want:  []Difference{{reportAt, "ETag", Header}}},
		{name: "the account list, its count and its body's tag dropped", reads: at(accountAt, held, `{"Name": "A"}`),
			want: []Difference{{accountAt, "/@odata.etag", Presence}, {accountAt, "/Members", Presence},
				{accountAt, "/Members@odata.count", Presence}}},
		{name: "the account collection's body tag of another type",
			reads: at(accountAt, held, strings.Replace(accountBody, `"@odata.etag": "1"`, `"@odata.etag": 1`, 1)),
			want:  []Difference{{accountAt, "/@odata.etag", Type}}},
		{name: "the account list and its count of another type",
			reads: at(accountAt, held, `{"@odata.etag": "1", "Name": "A", "Members": "m", "Members@odata.count": "1"}`),
			want:  []Difference{{accountAt, "/Members", Type}, {accountAt, "/Members@odata.count", Type}}},
		{name: "a member of the account collection past its list",
			reads: at(accountAt, held, strings.TrimSuffix(accountBody, "}")+`, "Members@odata.nextLink": "n"}`),
			want:  []Difference{{accountAt, "/Members@odata.nextLink", Presence}}},
		{name: "the report collection and a sibling of the account collection, which are not live",
			reads: instead(Read{Path: reportsHeld, Status: 200, Head: tagged, Body: []byte(twice)},
				Read{Path: siblingAt, Status: 200, Head: tagged, Body: []byte(twice)}),
			want: []Difference{{siblingAt, "/Members@odata.count", Value}, {siblingAt, "ETag", Header},
				{reportsHeld, "/Members@odata.count", Value}, {reportsHeld, "ETag", Header}}},
		{name: "with no live rules, a metric report's times", strict: true,
			reads: at(reportAt, held,
				`{"Timestamp": "t1", "MetricValues": [{"MetricValue": "1", "Timestamp": "t1", "X": {"Timestamp": "t0"}}]}`),
			want: []Difference{{reportAt, "/MetricValues/0/Timestamp", Value}, {reportAt, "/Timestamp", Value}}},
		{name: "with no live rules, an account read otherwise, and one never held", strict: true,
			reads: append(at(memberAt, held, `{"UserName": "w"}`), Read{Path: accountAt + "/2", Status: 200}),
			want:  []Difference{{memberAt, "/UserName", Value}, {accountAt + "/2", "", Extra}}},
		{name: "a time of a resource that is no metric report",
			reads: at(systemsAt, held, `{"Name": "S", "Members": [1, 2], "Flag": true, "Timestamp": "t1"}`),
			want:  []Difference{{systemsAt, "/Timestamp", Presence}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var asked []string
			live := Live(Served)
			if c.strict {
				live = nil
			}
			got, err := Diff(heldStore(t), crawlOf(c.reads...), func(path string) (Read, error) {
				asked = append(asked, path)
				if r, ok := c.get[path]; ok {
					return r, nil
				}
				return asHeld(path, bodies[path]), nil
			}, live)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("Diff = %v, want %v", got, c.want)
			}
			if !slices.Contains(asked, peerAt) {
				t.Errorf("the peer, which no link the crawl follows names, was never read by its path (%q)", asked)
			}
			for _, p := range []string{systemsAt, rootAt} {
				if slices.Contains(asked, p) {
					t.Errorf("%s, which a followed link names, was read by its path", p)
				}
			}
		})
	}
}

func TestDiffCapsOneBody(t *testing.T) {
	t.Parallel()
	var held, served []string
	for i := range maxChanges + 2 {
		held = append(held, fmt.Sprintf(`"M%03d": 1`, i))
		served = append(served, fmt.Sprintf(`"M%03d": 2`, i))
	}
	s, _, err := importer.ImportRecords([]answerer.Record{{Path: rootAt, Status: 200,
		Body: []byte("{" + strings.Join(held, ",") + "}")}}, importer.Options{})
	if err != nil {
		t.Fatal(err)
	}
	got, err := Diff(s, crawlOf(Read{Path: rootAt, Status: 200, Body: []byte("{" + strings.Join(served, ",") + "}")}),
		func(string) (Read, error) { t.Fatal("nothing should be read by its path"); return Read{}, nil }, Served)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != maxChanges+1 || got[0] != (Difference{rootAt, "", More}) || got[1] != (Difference{rootAt, "/M000", Value}) ||
		got[maxChanges] != (Difference{rootAt, fmt.Sprintf("/M%03d", maxChanges-1), Value}) {
		t.Errorf("Diff = %d differences %v, want the first %d changes and one for the rest", len(got), got, maxChanges)
	}
}

func TestDiffErrors(t *testing.T) {
	t.Parallel()
	broken := errors.New("broken")
	failing := func(yield func(Read, error) bool) { yield(Read{}, broken) }
	if _, err := Diff(heldStore(t), failing, func(string) (Read, error) { return Read{}, nil }, Served); !errors.Is(err, broken) {
		t.Errorf("a crawl that cannot be read: Diff = %v, want its error", err)
	}
	if _, err := Diff(heldStore(t), crawlOf(fullCrawl(nil)...), func(string) (Read, error) {
		return Read{}, broken
	}, Served); !errors.Is(err, broken) {
		t.Errorf("a read by path that fails: Diff = %v, want its error", err)
	}
}

// TestCrawledTargets holds a crawl's reads to the answers the store keys them by: a path as it was sent, escapes and all,
// and a query's answer apart from its path's.
func TestCrawledTargets(t *testing.T) {
	t.Parallel()
	const (
		escapedAt = systemsAt + "/A%20B"
		pageAt    = rootAt + "?$skip=1"
		root      = `{"Systems": {"@odata.id": "` + escapedAt + `"}}`
		escaped   = `{"Name": "S"}`
		page      = `{"Name": "Page"}`
		refusedAt = escapedAt + "?$skiptoken=2"
	)
	var recs []answerer.Record
	for _, r := range [][2]string{{rootAt, root}, {escapedAt, escaped}, {pageAt, page}} {
		recs = append(recs, answerer.Record{Path: r[0], Status: 200, Headers: heldHead, Body: []byte(r[1])})
	}
	recs = append(recs, answerer.Record{Path: refusedAt, Status: 404, Headers: heldHead})
	s, _, err := importer.ImportRecords(recs, importer.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Query(rootAt, "$skip=1"); !ok {
		t.Fatal("the store holds no answer to the query, so the test shows nothing")
	}
	head := [][2]string{{"Content-Type", "application/json"}, {"ETag", `"1"`}, {"Content-Length", "1"},
		{"Date", "Fri, 02 Jan 1970 00:00:00 GMT"}}
	crawled := func(bodies map[string]string, targets ...string) []Read {
		d := &capdir.Dir{}
		for _, u := range targets {
			d.Requests = append(d.Requests, capdir.Request{Phase: "crawl", Method: "GET", URL: u, Status: 200, RespHeaders: head})
		}
		var out []Read
		for r, err := range Crawled(d) {
			if err != nil {
				t.Fatal(err)
			}
			r.Body = []byte(bodies[r.Path])
			out = append(out, r)
		}
		return out
	}
	held := map[string]string{rootAt: root, escapedAt: escaped, pageAt: page}
	var paths []string
	for _, r := range crawled(held, rootAt, escapedAt, pageAt) {
		paths = append(paths, r.Path)
	}
	if want := []string{rootAt, escapedAt, pageAt}; !slices.Equal(paths, want) {
		t.Errorf("Crawled read %q, want each target as it was sent, %q", paths, want)
	}
	for _, c := range []struct {
		name    string
		bodies  map[string]string
		targets []string
		want    []Difference
	}{
		{name: "every answer read as captured differs in nothing", bodies: held, targets: []string{rootAt, escapedAt, pageAt}},
		{name: "a query's answer read alone leaves its path unread", bodies: held, targets: []string{escapedAt, pageAt},
			want: []Difference{{rootAt, "", Missing}}},
		{name: "a query's answer is held to its own", targets: []string{rootAt, escapedAt, pageAt},
			bodies: map[string]string{rootAt: root, escapedAt: escaped, pageAt: `{"Name": "Other"}`},
			want:   []Difference{{pageAt, "/Name", Value}}},
		{name: "a query the capture refused, answered as its path, differs",
			targets: []string{rootAt, escapedAt, pageAt, refusedAt},
			bodies:  map[string]string{rootAt: root, escapedAt: escaped, pageAt: page, refusedAt: escaped},
			want:    []Difference{{refusedAt, "", Status}, {refusedAt, "", Form}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got, err := Diff(s, crawlOf(crawled(c.bodies, c.targets...)...), func(path string) (Read, error) {
				t.Errorf("%s was read by its path", path)
				return Read{}, nil
			}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("Diff = %v, want %v", got, c.want)
			}
		})
	}
}
