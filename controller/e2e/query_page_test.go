// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/libhootl/redfish"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine"
)

const (
	skipAll   = "9223372036854775807"
	qBelowLog = "/redfish/v1/SessionService/Sessions/a/Inventory"
)

// pagedLog serves the log in pages of three.
func pagedLog() profile.Queries { return qPaged(qServed(2), "LogEntryCollection", 3) }

func TestPaging(t *testing.T) {
	t.Run("T-REPLAY-084", func(t *testing.T) {
		r := qsim(t, capture(), nil, pagedLog())
		t.Run("each page links the next as $skip of the members so far, the last links none", func(t *testing.T) {
			answered(t, r.get(qEntries, ""), logPage(0, 3, skipLink(3)))
			answered(t, r.get(qEntries, "$skip=3"), logPage(3, 6, skipLink(6)))
			answered(t, r.get(qEntries, "$skip=6"), logPage(6, 7, ""))
		})
		t.Run("the client's own query never reaches a nextLink, nor its top", func(t *testing.T) {
			got := r.get(qEntries, "tyto"+qPlanted+"=1")
			answered(t, got, logPage(0, 3, skipLink(3)))
			answered(t, r.get(qEntries, "$top=5&$skip=1"), logPage(1, 4, skipLink(4)))
		})
		t.Run("a skip at or past the end gives one member and links nothing; a top of 0 links itself", func(t *testing.T) {
			for _, q := range []string{"$skip=7", "$skip=" + skipAll, "$skip=" + skipAll + "&$top=1000"} {
				answered(t, r.get(qEntries, q), logPage(6, 7, ""))
			}
			answered(t, r.get(qEntries, "$top=0"), logPage(0, 0, skipLink(0)))
		})
		t.Run("a collection links its next page by the name it gives itself", func(t *testing.T) {
			named := capture()
			id := `"@odata.id":"` + qEntries + `"`
			slashed := `"@odata.id":"` + strings.ReplaceAll(qEntries, "/", `\/`) + `\/"`
			named[qEntries] = strings.Replace(named[qEntries], id, slashed, 1)
			want := strings.Replace(logPage(0, 3, qEntries+"/?$skip=3"), id, slashed, 1)
			answered(t, qsim(t, named, nil, pagedLog()).get(qEntries, ""), want)
		})
		t.Run("a collection with no members is served as captured", func(t *testing.T) {
			asCapturedBody(t, qsim(t, capture(), nil, qPaged(qServed(2), "EmptyCollection", 3)).get(qEmpty, ""), emptyBody)
		})
		t.Run("a select keeps the link to the next page", func(t *testing.T) {
			want := `{"@odata.id":"` + qEntries + `","@odata.type":"#LogEntryCollection.LogEntryCollection","Members":[` +
				ref(qEntries+"/1") + "," + ref(qEntries+"/2") + "," + ref(qEntries+"/3") +
				`],"Members@odata.nextLink":"` + skipLink(3) + `"}`
			answered(t, r.get(qEntries, "$select=Members"), want)
		})
		t.Run("an expand inlines the members of the page the window takes, and links the next", func(t *testing.T) {
			path, bodies, _, _ := portsRefs(5)
			want := pageOf(path, "PortCollection", 5, 1, 4, path+"?$skip=4")
			for i := 2; i <= 4; i++ {
				p := path + "/" + strconv.Itoa(i)
				want = strings.Replace(want, ref(p), bodies[p], 1)
			}
			rules := qPaged(qServed(2), "PortCollection", 3)
			answered(t, qsim(t, bodies, nil, rules).get(path, qLevels1+"&$skip=1"), want)
		})
		t.Run("a collection of a type the profile does not page is served whole, as captured", func(t *testing.T) {
			bodies := capture()
			sensors := pageOf(qSensors, "SensorCollection", 5, 0, 5, "")
			bodies[qSensors] = sensors
			asCapturedBody(t, qsim(t, bodies, nil, pagedLog()).get(qSensors, ""), sensors)
			asCapturedBody(t, qsim(t, capture(), nil, qServed(2)).get(qEntries, ""), logPage(0, 7, ""))
		})
	})

	t.Run("T-REPLAY-085", func(t *testing.T) {
		for _, c := range []struct {
			size, pages int
		}{{1, 3}, {2, 2}} {
			t.Run("pages of "+strconv.Itoa(c.size), func(t *testing.T) {
				path, bodies, _, _ := portsRefs(3)
				r := qsim(t, bodies, nil, qPaged(qServed(2), "PortCollection", c.size))
				from, query := 0, ""
				for page := range c.pages {
					to, next := min(from+c.size, 3), ""
					if to < 3 {
						next = path + "?$skip=" + strconv.Itoa(to)
					}
					answered(t, r.get(path, query), pageOf(path, "PortCollection", 3, from, to, next))
					from, query = to, "$skip="+strconv.Itoa(to)
					if page == c.pages-1 && next != "" {
						t.Errorf("the last of %d pages links %s", c.pages, next)
					}
				}
			})
		}
	})
}

