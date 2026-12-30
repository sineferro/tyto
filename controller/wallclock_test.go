// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/libhootl/redfish"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/machinetest"
	"github.com/sineferro/tyto/machine/null"
)

// oneLog is a log of the capture that the controller grows.
var oneLog = EventLog{"log", "/log", "/log/Entries", platform.LogModel{Capacity: 8}}

// queried is a capture that holds an answer to each query of those paths, and a 304 to each conditional read under "t".
type queried struct {
	tree
	asked map[string]string
	ask   func() // called as a query is asked for, nil for nothing
}

func (q queried) Resource(path string) (Resource, bool) { return q.Captured(path) }
func (queried) NotReady(string) ([]byte, bool)          { return nil, false }
func (queried) Expands() []QueryAnswer                  { return nil }
func (q queried) Asked(path, _ string) (Resource, bool) {
	if q.ask != nil {
		q.ask()
	}
	body, ok := q.asked[path]
	return Resource{Status: 200, Body: []byte(body)}, ok
}
func (queried) Conditional(_, tag string) (Resource, bool) {
	return Resource{Status: 304}, tag == `"t"`
}

// A running clock is no change of the resource that shows it: a captured answer to a query or a conditional read of it still
// answers, with the clock in each place that the answer holds, and in none that it does not.
func TestRunningInCapturedAnswers(t *testing.T) {
	t.Parallel()
	const captured = `"2026-01-01T00:00:00Z"`
	src := queried{tree: logCapture(nil), asked: map[string]string{
		"/log": `{"DateTime":` + captured + `,"X":1}`,
		"/m":   `{"DateTime":` + captured + `,"Y":2}`,
		"/short": `{"Members":[{"@odata.id":"/log"},{"@odata.id":"/log","Name":"Log"}],"L":{"@odata.id":"/other","DateTime":` +
			captured + `}}`,
		"/all": `{"DateTime":` + captured + `,"Members":[{"@odata.id":"/log","DateTime":` + captured +
			`},{"DateTime":` + captured + `,"@odata.id":"/m"}]}`,
	}}
	for _, p := range []string{"/all", "/short"} {
		src.tree[p] = Resource{Status: 200, Body: []byte(`{"Members":[]}`)}
	}
	clk := clock.NewDriven(time.Unix(2000, 0))
	s, err := New(src, testErrs, null.New(clk), clk, WithQueries(Reads{From: src}),
		WithSessions(Sessions{Seed: []byte("log"), Profile: logRules}),
		WithIPMI(IPMISettings{SEL: SEL{Log: "log", ClockAt: Place{"/m", "/DateTime"}}}),
		WithWrites(Writes{Forms: writeForms(), Logs: []EventLog{{"log", "/log", "/log/Entries", platform.LogModel{Capacity: 8}},
			{"other", "/other", "/other/Entries", platform.LogModel{Capacity: 8}}}}), WithBootTime("bmc", 0))
	testkit.Must(t, err)
	const now = `"1970-01-01T02:33:20+02:00"`
	for path, want := range map[string]string{
		"/log":   `{"DateTime":` + now + `,"X":1}`,
		"/m":     `{"DateTime":` + now + `,"Y":2}`,
		"/short": src.asked["/short"],
		"/all": `{"DateTime":` + captured + `,"Members":[{"@odata.id":"/log","DateTime":` + now + `},{"DateTime":` + now +
			`,"@odata.id":"/m"}]}`,
	} {
		got := s.Answer(context.Background(), &Request{Method: http.MethodGet, Path: path, RawQuery: "$q=1"}, Live(s.m.View()))
		if string(got.Body) != want {
			t.Errorf("a captured answer to a query of %s is %s, want %s", path, got.Body, want)
		}
	}
	if got := s.valuesAt([]Place{{"/log", "/DateTime"}}, Live(s.m.View())); string(got[Place{"/log", "/DateTime"}]) != now {
		t.Errorf("a command that reads the date of the log's service has %s, want %s", got, now)
	}
	for what, want := range map[[2]string]int{{"/log", `"t"`}: 304, {"/log", `"u"`}: 200, {"/m", `"t"`}: 304} {
		got := s.Answer(context.Background(), &Request{Method: http.MethodGet, Path: what[0],
			Header: []wire.Header{{Name: "If-None-Match", Value: what[1]}}}, Live(s.m.View()))
		if got.Status != want {
			t.Errorf("a read under a tag, %s = %d, want %d", what, got.Status, want)
		}
	}
}

