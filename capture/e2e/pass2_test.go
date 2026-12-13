// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sineferro/tyto/capture"
	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/testing/stubbmc"
)

const (
	// againAfter is the second pass's delay in these cases, longer than any interval they set.
	againAfter = 30 * time.Second
	sensorKind = "#Sensor.v1_0_0.Sensor"
	logKind    = "#LogEntryCollection.LogEntryCollection"
)

// typed is a body with its own id, its @odata.type, and the members given as JSON text.
func typed(id, odataType string, members ...string) string {
	return `{` + strings.Join(append([]string{`"@odata.id":` + quoted(id), `"@odata.type":` + quoted(odataType)},
		members...), ",") + `}`
}

// sensorAt answers path with a sensor body holding the members given.
func sensorAt(path string, members ...string) stubbmc.Rule {
	return at(path, typed(path, sensorKind, members...))
}

// secondly answers the second GET of path, the second pass's in these cases, with body.
func secondly(path, body string) stubbmc.Rule { return nth(at(path, body), 2) }

// withHeaders answers GET path's ordinal-th request with a JSON body and the headers given before its
// length.
func withHeaders(path string, ordinal int, body string, headers ...wire.Header) stubbmc.Rule {
	return answer("GET", path, ordinal, 200, slices.Concat([]wire.Header{{Name: "Content-Type", Value: "application/json"}},
		headers, []wire.Header{{Name: "Content-Length", Value: strconv.Itoa(len(body))}}), body)
}

// nestedObject is n objects, each the only member of the one around it.
func nestedObject(n int) string {
	return strings.Repeat(`{"x":`, n-1) + "{}" + strings.Repeat("}", n-1)
}

// armedTimers counts the waits a run arms on its clock: the transport's deadlines are AfterFuncs.
type armedTimers struct {
	clock.Clock
	n atomic.Int32
}

func (c *armedTimers) NewTimer(d time.Duration) clock.Timer {
	c.n.Add(1)
	return c.Clock.NewTimer(d)
}

// passing is a run against b whose second pass, in mode, waits againAfter.
func passing(t *testing.T, b *bmc, mode capture.Pass2) *capture.Run {
	t.Helper()
	r, _ := newRun(t, b)
	r.Pass2, r.Limits.Pass2Delay, r.Limits.Pass2Changes = mode, againAfter, 10000
	return r
}

// pass2Of is a whole run, which must end clean, with the second pass in mode against a tree of the rules
// given, and its directory.
func pass2Of(t *testing.T, mode capture.Pass2, rules ...stubbmc.Rule) (*bmc, *capdir.Dir) {
	t.Helper()
	b := serveTree(t, rules...)
	r := passing(t, b, mode)
	clean(t, driven(t, r, b))
	return b, readOut(t, r.Out)
}

// thenPass is sessionRun's requests with the own-session read and the pass's GETs before the end
// snapshot.
func thenPass(crawled []string, pass ...string) []stubbmc.Req {
	want := sessionRun(crawled...)
	more := []stubbmc.Req{get(session1)}
	for _, p := range pass {
		more = append(more, get(p))
	}
	return slices.Concat(want[:len(want)-2], more, want[len(want)-2:])
}

// passURLs are the URLs of the lines in phase pass2, in order, each checked to come from no link.
func passURLs(t *testing.T, d *capdir.Dir) []string {
	t.Helper()
	var out []string
	for _, l := range d.Requests {
		if l.Phase != "pass2" {
			continue
		}
		if l.Method != "GET" || l.From != "" {
			t.Errorf("pass-2 line %d is %s from %q, want a GET from nothing", l.Seq, l.Method, l.From)
		}
		out = append(out, l.URL)
	}
	return out
}

// lastSeq is the seq of the last GET of url in one of phases.
func lastSeq(t *testing.T, d *capdir.Dir, url string, phases ...capdir.Phase) int {
	t.Helper()
	seq := 0
	for _, l := range d.Requests {
		if l.Method == "GET" && l.URL == url && slices.Contains(phases, l.Phase) {
			seq = l.Seq
		}
	}
	if seq == 0 {
		t.Fatalf("requests.jsonl has no GET of %s in %v", url, phases)
	}
	return seq
}

// firstSeq is the seq of url's last first-pass line: the crawl's, or for the root its own in step 1.
func firstSeq(t *testing.T, d *capdir.Dir, url string) int {
	t.Helper()
	if url == "/redfish/v1/" && d.Requests[0].URL == url {
		return 1
	}
	return lastSeq(t, d, url, "crawl")
}

// comparedAs is the entry for url compared, its lines read from requests.jsonl.
func comparedAs(t *testing.T, d *capdir.Dir, url string, etag, length bool, changes ...capdir.Change) capdir.Refetch {
	t.Helper()
	return capdir.Refetch{URL: url, First: firstSeq(t, d, url), Second: lastSeq(t, d, url, "pass2"),
		Compared: true, Status: 200, Changes: append([]capdir.Change{}, changes...), Capped: new(false),
		ETagChanged: new(etag), LengthChanged: new(length)}
}

// notComparedAs is the entry for url not compared, for reason.
func notComparedAs(t *testing.T, d *capdir.Dir, url string, status int, reason string) capdir.Refetch {
	t.Helper()
	return capdir.Refetch{URL: url, First: firstSeq(t, d, url), Second: lastSeq(t, d, url, "pass2"),
		Status: status, Reason: reason}
}

func change(pointer, kind string) capdir.Change { return capdir.Change{Pointer: pointer, Kind: kind} }

// volatileIs holds when volatile.json is complete as given and lists want, in order.
func volatileIs(t *testing.T, d *capdir.Dir, complete bool, want ...capdir.Refetch) {
	t.Helper()
	w := capdir.Volatile{Complete: complete, Resources: append([]capdir.Refetch{}, want...)}
	if !reflect.DeepEqual(d.Volatile, w) {
		t.Errorf("volatile.json =\n%s\nwant\n%s", asJSON(t, d.Volatile), asJSON(t, w))
	}
}

// untouched holds when volatile.json is as created: incomplete, with no resource.
func untouched(t *testing.T, d *capdir.Dir) {
	t.Helper()
	volatileIs(t, d, false)
}

// entryFor is volatile.json's entry for url.
func entryFor(t *testing.T, d *capdir.Dir, url string) capdir.Refetch {
	t.Helper()
	i := slices.IndexFunc(d.Volatile.Resources, func(e capdir.Refetch) bool { return e.URL == url })
	if i < 0 {
		t.Fatalf("volatile.json lists no %s: %s", url, asJSON(t, d.Volatile))
	}
	return d.Volatile.Resources[i]
}

func isJSON(headers [][2]string) bool {
	for _, h := range headers {
		if strings.EqualFold(h[0], "Content-Type") {
			media, _, _ := strings.Cut(h[1], ";")
			media = strings.ToLower(strings.TrimSpace(media))
			return media == "application/json" || strings.HasSuffix(media, "+json")
		}
	}
	return false
}

// indexOf is the place in log of the first request for method and target.
func indexOf(t *testing.T, log []stubbmc.Entry, method, target string) int {
	t.Helper()
	i := slices.IndexFunc(log, func(e stubbmc.Entry) bool { return e.Method == method && e.Target == target })
	if i < 1 {
		t.Fatalf("the stub saw no %s %s after the first request", method, target)
	}
	return i
}

