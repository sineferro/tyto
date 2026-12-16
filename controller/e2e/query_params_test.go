// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"context"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/machinetest"
	"github.com/sineferro/tyto/platform/profile"
)

// sysKept is the system as a $select that names no property leaves it, with rest after the annotations.
func sysKept(rest string) string {
	return `{"@odata.id":"` + qSys + `","@odata.type":"#ComputerSystem.v1_1_0.ComputerSystem"` + rest + `}`
}

const relayDate = "Mon, 01 Dec 2025 08:00:00 GMT"

// datedRelay answers with a Date of its own, as a relayed controller does.
type datedRelay struct{ answering }

func (r *datedRelay) Relay(ctx context.Context, req *controller.Request, snap machine.Instant) controller.Answer {
	a := r.answering.Relay(ctx, req, snap)
	a.Header = hdr("Date", relayDate)
	return a
}

func TestQueryParameters(t *testing.T) {
	t.Run("T-REPLAY-087", func(t *testing.T) {
		t.Run("$select keeps the named properties in the captured order, and the annotations", func(t *testing.T) {
			pathed := qServed(2)
			pathed.Select = manually(profile.Rule{Support: profile.Served, Paths: true})
			ignored := qServed(2)
			ignored.Select = manually(profile.Rule{Support: profile.Ignored})
			for _, c := range []struct {
				name, query string
				rules       profile.Queries
				want        string
			}{
				{"two names", "$select=Id,Name", qServed(2), sysKept(`,"Id":"1","Name":"Sys"`)},
				{"in another order", "$select=Name,Id", qServed(2), sysKept(`,"Id":"1","Name":"Sys"`)},
				{"an absent name", "$select=TytoAbsent", qServed(2), sysKept("")},
				{"a path where the profile has none names no property", "$select=Status/Health", qServed(2), sysKept("")},
				{"a path within a property", "$select=Status/Health", pathed, sysKept(`,"Status":{"Health":"OK"}`)},
				{"a path and the property holding it", "$select=Status/Health,Status", pathed,
					sysKept(`,"Status":{"Health":"OK","State":"Enabled"}`)},
				{"paths that name nothing within", "$select=Status/TytoAbsent,Id/Health,Name", pathed, sysKept(`,"Name":"Sys"`)},
			} {
				t.Run(c.name, func(t *testing.T) { answered(t, qsim(t, capture(), nil, c.rules).get(qSys, c.query), c.want) })
			}
			asCapturedBody(t, qsim(t, capture(), nil, ignored).get(qSys, "$select=Id"), sysBody)
		})
		t.Run("$top and $skip take a window of the members, and link nothing", func(t *testing.T) {
			unbounded := qServed(2)
			unbounded.TopSkip = manually(profile.Rule{Support: profile.Served})
			for _, c := range []struct {
				query string
				rules profile.Queries
				want  string
			}{
				{"$top=2&$skip=1", qServed(2), logPage(1, 3, "")},
				{"$skip=1&$top=2", qServed(2), logPage(1, 3, "")},
				{"$top=0", qServed(2), logPage(0, 0, "")},
				{"$top=1000", qServed(2), logPage(0, 7, "")},
				{"$skip=1", qServed(2), logPage(1, 7, "")},
				{"$skip=7", qServed(2), logPage(7, 7, "")},
				{"$top=5000", unbounded, logPage(0, 7, "")},
				{"$skip=1&$top=9223372036854775807", unbounded, logPage(1, 7, "")},
			} {
				t.Run(c.query, func(t *testing.T) {
					answered(t, qsim(t, capture(), nil, c.rules).get(qEntries, c.query), c.want)
				})
			}
		})
		t.Run("a window of an empty collection leaves it as captured", func(t *testing.T) {
			r := qsim(t, capture(), nil, qServed(2))
			for _, q := range []string{"$top=1", "$skip=1", "$top=0&$skip=3"} {
				answered(t, r.get(qEmpty, q), emptyBody)
			}
		})
		t.Run("a window is refused where it cannot be taken", func(t *testing.T) {
			r := qsim(t, capture(), nil, qServed(2))
			refusedWith(t, r.get(qSys, "$top=1"), qServed(2).TopSkip.V.Refusal)
			refusedWith(t, r.get(qEntries, "$top=1001"), qServed(2).Range.V)
		})
		t.Run("only is the one member of a collection of one, in the member's head", func(t *testing.T) {
			inlined := `{"@odata.id":"/redfish/v1/Inline","Members":[{"Id":"i"}]}`
			bodies := capture()
			bodies["/redfish/v1/Inline"] = inlined
			r := qsim(t, bodies, nil, qServed(2))
			asCapturedBody(t, r.get(qCPUs, "only"), cpuBody)
			answered(t, r.get("/redfish/v1/Inline", "only"), `{"Id":"i"}`)
			asCapturedBody(t, r.get(qEmpty, "only"), emptyBody)
			asCapturedBody(t, r.get(qEntries, "only"), logPage(0, 7, ""))
			refusedWith(t, r.get(qSys, "only"), qServed(2).Only.V.Refusal)
		})
		t.Run("only is what the profile says: ignored, or refused", func(t *testing.T) {
			ignores := qServed(2)
			ignores.Only = manually(profile.Rule{Support: profile.Ignored})
			asCapturedBody(t, qsim(t, capture(), nil, ignores).get(qCPUs, "only"), cpusBody)
			refusedWith(t, qsim(t, capture(), nil, qOff()).get(qCPUs, "only"), qOff().Only.V.Refusal)
		})
		t.Run("only on a collection of one relayed member is that relay's answer", func(t *testing.T) {
			relay := &datedRelay{answering: answering{tag: "relayed", open: true}}
			r := qsim(t, capture(), nil, qServed(2), relaying(func(p string) bool { return p == qCPU }, relay))
			got := r.get(qCPUs, "only")
			if got.status != 200 || got.body != "relayed" {
				t.Errorf("= %d %q, want the relay's answer", got.status, got.body)
			}
			if dates := wire.Values(got.head, "Date"); len(dates) != 1 || dates[0] != relayDate {
				t.Errorf("Date %q, want the relay's alone, %q", dates, relayDate)
			}
			if relay.paths == nil || relay.paths[0] != qCPU {
				t.Errorf("the relay was asked for %v, want %s", relay.paths, qCPU)
			}
			copied := &controller.Frozen{Own: datedAt{machinetest.New(r.clk, nil).View(), epoch.Add(-time.Hour)}}
			r.sim.Do(context.Background(), &controller.Request{Method: "GET", Path: qCPUs, RawQuery: "only",
				Stale: func() *controller.Frozen { return copied }})
			if len(relay.frozen) != 2 || relay.frozen[0] != nil || relay.frozen[1] != copied {
				t.Errorf("the relay answered on the copies %v, want none and then the stale surface's", relay.frozen)
			}
		})
		t.Run("each refused parameter answers with its own refusal", func(t *testing.T) {
			off := qOff()
			for _, c := range []struct {
				path, query string
				want        profile.Refusal
			}{
				{qSys, "$select=Id", off.Select.V.Refusal}, {qEntries, "$top=1", off.TopSkip.V.Refusal},
				{qEntries, "$skip=1", off.TopSkip.V.Refusal}, {qCPUs, "only", off.Only.V.Refusal},
			} {
				t.Run(c.path+"?"+c.query, func(t *testing.T) {
					refusedWith(t, qsim(t, capture(), nil, off).get(c.path, c.query), c.want)
				})
			}
		})
	})
}