// What it takes to write the clock into a body grows as the body does, however many resources it links that show the clock.
func TestRunningCost(t *testing.T) {
	src := logCapture(nil)
	src["/log"] = Resource{Status: 200, Body: []byte(`{"DateTime":"2026-01-01T00:00:00Z"}`)}
	clk := clock.NewDriven(time.Unix(2000, 0))
	s, err := New(src, testErrs, null.New(clk), clk, WithBootTime("bmc", 0),
		WithWrites(Writes{Forms: writeForms(), Logs: []EventLog{oneLog}}))
	testkit.Must(t, err)
	cost := func(links int) float64 {
		const link, shown = `{"@odata.id":"/log"},`, `{"@odata.id":"/log","DateTime":"1970-01-01T00:33:20Z"}]}`
		body := []byte(`{"Members":[` + strings.Repeat(link, links) + `{"@odata.id":"/log","DateTime":"2026-01-01T00:00:00Z"}]}`)
		var got []byte
		n := testing.AllocsPerRun(1, func() { got = s.run("/all", body, nil, Live(s.m.View())) })
		if want := `{"Members":[` + strings.Repeat(link, links) + shown; string(got) != want {
			t.Fatalf("with %d links the body is %s", links, got)
		}
		return n
	}
	if few, many := cost(100), cost(1000); many > 20*few {
		t.Errorf("10 times the links take %v allocations, where the few take %v", many, few)
	}
}

// An answer that names no resource which shows a clock is not read, whoever's clock that would be; one that writes such a name
// with escapes is.
func TestRunningNowhere(t *testing.T) {
	src := logCapture(nil)
	src["/log"] = Resource{Status: 200, Body: []byte(`{"DateTime":"2026-01-01T00:00:00Z"}`)}
	src["/far"] = src["/log"]
	clk := clock.NewDriven(time.Unix(2000, 0))
	made := func(log EventLog, opts ...Option) *Sim {
		s, err := New(src, testErrs, null.New(clk), clk, append(opts, WithBootTime("bmc", 0),
			WithWrites(Writes{Forms: writeForms(), Logs: []EventLog{log}}))...)
		testkit.Must(t, err)
		return s
	}
	relay := far{sim: made(EventLog{"log", "/far", "/log/Entries", platform.LogModel{Capacity: 8}})}
	route := func(path string) Relayer {
		if path == "/far" {
			return relay
		}
		return nil
	}
	s := made(oneLog, WithRelays(route, far{}, relay))
	const member = `{"@odata.id":"%s","DateTime":"%s"}`
	body := func(id, at string) []byte {
		return []byte(`{"Members":[` + strings.Repeat(fmt.Sprintf(member, "/x", "then")+",", 50) +
			fmt.Sprintf(member, id, at) + `]}`)
	}
	for _, id := range []string{"/log", "/far", `\/log`, `\u002ffar`} {
		for what, s := range map[string]*Sim{"every relay is known": s, "they are not": made(oneLog, WithRelays(route))} {
			if got := s.run("/all", body(id, "2026-01-01T00:00:00Z"), nil, Live(s.m.View())); string(got) !=
				string(body(id, "1970-01-01T00:33:20Z")) {
				t.Errorf("where %s a member named %s is shown as %s, want it at the time of its clock", what, id, got)
			}
		}
	}
	none, view := body("/y", "then"), s.m.View()
	if n := testing.AllocsPerRun(10, func() { s.run("/all", none, nil, Live(view)) }); n > 8 {
		t.Errorf("an answer that shows no clock takes %v allocations, as many as its reading", n)
	}
}

// far is the relay of a controller.
type far struct {
	Relayer
	sim *Sim
}

func (f far) Owner() *Sim { return f.sim }

