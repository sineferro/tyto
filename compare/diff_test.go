// SPDX-License-Identifier: BSD-3-Clause

package compare

import (
	"bytes"
	"cmp"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"errors"
	"fmt"
	"io"
	"iter"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/roost/format/capdir"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/start/importer"
	"github.com/sineferro/roost/testing/fixtures"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller"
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
	clockAt     = "/redfish/v1/Managers/1/LogServices/Log"
)

// runs is the live rules of a node that shows its clock at the DateTime of the log service alone.
var runs = Served([]controller.Place{{Path: clockAt, Pointer: "/DateTime"}})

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
	clockBody   = `{"DateTime": "2026-01-01T00:00:00Z", "Logs": [{"DateTime": "2026-01-01T00:00:00+02:00"},
		{"DateTime": "0000-00-00T00:00:00Z"}, {"DateTime": "day 1"}], "LastDateTime": "2026-01-01T00:00:00Z"}`
)

// heldStore is a capture of a root that links its systems, holds a peer that only a link the crawl skips names, and
// holds the session and account collections, an account, a metric report and their collection, and a sibling of the
// account collection.
func heldStore(t *testing.T) *importer.Store {
	t.Helper()
	return heldWith(t, heldHead)
}

// heldWith is heldStore with the systems collection's answer given with head.
func heldWith(t *testing.T, head []answerer.Header) *importer.Store {
	t.Helper()
	var recs []answerer.Record
	for _, r := range [][2]string{{rootAt, rootBody}, {systemsAt, systemsBody}, {peerAt, peerBody}, {sessionAt, sessionBody},
		{accountAt, accountBody}, {memberAt, memberBody}, {reportAt, reportBody}, {reportsHeld, counted}, {siblingAt, counted},
		{clockAt, clockBody}} {
		h := heldHead
		if r[0] == systemsAt {
			h = head
		}
		recs = append(recs, answerer.Record{Path: r[0], Status: 200, Headers: h, Body: []byte(r[1])})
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
		asHeld(siblingAt, counted), asHeld(clockAt, clockBody)}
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
		accountAt: accountBody, memberAt: memberBody, reportAt: reportBody, reportsHeld: counted, siblingAt: counted,
		clockAt: clockBody}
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
		{name: "a metric report's ETag given twice", reads: at(reportAt, append(slices.Clone(tagged), `ETag: "8"`), reportBody),
			want: []Difference{{reportAt, "ETag", Header}}},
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
		{name: "a clock, which runs, and one that is no string now", reads: at(clockAt, held,
			`{"DateTime": "2031-02-03T04:05:06Z", "Logs": [{"DateTime": "2026-01-01T00:00:00+02:00"}, {"DateTime": 1},
				{"DateTime": "day 1"}], "LastDateTime": "2031-02-03T04:05:06Z"}`),
			want: []Difference{{clockAt, "/LastDateTime", Value}, {clockAt, "/Logs/1/DateTime", Type}}},
		{name: "a DateTime that moved where the node shows no clock", reads: at(clockAt, held,
			`{"DateTime": "2026-01-01T00:00:00Z", "Logs": [{"DateTime": "2031-02-03T04:05:06+02:00"},
				{"DateTime": "0000-00-00T00:00:00Z"}, {"DateTime": "day 1"}], "LastDateTime": "2026-01-01T00:00:00Z"}`),
			want: []Difference{{clockAt, "/Logs/0/DateTime", Value}}},
		{name: "a clock of another form, or of no date on either side or on both", reads: at(clockAt, held,
			`{"DateTime": "2026-13-01T00:00:00Z", "Logs": [{"DateTime": "2026-01-01T00:00:00.1234Z"},
				{"DateTime": "2026-01-01T00:00:00Z"}, {"DateTime": "day 2"}], "LastDateTime": "2026-01-01T00:00:00Z"}`),
			want: []Difference{{clockAt, "/DateTime", Value}, {clockAt, "/Logs/0/DateTime", Value},
				{clockAt, "/Logs/1/DateTime", Value}, {clockAt, "/Logs/2/DateTime", Value}}},
		{name: "a clock under another tag, or gone", reads: at(clockAt, tagged,
			strings.Replace(clockBody, `"DateTime": "2026-01-01T00:00:00Z", `, "", 1)),
			want: []Difference{{clockAt, "/DateTime", Presence}, {clockAt, "ETag", Header}}},
		{name: "with no live rules, a clock", strict: true,
			reads: at(clockAt, held, strings.Replace(clockBody, "2026", "2031", 1)),
			want:  []Difference{{clockAt, "/DateTime", Value}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var asked []string
			live := runs
			if c.strict {
				live = nil
			}
			got, err := Diff(heldStore(t), crawlOf(c.reads...), func(path string) (Read, error) {
				asked = append(asked, path)
				if r, ok := c.get[path]; ok {
					return r, nil
				}
				return asHeld(path, bodies[path]), nil
			}, live, wide)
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
		func(string) (Read, error) { t.Fatal("nothing should be read by its path"); return Read{}, nil }, runs, wide)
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
	if _, err := Diff(heldStore(t), failing, func(string) (Read, error) { return Read{}, nil }, runs, wide); !errors.Is(err,
		broken) {
		t.Errorf("a crawl that cannot be read: Diff = %v, want its error", err)
	}
	if _, err := Diff(heldStore(t), crawlOf(fullCrawl(nil)...), func(string) (Read, error) {
		return Read{}, broken
	}, runs, wide); !errors.Is(err, broken) {
		t.Errorf("a read by path that fails: Diff = %v, want its error", err)
	}
}