// The order a query is answered in: the capture's answer to the whole query, a malformed parameter anywhere, an unknown
// one, the combination rule, then each parameter's rule.
func TestQueryPrecedence(t *testing.T) {
	served, off := qServed(2), qOff()
	t.Run("refusals in order", func(t *testing.T) {
		for _, c := range []struct {
			name, path, query string
			rules             profile.Queries
			want              profile.Refusal
		}{
			{"unknown, then malformed", qEntries, "$tyto=1&$top=-1", served, served.Malformed.V},
			{"malformed, then unknown", qEntries, "$top=-1&$tyto=1", served, served.Malformed.V},
			{"malformed where parameters are refused", qEntries, "$top=x", off, off.Malformed.V},
			{"an empty $select where it is refused", qSys, "$select=", off, off.Malformed.V},
			{"unknown, then a select", qSys, "$tyto=1&$select=Id", served, served.Unknown.V},
			{"unknown where parameters are refused", qSys, "$tyto=1&$select=Id", off, off.Unknown.V},
			{"expand with select", qCPUs, "$expand=.&$select=Id", served, served.Combination.V},
			{"only with expand", qCPUs, "only&" + qLevels1, served, served.Combination.V},
			{"only with top", qEntries, "only&$top=1", served, served.Combination.V},
			{"expand with select where both are refused", qCPUs, "$expand=.&$select=Id", off, off.Combination.V},
			{"select, then top, where both are refused", qSys, "$select=Id&$top=1", off, off.Select.V.Refusal},
		} {
			t.Run(c.name, func(t *testing.T) { refusedWith(t, qsim(t, capture(), nil, c.rules).get(c.path, c.query), c.want) })
		}
	})
	t.Run("the capture's answer to a combination comes before the combination rule", func(t *testing.T) {
		answer := `{"@odata.id":"` + qCPUs + `","Id":"combined"}`
		r := qsim(t, capture(), map[string]string{qCPUs + "?$expand=.&$select=Id": answer}, served)
		asCapturedBody(t, r.get(qCPUs, "$expand=.&$select=Id"), answer)
		refusedWith(t, r.get(qCPUs, "$expand=.&$select=Name"), served.Combination.V)
	})
	t.Run("the capture's answer to a query comes before the malformed and unknown refusals", func(t *testing.T) {
		answer := `{"@odata.id":"` + qEntries + `","Id":"paged"}`
		r := qsim(t, capture(), map[string]string{qEntries + "?$skiptoken=2": answer, qEntries + "?$top=x": answer}, served)
		asCapturedBody(t, r.get(qEntries, "$skiptoken=2"), answer)
		asCapturedBody(t, r.get(qEntries, "$top=x"), answer)
		refusedWith(t, r.get(qEntries, "$skiptoken=3"), served.Unknown.V)
		refusedWith(t, r.get(qEntries, "$top=y"), served.Malformed.V)
	})
	t.Run("a query changes nothing where the path or method takes none", func(t *testing.T) {
		src := qheld(capture())
		src.answers[qGone] = controller.Resource{Status: 404, Body: []byte(`{"error":"gone"}`), Header: hdr("ETag", `"gone"`)}
		r := qsimOver(t, src, reader{bodies: capture()}, served, qbound)
		for _, c := range []struct{ method, path string }{{"GET", "/redfish/v1/Absent"}, {"PATCH", qSys}, {"GET", qGone}} {
			plain, queried := r.do(c.method, c.path, ""), r.do(c.method, c.path, "$select=Id&$tyto=1")
			if queried.status != plain.status || queried.body != plain.body {
				t.Errorf("%s %s with a query = %d %.100q, want it as without: %d %.100q", c.method, c.path, queried.status,
					queried.body, plain.status, plain.body)
			}
		}
	})
}

