// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"fmt"
	"math"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/tyto/capture"
	"github.com/sineferro/tyto/internal/config"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/wire"
)

// Nothing a capture at the capture tool's defaults can make passes the bounds the sanitizer reads it under by
// default, and its largest body is the default ceiling's.
func TestDefaultsFitSanitize(t *testing.T) {
	def := func(name string) string {
		return capture.Flags[slices.IndexFunc(capture.Flags, func(f config.Flag) bool { return f.Name == name })].Default
	}
	requests, err := strconv.Atoi(def("max-requests"))
	if err != nil {
		t.Fatal(err)
	}
	c := capdir.Capture{Limits: capdir.Limits{MaxRequests: requests}}
	if b := capdir.CaptureBounds(c, capdir.DefaultTotal); b.Lines < requests {
		t.Errorf("%d lines for a default run of %d requests", b.Lines, requests)
	}
	if got, want := def("max-body"), fmt.Sprintf("%dMiB", capdir.DefaultBody>>20); got != want {
		t.Errorf("the capture tool's default largest body is %s, the default ceiling %s", got, want)
	}
}

func TestBounds(t *testing.T) {
	const a, bb, c = "/redfish/v1/A", "/redfish/v1/B", "/redfish/v1/C"

	t.Run("the link that would pass the bound ends the run, the links held written", func(t *testing.T) {
		b := serveTree(t, at("/redfish/v1/", rootLinking(a, bb)), at(a, `{"@odata.id":"`+a+`","Next":`+odata(c)+`}`))
		r, _ := newRun(t, b)
		r.Limits.MaxLinks = 4
		ended(t, complete(t, r), r.Out.Path, 10, "max-links")
		onlyRequests(t, b, append(sessionRun(a)[:4+len(seedPaths)+1], remove(session1))...)
		linksAre(t, readOut(t, r.Out),
			linkFrom("/redfish/v1/", "/@odata.id", "/redfish/v1/", "fetched", ""),
			linkFrom("/redfish/v1/", "/L0/@odata.id", a, "fetched", ""),
			linkFrom("/redfish/v1/", "/L1/@odata.id", bb, "unfetched", ""),
			linkFrom(a, "/@odata.id", a, "fetched", ""))
	})

	t.Run("a run whose links reach the bound and no further is complete", func(t *testing.T) {
		b := serveTree(t, at("/redfish/v1/", rootLinking(a, bb)), at(a, `{"@odata.id":"`+a+`","Next":`+odata(c)+`}`))
		r, _ := newRun(t, b)
		r.Limits.MaxLinks = 5
		clean(t, complete(t, r))
		onlyRequests(t, b, sessionRun(a, bb, c)...)
		if n := len(readOut(t, r.Out).Links); n != 5 {
			t.Errorf("links.jsonl holds %d links, want 5", n)
		}
	})

	t.Run("the link whose bytes would pass the byte bound ends the run", func(t *testing.T) {
		// Each link is its pointer, its raw form and its key: the root's own is 10+12+11 bytes, L0's
		// and L1's 13+13+13.
		for bound, want := range map[int64][]capdir.Link{
			33 + 39 - 1: {linkFrom("/redfish/v1/", "/@odata.id", "/redfish/v1/", "fetched", "")},
			33 + 39: {linkFrom("/redfish/v1/", "/@odata.id", "/redfish/v1/", "fetched", ""),
				linkFrom("/redfish/v1/", "/L0/@odata.id", a, "unfetched", "")},
		} {
			b := serveTree(t, at("/redfish/v1/", rootLinking(a, bb)))
			r, _ := newRun(t, b)
			r.Limits.MaxLinkBytes = bound
			ended(t, complete(t, r), r.Out.Path, 10, "max-links")
			onlyRequests(t, b, get("/redfish/v1/"))
			d := readOut(t, r.Out)
			linksAre(t, d, want...)
			if d.Capture.Limits.MaxLinkBytes != bound {
				t.Errorf("capture.json limits %+v, want maxLinkBytes %d", d.Capture.Limits, bound)
			}
		}
	})

	t.Run("the root's links passing the bound end the run before the login", func(t *testing.T) {
		b := serveTree(t, at("/redfish/v1/", rootLinking(a, bb)))
		r, _ := newRun(t, b)
		r.Limits.MaxLinks = 2
		ended(t, complete(t, r), r.Out.Path, 10, "max-links")
		onlyRequests(t, b, get("/redfish/v1/"))
		d := readOut(t, r.Out)
		linksAre(t, d, linkFrom("/redfish/v1/", "/@odata.id", "/redfish/v1/", "fetched", ""),
			linkFrom("/redfish/v1/", "/L0/@odata.id", a, "unfetched", ""))
		if d.Capture.Logout != "none" || d.Capture.Limits.MaxLinks != 2 {
			t.Errorf("capture.json logout %q, limits %+v; want none and maxLinks 2", d.Capture.Logout, d.Capture.Limits)
		}
	})

	t.Run("the largest bounds hold nothing back", func(t *testing.T) {
		const sel = "/redfish/v1/Systems/1/LogServices/SEL/Entries"
		b := serveTree(t, at("/redfish/v1/", rootLinking(a, sel)),
			at(sel, `{"@odata.id":"`+sel+`","Members":[`+odata(sel+"/1")+`],"Members@odata.nextLink":"`+sel+`?$skip=1"}`))
		r, _ := newRun(t, b)
		r.Limits.MaxLinks, r.Limits.LogPages, r.Limits.LogEntries = math.MaxInt, math.MaxInt, math.MaxInt
		clean(t, complete(t, r))
		onlyRequests(t, b, sessionRun(a, sel, sel+"/1", sel+"?$skip=1")...)
	})

	t.Run("a body nested deeper than 64 levels gives no links, and the run goes on", func(t *testing.T) {
		nest := func(levels int, to string) string {
			return strings.Repeat(`{"a":`, levels-1) + odata(to) + strings.Repeat("}", levels-1)
		}
		const deep, deeper, after = "/redfish/v1/Deep", "/redfish/v1/Deeper", "/redfish/v1/After"
		b := serveTree(t, at("/redfish/v1/", rootLinking(deep, deeper, after)),
			at(deep, nest(64, "/redfish/v1/FromDeep")), at(deeper, nest(65, "/redfish/v1/FromDeeper")), at(after, "{}"))
		r, _ := newRun(t, b)
		clean(t, complete(t, r))
		onlyRequests(t, b, sessionRun(deep, deeper, after, "/redfish/v1/FromDeep")...)
	})

	t.Run("a body holding a link whose pointer is over 1 KiB gives no links, and the run goes on", func(t *testing.T) {
		const long, longer, after = "/redfish/v1/Long", "/redfish/v1/Longer", "/redfish/v1/After"
		key := strings.Repeat("k", 1024-len("//@odata.id"))
		b := serveTree(t, at("/redfish/v1/", rootLinking(long, longer, after)),
			at(long, `{"`+key+`":`+odata("/redfish/v1/FromLong")+`}`),
			at(longer, `{"`+key+`k":`+odata("/redfish/v1/FromLonger")+`,"Next":`+odata("/redfish/v1/Beside")+`}`),
			at(after, "{}"))
		r, _ := newRun(t, b)
		clean(t, complete(t, r))
		onlyRequests(t, b, sessionRun(long, longer, after, "/redfish/v1/FromLong")...)
	})

	for name, c := range map[string]struct {
		members []string
		want    capdir.SessionCount
	}{
		"the session snapshot counts the members past the links it holds": {[]string{session1, coll + "/2", coll + "/3",
			coll + "/4", coll + "/5"}, capdir.SessionCount{Count: 5, Own: true}},
		"the session snapshot holds no member id past the link bound": {[]string{coll + "/7", coll + "/8", session1},
			capdir.SessionCount{Count: 3}},
	} {
		t.Run(name, func(t *testing.T) {
			var members []string
			for _, m := range c.members {
				members = append(members, odata(m))
			}
			b := serve(t, addRules(jsonAnswer("GET", coll, 0, `{"Members":[`+strings.Join(members, ",")+`]}`)))
			r, _ := newRun(t, b)
			r.Limits.MaxLinks = 2
			complete(t, r)
			if got := readOut(t, r.Out).Capture.Sessions.Start; !reflect.DeepEqual(got, &c.want) {
				t.Errorf("capture.json sessions.start %+v, want %+v", got, c.want)
			}
		})
	}

	t.Run("the Systems members: an id given twice counts as the last, a member without one as no key", func(t *testing.T) {
		const sysA, sysX = "/redfish/v1/Systems/A", "/redfish/v1/Systems/X"
		b := serve(t, addRules(
			jsonAnswer("GET", "/redfish/v1/Systems", 0, `{"Members":[{"@odata.id":"`+sysX+`","@odata.id":"`+sysA+`"},{}]}`),
			jsonAnswer("GET", sysA, 0, `{"PowerState":"On"}`)))
		r, _ := newRun(t, b)
		clean(t, complete(t, r))
		want := map[string]string{sysA: "On", "": ""}
		if got := readOut(t, r.Out).Capture.HostState.Start; !reflect.DeepEqual(got, want) {
			t.Errorf("capture.json hostState.start %v, want %v", got, want)
		}
		if sent("GET", sysX)(b.Log()) {
			t.Errorf("%s, given first and then replaced, was read", sysX)
		}
	})

	t.Run("a crawled body that can give no links is not kept in memory", func(t *testing.T) {
		const size = 16 << 20
		allocated := func(contentType, first string) uint64 {
			body := first + strings.Repeat(" ", size-len(first))
			b := serveTree(t, at("/redfish/v1/", rootLinking(a)), answer("GET", a, 0, 200,
				[]wire.Header{{Name: "Content-Type", Value: contentType}, {Name: "Content-Length", Value: strconv.Itoa(size)}},
				body))
			r, _ := newRun(t, b)
			r.Limits.MaxBody = 2 * size
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			clean(t, complete(t, r))
			runtime.ReadMemStats(&after)
			return after.TotalAlloc - before.TotalAlloc
		}
		kept, notKept := allocated("application/json", "x"), allocated("text/html", "<")
		if kept < notKept+size/2 {
			t.Errorf("the run allocated %d bytes for a JSON body and %d for an HTML one of %d; want the HTML one never "+
				"held", kept, notKept, size)
		}
	})

	t.Run("a body that would pass the bound on a capture's bodies in total ends the capture max-bodies, for good",
		func(t *testing.T) {
			lowerBodies(t, 512)
			inBubble(func(t *testing.T) {
				r, _ := newRun(t, serve(t, nil))
				res := complete(t, r)
				ended(t, res, r.Out.Path, 10, "max-bodies")
				if !res.sum.Ended {
					t.Error("the capture can be resumed, want it ended: a resume would meet the same bound")
				}
			})(t)
		})

	t.Run("a head whose line would pass the line bound ends the capture max-line, for good", func(t *testing.T) {
		headers := []wire.Header{{Name: "Content-Type", Value: "application/json"}, {Name: "Content-Length", Value: "2"}}
		for i := range 5 {
			headers = append(headers, wire.Header{Name: "X-Odd-" + strconv.Itoa(i), Value: strings.Repeat("\xff", 60<<10)})
		}
		b := serveTree(t, at("/redfish/v1/", rootLinking(a)), answer("GET", a, 0, 200, headers, "{}"))
		r, _ := newRun(t, b)
		res := complete(t, r)
		ended(t, res, r.Out.Path, 10, "max-line")
		if !res.sum.Ended {
			t.Error("the capture can be resumed, want it ended: a resume would meet the same head")
		}
	})
}