// sensorsWith is the sensor collection with members as its Members array.
func sensorsWith(members string) string {
	return `{"@odata.id":"` + qSensors + `","@odata.type":"#SensorCollection.SensorCollection","Members":` + members + `}`
}

func TestMembersForms(t *testing.T) {
	paged := qPaged(qServed(2), "SensorCollection", 2)
	t.Run("T-REPLAY-086", func(t *testing.T) {
		inline := func(name string) string {
			return `{"@odata.id":"` + qSensors + "/" + name + `","Id":"` + name + `","Chassis":` + ref(qChassis) + `}`
		}
		all := "[" + inline("Inlet") + "," + inline("CPU_1") + "," + inline("Power_1") + "]"
		bodies := capture()
		bodies[qSensors] = sensorsWith(all)
		r := qsim(t, bodies, nil, paged)
		unpaged := qsim(t, bodies, nil, qServed(2))
		link := `,"Members@odata.nextLink":"` + qSensors + `?$skip=2"}`
		t.Run("inlined members are paged as they were captured", func(t *testing.T) {
			first := sensorsWith("[" + inline("Inlet") + "," + inline("CPU_1") + "]")
			answered(t, r.get(qSensors, ""), strings.TrimSuffix(first, "}")+link)
			answered(t, r.get(qSensors, "$skip=2"), sensorsWith("["+inline("Power_1")+"]"))
			asCapturedBody(t, unpaged.get(qSensors, ""), sensorsWith(all))
		})
		t.Run("an inlined member counts as level 0: an expand inlines what it links to", func(t *testing.T) {
			answered(t, unpaged.get(qSensors, qLevels1), strings.ReplaceAll(sensorsWith(all), ref(qChassis), chassisBody))
		})
		t.Run("only on a collection of several inlined members is the collection", func(t *testing.T) {
			asCapturedBody(t, unpaged.get(qSensors, "only"), sensorsWith(all))
		})
	})
	t.Run("T-REPLAY-088", func(t *testing.T) {
		null := sensorsWith("null")
		bodies := capture()
		bodies[qSensors] = null
		r := qsim(t, bodies, nil, paged)
		asCapturedBody(t, r.get(qSensors, ""), null)
		for _, q := range []string{"$skip=2", qLevels1, "only", "$top=0"} {
			if got := r.get(qSensors, q); got.status != 200 || got.body != null {
				t.Errorf("?%s = %d %.200q, want the collection as captured", q, got.status, got.body)
			}
		}
		answered(t, r.get(qSensors, "$select=Members"), sensorsWith("null")[:strings.Index(null, `"Members"`)]+`"Members":null}`)
	})
}