func TestQueryMalformed(t *testing.T) {
	served := qServed(3)
	r := qsim(t, capture(), nil, served)
	names := make([]string, 257)
	for i := range names {
		names[i] = "n" + strconv.Itoa(i)
	}
	t.Run("a value that cannot be read gets the malformed refusal, quoting nothing", func(t *testing.T) {
		for _, query := range []string{
			"$top=-1" + qPlanted, "$top=" + qPlanted, "$top=", "$top", "$top=-1", "$top=1.5", "$top=%2B1",
			"$skip=99999999999999999999999", "$skip=-1", "$top=1&$top=2", "$top=1&$top=1", "%24top=1&$top=1",
			"$expand=", "$expand=" + qPlanted, "$expand=.($levels=" + qPlanted + ")", "$expand=.($levels=-1)",
			"$expand=.($levels=99999999999999999999)", "$expand=.($levels=1", "$expand=.(($levels=1))",
			"$expand=.($levels=1;$select=Id)", "$expand=." + strings.Repeat("(", 4096) + strings.Repeat(")", 4096),
			"$expand=.&$expand=.", "$select=", "$select=Id,,Name", "%zz" + qPlanted, "%2", "only=" + qPlanted,
			"only&only", "$select=%0d%0a" + qPlanted, "$select=Id%00", "$select=%ff" + qPlanted,
			"$top=1%26$skip=1", "$top=1;$skip=1", "&$top=1", "$top=1&&$skip=1", "$expand=.($levels=01)",
			"$select=" + strings.Join(names, ","),
		} {
			refusedWith(t, r.get(qEntries, query), served.Malformed.V)
		}
		answered(t, r.get(qSys, "$select="+strings.Join(names[:256], ",")), sysKept(""))
	})
	t.Run("a select of 16K names is refused before its names are read", func(t *testing.T) {
		many := make([]string, 16<<10)
		for i := range many {
			many[i] = "n" + strconv.Itoa(i)
		}
		query := "$select=" + strings.Join(many, ",")
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		got := r.get(qEntries, query)
		runtime.ReadMemStats(&after)
		refusedWith(t, got, served.Malformed.V)
		if used := after.TotalAlloc - before.TotalAlloc; used > 128<<10 {
			t.Errorf("refusing %d names allocated %d bytes", len(many), used)
		}
	})
	t.Run("an unknown $ parameter gets the profile's unknown refusal; another parameter says nothing", func(t *testing.T) {
		for _, query := range []string{"$" + qPlanted + "=1", "$Expand=.", "$TOP=1", "$filter=Id%20eq%20" + qPlanted,
			"$excerpt", "%24" + qPlanted} {
			refusedWith(t, r.get(qEntries, query), served.Unknown.V)
		}
		other := qServed(3)
		other.Unknown = manually(qrefusal(422, "QueryNotSupported"))
		refusedWith(t, qsim(t, capture(), nil, other).get(qEntries, "$excerpt"), other.Unknown.V)
		for _, query := range []string{qPlanted + "=1", "ONLY", "Only=1", "tyto=%24top%3D1", "%2524top=1"} {
			asCapturedBody(t, r.get(qSys, query), sysBody)
		}
	})
	t.Run("a query captured as asked, unknown or malformed, is answered as captured, not refused", func(t *testing.T) {
		asked := map[string]string{"$skiptoken=2": logPage(2, qEntryN, ""), "$top=-1": logPage(3, qEntryN, "")}
		byTarget := map[string]string{}
		for query, body := range asked {
			byTarget[qEntries+"?"+query] = body
		}
		seen := qsim(t, capture(), byTarget, served)
		for query, body := range asked {
			asCapturedBody(t, seen.get(qEntries, query), body)
		}
		refusedWith(t, seen.get(qEntries, "$skiptoken=3"), served.Unknown.V)
	})
	t.Run("counts past the most, and levels past the profile's, are refused", func(t *testing.T) {
		refusedWith(t, r.get(qEntries, "$top=9223372036854775807"), served.Range.V)
		refusedWith(t, r.get(qCPUs, "$expand=.($levels=4)"), served.Expand[""].V.Refusal)
		refusedWith(t, r.get(qCPUs, "$expand=.($levels=2147483648)"), served.Expand[""].V.Refusal)
		answered(t, r.get(qEntries, "$skip=9223372036854775807"), logPage(7, 7, ""))
	})
}