// A captured answer that holds a relayed controller's resources whole shows the times that its own clock tells.
func TestRunningRelayed(t *testing.T) {
	t.Parallel()
	const (
		whole = `{"Members":[{"@odata.id":"/log","DateTime":"%[1]s"},{"@odata.id":"/a","Since":"%[2]s"},` +
			`{"@odata.id":"/far","DateTime":"%[3]s"},{"@odata.id":"/b","Since":"%[4]s"}]}`
		captured = "2026-01-01T00:00:00Z"
	)
	src := queried{tree: logCapture(nil), asked: map[string]string{
		"/all": fmt.Sprintf(whole, captured, "then", captured, "then")}}
	src.tree["/log"] = Resource{Status: 200, Body: []byte(`{"DateTime":"` + captured + `"}`)}
	src.tree["/far"], src.tree["/all"] = src.tree["/log"], Resource{Status: 200, Body: []byte(`{"Members":[]}`)}
	clk := clock.NewDriven(time.Unix(2000, 0))
	since := statekey.Region("host", statekey.BootProgressSince)
	m := machinetest.New(clk, map[statekey.Key]machine.Value{since: {Text: "1970-01-01T00:10:00Z", Validity: machine.Valid}})
	made := func(log EventLog, opts ...Option) *Sim {
		s, err := New(src, testErrs, m, clk, append(opts, WithBootTime("bmc", 0),
			WithWrites(Writes{Forms: writeForms(), Logs: []EventLog{log}}))...)
		testkit.Must(t, err)
		return s
	}
	relayed := made(EventLog{"log", "/far", "/log/Entries", platform.LogModel{Capacity: 8}})
	s := made(oneLog, WithQueries(Reads{From: src}), WithRelays(func(path string) Relayer {
		if path == "/far" || path == "/b" {
			return far{sim: relayed}
		}
		return nil
	}), WithBinding(Binding{At: func(path string) []BoundProperty {
		if path == "/a" || path == "/b" {
			return []BoundProperty{{Pointer: "/Since", Key: since, Kind: Text}}
		}
		return nil
	}}))
	s.clock.now.Store(&reading{ahead: time.Hour})
	got := s.Answer(t.Context(), &Request{Method: http.MethodGet, Path: "/all", RawQuery: "$q=1"}, Live(s.m.View()))
	if want := fmt.Sprintf(whole, "1970-01-01T01:33:20Z", "1970-01-01T01:10:00Z", "1970-01-01T00:33:20Z",
		"1970-01-01T00:10:00Z"); string(got.Body) != want {
		t.Errorf("the answer is %s, want %s", got.Body, want)
	}
}

// The identify light goes out by the reference, whatever the clock is set to.
func TestClockIdentify(t *testing.T) {
	t.Parallel()
	src := logCapture(nil)
	src["/led"] = Resource{Status: 200, Body: []byte(`{"Lit":false}`)}
	clk := clock.NewDriven(time.Unix(2000, 0))
	lit := Place{"/led", "/Lit"}
	s, err := New(src, testErrs, null.New(clk), clk, WithBootTime("bmc", 0),
		WithSessions(Sessions{Seed: []byte("log"), Profile: logRules}),
		WithIPMI(IPMISettings{SEL: SEL{Log: "log"}, Chassis: Chassis{Identify: lit, Lit: "true", Off: "false"}}),
		WithWrites(Writes{Forms: writeForms(), Logs: []EventLog{oneLog}}))
	testkit.Must(t, err)
	i := IPMITable{s: s, ctx: t.Context(), may: func() error { return nil }}
	testkit.Must(t, i.Identify(true, 15*time.Second))
	testkit.Must(t, i.SetClock(time.Unix(90000, 0)))
	for _, want := range []string{"true", "false"} {
		if got, _ := s.valueAt(lit, Live(s.m.View())); string(got) != want {
			t.Errorf("at %v the light is %s, want %s", clk.Now(), got, want)
		}
		clk.Advance(15 * time.Second)
	}
}

// An answer of a level that reads no query tells one time, whatever sets the clock as it is made.
func TestRunningUnread(t *testing.T) {
	t.Parallel()
	var s *Sim
	src := queried{tree: logCapture(nil), asked: map[string]string{"/log": `{"DateTime":"2026-01-01T00:00:00Z"}`},
		ask: func() { s.setClock(func(time.Time) time.Duration { return time.Hour }) }}
	clk := clock.NewDriven(time.Unix(2000, 0))
	s, err := New(src, testErrs, null.New(clk), clk, WithBootTime("bmc", 0),
		WithQueries(Reads{From: src, Queries: profile.Queries{All: writeForms().Malformed}}),
		WithWrites(Writes{Forms: writeForms(), Logs: []EventLog{oneLog}}))
	testkit.Must(t, err)
	for _, want := range [][2]string{{"02:33:20+02:00", "00:33:20 GMT"}, {"03:33:20+02:00", "01:33:20 GMT"}} {
		got, _ := s.unreadQuery(t.Context(), &Request{Method: http.MethodGet, Path: "/log", RawQuery: "$q=1"})
		date, _ := header(got.Header, "Date")
		if !strings.Contains(string(got.Body), want[0]) || !strings.HasSuffix(date, want[1]) {
			t.Errorf("a query is answered %s at %s, want %v", got.Body, date, want)
		}
	}
}