// firstPages is the log captured in two pages: the first k members linking the rest, and the second.
func firstPages(k int, next string) (bodies, asked map[string]string) {
	bodies, asked = capture(), map[string]string{}
	skip := "$skip=" + strconv.Itoa(k)
	bodies[qEntries] = logPage(0, k, qEntries+"?"+skip)
	asked[qEntries+"?"+skip] = logPage(k, qEntryN, next)
	return bodies, asked
}

func TestCapturedPages(t *testing.T) {
	const k = 2
	bodies, asked := firstPages(k, "")
	r := qsim(t, bodies, asked, qServed(2))
	t.Run("the pages are served as captured", func(t *testing.T) {
		asCapturedBody(t, r.get(qEntries, ""), logPage(0, k, skipLink(k)))
		asCapturedBody(t, r.get(qEntries, "$skip=2"), logPage(k, qEntryN, ""))
	})
	t.Run("a window counts the members of every captured page, and links no page after it", func(t *testing.T) {
		for q, span := range map[string][2]int{"$skip=1": {1, 7}, "$skip=3": {3, 7}, "$top=1": {0, 1}, "$top=1&$skip=2": {2, 3},
			"$skip=10": {7, 7}, "$top=3": {0, 3}} {
			answered(t, r.get(qEntries, q), logPage(span[0], span[1], ""))
		}
	})
	t.Run("no page is followed once the members pass the bytes an answer may inline", func(t *testing.T) {
		three, askedThree := firstPages(3, skipLink(6))
		askedThree[skipLink(3)] = logPage(3, 6, skipLink(6))
		askedThree[skipLink(6)] = logPage(6, qEntryN, "")
		twoPages := 6 * len(ref(qEntries+"/1"))
		for bytes, last := range map[int]int{twoPages: 6, twoPages - 1: qEntryN} {
			r := qsimOver(t, qheld(three), reader{bodies: three, asked: askedThree}, qServed(2),
				redfish.ExpandLimits{Bodies: 64, Bytes: bytes})
			answered(t, r.get(qEntries, "$skip=6&$top=2"), logPage(last, qEntryN, ""))
		}
	})
	t.Run("a page that links back adds nothing", func(t *testing.T) {
		for _, next := range []string{skipLink(k), skipLink(0), skipLink(1)} {
			looped, askedLooped := firstPages(k, next)
			answered(t, qsim(t, looped, askedLooped, qServed(2)).get(qEntries, "$skip=1"), logPage(1, qEntryN, ""))
		}
	})
	t.Run("a link that carries another parameter adds nothing", func(t *testing.T) {
		bodies, asked := capture(), map[string]string{}
		bodies[qEntries] = logPage(0, k, skipLink(k)+"&tyto=1")
		asked[qEntries+"?$skip=2&tyto=1"] = logPage(k, qEntryN, "")
		answered(t, qsim(t, bodies, asked, qServed(2)).get(qEntries, "$skip=1"), logPage(1, k, ""))
	})
	t.Run("a link elsewhere adds nothing", func(t *testing.T) {
		elsewhere, askedElsewhere := capture(), map[string]string{}
		elsewhere[qEntries] = logPage(0, k, qSensors+"?$skip=2")
		for _, p := range []string{qSensors, qEntries} {
			askedElsewhere[p+"?$skip=2"] = logPage(k, qEntryN, "")
		}
		answered(t, qsim(t, elsewhere, askedElsewhere, qServed(2)).get(qEntries, "$skip=1"), logPage(1, k, ""))
	})
	t.Run("the pages are followed for a collection elsewhere, never for one under the session collection", func(t *testing.T) {
		below, askedBelow := capture(), map[string]string{}
		below[qBelowLog] = pageOf(qBelowLog, "LogEntryCollection", qEntryN, 0, k, qBelowLog+"?$skip=2")
		askedBelow[qBelowLog+"?$skip=2"] = pageOf(qBelowLog, "LogEntryCollection", qEntryN, k, qEntryN, "")
		want := pageOf(qBelowLog, "LogEntryCollection", qEntryN, 1, k, "")
		answered(t, qsim(t, below, askedBelow, qServed(2)).get(qBelowLog, "$skip=1"), want)
	})
}