const (
	pagedAt  = "/redfish/v1/Logs"
	pagedTop = `{"Logs": {"@odata.id": "` + pagedAt + `"}}`
)

// page is the body of the page of a collection of three members, one to a page, that starts at member skip.
func page(skip int, member string) string {
	b := `{"Name": "L", "Members": [` + member + `], "Members@odata.count": 3`
	if skip < 2 {
		b += `, "Members@odata.nextLink": "` + pagedAt + `?$skip=` + strconv.Itoa(skip+1) + `"`
	}
	return b + "}"
}

// wide bounds a compare's decoding past any body here.
var wide = Bounds{Body: 1 << 20, Total: 1 << 30}

// selectedAt is a query of the paged collection that no body links, and tokenAt a page that only its answer links,
// a page of no members, as a sanitizer that drops a log's entries leaves one.
const (
	selectedAt = pagedAt + "?$select=Name"
	tokenAt    = pagedAt + "?$skiptoken=2"
	selected   = `{"Name": "L", "Members": [], "@odata.nextLink": "` + tokenAt + `"}`
	token      = `{"@odata.id": "` + tokenAt + `", "Name": "L", "Members": []}`
)

// pagedStore is a capture of a root that links a collection captured over three pages, the first at its path and the
// others at their queries, and of a query of it nothing links, which links one more page.
func pagedStore(t *testing.T) *importer.Store {
	t.Helper()
	recs := []answerer.Record{{Path: rootAt, Status: 200, Headers: heldHead, Body: []byte(pagedTop)},
		{Path: selectedAt, Status: 200, Headers: heldHead, Body: []byte(selected)},
		{Path: tokenAt, Status: 200, Headers: heldHead, Body: []byte(token)}}
	for skip, p := range []string{pagedAt, pagedAt + "?$skip=1", pagedAt + "?$skip=2"} {
		recs = append(recs, answerer.Record{Path: p, Status: 200, Headers: heldHead,
			Body: []byte(page(skip, strconv.Itoa(skip+1)))})
	}
	s, _, err := importer.ImportRecords(recs, importer.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestDiffQueries(t *testing.T) {
	t.Parallel()
	t.Run("T-ROOST-076", func(t *testing.T) {
		paged := func(skip int, member string) Read {
			r := asHeld(pagedAt, page(skip, member))
			if skip > 0 {
				r.Query = "$skip=" + strconv.Itoa(skip)
			}
			return r
		}
		crawl := []Read{asHeld(rootAt, pagedTop), paged(0, "1"), paged(1, "2"), paged(2, "3")}
		with := func(more ...Read) []Read { return append(slices.Clone(crawl), more...) }
		notFound := func(path, query string) Read {
			return Read{Path: path, Query: query, Status: 404, Head: []string{"Content-Length: 0"}}
		}
		slashed := paged(1, "2")
		slashed.Path += "/"
		spelled := paged(1, "2")
		spelled.Query = "%24skip=1"
		for _, c := range []struct {
			name  string
			reads []Read
			get   map[string]Read // what a read by its target answers, a query and all
			want  []Difference
		}{
			{name: "every page read as captured differs in nothing", reads: crawl},
			{name: "a page read otherwise differs at the page, named with its query",
				reads: append(slices.Clone(crawl[:3]), paged(2, "4")),
				want:  []Difference{{pagedAt + "?$skip=2", "/Members/0", Value}}},
			{name: "a page read in its path's other slash form", reads: append(slices.Clone(crawl[:2]), slashed, crawl[3])},
			{name: "a query of a held path the capture never held, though not found",
				reads: with(notFound(pagedAt, "$skip=3")), want: []Difference{{pagedAt + "?$skip=3", "", Query}}},
			{name: "the first page unread is missing, though its pages were read",
				reads: []Read{crawl[0], crawl[2], crawl[3]}, want: []Difference{{pagedAt, "", Missing}}},
			{name: "a query of a path never held, not found alike when read again by its target",
				reads: with(notFound(goneAt, "$skip=1")), get: map[string]Read{goneAt + "?$skip=1": notFound(goneAt, "$skip=1")}},
			{name: "a query of a path never held, answered",
				reads: with(Read{Path: goneAt, Query: "$skip=1", Status: 200}),
				want:  []Difference{{goneAt + "?$skip=1", "", Extra}}},
			{name: "a page read in another spelling of its query, as serve reads it",
				reads: append(slices.Clone(crawl[:2]), spelled, crawl[3])},
			{name: "a held page that a held page links, unread, is missing", reads: crawl[:3],
				want: []Difference{{pagedAt + "?$skip=2", "", Missing}}},
			{name: "a held query nothing links, unread, is read by its target and held to the capture",
				reads: crawl, get: map[string]Read{selectedAt: asHeld(pagedAt, strings.Replace(selected, `"L"`, `"M"`, 1))},
				want: []Difference{{selectedAt, "/Name", Value}}},
			{name: "a held page that only a page of no members links, unread, is read by its target, as the crawl caps it",
				reads: crawl, get: map[string]Read{tokenAt: asHeld(pagedAt, strings.Replace(token, `"L"`, `"M"`, 1))},
				want: []Difference{{tokenAt, "/Name", Value}}},
		} {
			t.Run(c.name, func(t *testing.T) {
				t.Parallel()
				var asked []string
				got, err := Diff(pagedStore(t), crawlOf(c.reads...), func(target string) (Read, error) {
					asked = append(asked, target)
					if r, ok := c.get[target]; ok {
						return r, nil
					}
					unlinked := map[string]string{selectedAt: selected, tokenAt: token}
					if _, ok := unlinked[target]; !ok {
						t.Errorf("%s was read by its target, which nothing here answers", target)
					}
					return asHeld(pagedAt, unlinked[target]), nil
				}, runs, wide)
				if err != nil {
					t.Fatal(err)
				}
				if !slices.Equal(got, c.want) {
					t.Errorf("Diff = %v, want %v", got, c.want)
				}
				if !slices.Contains(asked, selectedAt) || !slices.Contains(asked, tokenAt) {
					t.Errorf("a held query no crawl reaches was never read by its target (%q)", asked)
				}
			})
		}
		t.Run("a capture read back as it crawled differs in nothing, and its probes' queries are no crawl's to read",
			func(t *testing.T) {
				t.Parallel()
				m := machines.Named(t, "relay")
				dir := m.Sanitized(t, fixtures.CaptureDirPasses)
				s, _, err := importer.Import(dir, importer.Options{Family: m.Machine.Family, Families: m.Families(t)})
				testkit.Must(t, err)
				queried := func(p importer.Probe) bool { return p.Answer != nil && p.Answer.Query != "" }
				if !slices.ContainsFunc(s.Probes(), queried) {
					t.Fatal("the capture holds no probe answered with a query")
				}
				d, err := capdir.Open(dir)
				testkit.Must(t, err)
				got, err := Diff(s, Crawled(d), func(target string) (Read, error) {
					t.Errorf("%s was read by its target, though the crawl read every answer it holds", target)
					return Read{}, nil
				}, runs, wide)
				if err != nil || len(got) != 0 {
					t.Errorf("Diff = %v (%v), want no difference", got, err)
				}
			})
	})
}

const (
	codedAt  = "/redfish/v1/Coded"
	codedTop = `{"Coded": {"@odata.id": "` + codedAt + `"}}`
	plain    = `{"Name": "C", "Members": [1, 2]}`
)

// codes are bodies in each content coding a capture decodes, by the name its head gives: deflate as a server sends it
// zlib-wrapped, and raw.
func codes(t *testing.T, body string) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	for _, name := range []string{"gzip", "x-gzip", "deflate", "raw deflate"} {
		var b bytes.Buffer
		var w io.WriteCloser
		switch name {
		case "deflate":
			w = zlib.NewWriter(&b)
		case "raw deflate":
			w, _ = flate.NewWriter(&b, flate.DefaultCompression)
		default:
			w = gzip.NewWriter(&b)
		}
		if _, err := io.WriteString(w, body); err != nil || w.Close() != nil {
			t.Fatal("the body does not code")
		}
		out[name] = b.Bytes()
	}
	return out
}

// codedStore is a capture of a root that links an answer whose body came as coded, in the coding its head names.
func codedStore(t *testing.T, coding string, coded []byte) *importer.Store {
	t.Helper()
	head := []answerer.Header{{Name: "Content-Type", Value: "application/json"}, {Name: "Content-Encoding", Value: coding},
		{Name: "Content-Length", Value: strconv.Itoa(len(coded))}}
	s, _, err := importer.ImportRecords([]answerer.Record{{Path: rootAt, Status: 200, Headers: heldHead,
		Body: []byte(codedTop)}, {Path: codedAt, Status: 200, Headers: head, Body: coded}}, importer.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestDiffCoding(t *testing.T) {
	t.Parallel()
	t.Run("T-ROOST-077", func(t *testing.T) {
		coded := codes(t, plain)
		// written is the read of the coded answer as tyto's capture writes it: decoded, its coding kept beside the head,
		// which gives the length that came, the held body's.
		written := func(coding, body string) Read {
			return Read{Path: codedAt, Status: 200, Head: []string{"Content-Type: application/json", "Content-Length: "},
				Body: []byte(body), Coding: coding}
		}
		asCame := Read{Path: codedAt, Status: 200, Head: []string{"Content-Type: application/json",
			"Content-Encoding: gzip", "Content-Length: "}, Body: coded["gzip"]}
		for _, c := range []struct {
			name, held string // the coding the capture's head names, and the body it holds, coded so where it is empty
			body       []byte
			length     int    // the length the read's head gives, where it is not the held body's
			bounds     Bounds // what the compare decodes, where it is not wide
			read       Read
			want       []Difference
		}{
			{name: "a gzip body read as a capture writes it", held: "gzip", read: written("gzip", plain)},
			{name: "a gzip body read as it came, coded", held: "gzip", read: asCame},
			{name: "an x-gzip body, which a capture writes as gzip", held: "x-gzip", read: written("gzip", plain)},
			{name: "a deflate body", held: "deflate", read: written("deflate", plain)},
			{name: "a raw deflate body", held: "raw deflate", read: written("deflate", plain)},
			{name: "a gzip body read with no coding", held: "gzip", read: written("", plain),
				want: []Difference{{codedAt, "Content-Encoding", Header}}},
			{name: "a gzip body read in another coding", held: "gzip", read: written("deflate", plain),
				want: []Difference{{codedAt, "Content-Encoding", Header}}},
			{name: "a coded body framed at another length, as coding it again makes it", held: "gzip", length: 1,
				read: written("gzip", plain)},
			{name: "a gzip body whose content is read otherwise", held: "gzip",
				read: written("gzip", `{"Name": "D", "Members": [1, 2]}`), want: []Difference{{codedAt, "/Name", Value}}},
			{name: "a body that decodes past the body cap, held as it came", held: "gzip", read: written("gzip", plain),
				bounds: Bounds{Body: int64(len(plain)) - 1, Total: 1 << 30},
				want:   []Difference{{codedAt, "", Form}, {codedAt, "Content-Encoding", Header}}},
			{name: "a body that decodes past what the run has left to decode, held as it came", held: "gzip", read: asCame,
				bounds: Bounds{Body: 1 << 20, Total: 2*int64(len(plain)) - 1},
				want:   []Difference{{codedAt, "", Form}, {codedAt, "Content-Encoding", Header}}},
			{name: "bodies that decode to what the run has left to decode", held: "gzip", read: asCame,
				bounds: Bounds{Body: int64(len(plain)), Total: 2 * int64(len(plain))}},
			{name: "a body its coding does not decode, held as it came", held: "gzip", body: []byte("not gzip"),
				read: written("gzip", plain), want: []Difference{{codedAt, "", Form}, {codedAt, "Content-Encoding", Header}}},
		} {
			t.Run(c.name, func(t *testing.T) {
				t.Parallel()
				body := c.body
				if body == nil {
					body = coded[c.held]
				}
				coding := strings.TrimPrefix(c.held, "raw ")
				c.read.Head = slices.Clone(c.read.Head)
				c.read.Head[len(c.read.Head)-1] += strconv.Itoa(cmp.Or(c.length, len(body)))
				got, err := Diff(codedStore(t, coding, body), crawlOf(asHeld(rootAt, codedTop), c.read),
					func(target string) (Read, error) {
						t.Errorf("%s was read by its target", target)
						return Read{}, nil
					}, runs, cmp.Or(c.bounds, wide))
				if err != nil {
					t.Fatal(err)
				}
				if !slices.Equal(got, c.want) {
					t.Errorf("Diff = %v, want %v", got, c.want)
				}
			})
		}
	})
}

// A path the capture never held is read in the crawl as a capture writes it, decoded, and again as it came: the two are
// one answer where they decode alike, in one coding.
func TestDiffCodedAbsent(t *testing.T) {
	t.Parallel()
	coded := codes(t, "<html>none</html>")["gzip"]
	length := "Content-Length: " + strconv.Itoa(len(coded))
	crawled := Read{Path: goneAt, Status: 404, Head: []string{"Content-Type: text/html", length},
		Body: []byte("<html>none</html>"), Coding: "gzip"}
	again := func(body []byte) Read {
		return Read{Path: goneAt, Status: 404, Head: []string{"Content-Type: text/html", "Content-Encoding: gzip", length},
			Body: body}
	}
	unsteady := []Difference{{goneAt, "", Unsteady}}
	plainly := crawled
	plainly.Coding = ""
	for _, c := range []struct {
		name  string
		again Read
		want  []Difference
	}{
		{"the same page, coded", again(coded), nil},
		{"another page, coded", again(codes(t, "<html>other</html>")["gzip"]), unsteady},
		{"the same page, not coded", plainly, unsteady},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got, err := Diff(heldStore(t), crawlOf(append(fullCrawl(nil), crawled)...), func(path string) (Read, error) {
				if path == goneAt {
					return c.again, nil
				}
				return asHeld(path, peerBody), nil
			}, runs, wide)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("Diff = %v, want %v", got, c.want)
			}
		})
	}
}

