// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"context"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/libhootl/redfish"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/machinetest"
)

const (
	qSystems = "/redfish/v1/Systems"
	qSys     = qSystems + "/1"
	qCPUs    = qSys + "/Processors"
	qCPU     = qCPUs + "/1"
	qMetrics = qCPU + "/ProcessorMetrics"
	qChassis = "/redfish/v1/Chassis/1"
	qSensors = qChassis + "/Sensors"
	qEmpty   = "/redfish/v1/Empty"
	qGone    = "/redfish/v1/Gone"
	qEntries = "/redfish/v1/Managers/1/LogServices/Log/Entries"
	qBelow   = "/redfish/v1/SessionService/Sessions/a/b"
	qPlanted = "TytoQueryMarker"
	qLevels1 = "$expand=.($levels=1)"
	qLevels2 = "$expand=.($levels=2)"
	qEntryN  = 7
)

func ref(p string) string { return `{"@odata.id":"` + p + `"}` }

// The bodies are written out here by hand, so that no expectation is derived by the code under test.
var (
	sysBody = `{"@odata.id":"` + qSys + `","@odata.type":"#ComputerSystem.v1_1_0.ComputerSystem","Id":"1","Name":"Sys",` +
		`"Status":{"Health":"OK","State":"Enabled"},"IndicatorLED":"Off","Processors":` + ref(qCPUs) +
		`,"Links":{"Chassis":[` + ref(qChassis) + `]}}`
	cpusBody = `{"@odata.id":"` + qCPUs + `","@odata.type":"#ProcessorCollection.ProcessorCollection",` +
		`"Members@odata.count":1,"Members":[` + ref(qCPU) + `]}`
	cpuBody = `{"@odata.id":"` + qCPU + `","@odata.type":"#Processor.v1_0_0.Processor","Id":"1","Metrics":` +
		ref(qMetrics) + `}`
	metricsBody = `{"@odata.id":"` + qMetrics + `","Id":"Metrics","Reading":7}`
	chassisBody = `{"@odata.id":"` + qChassis + `","Id":"C"}`
	emptyBody   = `{"@odata.id":"` + qEmpty + `","@odata.type":"#EmptyCollection.EmptyCollection",` +
		`"Members@odata.count":0,"Members":[]}`
	systemsBody = `{"@odata.id":"` + qSystems + `","@odata.type":"#ComputerSystemCollection.ComputerSystemCollection",` +
		`"Members@odata.count":1,"Members":[` + ref(qSys) + `]}`
)

// pageOf is the collection at path, of type typ and n members numbered from 1, with members from+1 to to listed, linking
// next where it is not empty.
func pageOf(path, typ string, n, from, to int, next string) string {
	var refs []string
	for i := from + 1; i <= to; i++ {
		refs = append(refs, ref(path+"/"+strconv.Itoa(i)))
	}
	link := ""
	if next != "" {
		link = `"Members@odata.nextLink":"` + next + `",`
	}
	return `{"@odata.id":"` + path + `","@odata.type":"#` + typ + `.` + typ + `",` +
		`"Members@odata.count":` + strconv.Itoa(n) + `,` + link + `"Members":[` + strings.Join(refs, ",") + `]}`
}

// logPage is the log with members from+1 to to of its seven listed.
func logPage(from, to int, next string) string {
	return pageOf(qEntries, "LogEntryCollection", qEntryN, from, to, next)
}

// skipLink is the link to the page of the log starting after n members.
func skipLink(n int) string { return qEntries + "?$skip=" + strconv.Itoa(n) }

// capture is the bodies every query test reads.
func capture() map[string]string {
	return map[string]string{qSys: sysBody, qCPUs: cpusBody, qCPU: cpuBody, qMetrics: metricsBody, qChassis: chassisBody,
		qEmpty: emptyBody, qSystems: systemsBody, qEntries: logPage(0, qEntryN, "")}
}

func qrefusal(status int, message string) profile.Refusal {
	return profile.Refusal{Status: status, Form: profile.Redfish, Message: message}
}

func manually[T any](v T) profile.Value[T] { return profile.Value[T]{V: v, From: profile.Manual} }

// qServed serves every parameter, $expand to levels; each refusal differs from the others in status or message.
func qServed(levels int) profile.Queries {
	return profile.Queries{
		Expand: map[string]profile.Value[profile.Expansion]{"": manually(profile.Expansion{Levels: levels,
			Refusal: qrefusal(501, "QueryNotSupportedOnResource")})},
		Select: manually(profile.Rule{Support: profile.Served}),
		TopSkip: manually(profile.Rule{Support: profile.Served, Most: 1000,
			Refusal: qrefusal(400, "QueryNotSupportedOnResource")}),
		Only:        manually(profile.Rule{Support: profile.Served, Refusal: qrefusal(400, "QueryNotSupportedOnResource")}),
		Unknown:     manually(qrefusal(501, "QueryParameterValueFormatError")),
		Malformed:   manually(qrefusal(400, "QueryParameterValueFormatError")),
		Range:       manually(qrefusal(400, "QueryParameterOutOfRange")),
		Combination: manually(qrefusal(400, "QueryCombinationInvalid")),
	}
}

// qOff refuses every parameter, each with its own status.
func qOff() profile.Queries {
	q := qServed(0)
	q.Expand = map[string]profile.Value[profile.Expansion]{"": manually(profile.Expansion{
		Refusal: qrefusal(405, "QueryNotSupported")})}
	q.Select = manually(profile.Rule{Support: profile.Refused, Refusal: qrefusal(406, "QueryNotSupported")})
	q.TopSkip = manually(profile.Rule{Support: profile.Refused, Refusal: qrefusal(409, "QueryNotSupported")})
	q.Only = manually(profile.Rule{Support: profile.Refused, Refusal: qrefusal(410, "QueryNotSupported")})
	return q
}