// afterDelay sends a GET of path and query and fails unless it is answered only once the clock has moved delay past the
// moment the controller began to wait: nothing a second before, the answer at it.
func (r *qrig) afterDelay(path, query string, delay time.Duration, h ...wire.Header) qans {
	r.t.Helper()
	done := make(chan qans, 1)
	go func() {
		done <- flat(r.sim.Do(context.Background(), &controller.Request{Method: "GET", Path: path, RawQuery: query, Header: h}))
	}()
	if err := r.clk.BlockUntil(1, 10*time.Second); err != nil {
		select {
		case <-done:
			r.t.Fatalf("GET %s?%.80s was answered at once, not after the delay", path, query)
		default:
			r.t.Fatalf("GET %s?%.80s never waited on the clock: %v", path, query, err)
		}
	}
	r.clk.Advance(delay - time.Second)
	select {
	case <-done:
		r.t.Fatalf("GET %s?%.80s was answered a second before its delay", path, query)
	default:
	}
	r.clk.Advance(time.Second)
	return <-done
}

func redirectedTo(t *testing.T, got qans, want string) {
	t.Helper()
	if got.status != 301 || got.body != "" || len(wire.Values(got.head, "Location")) != 1 ||
		wire.Values(got.head, "Location")[0] != want {
		t.Errorf("= %d %.100q, Location %q; want 301 to %q", got.status, got.body, wire.Values(got.head, "Location"), want)
	}
}