// FuzzUncoded holds a gzip body to its content and its head to the head less its Content-Encoding, where the head names
// gzip and nothing follows the stream, and any body it does not decode, in a coding a capture does not read or
// otherwise, head and all, to as it came, as it does a body of no bytes, which a capture writes with its head as it came.
func FuzzUncoded(f *testing.F) {
	for _, s := range []struct {
		coding        string
		content, tail string
	}{{"gzip", plain, ""}, {"x-gzip", plain, ""}, {" GZip ", "", ""}, {"gzip", plain, "x"}, {"deflate", plain, ""},
		{"gzip, gzip", plain, ""}, {"identity", plain, ""}, {"br", plain, ""}, {"", plain, ""}} {
		f.Add(s.coding, []byte(s.content), []byte(s.tail))
	}
	var member bytes.Buffer
	z := gzip.NewWriter(&member)
	if _, err := z.Write([]byte("x")); err != nil || z.Close() != nil {
		f.Fatal("a gzip member does not code")
	}
	f.Add("gzip", []byte(plain), member.Bytes())
	f.Fuzz(func(t *testing.T, coding string, content, tail []byte) {
		var b bytes.Buffer
		w := gzip.NewWriter(&b)
		if _, err := w.Write(content); err != nil || w.Close() != nil {
			t.Fatal("the content does not code")
		}
		body := append(b.Bytes(), tail...)
		head := []string{"Content-Type: application/json", "Content-Encoding: " + coding}
		got, h, decoded := uncoded(slices.Clone(head), slices.Clone(body), 1<<20)
		if got, h, none := uncoded(slices.Clone(head), []byte{}, 1<<20); got != "" || !slices.Equal(h, head) || len(none) != 0 {
			t.Errorf("uncoded(%q) of no bytes = %q, %q, %d bytes; want the head and body as they came", coding, got, h,
				len(none))
		}
		name := strings.ToLower(strings.TrimSpace(coding))
		unread := !strings.Contains(name, ",") && !slices.Contains([]string{"", "identity", "gzip", "x-gzip", "deflate"}, name)
		// A tail that is itself a gzip member decodes after the content.
		whole := len(tail) == 0
		switch {
		case (name == "gzip" || name == "x-gzip") && whole, got != "" && !unread:
			if got != "gzip" || !slices.Equal(h, head[:1]) || !bytes.HasPrefix(decoded, content) ||
				whole && len(decoded) != len(content) {
				t.Errorf("uncoded(%q) = %q, %q, %d bytes; want gzip, the head less its coding, the content", coding, got, h,
					len(decoded))
			}
		case !slices.Equal(h, head) || !bytes.Equal(decoded, body) || got != "":
			t.Errorf("uncoded(%q) = %q, %q; want no coding, the head and body as they came", coding, got, h)
		}
	})
}