// qPaged is q paging collections of type kind at n.
func qPaged(q profile.Queries, kind string, n int) profile.Queries {
	q.PerPage = map[string]profile.Value[int]{kind: manually(n)}
	return q
}

// qrig is a controller answering queries over a capture.
type qrig struct {
	t       *testing.T
	sim     *controller.Sim
	clk     *clock.Driven
	bounded *atomic.Int64
}

// qans is an answer as the wire carries it.
type qans struct {
	status int
	head   []wire.Header
	body   string
	pinned bool
}

func (a qans) tag() string {
	if vs := wire.Values(a.head, "ETag"); len(vs) > 0 {
		return vs[0]
	}
	return ""
}

// qbound is how much an answer may inline, unless a test sets it.
var qbound = redfish.ExpandLimits{Bodies: 64, Bytes: 1 << 20}

// qheld is a capture holding each of bodies as a 200 under its tag.
func qheld(bodies map[string]string) held {
	answers := map[string]controller.Resource{}
	for p, body := range bodies {
		answers[p] = controller.Resource{Status: 200, Body: []byte(body), Header: hdr("ETag", capturedTag)}
	}
	return held{answers: answers, head: own}
}

func qsim(t *testing.T, bodies, asked map[string]string, q profile.Queries, opts ...controller.Option) *qrig {
	t.Helper()
	return qsimOver(t, qheld(bodies), reader{bodies: bodies, asked: asked}, q, qbound, opts...)
}

func qsimOver(t *testing.T, src controller.Recorded, rd reader, q profile.Queries, b redfish.ExpandLimits,
	opts ...controller.Option) *qrig {
	t.Helper()
	clk := clock.NewDriven(epoch)
	bounded := new(atomic.Int64)
	reads := controller.WithQueries(controller.Reads{From: rd, Queries: q, Bounds: b, Bounded: func() { bounded.Add(1) }})
	s, err := controller.New(src, wrapped, machinetest.New(clk, nil), clk,
		append([]controller.Option{reads}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return &qrig{t: t, sim: s, clk: clk, bounded: bounded}
}

// staleAfterDelay is afterDelay with the request asking stale for the copy of a stale surface.
func (r *qrig) staleAfterDelay(path, query string, delay time.Duration, stale func() *controller.Frozen,
	h ...wire.Header) qans {
	r.t.Helper()
	done := make(chan qans, 1)
	go func() {
		done <- flat(r.sim.Do(context.Background(), &controller.Request{Method: "GET", Path: path, RawQuery: query, Header: h,
			Stale: stale}))
	}()
	if err := r.clk.BlockUntil(1, 10*time.Second); err != nil {
		r.t.Fatalf("GET %s?%.80s never waited on the clock: %v", path, query, err)
	}
	r.clk.Advance(delay)
	return <-done
}

// datedAt is a view dated at, apart from the clock, so that an answer tells which view it was made on.
type datedAt struct {
	machine.Instant
	at time.Time
}

func (d datedAt) Now() time.Time { return d.at }

// flat is the answer a request got, its parts written out and its hold on the slot given back.
func flat(a controller.Answer) qans {
	if a.Done != nil {
		defer a.Done()
	}
	return qans{status: a.Status, head: a.Header, body: string(a.Body) + string(joined(a.Parts)), pinned: a.Pinned}
}

func (r *qrig) do(method, path, query string, h ...wire.Header) qans {
	r.t.Helper()
	return flat(r.sim.Do(context.Background(), &controller.Request{Method: method, Path: path, RawQuery: query, Header: h}))
}

func (r *qrig) get(path, query string, h ...wire.Header) qans { return r.do("GET", path, query, h...) }

// answered fails unless got is the derived body want: a 200 with no tag, which the body it replaces carried.
func answered(t *testing.T, got qans, want string) {
	t.Helper()
	if got.status != 200 || got.body != want || got.tag() != "" {
		t.Errorf("= %d %.300q tag %q;\nwant a derived 200 %.300q", got.status, got.body, got.tag(), want)
	}
}

// asCapturedBody fails unless got is want as captured, under its captured tag.
func asCapturedBody(t *testing.T, got qans, want string) {
	t.Helper()
	if got.status != 200 || got.body != want || got.tag() != capturedTag {
		t.Errorf("= %d %.300q tag %q;\nwant the captured 200 %.300q", got.status, got.body, got.tag(), want)
	}
}

// refusedWith fails unless got is the refusal want, naming nothing of the request.
func refusedWith(t *testing.T, got qans, want profile.Refusal) {
	t.Helper()
	if want.Status == 0 {
		t.Error("the rules state no refusal to compare with")
		return
	}
	if strings.Contains(strings.ToLower(got.body), strings.ToLower(qPlanted)) {
		t.Errorf("the refusal quotes the query: %.200q", got.body)
	}
	if got.status != want.Status {
		t.Errorf("= %d %.200q, want the refusal's %d", got.status, got.body, want.Status)
		return
	}
	if id := `"` + wrapped.MessageID.V + want.Message + `"`; want.Form == profile.Redfish && !strings.Contains(got.body, id) {
		t.Errorf("= %.200q, want the message %s", got.body, id)
	}
	if want.Form == profile.Empty && got.body != "" {
		t.Errorf("body %q, want none", got.body)
	}
}