// A level that reads no query answers every query alike, after its delay: with the capture's answer to that query where
// it holds one, else with the profile's one refusal.
func TestQueriesUnread(t *testing.T) {
	const delay = 10 * time.Second
	host := wire.Header{Name: "Host", Value: "bmc"}
	answer := `{"@odata.id":"` + qSys + `","Id":"1"}`
	asked := map[string]string{qSys + "?$select=Id&tyto=1": answer, qBelow + "?$select=Id&tyto=1": answer}
	redirects := qOff()
	redirects.All = manually(profile.Refusal{Status: 301, Form: profile.Empty, Location: "https://"})
	redirects.AllAfter = manually(delay)
	t.Run("a query the capture holds is answered as captured", func(t *testing.T) {
		got := qsim(t, capture(), asked, redirects).afterDelay(qSys, "$select=Id&tyto=1", delay, host)
		if got.status != 200 || got.body != answer {
			t.Errorf("= %d %.100q, want the captured answer", got.status, got.body)
		}
	})
	t.Run("any other query is redirected to its slash form on the host", func(t *testing.T) {
		r := qsim(t, capture(), asked, redirects)
		for query, want := range map[string]string{"$select=Id": "https://bmc" + qSys + "/?$select=Id",
			"$select=Id&tyto=2":        "https://bmc" + qSys + "/?$select=Id&tyto=2",
			"$skip=1%00%3D%01$top%001": "https://bmc" + qSys + "/?$skip=1%00%3D%01$top%001"} {
			redirectedTo(t, r.afterDelay(qSys, query, delay, host), want)
		}
		redirectedTo(t, r.afterDelay(qSys+"/", "$select=Id", delay, host), "https://bmc"+qSys+"/?$select=Id")
		q := "$select=Id&tyto=1"
		redirectedTo(t, r.afterDelay(qBelow, q, delay, host), "https://bmc"+qBelow+"/?"+q)
		asCapturedBody(t, r.get(qSys, ""), sysBody)
	})
	t.Run("a host that is not one is named by none", func(t *testing.T) {
		r := qsim(t, capture(), asked, redirects)
		for _, h := range []string{"bmc/x", "bmc?x", "bmc#x", "user@bmc", "b mc", ""} {
			redirectedTo(t, r.afterDelay(qSys, "$select=Id", delay, wire.Header{Name: "Host", Value: h}),
				"https://"+qSys+"/?$select=Id")
		}
		redirectedTo(t, r.afterDelay(qSys, "$select=Id", delay, host, host), "https://"+qSys+"/?$select=Id")
	})
	t.Run("a stale surface's copy is asked once the delay is over, whether it went stale or caught up meanwhile",
		func(t *testing.T) {
			held := epoch.Add(-time.Hour) // the copy's date, which no answer of the clock's carries
			for name, c := range map[string]struct {
				staleAfter bool
				want       time.Time
			}{"went stale": {true, held}, "caught up": {false, epoch.Add(delay)}} {
				t.Run(name, func(t *testing.T) {
					r := qsim(t, capture(), asked, redirects)
					copied := &controller.Frozen{Own: datedAt{machinetest.New(r.clk, nil).View(), held}}
					stale := func() *controller.Frozen {
						if r.clk.Now().Before(epoch.Add(delay)) != c.staleAfter {
							return copied
						}
						return nil
					}
					got := r.staleAfterDelay(qSys, "$select=Id&tyto=1", delay, stale, host)
					if dates := wire.Values(got.head, "Date"); len(dates) != 1 || dates[0] != c.want.Format(http.TimeFormat) {
						t.Errorf("Date %q, want %s: the copy as it stands once the delay is over", dates, c.want)
					}
				})
			}
		})
	t.Run("a query on a write is no read, so it is answered as without", func(t *testing.T) {
		r := qsim(t, capture(), asked, redirects)
		plain, queried := r.do("PATCH", qSys, ""), r.do("PATCH", qSys, "$select=Id", host)
		if queried.status != plain.status || queried.body != plain.body {
			t.Errorf("PATCH with a query = %d %.100q, want it as without: %d", queried.status, queried.body, plain.status)
		}
	})
	t.Run("the refusal is the profile's, in its form, for every query alike", func(t *testing.T) {
		gone := qOff()
		gone.All = manually(qrefusal(404, "ResourceNotFound"))
		r := qsim(t, capture(), nil, gone)
		first := r.get(qSys, "$select=Id")
		refusedWith(t, first, gone.All.V)
		for _, query := range []string{"only", "$expand=.", "tyto=1", "$top=1"} {
			if got := r.get(qSys, query); got.status != first.status || got.body != first.body {
				t.Errorf("GET ?%s = %d %.100q;\nwant the refusal %d %.100q", query, got.status, got.body, first.status,
					first.body)
			}
		}
		asCapturedBody(t, r.get(qSys, ""), sysBody)
		paged := qOff()
		paged.All = manually(profile.Refusal{Status: 404, Form: profile.Page})
		if got := qsim(t, capture(), nil, paged).get(qSys, "$select=Id"); got.status != 404 || got.body != wrapped.Page.V {
			t.Errorf("a level answering queries with its page = %d %.100q, want 404 and the page", got.status, got.body)
		}
	})
}