// The date of a log's service runs where it is the controller's alone to show, once where a client sets the clock there too.
func TestRunningPlaces(t *testing.T) {
	t.Parallel()
	const captured, now = `"2026-01-01T00:00:00Z"`, `"1970-01-01T00:33:20Z"`
	own, claimed := Place{"/log", "/DateTime"}, Place{"/claimed", "/DateTime"}
	src := logCapture(nil)
	for _, pl := range []Place{own, claimed} {
		src[pl.Path] = Resource{Status: 200, Body: []byte(`{"@odata.id":"` + pl.Path + `","DateTime":` + captured + `}`)}
		src[pl.Path+"/Entries"] = Resource{Status: 200, Body: []byte(`{"Members":[]}`)}
	}
	clk := clock.NewDriven(time.Unix(2000, 0))
	s, err := New(src, testErrs, null.New(clk), clk, WithBootTime("bmc", 0),
		WithSessions(Sessions{Seed: []byte("log"), Profile: logRules}),
		WithIPMI(IPMISettings{SEL: SEL{Log: "log", ClockAt: own}}),
		WithWrites(Writes{Forms: writeForms(), Claimed: []Place{claimed}, Logs: []EventLog{
			{"log", own.Path, own.Path + "/Entries", platform.LogModel{Capacity: 8}},
			{"claimed", claimed.Path, claimed.Path + "/Entries", platform.LogModel{Capacity: 8}}}}))
	testkit.Must(t, err)
	for pl, want := range map[Place]string{own: now, claimed: captured} {
		got := s.Answer(context.Background(), &Request{Method: http.MethodGet, Path: pl.Path}, Live(s.m.View()))
		if string(got.Body) != `{"@odata.id":"`+pl.Path+`","DateTime":`+want+`}` {
			t.Errorf("%s = %d %s, want its date %s", pl.Path, got.Status, got.Body, want)
		}
	}
}

// The date of each manager that the controller answers for runs, with or without a write path, but where it is no date, another
// writes it, or a client had one stored, which stays until the store lets go of it.
func TestRunningManagers(t *testing.T) {
	t.Parallel()
	const captured, now = `"2026-01-01T02:00:00+02:00"`, `"1970-01-01T02:33:20+02:00"`
	bmc, claimed, stored := Place{"/bmc", "/DateTime"}, Place{"/claimed", "/DateTime"}, Place{"/stored", "/DateTime"}
	src, paths := tree{}, []string{"/absent"}
	for path, date := range map[string]string{"/bmc": captured, "/claimed": captured, "/stored": captured, "/text": `"noon"`} {
		src[path] = Resource{Status: 200, Header: []wire.Header{{Name: "Allow", Value: "GET, PATCH"}},
			Body: []byte(`{"DateTime":` + date + `,"DateTimeLocalOffset":"+02:00"}`)}
		paths = append(paths, path)
	}
	clk := clock.NewDriven(time.Unix(2000, 0))
	made := func(opts ...Option) *Sim {
		s, err := New(src, testErrs, null.New(clk), clk, append(opts, WithManagers(paths...))...)
		testkit.Must(t, err)
		return s
	}
	shows := func(what string, s *Sim, path, want string) {
		t.Helper()
		got := s.Answer(t.Context(), &Request{Method: http.MethodGet, Path: path}, Live(s.m.View()))
		if string(got.Body) != `{"DateTime":`+want+`,"DateTimeLocalOffset":"+02:00"}` {
			t.Errorf("%s, %s = %d %s, want its date %s", what, path, got.Status, got.Body, want)
		}
	}
	shows("with no write path", made(), bmc.Path, now)
	s := made(WithBootTime("bmc", 0), WithWrites(Writes{Forms: writeForms(), Claimed: []Place{claimed},
		Properties: map[Place]WriteRule{stored: {Class: WriteStored}}}))
	for path, want := range map[string]string{bmc.Path: now, claimed.Path: captured, stored.Path: now, "/text": `"noon"`} {
		shows("as captured", s, path, want)
	}
	const kept = `"2030-01-01T00:00:00Z"`
	if got := s.Answer(t.Context(), &Request{Method: http.MethodPatch, Path: stored.Path,
		Write: &Write{Props: []Property{{Pointer: stored.Pointer, Value: []byte(kept)}}}},
		Live(s.m.View())); got.Status/100 != 2 {
		t.Fatalf("a PATCH of the date = %d %s", got.Status, got.Body)
	}
	shows("with one stored", s, stored.Path, kept)
	p, err := s.Prepare(Durable{})
	testkit.Must(t, err)
	s.Commit(p)
	shows("with the store emptied", s, stored.Path, now)
}