func TestDiffFraming(t *testing.T) {
	t.Parallel()
	t.Run("T-ROOST-095", func(t *testing.T) {
		chunked := []string{"Content-Type: application/json", `ETag: "1"`, "Transfer-Encoding: chunked"}
		framedTwice := append(slices.Clone(heldHead), answerer.Header{Name: "Transfer-Encoding", Value: "chunked"})
		for _, c := range []struct {
			name string
			head []string
			held []answerer.Header
			want []Difference
		}{
			{"an answer read with a coding past chunked", []string{"Content-Type: application/json", `ETag: "1"`,
				"Transfer-Encoding: gzip, chunked"}, nil, []Difference{{systemsAt, "Content-Length", Header},
				{systemsAt, "Transfer-Encoding", Header}}},
			{"an answer captured framed both ways, read by length", []string{"Content-Type: application/json", `ETag: "1"`,
				"Content-Length: 1"}, framedTwice, []Difference{{systemsAt, "Transfer-Encoding", Header}}},
			{"an answer read framed both ways", []string{"Content-Type: application/json", `ETag: "1"`, "Content-Length: 1",
				"Transfer-Encoding: chunked"}, nil, []Difference{{systemsAt, "Transfer-Encoding", Header}}},
			{"an answer read chunked that was captured framed by length", chunked, nil, nil},
			{"an answer read chunked whose other header differs", []string{"Content-Type: application/json", `ETag: "9"`,
				"Transfer-Encoding: chunked"}, nil, []Difference{{systemsAt, "ETag", Header}}},
			{"an answer read chunked whose body differs", chunked, nil, []Difference{{systemsAt, "/Name", Value}}},
			{"an answer framed by another length", []string{"Content-Type: application/json", `ETag: "1"`,
				"Content-Length: 2"}, nil, []Difference{{systemsAt, "Content-Length", Header}}},
		} {
			t.Run(c.name, func(t *testing.T) {
				t.Parallel()
				reads := fullCrawl(func(r *Read) {
					r.Head = c.head
					if len(c.want) > 0 && c.want[0].Where == "/Name" {
						r.Body = []byte(strings.Replace(systemsBody, `"S"`, `"T"`, 1))
					}
				})
				held := heldStore(t)
				if c.held != nil {
					held = heldWith(t, c.held)
				}
				got, err := Diff(held, crawlOf(reads...), func(string) (Read, error) {
					return asHeld(peerAt, peerBody), nil
				}, runs, wide)
				if err != nil {
					t.Fatal(err)
				}
				if !slices.Equal(got, c.want) {
					t.Errorf("Diff = %v, want %v", got, c.want)
				}
			})
		}
	})
}