// entriesOf is the log with only the members numbered ids, under the count n and linking next where it is given.
func entriesOf(n int, next string, ids ...int) string {
	refs := make([]string, len(ids))
	for i, id := range ids {
		refs[i] = ref(qEntries + "/" + strconv.Itoa(id))
	}
	link := ""
	if next != "" {
		link = `"Members@odata.nextLink":"` + next + `",`
	}
	return `{"@odata.id":"` + qEntries + `","@odata.type":"#LogEntryCollection.LogEntryCollection",` +
		`"Members@odata.count":` + strconv.Itoa(n) + `,` + link + `"Members":[` + strings.Join(refs, ",") + `]}`
}

// A collection captured in pages leaves out the members whose reading cannot be read on every page and in every
// window, and each states the count of the whole collection, so that a client following the links sees as many as
// it is told.
func TestCapturedPagesDropped(t *testing.T) {
	const k = 2
	bodies, asked := firstPages(k, "")
	sim := func(drop ...int) *qrig {
		at := map[string][]controller.BoundProperty{}
		vals := map[statekey.Key]machine.Value{}
		form := profile.Invalid{Reading: profile.Null, Resource: profile.Dropped}
		for id := 1; id <= qEntryN; id++ {
			key := statekey.Key("r" + strconv.Itoa(id))
			at[qEntries+"/"+strconv.Itoa(id)] = []controller.BoundProperty{{Pointer: "/Reading", Key: key, Invalid: form}}
			vals[key] = valid("1")
			if slices.Contains(drop, id) {
				vals[key] = machine.Value{Text: "1", Validity: machine.Unpowered}
			}
		}
		reads := controller.WithQueries(controller.Reads{From: reader{bodies: bodies, asked: asked}, Queries: qServed(2),
			Bounds: qbound, Bounded: func() {}})
		return &qrig{t: t, sim: staged(t, bodies, at, vals, reads).sim}
	}
	for _, c := range []struct {
		name  string
		drop  []int
		query string
		want  string
	}{
		{"the first page", []int{1, 5}, "", entriesOf(5, skipLink(k), 2)},
		{"the captured second page", []int{1, 5}, "$skip=2", entriesOf(5, "", 3, 4, 6, 7)},
		{"a window over every page", []int{1, 5}, "$top=10", entriesOf(5, "", 2, 3, 4, 6, 7)},
		{"a window skipping one", []int{1, 5}, "$skip=1", entriesOf(5, "", 3, 4, 6, 7)},
		{"a window of one", []int{1, 5}, "$top=1&$skip=2", entriesOf(5, "", 4)},
		{"a window past a member left out", []int{1, 5}, "$skip=3", entriesOf(5, "", 6, 7)},
		{"a window over every page, a later member left out", []int{5}, "$top=10", entriesOf(6, "", 1, 2, 3, 4, 6, 7)},
		{"the first page, a later member left out", []int{5}, "", entriesOf(6, skipLink(k), 1, 2)},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := sim(c.drop...).get(qEntries, c.query); got.status != 200 || got.body != c.want {
				t.Errorf("?%s = %d %s; want %s", c.query, got.status, got.body, c.want)
			}
		})
	}
}

// A query answer captured below a session is not served, though its path was captured plain; elsewhere it is.
func TestQueryBelowSession(t *testing.T) {
	const other = "/redfish/v1/Systems/1/Bios"
	plain := func(p string) string { return `{"@odata.id":"` + p + `","Id":"c","Name":"plain"}` }
	bodies, asked := capture(), map[string]string{}
	for _, p := range []string{qBelow, other} {
		bodies[p] = plain(p)
		asked[p+"?$select=Id"] = `{"@odata.id":"` + p + `","Captured":true}`
	}
	r := qsim(t, bodies, asked, qServed(2))
	asCapturedBody(t, r.get(other, "$select=Id"), asked[other+"?$select=Id"])
	answered(t, r.get(qBelow, "$select=Id"), `{"@odata.id":"`+qBelow+`","Id":"c"}`)
}