// keptRules are the rules whose skipped link keeps its key from every probe and from the second pass.
var keptRules = []capdir.Rule{capdir.RuleAction, capdir.RuleSSE, capdir.RuleAttachment, capdir.RuleImage, capdir.RuleUpload}

// taintedKeys are the keys a tainting link in links.jsonl names, which the second pass never takes.
func taintedKeys(d *capdir.Dir) map[string]bool {
	keys := map[string]bool{}
	for _, l := range d.Links {
		if l.Action == "skipped" && slices.Contains(keptRules, l.Rule) {
			keys[l.Key] = true
		}
	}
	return keys
}

// changingFirst and changingSecond are a sensor's two bodies whose changes are each kind of change.
const (
	changingFirst = `{"@odata.type": "#Sensor.v1_0_0.Sensor", "Reading": 1.0, "Name": "AA", "Status": {"State": "Enabled", ` +
		`"Health": "OK"}, "Thresholds": {"Upper": 5}, "List": [1, 2, 3], "Big": [0,1,2,3,4,5,6,7,8,9,10,11], "Gone": true, ` +
		`"Dup": 1, "Dup": 2, "Kind": 5, "Obj": {"x": 1}, "x/y~z": 1, "On": true, "Esc": "A\/B"}`
	changingSecond = `{"Name":"AA","@odata.type":"#Sensor.v1_0_0.Sensor","Reading":1,` +
		`"Status":{"Health":"OK","State":"Disabled"},"Thresholds":{"Upper":5,"Lower":0},"List":[1,9],` +
		`"Big":[0,1,20,3,4,5,6,7,8,9,10,12],"Dup":2,"Kind":"5","Obj":null,` +
		`"New":{"a":1},"x/y~z":2,"On":false,"Esc":"A/B"}`
)

var allChanges = []capdir.Change{
	change("/Big/11", "value"), change("/Big/2", "value"), change("/Gone", "presence"), change("/Kind", "type"),
	change("/List", "length"), change("/List/1", "value"), change("/New", "presence"), change("/Obj", "type"),
	change("/On", "value"), change("/Reading", "value"), change("/Status/State", "value"),
	change("/Thresholds/Lower", "presence"),
	change("/x~1y~0z", "value"),
}

// changing serves changingFirst and then second at S, keeping most changes, and returns S's entry.
func changing(t *testing.T, second string, most int) capdir.Refetch {
	t.Helper()
	const s = "/redfish/v1/S"
	b := serveTree(t, at("/redfish/v1/", rootLinking(s)), secondly(s, second), at(s, changingFirst))
	r := passing(t, b, capture.Pass2Default)
	r.Limits.Pass2Changes = most
	clean(t, driven(t, r, b))
	d := readOut(t, r.Out)
	if got := passURLs(t, d); !slices.Equal(got, []string{s}) {
		t.Fatalf("pass-2 lines for %v, want S alone", got)
	}
	return entryFor(t, d, s)
}

func changesAre(t *testing.T, e capdir.Refetch, capped bool, want ...capdir.Change) {
	t.Helper()
	if !e.Compared || !reflect.DeepEqual(e.Changes, append([]capdir.Change{}, want...)) || e.Capped == nil ||
		*e.Capped != capped {
		t.Errorf("%s: compared %v, changes %+v, capped %v; want compared, changes %+v, capped %v", e.URL, e.Compared,
			e.Changes, e.Capped, want, capped)
	}
}