// A date that runs is in the offset that a client stored beside it, as the resource shows both, at the instant that it had in
// the captured one, and moves the resource's tag no more than it did. One that is no offset leaves the captured one.
func TestRunningOffset(t *testing.T) {
	t.Parallel()
	src := logCapture(nil)
	rules := map[Place]WriteRule{}
	for path, date := range map[string]string{"/bmc": "2026-01-01T00:00:00Z", "/log": "2026-01-01T02:00:00.0+02:00"} {
		src[path] = Resource{Status: 200,
			Header: []wire.Header{{Name: "Allow", Value: "GET, PATCH"}, {Name: "ETag", Value: `"captured"`}},
			Body:   []byte(`{"DateTime":"` + date + `","DateTimeLocalOffset":"+02:00"}`)}
		rules[Place{path, "/DateTimeLocalOffset"}] = WriteRule{Class: WriteStored}
	}
	clk := clock.NewDriven(time.Unix(2000, 0))
	s, err := New(src, testErrs, null.New(clk), clk, WithBootTime("bmc", 0), WithManagers("/bmc"),
		WithWrites(Writes{Forms: writeForms(), Properties: rules, Logs: []EventLog{oneLog}}),
		WithBinding(Binding{At: func(string) []BoundProperty { return nil },
			ETag: func(string) profile.ETag { return profile.ETag{Digits: 12} }}))
	testkit.Must(t, err)
	read := func(path string) Answer {
		return s.Answer(t.Context(), &Request{Method: http.MethodGet, Path: path}, Live(s.m.View()))
	}
	for _, c := range []struct{ offset, bmc, log string }{
		{`"-05:30"`, "1969-12-31T19:03:20-05:30", "1969-12-31T19:03:20.0-05:30"},
		{`"+00:00"`, "1970-01-01T00:33:20Z", "1970-01-01T00:33:20.0+00:00"},
		{`"+24:00"`, "1970-01-01T00:33:20Z", "1970-01-01T02:33:20.0+02:00"},
		{`"east"`, "1970-01-01T00:33:20Z", "1970-01-01T02:33:20.0+02:00"},
		{`""`, "1970-01-01T00:33:20Z", "1970-01-01T02:33:20.0+02:00"},
	} {
		for path, want := range map[string]string{"/bmc": c.bmc, "/log": c.log} {
			got := s.Answer(t.Context(), &Request{Method: http.MethodPatch, Path: path, Write: &Write{
				Props: []Property{{Pointer: "/DateTimeLocalOffset", Value: []byte(c.offset)}}}}, Live(s.m.View()))
			if got.Status/100 != 2 {
				t.Fatalf("a PATCH of the offset at %s = %d %s", path, got.Status, got.Body)
			}
			if got := read(path); string(got.Body) != `{"DateTime":"`+want+`","DateTimeLocalOffset":`+c.offset+`}` {
				t.Errorf("%s shows %s, want its date %s", path, got.Body, want)
			}
		}
	}
	tag, n := header(read("/bmc").Header, "ETag")
	clk.Advance(time.Hour)
	if later, _ := header(read("/bmc").Header, "ETag"); n != 1 || tag == `"captured"` || later != tag {
		t.Errorf("the tag is %s, and %s an hour later", tag, later)
	}
}

// FuzzZoneOf holds a date written in a stored offset to a date of the same instant, in that offset.
func FuzzZoneOf(f *testing.F) {
	for _, offset := range []string{`"-05:30"`, `"+00:00"`, `"+23:59"`, `"+24:00"`, `"east"`, `""`, `null`, ``} {
		f.Add([]byte(offset), int64(1_000_000_007))
	}
	f.Fuzz(func(t *testing.T, offset []byte, second int64) {
		at, zone := time.Unix(second&0xffffffff, 0), zoneOf(offset)
		if zone == nil {
			return
		}
		out, _ := stampedIn([]byte(`"2026-01-01T00:00:00+02:00"`), at, zone)
		_, got, ok := dateIn(out)
		_, ahead := got.Zone()
		if _, want := at.In(zone).Zone(); !ok || !got.Equal(at) || ahead != want {
			t.Fatalf("%v in %q is %q", at, offset, out)
		}
	})
}

// answering is a behaviour whose every action gives a body.
type answering struct{ Behaviour }

func (answering) Shown(string, []byte, machine.Instant) []Property { return nil }

func (answering) Action(string, []Property, machine.Instant) ActionOutcome {
	return ActionOutcome{Verdict: Passed, Body: []byte("{}")}
}