func TestSeedsOf(t *testing.T) {
	t.Parallel()
	t.Run("T-ROOST-096", func(t *testing.T) {
		var recs []answerer.Record
		for _, r := range [][2]string{{rootAt, rootBody}, {systemsAt, systemsBody}, {peerAt, peerBody},
			{"/redfish/v1/Seeded", peerBody}, {"/redfish/v1/$metadata", peerBody}, {"/redfish/v1/Peer/Actions/Do", peerBody}} {
			recs = append(recs, answerer.Record{Path: r[0], Status: 200, Headers: heldHead, Body: []byte(r[1])})
		}
		recs = append(recs, answerer.Record{Path: goneAt, Status: 404, Headers: heldHead, Body: []byte(peerBody)})
		s, _, err := importer.ImportRecords(recs, importer.Options{})
		testkit.Must(t, err)
		// The peer is named by a link the crawl never follows, so only a seed reached it, as the failure at gone; the
		// systems are linked, and no crawl reads an action.
		want := []string{"/redfish/v1/Seeded", peerAt, goneAt}
		if got := seedsOf(s, []string{"/redfish/v1/Seeded"}); !slices.Equal(got, want) {
			t.Errorf("seedsOf = %q, want %q", got, want)
		}
	})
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
			r.Body = []byte(bodies[sent(r)])
			out = append(out, r)
		}
		return out
	}
	held := map[string]string{rootAt: root, escapedAt: escaped, pageAt: page}
	var targets []string
	for _, r := range crawled(held, rootAt, escapedAt, pageAt) {
		targets = append(targets, sent(r))
	}
	if want := []string{rootAt, escapedAt, pageAt}; !slices.Equal(targets, want) {
		t.Errorf("Crawled read %q, want each target as it was sent, %q", targets, want)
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
			got, err := Diff(s, crawlOf(crawled(c.bodies, c.targets...)...), func(target string) (Read, error) {
				// A captured answer no crawl read is read by its target; only the refused query goes unread here.
				if target != refusedAt {
					t.Errorf("%s was read by its target", target)
				}
				r := asHeld(escapedAt, "")
				r.Query, r.Status = "$skiptoken=2", 404
				return r, nil
			}, nil, wide)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("Diff = %v, want %v", got, c.want)
			}
		})
	}
}