// pathless is a capture that holds a query's answer for a path it holds no body of.
type pathless struct {
	held
	by map[string]string
}

func (p pathless) Query(path, raw string) (controller.Resource, bool) {
	b, ok := p.by[path+"?"+raw]
	return controller.Resource{Status: 200, Header: hdr("ETag", capturedTag), Body: []byte(b)}, ok
}

// A query answer captured for a path never captured plain is served to a GET of exactly that query; the plain path,
// another query, a path under the session collection and a write answer as a path never captured does.
func TestQueryWithoutItsPath(t *testing.T) {
	const (
		ports  = "/redfish/v1/Systems/1/Processors/Accel_0/Ports"
		query  = "$expand=.($levels=2)"
		lower  = "/redfish/v1/sessionservice/sessions/a/b"
		absent = "/redfish/v1/Systems/1/Processors/Accel_9/Ports"
		// A neighbour of the session collection by name alone.
		sessionsLike = "/redfish/v1/SessionService/SessionsLog"
	)
	answer := `{"@odata.id":"` + ports + `","Members":[]}`
	by := map[string]string{ports + "?" + query: answer, qBelow + "?" + query: answer, lower + "?" + query: answer,
		sessionsLike + "?" + query: answer}
	src := pathless{held: held{answers: map[string]controller.Resource{}, head: own}, by: by}
	r := qsimOver(t, src, reader{}, qServed(2), qbound)
	for _, p := range []string{ports, sessionsLike} {
		if got := r.get(p, query); got.status != 200 || got.body != answer {
			t.Errorf("GET of the captured query at %s = %d %q, want 200 with its bytes", p, got.status, got.body)
		}
	}
	for _, c := range []struct{ method, path, query string }{
		{"GET", ports, ""}, {"GET", ports, "$expand=.($levels=3)"}, {"GET", ports + "/", query},
		{"GET", ports, "%24expand=.($levels=2)"},
		{"GET", qBelow, query}, {"GET", lower, query}, {"PATCH", ports, query}, {"DELETE", ports, query},
	} {
		got, want := r.do(c.method, c.path, c.query), r.do(c.method, absent, c.query)
		if got.status != 404 || got.status != want.status || got.body != want.body {
			t.Errorf("%s %s?%s = %d %q, want the not-found form %d %q", c.method, c.path, c.query, got.status, got.body,
				want.status, want.body)
		}
	}
}

// The log marks a captured query's answer that a pin changed as it marks a resource's.
func TestPinnedQueryWithoutItsPath(t *testing.T) {
	const ports, others, query = "/redfish/v1/Systems/1/Ports", "/redfish/v1/Systems/2/Ports", "$expand=."
	src := pathless{held: held{answers: map[string]controller.Resource{}, head: own},
		by: map[string]string{ports + "?" + query: `{}`, others + "?" + query: `{}`}}
	r := qsimOver(t, src, reader{}, qServed(2), qbound,
		controller.WithSessions(sessionsFrom([]byte("seed-pins"), []controller.Account{admin}, rulesA, pinTree())),
		controller.WithPins(&pinDouble{overPath: ports, overBody: `{"pinned":true}`}, false))
	for path, want := range map[string]string{ports: `{"pinned":true}`, others: `{}`} {
		got := r.get(path, query, basicFor(admin))
		log := r.sim.Log()
		if e := log[len(log)-1]; got.body != want || e.Path != path || e.Pinned != (path == ports) {
			t.Errorf("GET of the captured query at %s = %s, logged %+v; want %s, marked only where pinned", path, got.body, e,
				want)
		}
	}
}