// Every answer is dated by the clock, whatever of the controller makes it, also in a family's own form that holds a Date.
func TestClockDatesAnswers(t *testing.T) {
	t.Parallel()
	form := func(s int) profile.Value[profile.Answer] {
		a := status(s)
		a.V.Headers = [][]string{{"Date", "then"}}
		return a
	}
	rules := logRules
	rules.Unauthorized, rules.Logout, rules.Forbidden = form(401), form(204), form(403)
	rules.NotFound = profile.Value[profile.Answer]{} // the controller's own
	clk := clock.NewDriven(time.Unix(2000, 0))
	const (
		sessions, accounts = "/redfish/v1/SessionService/Sessions", "/redfish/v1/AccountService/Accounts"
		unlisted, acting   = "/log/Actions/Unlisted", "/acts/Actions/Run"
	)
	src := logCapture(nil)
	for path, body := range map[string]string{
		sessions: `{"Members":[]}`, accounts: `{"Members":[]}`, "/subs": `{"Members":[]}`,
		"/redfish/v1/AccountService": `{"Accounts":{"@odata.id":"` + accounts + `"}}`,
		"/acts":                      `{"Actions":{"#Run":{"target":"` + acting + `"}}}`,
	} {
		src[path] = Resource{Status: 200, Body: []byte(body)}
	}
	shut := controllerShut{}
	s, err := New(src, testErrs, null.New(clk), clk,
		WithSessions(Sessions{Seed: []byte("log"), Profile: rules,
			Accounts: []Account{{UserName: "a", Password: "pw-a-0123", RoleID: "Administrator"}}}),
		WithIPMI(IPMISettings{SEL: SEL{Log: "log"}}),
		WithRelays(func(path string) Relayer {
			if path == "/relayed" {
				return shut
			}
			return nil
		}),
		WithWrites(Writes{Forms: writeForms(), Behaviour: answering{},
			Logs: []EventLog{oneLog},
			Events: &Events{Subscriptions: "/subs", Stream: "/stream",
				EventService: platform.EventService{Subscriptions: 1, Streams: 1, Timeout: time.Second}}}),
		WithBootTime("bmc", time.Minute))
	testkit.Must(t, err)
	testkit.Must(t, IPMITable{s: s, ctx: t.Context(), may: func() error { return nil }}.SetClock(time.Unix(90000, 0)))
	login := s.Do(t.Context(), &Request{Method: "POST", Path: sessions, Body: []byte(`{"UserName":"a","Password":"pw-a-0123"}`)})
	token, _ := header(login.Header, "X-Auth-Token")
	at, _ := header(login.Header, "Location")
	const subscription = `{"Destination":"https://192.0.2.1/","Protocol":"Redfish","Context":"c"}`
	const account = `{"UserName":"b","Password":"pw-b-0123","RoleId":"Administrator"}`
	dated := func(what string, a Answer, want int) {
		t.Helper()
		if got, n := header(a.Header, "Date"); a.Status != want || n != 1 || got != "Fri, 02 Jan 1970 01:00:00 GMT" {
			t.Errorf("%s = %d %s, dated %s, %d times, want %d at the controller's time", what, a.Status, a.Body, got, n, want)
		}
	}
	dated("a login", login, 201)
	dated("no credentials", s.Do(t.Context(), &Request{Method: "GET", Path: "/log"}), 401)
	dated("a fault's", s.Failure("/log", 500), 500)
	dated("one too many", s.Unavailable(503), 503)
	for _, c := range []struct {
		method, path, body string
		want               int
	}{
		{"GET", "/log", "", 200}, {"GET", "/absent", "", 404}, {"PUT", "/log", "{}", 405}, {"PATCH", "/log", "{}", 405},
		{"GET", "/relayed", "", 503},
		{"GET", sessions, "", 200}, {"GET", at, "", 200}, {"GET", sessions + "/none", "", 404},
		{"POST", accounts, account, 201}, {"GET", accounts, "", 200}, {"GET", accounts + "/2", "", 200},
		{"GET", accounts + "/none", "", 404}, {"PUT", accounts + "/2", "{}", 405},
		{"GET", "/subs", "", 200}, {"POST", "/subs", subscription, 201}, {"GET", "/subs", "", 200}, {"GET", "/subs/1", "", 200},
		{"POST", "/subs", subscription, 400}, {"PUT", "/subs/1", "{}", 405}, {"DELETE", "/subs/1", "", 204},
		{"DELETE", "/subs/1", "", 404}, {"GET", "/subs/1", "", 404},
		{"GET", "/stream", "", 200}, {"GET", "/stream", "", 503},
		{"PATCH", unlisted, "{}", 404}, {"POST", unlisted, "", 400}, {"POST", acting, "", 200},
		{"PATCH", "/log", "{}", 403},
		{"DELETE", at, "", 204},
	} {
		s.locked = c.want == 403
		r := &Request{Method: c.method, Path: c.path, Body: []byte(c.body),
			Header: []wire.Header{{Name: "X-Auth-Token", Value: token}}}
		if c.body != "" {
			props, _ := redfish.ReadPatch(r.Body)
			r.Write = &Write{Props: props}
		}
		dated(c.method+" "+c.path, s.Do(t.Context(), r), c.want)
	}
	s.downUntil = clk.Now().Add(time.Minute)
	dated("one that boots", s.Do(t.Context(), &Request{Method: "PATCH", Path: "/log"}), 503)
}