// sent is the target r was read at, its query and all.
func sent(r Read) string {
	if r.Query == "" {
		return r.Path
	}
	return r.Path + "?" + r.Query
}

func TestDiffClockInlined(t *testing.T) {
	t.Parallel()
	const date, moved = "2026-01-01T00:00:00Z", "2031-02-03T04:05:06Z"
	list := func(id, when string, deeper bool) string {
		if deeper {
			return `{"Members": [{"@odata.id": "` + id + `", "Sub": {"DateTime": "` + when + `"}}], "Members@odata.count": 1}`
		}
		return `{"Members": [{"@odata.id": "` + id + `", "DateTime": "` + when + `"}], "Members@odata.count": 1}`
	}
	for _, c := range []struct {
		name, id, served string
		deeper           bool
		want             []Difference
	}{
		{name: "a clock's resource inlined, which runs", id: clockAt, served: moved},
		{name: "a resource inlined that is no clock", id: peerAt, served: moved,
			want: []Difference{{rootAt, "/Members/0/DateTime", Value}}},
		{name: "a clock inlined that runs to another form", id: clockAt, served: "2031-02-03T04:05:06.5Z",
			want: []Difference{{rootAt, "/Members/0/DateTime", Value}}},
		{name: "a date deeper than the clock's own place in its resource", id: clockAt, served: moved, deeper: true,
			want: []Difference{{rootAt, "/Members/0/Sub/DateTime", Value}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s, _, err := importer.ImportRecords([]answerer.Record{{Path: rootAt, Status: 200,
				Body: []byte(list(c.id, date, c.deeper))}}, importer.Options{})
			if err != nil {
				t.Fatal(err)
			}
			got, err := Diff(s, crawlOf(Read{Path: rootAt, Status: 200, Body: []byte(list(c.id, c.served, c.deeper))}),
				func(string) (Read, error) { t.Fatal("nothing should be read by its path"); return Read{}, nil }, runs, wide)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("Diff = %v, want %v", got, c.want)
			}
		})
	}
}