func TestSecondPass(t *testing.T) {
	const (
		root = "/redfish/v1/"
		c    = "/redfish/v1/C"
		s    = "/redfish/v1/S"
		m    = "/redfish/v1/M"
		l    = "/redfish/v1/L"
	)

	t.Run("T-CAP-060", inBubble(func(t *testing.T) {
		members := func(n int) string {
			ids := make([]string, n)
			for i := range ids {
				ids[i] = `{"Id":"` + strconv.Itoa(i+1) + `"}`
			}
			return `"Members@odata.count":` + strconv.Itoa(n) + `,"Members":[` + strings.Join(ids, ",") + `]`
		}
		b, d := pass2Of(t, capture.Pass2Default, at(root, rootLinking(c, s, m, l)),
			at(c, typed(c, "#Chassis.v1_0_0.Chassis")),
			withHeaders(s, 2, typed(s, sensorKind, `"Reading":42`), wire.Header{Name: "ETag", Value: `"b"`}),
			withHeaders(s, 0, typed(s, sensorKind, `"Reading":41`), wire.Header{Name: "ETag", Value: `"a"`}),
			secondly(m, typed(m, "#Manager.v1_0_0.Manager", `"DateTime":"2026-11-23T09:00:30Z"`)),
			at(m, typed(m, "#Manager.v1_0_0.Manager", `"DateTime":"2026-11-23T09:00:00Z"`)),
			secondly(l, typed(l, logKind, members(4))), at(l, typed(l, logKind, members(3))))
		onlyRequests(t, b, thenPass([]string{c, s, m, l}, s, m, l)...)
		if got := passURLs(t, d); !slices.Equal(got, []string{s, m, l}) {
			t.Errorf("pass-2 lines for %v, want S, M and L", got)
		}
		if reads := linesOf(d, "GET", session1); len(reads) != 1 || reads[0].Phase != "session" || reads[0].From != "" {
			t.Errorf("session read lines %+v, want one, in phase session, from nothing", reads)
		}
		volatileIs(t, d, true,
			comparedAs(t, d, s, true, false, change("/Reading", "value")),
			comparedAs(t, d, m, false, false, change("/DateTime", "value")),
			comparedAs(t, d, l, false, true, change("/Members", "length"), change("/Members@odata.count", "value")))
	}))

	t.Run("T-CAP-061", inBubble(func(t *testing.T) {
		const (
			sensor = "/redfish/v1/Chassis/RELAY_GPU_0/Sensors/RELAY_GPU_0_Temp_0"
			port   = "/redfish/v1/Systems/RELAY_Baseboard_0/Processors/GPU_0/Ports/Link_0/Metrics"
		)
		b, d := pass2Of(t, capture.Pass2Default, at(root, rootLinking(sensor, port)), sensorAt(sensor),
			at(port, typed(port, "#PortMetrics.v1_9_1.PortMetrics")))
		onlyRequests(t, b, thenPass([]string{sensor, port}, sensor, port)...)
		if got := passURLs(t, d); !slices.Equal(got, []string{sensor, port}) {
			t.Errorf("pass-2 lines for %v, want both relayed resources", got)
		}
		volatileIs(t, d, true, comparedAs(t, d, sensor, false, false), comparedAs(t, d, port, false, false))
	}))

	t.Run("T-CAP-062", func(t *testing.T) {
		t.Run("all", inBubble(func(t *testing.T) {
			b := serveMockup(t, nil)
			r := passing(t, b, capture.Pass2All)
			clean(t, driven(t, r, b))
			d := readOut(t, r.Out)
			var want, notWhole []string
			tainted := taintedKeys(d)
			for _, line := range d.Requests {
				if line.Method != "GET" || line.Phase != "crawl" && line.Seq != 1 || tainted[redfish.ParseRef(line.URL).Key] {
					continue
				}
				if line.Status == 200 && line.Error == "" && line.Body != nil && isJSON(line.RespHeaders) {
					want = append(want, line.URL)
				} else {
					notWhole = append(notWhole, line.URL)
				}
			}
			if !slices.Contains(want, root) || !slices.Contains(notWhole, "/redfish/v1/$metadata") || len(notWhole) < 2 {
				t.Fatalf("the crawl read the root %v and $metadata %v, and %d answers that are not whole JSON; want "+
					"the root, $metadata and a 404 seed", slices.Contains(want, root),
					slices.Contains(notWhole, "/redfish/v1/$metadata"), len(notWhole))
			}
			got := passURLs(t, d)
			if !slices.Equal(got, want) {
				t.Errorf("pass-2 lines for\n%v\nwant every whole JSON 200 of the crawl, once, in its order\n%v", got, want)
			}
			for _, u := range notWhole {
				if slices.Contains(got, u) {
					t.Errorf("%s, not a whole JSON 200, was requested again", u)
				}
			}
			var entries []capdir.Refetch
			for _, u := range want {
				entries = append(entries, comparedAs(t, d, u, false, false))
			}
			volatileIs(t, d, true, entries...)
			if d.Capture.Pass2 != "all" {
				t.Errorf("capture.json pass2 %q, want all", d.Capture.Pass2)
			}
		}))
		t.Run("none", inBubble(func(t *testing.T) {
			b := serveMockup(t, nil)
			r := passing(t, b, capture.Pass2None)
			clean(t, driven(t, r, b))
			d := readOut(t, r.Out)
			log := b.Log()
			if n := count(log, "GET", session1); n != 0 || len(passURLs(t, d)) != 0 {
				t.Errorf("%d reads of the session and pass-2 lines %v, want none", n, passURLs(t, d))
			}
			if waited := log[len(log)-1].Arrived.Sub(log[0].Arrived); waited != 0 {
				t.Errorf("the run waited %v, want no delay", waited)
			}
			untouched(t, d)
			if d.Capture.Pass2 != "none" {
				t.Errorf("capture.json pass2 %q, want none", d.Capture.Pass2)
			}
		}))
	})

	t.Run("T-CAP-063", inBubble(func(t *testing.T) {
		values := []string{"S-PLANTED-0001", "S-PLANTED-0002", "plantedhost", "host-planted.example",
			"1152921504606846977", "1152921504606846978"}
		b := serveTree(t, at(root, rootLinking(s)),
			secondly(s, typed(s, sensorKind, `"SerialNumber":"S-PLANTED-0002"`, `"Name":"host-planted.example"`,
				`"Reading":1152921504606846978`)),
			sensorAt(s, `"SerialNumber":"S-PLANTED-0001"`, `"Name":"plantedhost"`, `"Reading":1152921504606846977`))
		r := passing(t, b, capture.Pass2Default)
		clean(t, driven(t, r, b))
		d := readOut(t, r.Out)
		volatileIs(t, d, true, comparedAs(t, d, s, false, true, change("/Name", "value"), change("/Reading", "value"),
			change("/SerialNumber", "value")))
		data, err := os.ReadFile(filepath.Join(r.Out.Path, "volatile.json"))
		if err != nil {
			t.Fatal(err)
		}
		for _, v := range values {
			if strings.Contains(string(data), v) {
				t.Errorf("volatile.json holds %q", v)
			}
		}
		var doc any
		if err := json.Unmarshal(data, &doc); err != nil {
			t.Fatal(err)
		}
		var walk func(v any, key string)
		walk = func(v any, key string) {
			switch v := v.(type) {
			case map[string]any:
				for k, inner := range v {
					if !slices.Contains([]string{"complete", "resources", "url", "first", "second", "compared", "status",
						"reason", "changes", "pointer", "kind", "capped", "etagChanged", "lengthChanged"}, k) {
						t.Errorf("volatile.json has a field %q", k)
					}
					walk(inner, k)
				}
			case []any:
				for _, inner := range v {
					walk(inner, key)
				}
			case string:
				if !slices.Contains([]string{"url", "pointer", "kind", "reason"}, key) {
					t.Errorf("volatile.json holds the string %q under %q", v, key)
				}
			}
		}
		walk(doc, "")
	}))

	t.Run("T-CAP-064", func(t *testing.T) {
		// late is how long the last exchange before the delay takes, so the delay is seen to run from its end.
		const interval, late = 2 * time.Second, 5 * time.Second
		// The root has an ETag, so root-if-none-match is the last probe sent.
		rooted := func(first ...stubbmc.Rule) []stubbmc.Rule {
			return append(first, withHeaders(root, 0, rootLinking(s), wire.Header{Name: "ETag", Value: `"r"`}), sensorAt(s))
		}
		// cutShortAt holds when the delay ended at after, the logout's DELETE the only request after S.
		cutShortAt := func(t *testing.T, log []stubbmc.Entry, after time.Duration) {
			t.Helper()
			k := indexOf(t, log, "GET", s)
			if rest := log[k+1:]; len(rest) != 1 || rest[0].Method != "DELETE" || rest[0].Target != session1 {
				t.Fatalf("after S the stub saw %+v, want the logout's DELETE alone", rest)
			}
			if gap := log[k+1].Arrived.Sub(log[k].Arrived); gap != after {
				t.Errorf("the logout came %v after S, want the delay cut short at %v", gap, after)
			}
		}
		sessionReadAfter := func(t *testing.T, log []stubbmc.Entry) (before, read stubbmc.Entry) {
			t.Helper()
			k := indexOf(t, log, "GET", session1)
			if k+1 >= len(log) || log[k+1].Method != "GET" || log[k+1].Target != s {
				t.Fatalf("the session read is not followed by S: %+v", log[k:])
			}
			if gap := log[k+1].Arrived.Sub(log[k].Arrived); gap != interval {
				t.Errorf("S was sent %v after the session read, want the interval %v", gap, interval)
			}
			return log[k-1], log[k]
		}
		lastProbe := func(delay time.Duration) stubbmc.Rule {
			r := delayed(withHeaders(root, 0, rootLinking(s)), delay)
			r.Match.Headers = []wire.Header{{Name: "If-None-Match", Value: `"r"`}}
			return r
		}
		for _, tc := range []struct {
			name    string
			last    stubbmc.Rule // the last exchange before the delay, held back
			probes  bool
			latency int
			gap     time.Duration // from the last exchange's send to the session read
		}{
			{"probes on", lastProbe(late), true, 0, late + againAfter},
			{"no probes", nth(delayed(sensorAt(s), late), 1), false, 0, late + againAfter},
			{"a slow last probe", lastProbe(2 * againAfter), true, 1, 4 * againAfter},
		} {
			t.Run(tc.name, inBubble(func(t *testing.T) {
				b := serveTree(t, rooted(tc.last)...)
				r := passing(t, b, capture.Pass2Default)
				r.Probes, r.Limits.Interval, r.Limits.LatencyFactor = tc.probes, interval, tc.latency
				clean(t, driven(t, r, b))
				before, read := sessionReadAfter(t, b.Log())
				if _, ok := header(before, "If-None-Match"); ok != tc.probes || !tc.probes && before.Target != s {
					t.Fatalf("the request before the session read is %s %s, not the last probe or crawl request",
						before.Method, before.Target)
				}
				if gap := read.Arrived.Sub(before.Arrived); gap != tc.gap {
					t.Errorf("the session read was sent %v after the last exchange, want %v", gap, tc.gap)
				}
			}))
		}
		t.Run("a signal during the delay", inBubble(func(t *testing.T) {
			b := serveTree(t, rooted()...)
			r := passing(t, b, capture.Pass2Default)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			w := launchWatched(t, ctx, r, b)
			w.reach(t, sent("GET", s))
			time.Sleep(againAfter / 2)
			cancel()
			ended(t, w.finish(t), r.Out.Path, 10, "signal")
			cutShortAt(t, b.Log(), againAfter/2)
			untouched(t, readOut(t, r.Out))
		}))
		t.Run("the runtime cap inside the delay", inBubble(func(t *testing.T) {
			b := serveTree(t, rooted()...)
			r := passing(t, b, capture.Pass2Default)
			r.Limits.MaxRuntime = againAfter / 2
			ended(t, driven(t, r, b), r.Out.Path, 10, "max-runtime")
			cutShortAt(t, b.Log(), againAfter/2)
			untouched(t, readOut(t, r.Out))
		}))
	})

	t.Run("T-CAP-218", func(t *testing.T) {
		t.Run("A to G", inBubble(func(t *testing.T) {
			const maxBody = 1024
			ids := []string{"/redfish/v1/A", "/redfish/v1/B", "/redfish/v1/C", "/redfish/v1/D", "/redfish/v1/E",
				"/redfish/v1/F", "/redfish/v1/G"}
			cut := jsonAnswer("GET", ids[3], 0, `{"Oem":"half of this body is never sent"}`)
			cut.Fault = stubbmc.FaultResetMidBody
			b := serveTree(t, at(root, rootLinking(ids...)), at(ids[0], odata(ids[0])), busy(ids[1], 1),
				at(ids[1], odata(ids[1])),
				cut, answer("GET", ids[4], 0, 200, []wire.Header{{Name: "Content-Type", Value: "text/plain"},
					{Name: "Content-Length", Value: "5"}}, "plain"),
				at(ids[5], strings.Repeat("[", 65)+strings.Repeat("]", 65)),
				at(ids[6], `{"Pad":"`+strings.Repeat("x", maxBody)+`"}`))
			r := passing(t, b, capture.Pass2All)
			r.Limits.MaxBody = maxBody
			clean(t, driven(t, r, b))
			d := readOut(t, r.Out)
			if got := passURLs(t, d); !slices.Equal(got, []string{root, ids[0], ids[1]}) {
				t.Errorf("pass-2 lines for %v, want the root, A and B", got)
			}
			for _, id := range ids[2:] {
				if n := count(b.Log(), "GET", id); n != 1 {
					t.Errorf("%s was requested %d times, want once", id, n)
				}
			}
			crawled := statusesAre(t, d, ids[1], 503, 200, 200)
			volatileIs(t, d, true, comparedAs(t, d, root, false, false), comparedAs(t, d, ids[0], false, false),
				comparedAs(t, d, ids[1], false, false))
			if e := entryFor(t, d, ids[1]); e.First != crawled[1].Seq {
				t.Errorf("B's first is line %d, want its second first-pass line, %d", e.First, crawled[1].Seq)
			}
		}))
		t.Run("H, I and J", inBubble(func(t *testing.T) {
			h, i, j, k := "/redfish/v1/H", "/redfish/v1/I", "/redfish/v1/J", "/redfish/v1/K"
			b := serveTree(t, at(root, rootLinking(h, i, j, k)),
				at(h, typed(h, sensorKind, `"a":1`, `"b":1`, `"c":1`, `"d":1`, `"e":1`)),
				answer("GET", i, 0, 404, []wire.Header{{Name: "Content-Type", Value: "application/json"},
					{Name: "Content-Length", Value: "2"}}, "{}"),
				answer("GET", j, 0, 200, []wire.Header{{Name: "Content-Type", Value: "text/plain"},
					{Name: "Content-Length", Value: strconv.Itoa(len(odata(j)))}}, odata(j)),
				at(k, odata(k)))
			r := passing(t, b, capture.Pass2All)
			// The crawl holds six links; H holds eight values, the root ten and K two.
			r.Limits.MaxLinks = 7
			clean(t, driven(t, r, b))
			d := readOut(t, r.Out)
			if got := passURLs(t, d); !slices.Equal(got, []string{k}) {
				t.Errorf("pass-2 lines for %v, want K alone", got)
			}
			for _, id := range []string{h, i, j} {
				if n := count(b.Log(), "GET", id); n != 1 {
					t.Errorf("%s was requested %d times, want once", id, n)
				}
			}
		}))
	})

	t.Run("T-CAP-219", func(t *testing.T) {
		t.Run("one answer each", inBubble(func(t *testing.T) {
			var ids []string
			for i := 1; i <= 6; i++ {
				ids = append(ids, "/redfish/v1/S"+strconv.Itoa(i))
			}
			cut := jsonAnswer("GET", ids[1], 2, typed(ids[1], sensorKind, `"Oem":"half of this body is never sent"`))
			cut.Fault = stubbmc.FaultResetMidBody
			rules := []stubbmc.Rule{at(root, rootLinking(ids...)),
				answer("GET", ids[0], 2, 404, []wire.Header{{Name: "Content-Length", Value: "0"}}, ""), cut,
				answer("GET", ids[2], 2, 200, []wire.Header{{Name: "Content-Type", Value: "application/xml"},
					{Name: "Content-Length", Value: "4"}}, "<x/>"),
				// The reset comes before any byte of the answer, so the request is sent once more on a new connection.
				fault("GET", ids[3], 2, stubbmc.FaultReset), fault("GET", ids[3], 3, stubbmc.FaultReset),
				secondly(ids[4], nestedObject(65))}
			for _, id := range ids {
				rules = append(rules, sensorAt(id))
			}
			b := serveTree(t, rules...)
			r := passing(t, b, capture.Pass2Default)
			r.Limits.Retries = 0
			clean(t, driven(t, r, b))
			d := readOut(t, r.Out)
			volatileIs(t, d, true,
				notComparedAs(t, d, ids[0], 404, "status"), notComparedAs(t, d, ids[1], 200, "body"),
				notComparedAs(t, d, ids[2], 200, "media"), notComparedAs(t, d, ids[3], 0, "none"),
				notComparedAs(t, d, ids[4], 200, "parse"), comparedAs(t, d, ids[5], false, false))
		}))
		t.Run("more second answers", inBubble(func(t *testing.T) {
			const maxBody = 512
			var ids []string
			for _, n := range []string{"T1", "T2", "T3", "T4", "T5", "U1", "U2"} {
				ids = append(ids, "/redfish/v1/"+n)
			}
			cut := answer("GET", ids[0], 2, 404, []wire.Header{{Name: "Content-Type", Value: "application/json"},
				{Name: "Content-Length", Value: "40"}}, `{"error":"half of this is never sent ok"}`)
			cut.Fault = stubbmc.FaultResetMidBody
			slow := secondly(ids[2], typed(ids[2], sensorKind))
			slow.Respond.Trickle = &stubbmc.Trickle{Bytes: 2, Every: 2 * timeout}
			sensor := func(id string, status int) stubbmc.Rule {
				body := typed(id, sensorKind)
				return answer("GET", id, 0, status, []wire.Header{{Name: "Content-Type", Value: "application/json"},
					{Name: "Content-Length", Value: strconv.Itoa(len(body))}}, body)
			}
			b := serveTree(t, at(root, rootLinking(ids...)), cut,
				answer("GET", ids[1], 2, 200, []wire.Header{{Name: "Content-Type", Value: "text/event-stream"},
					{Name: "Content-Length", Value: "9"}}, "data: x\n\n"),
				slow, secondly(ids[3], typed(ids[3], sensorKind, `"Pad":"`+strings.Repeat("x", maxBody)+`"`)),
				answer("GET", ids[4], 2, 204, nil, ""),
				sensorAt(ids[0]), sensorAt(ids[1]), sensorAt(ids[2]), sensorAt(ids[3]), sensorAt(ids[4]),
				sensor(ids[5], 204), sensor(ids[6], 206))
			r := passing(t, b, capture.Pass2Default)
			r.Limits.Retries, r.Limits.MaxBody = 0, maxBody
			clean(t, driven(t, r, b))
			d := readOut(t, r.Out)
			volatileIs(t, d, true,
				notComparedAs(t, d, ids[0], 404, "status"), notComparedAs(t, d, ids[1], 200, "body"),
				notComparedAs(t, d, ids[2], 200, "body"), notComparedAs(t, d, ids[3], 200, "body"),
				notComparedAs(t, d, ids[4], 204, "status"))
			for _, id := range ids[5:] {
				if n := count(b.Log(), "GET", id); n != 1 {
					t.Errorf("%s, first answered other than 200, was requested %d times, want once", id, n)
				}
			}
		}))
		t.Run("a retried second answer", inBubble(func(t *testing.T) {
			const s7 = "/redfish/v1/S7"
			b := serveTree(t, at(root, rootLinking(s7)), busy(s7, 2), sensorAt(s7))
			r := passing(t, b, capture.Pass2Default)
			r.Limits.Retries = 1
			clean(t, driven(t, r, b))
			d := readOut(t, r.Out)
			statusesAre(t, d, s7, 200, 503, 200)
			volatileIs(t, d, true, comparedAs(t, d, s7, false, false))
		}))
	})

	t.Run("T-CAP-220", func(t *testing.T) {
		t.Run("every kind of change", inBubble(func(t *testing.T) {
			changesAre(t, changing(t, changingSecond, 100), false, allChanges...)
		}))
	})

	t.Run("T-CAP-221", func(t *testing.T) {
		t.Run("twelve kept", inBubble(func(t *testing.T) {
			changesAre(t, changing(t, changingSecond, 12), true, allChanges[:12]...)
		}))
	})

	t.Run("T-CAP-222", func(t *testing.T) {
		t.Run("depth and trailing data", inBubble(func(t *testing.T) {
			p1, p2, p5 := "/redfish/v1/P1", "/redfish/v1/P2", "/redfish/v1/P5"
			_, d := pass2Of(t, capture.Pass2Default, at(root, rootLinking(p1, p2, p5)), secondly(p1, nestedObject(64)),
				secondly(p2, nestedObject(65)), secondly(p5, typed(p5, sensorKind)+" {}"), sensorAt(p1), sensorAt(p2),
				sensorAt(p5))
			if e := entryFor(t, d, p1); !e.Compared {
				t.Errorf("P1, nested 64 deep, is not compared: %+v", e)
			}
			volatileIs(t, d, true, entryFor(t, d, p1), notComparedAs(t, d, p2, 200, "parse"),
				notComparedAs(t, d, p5, 200, "parse"))
		}))
		t.Run("exactly the values, then one more", inBubble(func(t *testing.T) {
			const e3, e4, most = "/redfish/v1/E3", "/redfish/v1/E4", 10
			valued := func(id string, n int) string { // n values: the object, its id and type, and n-3 members
				var members []string
				for i := range n - 3 {
					members = append(members, `"m`+strconv.Itoa(i)+`":1`)
				}
				return typed(id, sensorKind, members...)
			}
			b := serveTree(t, at(root, rootLinking(e3, e4)), secondly(e3, valued(e3, most)), secondly(e4, valued(e4, most+1)),
				sensorAt(e3), sensorAt(e4))
			r := passing(t, b, capture.Pass2Default)
			r.Limits.MaxLinks = most // the crawl holds four links
			clean(t, driven(t, r, b))
			d := readOut(t, r.Out)
			if e := entryFor(t, d, e3); !e.Compared {
				t.Errorf("E3, of exactly %d values, is not compared: %+v", most, e)
			}
			volatileIs(t, d, true, entryFor(t, d, e3), notComparedAs(t, d, e4, 200, "parse"))
		}))
		t.Run("exactly the bytes, then one more", inBubble(func(t *testing.T) {
			// The crawl holds 158 bytes of links. A second body's type is 33 bytes, and each d 2 + its text: the
			// member given twice counts twice.
			const e5, e6, room = "/redfish/v1/E5", "/redfish/v1/E6", 201
			twice := func(id string, n1, n2 int) string {
				return `{"@odata.type":"` + sensorKind + `","d":"` + strings.Repeat("x", n1) + `","d":"` +
					strings.Repeat("x", n2) + `"}`
			}
			b := serveTree(t, at(root, rootLinking(e5, e6)), secondly(e5, twice(e5, 82, 82)), secondly(e6, twice(e6, 82, 83)),
				sensorAt(e5), sensorAt(e6))
			r := passing(t, b, capture.Pass2Default)
			r.Limits.MaxLinkBytes = room
			clean(t, driven(t, r, b))
			d := readOut(t, r.Out)
			volatileIs(t, d, true, comparedAs(t, d, e5, false, true, change("/@odata.id", "presence"), change("/d", "presence")),
				notComparedAs(t, d, e6, 200, "parse"))
		}))
		t.Run("one value over the links", inBubble(func(t *testing.T) {
			const p4 = "/redfish/v1/P4"
			b := serveTree(t, at(root, rootLinking(p4)), secondly(p4, typed(p4, sensorKind, `"Extra":1`)), sensorAt(p4))
			r := passing(t, b, capture.Pass2Default)
			r.Limits.MaxLinks = 3 // the crawl holds two links, and the first body three values
			clean(t, driven(t, r, b))
			d := readOut(t, r.Out)
			volatileIs(t, d, true, notComparedAs(t, d, p4, 200, "parse"))
		}))
		t.Run("the pass's count bound", func(t *testing.T) {
			const q1, q2, most = "/redfish/v1/Q1", "/redfish/v1/Q2", 10
			// bodies hold six members, a to f, the first n of them changed by the second.
			bodies := func(id string, n int) (string, string) {
				var first, second []string
				for i, k := range []string{"a", "b", "c", "d", "e", "f"} {
					v := "1"
					if i < n {
						v = "2"
					}
					first, second = append(first, quoted(k)+":1"), append(second, quoted(k)+":"+v)
				}
				return typed(id, sensorKind, first...), typed(id, sensorKind, second...)
			}
			changed := func(n int) []capdir.Change {
				var out []capdir.Change
				for _, k := range []string{"a", "b", "c", "d", "e", "f"}[:n] {
					out = append(out, change("/"+k, "value"))
				}
				return out
			}
			for _, c := range []struct {
				name string
				n2   int
			}{{"exactly reached", 5}, {"one past", 6}} {
				t.Run(c.name, inBubble(func(t *testing.T) {
					f1, s1 := bodies(q1, 5)
					f2, s2 := bodies(q2, c.n2)
					b := serveTree(t, at(root, rootLinking(q1, q2)), secondly(q1, s1), secondly(q2, s2), at(q1, f1), at(q2, f2))
					r := passing(t, b, capture.Pass2Default)
					r.Limits.MaxLinks = most
					res := driven(t, r, b)
					d := readOut(t, r.Out)
					if got := passURLs(t, d); !slices.Equal(got, []string{q1, q2}) {
						t.Errorf("pass-2 lines for %v, want Q1 and Q2", got)
					}
					if c.n2 == 5 {
						clean(t, res)
						volatileIs(t, d, true, comparedAs(t, d, q1, false, false, changed(5)...),
							comparedAs(t, d, q2, false, false, changed(5)...))
						return
					}
					ended(t, res, r.Out.Path, 10, "max-links")
					volatileIs(t, d, false, comparedAs(t, d, q1, false, false, changed(5)...))
				}))
			}
		})
		t.Run("the pass's byte bound", func(t *testing.T) {
			// The crawl holds 158 bytes of links and each body under 260; the changes' pointers are 1 + a name.
			const q1, q2, room = "/redfish/v1/Q1", "/redfish/v1/Q2", 400
			for _, c := range []struct {
				name string
				n2   int
			}{{"exactly reached", 199}, {"one past", 200}} {
				t.Run(c.name, inBubble(func(t *testing.T) {
					k1, k2 := strings.Repeat("a", 199), strings.Repeat("b", c.n2)
					b := serveTree(t, at(root, rootLinking(q1, q2)),
						secondly(q1, typed(q1, sensorKind, quoted(k1)+":2")),
						secondly(q2, typed(q2, sensorKind, quoted(k2)+":2")),
						sensorAt(q1, quoted(k1)+":1"), sensorAt(q2, quoted(k2)+":1"))
					r := passing(t, b, capture.Pass2Default)
					r.Limits.MaxLinkBytes = room
					res := driven(t, r, b)
					d := readOut(t, r.Out)
					first := comparedAs(t, d, q1, false, false, change("/"+k1, "value"))
					if c.n2 == 199 {
						clean(t, res)
						volatileIs(t, d, true, first, comparedAs(t, d, q2, false, false, change("/"+k2, "value")))
						return
					}
					ended(t, res, r.Out.Path, 10, "max-links")
					volatileIs(t, d, false, first)
				}))
			}
		})
		t.Run("a capped resource counts its kept changes", inBubble(func(t *testing.T) {
			const q, most = "/redfish/v1/Q", 10
			var gone, added []string
			for i := range 7 {
				gone, added = append(gone, `"a`+strconv.Itoa(i)+`":1`), append(added, `"b`+strconv.Itoa(i)+`":1`)
			}
			b := serveTree(t, at(root, rootLinking(q)), secondly(q, typed(q, sensorKind, added...)), sensorAt(q, gone...))
			r := passing(t, b, capture.Pass2Default)
			r.Limits.MaxLinks, r.Limits.Pass2Changes = most, most // fourteen changes found, ten kept
			clean(t, driven(t, r, b))
			d := readOut(t, r.Out)
			e := entryFor(t, d, q)
			if len(e.Changes) != most || e.Capped == nil || !*e.Capped || !d.Volatile.Complete {
				t.Errorf("Q's entry %s, volatile.json complete %v; want ten changes, capped, complete", asJSON(t, e),
					d.Volatile.Complete)
			}
		}))
	})

	t.Run("T-CAP-223", func(t *testing.T) {
		t.Run("E1 to E5, L1 and L2", inBubble(func(t *testing.T) {
			etag := func(v string) wire.Header { return wire.Header{Name: "ETag", Value: v} }
			var ids []string
			for _, n := range []string{"E1", "E2", "E3", "E4", "E5", "L1", "L2"} {
				ids = append(ids, "/redfish/v1/"+n)
			}
			body := func(id string) string { return typed(id, sensorKind, `"Reading":41`) }
			_, d := pass2Of(t, capture.Pass2Default, at(root, rootLinking(ids...)),
				withHeaders(ids[0], 2, body(ids[0]), etag(`"a"`), etag(`"b"`)), withHeaders(ids[1], 2, body(ids[1]), etag(`"b"`)),
				withHeaders(ids[2], 2, body(ids[2])),
				withHeaders(ids[3], 2, body(ids[3]), wire.Header{Name: "etag", Value: `"a"`}),
				withHeaders(ids[0], 0, body(ids[0]), etag(`"a"`)), withHeaders(ids[1], 0, body(ids[1]), etag(`"a"`)),
				withHeaders(ids[2], 0, body(ids[2]), etag(`"a"`)), withHeaders(ids[3], 0, body(ids[3]), etag(`"a"`)),
				at(ids[4], body(ids[4])),
				secondly(ids[5], typed(ids[5], sensorKind, `"Reading":42`)), at(ids[5], body(ids[5])),
				secondly(ids[6], "{ "+strings.TrimPrefix(body(ids[6]), "{")), at(ids[6], body(ids[6])))
			volatileIs(t, d, true, comparedAs(t, d, ids[0], false, false), comparedAs(t, d, ids[1], true, false),
				comparedAs(t, d, ids[2], true, false), comparedAs(t, d, ids[3], false, false),
				comparedAs(t, d, ids[4], false, false), comparedAs(t, d, ids[5], false, false, change("/Reading", "value")),
				comparedAs(t, d, ids[6], false, true))
		}))
	})

	t.Run("T-CAP-224", func(t *testing.T) {
		t.Run("none of the listed types", inBubble(func(t *testing.T) {
			b, d := pass2Of(t, capture.Pass2Default, at(root, rootLinking(c)), at(c, typed(c, "#Chassis.v1_0_0.Chassis")))
			onlyRequests(t, b, sessionRun(c)...)
			log := b.Log()
			if waited := log[len(log)-1].Arrived.Sub(log[0].Arrived); waited != 0 {
				t.Errorf("the run waited %v, want no delay", waited)
			}
			if got := passURLs(t, d); len(got) != 0 {
				t.Errorf("pass-2 lines for %v, want none", got)
			}
			volatileIs(t, d, true)
		}))
		t.Run("each type", inBubble(func(t *testing.T) {
			selected := []string{"Sensor", "Thermal", "Power", "EnvironmentMetrics", "MetricReport", "Manager", "PortMetrics",
				"ThermalSubsystem", "ThermalMetrics", "Fan", "LeakDetector", "PowerSubsystem", "PowerSupply",
				"PowerSupplyMetrics", "LogEntryCollection"}
			others := []string{"ComputerSystem", "Chassis", "SensorCollection", "FanCollection", "LogEntry", "SensorX"}
			const sel, page = "/redfish/v1/Systems/1/LogServices/SEL/Entries", "/redfish/v1/K/LogEntryCollection2"
			const box = "/redfish/v1/Chassis/1/Sensors/Box"
			var linked, want []string
			var rules []stubbmc.Rule
			for i, kind := range slices.Concat(selected, others) {
				id := "/redfish/v1/K/" + kind
				linked = append(linked, id)
				more := []string{}
				if kind == "LogEntryCollection" {
					more = []string{`"Members":[{"Id":"1"}]`, `"Members@odata.nextLink":` + quoted(page)}
				}
				rules = append(rules, at(id, typed(id, "#"+kind+".v1_0_0."+kind, more...)))
				if i < len(selected) {
					want = append(want, id)
				}
			}
			rules = append(rules, at(box, typed(box, "#Chassis.v1_0_0.Chassis")),
				at(page, typed(page, logKind, `"Members":[{"Id":"2"}]`)),
				at(sel, `{"@odata.id":`+quoted(sel)+`,"Members":[{"Id":"1"}]}`))
			b, d := pass2Of(t, capture.Pass2Default,
				append([]stubbmc.Rule{at(root, rootLinking(append(linked, sel, box)...))}, rules...)...)
			onlyRequests(t, b, thenPass(slices.Concat(linked, []string{sel, box, page}), want...)...)
			if got := passURLs(t, d); !slices.Equal(got, want) {
				t.Errorf("pass-2 lines for\n%v\nwant\n%v", got, want)
			}
		}))
	})

	t.Run("T-CAP-225", func(t *testing.T) {
		sessionTree := func(t *testing.T, idle time.Duration, first ...stubbmc.Rule) *bmc {
			return serveBare(t, func(sc *stubbmc.Script) {
				sc.Sessions.Idle = idle
				sc.Rules = slices.Concat(first, []stubbmc.Rule{at(root, rootLinking(s)), sensorAt(s)})
			})
		}
		tokenOf := func(t *testing.T, e stubbmc.Entry) string {
			t.Helper()
			v, ok := header(e, "X-Auth-Token")
			if !ok {
				t.Fatalf("%s %s carries no token", e.Method, e.Target)
			}
			return v
		}
		t.Run("idled out during the delay", inBubble(func(t *testing.T) {
			b := sessionTree(t, againAfter/2)
			r := passing(t, b, capture.Pass2Default)
			clean(t, driven(t, r, b))
			want := sessionRun(s)
			onlyRequests(t, b, slices.Concat(want[:len(want)-2], []stubbmc.Req{get(session1), post(coll), remove(session1),
				get(s), get(coll), remove(coll + "/2")})...)
			log := b.Log()
			if tokenOf(t, log[indexOf(t, log, "GET", s)]) == tokenOf(t, log[len(log)-3]) {
				t.Error("S was sent again with the old session's token")
			}
			volatileIs(t, readOut(t, r.Out), true, comparedAs(t, readOut(t, r.Out), s, false, false))
		}))
		t.Run("live after the delay", inBubble(func(t *testing.T) {
			b := sessionTree(t, 2*againAfter)
			r := passing(t, b, capture.Pass2Default)
			clean(t, driven(t, r, b))
			onlyRequests(t, b, thenPass([]string{s}, s)...)
		}))
		t.Run("basic auth", inBubble(func(t *testing.T) {
			b := sessionTree(t, 0)
			r := passing(t, b, capture.Pass2Default)
			r.Auth.Basic = true
			clean(t, driven(t, r, b))
			want := []stubbmc.Req{get(root), get(coll), get("/redfish/v1/Systems")}
			for _, p := range append(slices.Clone(seedPaths), s, s) {
				want = append(want, get(p))
			}
			onlyRequests(t, b, append(want, get(coll))...)
			log := b.Log()
			if gap := log[len(log)-2].Arrived.Sub(log[len(log)-3].Arrived); gap != againAfter {
				t.Errorf("S was sent again %v after the crawl's, want the delay %v", gap, againAfter)
			}
		}))
		t.Run("the read answered 503 once", inBubble(func(t *testing.T) {
			b := sessionTree(t, 0, busy(session1, 1))
			r := passing(t, b, capture.Pass2Default)
			clean(t, driven(t, r, b))
			want := sessionRun(s)
			onlyRequests(t, b, slices.Concat(want[:len(want)-2], []stubbmc.Req{get(session1), get(root), get(session1),
				get(s)}, want[len(want)-2:])...)
		}))
		t.Run("the read and its check answered 503", inBubble(func(t *testing.T) {
			b := sessionTree(t, 0, busy(session1, 1), busy(root, 2))
			r := passing(t, b, capture.Pass2Default)
			r.Limits.HealthFails = 1
			ended(t, driven(t, r, b), r.Out.Path, 10, "unhealthy")
			want := sessionRun(s)
			onlyRequests(t, b, slices.Concat(want[:len(want)-2], []stubbmc.Req{get(session1), get(root), remove(session1)})...)
			d := readOut(t, r.Out)
			if got := passURLs(t, d); len(got) != 0 {
				t.Errorf("pass-2 lines for %v, want none", got)
			}
			untouched(t, d)
		}))
		t.Run("the second answer 401 once", inBubble(func(t *testing.T) {
			b := sessionTree(t, 2*againAfter, answer("GET", s, 2, 401, []wire.Header{{Name: "Content-Length", Value: "0"}}, ""))
			r := passing(t, b, capture.Pass2Default)
			clean(t, driven(t, r, b))
			want := sessionRun(s)
			onlyRequests(t, b, slices.Concat(want[:len(want)-2], []stubbmc.Req{get(session1), get(s), post(coll),
				remove(session1), get(s), get(coll), remove(coll + "/2")})...)
		}))
	})

	t.Run("T-CAP-227", func(t *testing.T) {
		const (
			x     = "/redfish/v1/X"
			n     = "/redfish/v1/N"
			y     = "/redfish/v1/Y/"
			z     = "/redfish/v1/Z%41"
			entry = "/redfish/v1/L/1"
		)
		run := func(t *testing.T, mode capture.Pass2) (*bmc, *capdir.Dir) {
			b := serveTree(t, at(root, rootLinking(x, l, y, z)),
				secondly(x, typed(x, sensorKind, `"Related":`+odata(n))), sensorAt(x),
				at(l, typed(l, logKind, `"Members":[`+odata(entry)+`]`)),
				at(y, typed(strings.TrimSuffix(y, "/"), sensorKind)), sensorAt(z))
			r := passing(t, b, mode)
			clean(t, driven(t, r, b))
			return b, readOut(t, r.Out)
		}
		t.Run("with and without the pass", inBubble(func(t *testing.T) {
			_, without := run(t, capture.Pass2None)
			b, d := run(t, capture.Pass2Default)
			onlyRequests(t, b, thenPass([]string{x, l, y, z, entry}, x, l, y, z)...)
			if got := passURLs(t, d); !slices.Equal(got, []string{x, l, y, z}) {
				t.Errorf("pass-2 lines for %v, want X, L, Y/ and Z%%41, as the crawl sent them", got)
			}
			if count(b.Log(), "GET", n) != 0 {
				t.Error("N, linked only from X's second body, was requested")
			}
			if !reflect.DeepEqual(d.Links, without.Links) {
				t.Errorf("links.jsonl\n%s\nwant it as without the pass\n%s", asJSON(t, d.Links), asJSON(t, without.Links))
			}
			capsAre(t, d, capdir.Cap{Collection: l, Pages: 1, Entries: 1})
		}))
	})

	t.Run("T-CAP-228", func(t *testing.T) {
		for _, tc := range []struct {
			mode         string
			sends, reads int // of S and of the registry collection, a JSON seed of no listed kind
			sessionReads int
		}{{"all", 2, 2, 1}, {"none", 1, 1, 0}} {
			t.Run("--pass2 "+tc.mode, func(t *testing.T) {
				withCredentials(t)
				b := serve(t, addRules(at(root, rootLinking(s)), sensorAt(s)))
				out := filepath.Join(t.TempDir(), "out")
				if got := command(t, cliArgs(t, "https://"+b.Addr(), "plat", "--out", out, "--no-probes", "--pass2", tc.mode,
					"--pass2-delay", "0s")...); got.code != 0 {
					t.Fatalf("command exited %d, want 0 (stderr %q)", got.code, got.stderr)
				}
				log := b.Log()
				if count(log, "GET", s) != tc.sends || count(log, "GET", registries) != tc.reads ||
					count(log, "GET", session1) != tc.sessionReads {
					t.Errorf("the stub saw S %d times, the registries %d and the session %d; want %d, %d and %d",
						count(log, "GET", s), count(log, "GET", registries), count(log, "GET", session1), tc.sends, tc.reads,
						tc.sessionReads)
				}
				if c := captured(t, out); c.Pass2 != tc.mode {
					t.Errorf("capture.json pass2 %q, want %q", c.Pass2, tc.mode)
				}
			})
		}
		t.Run("no delay, in a bubble", inBubble(func(t *testing.T) {
			b := serveTree(t, at(root, rootLinking(s)), sensorAt(s))
			r := passing(t, b, capture.Pass2Default)
			armed := &armedTimers{Clock: r.Clock}
			r.Limits.Pass2Delay, r.Clock = 0, armed
			clean(t, driven(t, r, b))
			log := b.Log()
			read := indexOf(t, log, "GET", session1)
			if log[read-1].Target != s || log[read].Arrived != log[read-1].Arrived || armed.n.Load() != 0 {
				t.Errorf("the session read came %v after %s, with %d waits armed; want at once after S, none armed",
					log[read].Arrived.Sub(log[read-1].Arrived), log[read-1].Target, armed.n.Load())
			}
		}))
		for _, c := range []struct {
			name    string
			last    time.Duration // how long S's first answer takes
			latency int           // guards.latency
		}{{"a delay longer than the latency term", againAfter / 2, 0}, {"a latency term longer", 2 * againAfter, 1}} {
			t.Run(c.name, inBubble(func(t *testing.T) {
				b := serveTree(t, at(root, rootLinking(s)), nth(delayed(sensorAt(s), c.last), 1), sensorAt(s))
				r := passing(t, b, capture.Pass2Default)
				r.Limits.LatencyFactor, r.Limits.Timeout = 1, 4*againAfter
				clean(t, driven(t, r, b))
				log := b.Log()
				read := indexOf(t, log, "GET", session1)
				if gap, want := log[read].Arrived.Sub(log[read-1].Arrived), c.last+max(c.last, againAfter); gap != want {
					t.Errorf("the session read came %v after S was sent, want %v", gap, want)
				}
				guardsAre(t, readOut(t, r.Out), capdir.Guards{Latency: c.latency})
			}))
		}
		t.Run("no delay and seven changes", func(t *testing.T) {
			needFixed(t)
			withCredentials(t)
			b := serve(t, addRules(at(root, rootLinking(s)), sensorAt(s)))
			out := filepath.Join(t.TempDir(), "out")
			if got := command(t, cliArgs(t, "https://"+b.Addr(), "plat", "--out", out, "--no-probes", "--pass2-delay", "0s",
				"--pass2-changes", "7")...); got.code != 0 {
				t.Fatalf("command exited %d, want 0 (stderr %q)", got.code, got.stderr)
			}
			if count(b.Log(), "GET", session1) != 1 || count(b.Log(), "GET", s) != 2 {
				t.Errorf("the stub saw %d session reads and %d GETs of S, want one and two", count(b.Log(), "GET", session1),
					count(b.Log(), "GET", s))
			}
			c := captured(t, out)
			if c.Limits.Pass2DelayMS != 0 || c.Limits.Pass2Changes != 7 || c.Pass2 != "default" {
				t.Errorf("capture.json pass2Delay_ms %d, pass2Changes %d, pass2 %q; want 0, 7 and default",
					c.Limits.Pass2DelayMS, c.Limits.Pass2Changes, c.Pass2)
			}
		})
	})

	t.Run("T-CAP-232", func(t *testing.T) {
		const q, u = "/redfish/v1/Q", "/redfish/v1/U"
		t.Run("a key named after it was fetched", inBubble(func(t *testing.T) {
			// S is fetched before Q is read, so only Q's link names it.
			b, d := pass2Of(t, capture.Pass2Default, at(root, rootLinking(s, q, u)), sensorAt(s), sensorAt(u),
				at(q, `{"Actions":{"#Q.Reset":{"target":"`+s+`"}}}`))
			onlyRequests(t, b, thenPass([]string{s, q, u}, u)...)
			if got := passURLs(t, d); !slices.Equal(got, []string{u}) {
				t.Errorf("pass-2 lines for %v, want U alone", got)
			}
			volatileIs(t, d, true, comparedAs(t, d, u, false, false))
		}))
		t.Run("the root named", inBubble(func(t *testing.T) {
			_, d := pass2Of(t, capture.Pass2All, at(root, rootLinking(q)),
				at(q, `{"Actions":{"#Q.Reset":{"target":"`+root+`"}}}`))
			if got := passURLs(t, d); !slices.Equal(got, []string{root, q}) {
				t.Errorf("pass-2 lines for %v, want the root and Q", got)
			}
		}))
	})

	t.Run("T-CAP-233", func(t *testing.T) {
		credentials := func(t *testing.T, l capdir.Request) []string {
			t.Helper()
			var names []string
			for _, h := range l.ReqHeaders {
				if strings.EqualFold(h[0], "X-Auth-Token") || strings.EqualFold(h[0], "Authorization") {
					names = append(names, h[0])
				}
			}
			return names
		}
		pass2Line := func(t *testing.T, d *capdir.Dir, url string) capdir.Request {
			t.Helper()
			i := slices.IndexFunc(d.Requests, func(l capdir.Request) bool { return l.Phase == "pass2" && l.URL == url })
			if i < 0 {
				t.Fatalf("no pass-2 line for %s", url)
			}
			return d.Requests[i]
		}
		t.Run("as the first pass sent them", inBubble(func(t *testing.T) {
			_, d := pass2Of(t, capture.Pass2All, at(root, rootLinking(s)), sensorAt(s))
			if got := credentials(t, d.Requests[0]); d.Requests[0].URL != root || len(got) != 0 {
				t.Fatalf("step 1 read %s with %v, want the root without credentials", d.Requests[0].URL, got)
			}
			if got := credentials(t, pass2Line(t, d, root)); len(got) != 0 {
				t.Errorf("the root's pass-2 line carries %v, want no credentials", got)
			}
			if got := credentials(t, pass2Line(t, d, s)); !slices.Equal(got, []string{"X-Auth-Token"}) {
				t.Errorf("S's pass-2 line carries %v, want the session token", got)
			}
		}))
		t.Run("a 401 to the root's is its answer", inBubble(func(t *testing.T) {
			refused := answer("GET", root, 0, 401, []wire.Header{{Name: "Content-Length", Value: "0"}}, "")
			refused.Match.Ordinal = 2
			b, d := pass2Of(t, capture.Pass2All, refused, at(root, rootLinking(s)), sensorAt(s))
			if n := count(b.Log(), "POST", coll); n != 1 {
				t.Errorf("%d logins, want the first alone", n)
			}
			volatileIs(t, d, true, notComparedAs(t, d, root, 401, "status"), comparedAs(t, d, s, false, false))
		}))
	})

	t.Run("T-CAP-236", inBubble(func(t *testing.T) {
		const p1, p2 = "/redfish/v1/P1", "/redfish/v1/P2"
		// P2 is reached by the root's link before P1's nextLink names it.
		_, d := pass2Of(t, capture.Pass2Default, at(root, rootLinking(p2, p1)),
			at(p2, typed(p2, logKind, `"Members":[{"Id":"2"}]`)),
			at(p1, typed(p1, logKind, `"Members":[{"Id":"1"}]`, `"Members@odata.nextLink":`+quoted(p2))))
		if got := passURLs(t, d); !slices.Equal(got, []string{p1}) {
			t.Errorf("pass-2 lines for %v, want P1 alone", got)
		}
	}))
}