// controllerShut is a relay that is shut.
type controllerShut struct{ Relayer }

func (controllerShut) Open(machine.Instant) bool { return false }
func (controllerShut) NotReady() []byte          { return nil }

// What is kept of the dates of the machine's is one of each key that the controller shows a date of.
func TestDatingsRefused(t *testing.T) {
	t.Parallel()
	clk := clock.NewDriven(time.Unix(2000, 0))
	since := statekey.Region("host", statekey.BootProgressSince)
	m := machinetest.New(clk, map[statekey.Key]machine.Value{since: {Text: "1970-01-01T00:10:00Z", Validity: machine.Valid}})
	w := Writes{Forms: writeForms(), Systems: map[string]string{"/a": "host", "/b": "host"}}
	s, err := New(logCapture(nil), testErrs, m, clk, WithWrites(w), WithBootTime("bmc", 0))
	testkit.Must(t, err)
	one := Dating{Key: since, At: time.Unix(600, 0), Shown: time.Unix(7, 0)}
	other := Dating{Key: statekey.Region("other", statekey.BootProgressSince), At: one.At, Shown: one.Shown}
	for what, c := range map[string]struct {
		ds   []Dating
		want error
	}{
		"one":                   {[]Dating{one}, nil},
		"one key twice":         {[]Dating{one, one}, ErrDurable},
		"a key of no system's":  {[]Dating{other}, ErrDurable},
		"a key of another kind": {[]Dating{{Key: statekey.Region("host", statekey.PowerRegion)}}, ErrDurable},
	} {
		if _, err := s.Prepare(Durable{Dated: c.ds}); err != c.want { //nolint:errorlint // as it is
			t.Errorf("%s: %v, want %v", what, err, c.want)
		}
	}
	if got := s.Fit(Durable{Dated: []Dating{other, one}}).Dated; len(got) != 1 || got[0] != one {
		t.Errorf("of another level's dates %+v fit, want %+v", got, one)
	}
	for text, want := range map[string]string{"1970-01-01T00:10:00Z": "1970-01-01T00:00:07Z",
		"1970-01-01T00:10:01Z": "1970-01-01T00:10:01Z", "1970-01-01T00:10:00.7Z": "1970-01-01T00:10:00Z", "none": "none"} {
		testkit.Must(t, s.Restore(Durable{Dated: []Dating{one}}))
		if got := s.shownText("/a", since, []byte("null"), text, Live(m.View())); got != want {
			t.Errorf("%s shows as %s, want %s", text, got, want)
		}
	}
	const text = "1970-01-01T00:10:01Z"
	s.clock.now.Store(&reading{ahead: time.Hour})
	if got := s.shownText("/a", statekey.Region("host", statekey.BootTarget), nil, text, Live(m.View())); got != text {
		t.Errorf("another key's text shows as %s", got)
	}
}

// NTP that is on as a state is restored takes the clock's set away, and no date from before.
func TestClockRestoredUnderNTP(t *testing.T) {
	t.Parallel()
	clk := clock.NewDriven(time.Unix(2000, 0))
	since := statekey.Region("host", statekey.BootProgressSince)
	m := machinetest.New(clk, map[statekey.Key]machine.Value{since: {Text: "1970-01-01T00:10:00Z", Validity: machine.Valid}})
	src := logCapture(nil)
	src["/ntp"] = Resource{Status: 200, Body: []byte(`{"On":true}`)}
	s, err := New(src, testErrs, m, clk, WithBootTime("bmc", 0),
		WithSessions(Sessions{Seed: []byte("log"), Profile: logRules}),
		WithIPMI(IPMISettings{SEL: SEL{Log: "log", NTPAt: Place{"/ntp", "/On"}}}),
		WithWrites(Writes{Forms: writeForms(), Systems: map[string]string{"/a": "host"},
			Logs: []EventLog{oneLog}}))
	testkit.Must(t, err)
	want := []Dating{{Key: since, At: time.Unix(600, 0).UTC(), Shown: time.Unix(7, 0)}}
	testkit.Must(t, s.Restore(Durable{ClockAhead: time.Hour, Dated: want}))
	if d := s.Save(); d.ClockAhead != 0 || !slices.Equal(d.Dated, want) {
		t.Errorf("restored, the clock is %v ahead with the dates %v, want none and %v", d.ClockAhead, d.Dated, want)
	}
}