// A node writes its clock only where the path asked for is the one it names, so a resource read by a path with a slash
// that the clock's place lacks keeps the date it was captured with.
func TestDiffClockSlashed(t *testing.T) {
	t.Parallel()
	const date, moved = "2026-01-01T00:00:00Z", "2031-02-03T04:05:06Z"
	at := clockAt + "/"
	s, _, err := importer.ImportRecords([]answerer.Record{{Path: at, Status: 200,
		Body: []byte(`{"DateTime": "` + date + `"}`)}}, importer.Options{})
	if err != nil {
		t.Fatal(err)
	}
	got, err := Diff(s, crawlOf(Read{Path: at, Status: 200, Body: []byte(`{"DateTime": "` + moved + `"}`)}),
		func(string) (Read, error) { t.Fatal("nothing should be read by its path"); return Read{}, nil }, runs, wide)
	if err != nil {
		t.Fatal(err)
	}
	if want := []Difference{{at, "/DateTime", Value}}; !slices.Equal(got, want) {
		t.Errorf("Diff = %v, want %v", got, want)
	}
}

func TestFailedRead(t *testing.T) {
	for words, want := range map[string]bool{
		"timeout": true, "connection failed": true,
		"wire: malformed response: a rule":       true,
		"wire: invalid message: request: a rule": true,
		"event stream":                           false, "": false,
	} {
		if got := failedRead(words); got != want {
			t.Errorf("failedRead(%q) = %v, want %v", words, got, want)
		}
	}
}