// A body a query derives goes out with no ETag, and repeats none in itself where the family states that the body
// repeats its tag; as captured where it does not.
func TestDerivedBodyTag(t *testing.T) {
	tagged := func(body string) string {
		return strings.Replace(body, `{"@odata.id"`, `{"@odata.etag":"\"capturedtag01\"","@odata.id"`, 1)
	}
	bodies := capture()
	bodies[qSys], bodies[qCPUs] = tagged(sysBody), tagged(cpusBody)
	for _, q := range []struct{ path, query, holds string }{{qSys, "$select=Id", `"Id":"1"`}, {qCPUs, "$expand=.", `"Id":"1"`}} {
		for _, c := range []struct {
			rule profile.ETag
			kept bool
		}{{profile.ETag{Digits: 12, InBody: profile.AsHeader}, false}, {profile.ETag{Digits: 12}, true}} {
			got := qsim(t, bodies, nil, qServed(2), controller.WithBinding(binding(c.rule))).get(q.path, q.query)
			if got.status != 200 || got.tag() != "" || strings.Contains(got.body, "capturedtag01") != c.kept ||
				!strings.Contains(got.body, q.holds) {
				t.Errorf("%s %+v: %d %v %s; want no ETag, and the body's own kept: %v", q.query, c.rule, got.status, got.head,
					got.body, c.kept)
			}
		}
	}
}