// What a snapshot keeps is nothing for a clock that has only ever been the reference, else each date as it is shown, which
// outlasts the clock's going back. Each machine's date and each controller's clock is its own.
func TestClockKept(t *testing.T) {
	t.Parallel()
	clk := clock.NewDriven(time.Unix(2000, 0))
	first, second := statekey.Region("host", statekey.BootProgressSince), statekey.Region("peer", statekey.BootProgressSince)
	m := machinetest.New(clk, map[statekey.Key]machine.Value{first: {Text: "1970-01-01T00:10:00Z", Validity: machine.Valid},
		second: {Text: "1970-01-01T00:10:00Z", Validity: machine.Valid}})
	made := func() *Sim {
		s, err := New(logCapture(nil), testErrs, m, clk, WithBootTime("bmc", 0),
			WithWrites(Writes{Forms: writeForms(), Systems: map[string]string{"/a": "host", "/b": "peer", "/c": "dateless"},
				Logs: []EventLog{oneLog}}))
		testkit.Must(t, err)
		return s
	}
	s := made()
	shown := func(what string, ahead time.Duration, want ...int64) {
		t.Helper()
		d := s.Save()
		var got []int64
		for _, x := range d.Dated {
			got = append(got, x.Shown.Unix())
		}
		if d.ClockAhead != ahead || !slices.Equal(got, want) {
			t.Errorf("%s: %v ahead with dates shown at %d, want %v and %d", what, d.ClockAhead, got, ahead, want)
		}
	}
	s.synchronise()
	shown("never set", 0)
	s.clock.now.Store(&reading{ahead: time.Hour, dated: []Dating{{Key: first, At: time.Unix(600, 0), Shown: time.Unix(7, 0)}}})
	shown("set", time.Hour, 7, 4200)
	s.synchronise()
	shown("synchronised", 0, 7, 4200)
	s.setClock(func(time.Time) time.Duration { return time.Minute })
	view, other := m.View(), made()
	if got := other.Time(s.timing(Live(view))); got.Unix() != 2000 {
		t.Errorf("on a view that another controller timed the clock is at %v", got)
	}
	if got := other.timing(s.timing(Live(view))); got.told.of != other {
		t.Error("a view that two controllers timed does not tell the time of the second")
	}
}

// hiding is a machine that holds key from its controller while hidden is set, as a desync does.
type hiding struct {
	machine.Machine
	key    statekey.Key
	hidden bool
}

func (h *hiding) View() machine.Instant {
	if h.hidden {
		return lacking{h.Machine.View(), h.key}
	}
	return h.Machine.View()
}

type lacking struct {
	machine.Instant
	key statekey.Key
}

func (w lacking) Value(k statekey.Key) (machine.Value, bool) {
	if k == w.key {
		return machine.Value{}, false
	}
	return w.Instant.Value(k)
}

// An event that a desync hides from the controller as the clock is set is dated by the clock as the controller learns of it,
// where one that it knew of stays as it was.
func TestClockLearnsLate(t *testing.T) {
	t.Parallel()
	clk := clock.NewDriven(time.Unix(2000, 0))
	since := statekey.Region("host", statekey.BootProgressSince)
	src := logCapture(nil)
	src["/a"] = Resource{Status: 200, Body: []byte(`{"Since":"then"}`)}
	for hidden, want := range map[bool]string{false: "1970-01-01T00:10:00Z", true: "1970-01-01T01:10:00Z"} {
		m := &hiding{machinetest.New(clk, map[statekey.Key]machine.Value{since: {Text: "1970-01-01T00:10:00Z",
			Validity: machine.Valid}}), since, hidden}
		s, err := New(src, testErrs, m, clk, WithBootTime("bmc", 0),
			WithBinding(Binding{At: func(string) []BoundProperty {
				return []BoundProperty{{Pointer: "/Since", Key: since, Kind: Text}}
			}}),
			WithWrites(Writes{Forms: writeForms(), Systems: map[string]string{"/a": "host"}, Logs: []EventLog{oneLog}}))
		testkit.Must(t, err)
		s.setClock(func(time.Time) time.Duration { return time.Hour })
		m.hidden = false
		got := s.Answer(t.Context(), &Request{Method: http.MethodGet, Path: "/a"}, Live(s.m.View()))
		if string(got.Body) != `{"Since":"`+want+`"}` {
			t.Errorf("hidden %v as the clock is set, the event is shown as %s, want %s", hidden, got.Body, want)
		}
	}
}
