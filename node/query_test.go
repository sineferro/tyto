// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"bytes"
	"context"
	"crypto/sha256"
	"io"
	"runtime"
	"runtime/metrics"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/platform/answerer"
	"github.com/sineferro/tyto/platform/profile"
)

// expandsOf is a capture's reads that hold only the expands asked of resources.
type expandsOf struct {
	resources map[string]controller.Resource
	expands   []controller.Queried
}

func (e expandsOf) Resource(path string) (controller.Resource, bool) {
	r, ok := e.resources[path]
	return r, ok
}
func (expandsOf) NotReady(string) ([]byte, bool)  { return nil, false }
func (e expandsOf) Expands() []controller.Queried { return e.expands }
func (expandsOf) Asked(string, string) (controller.Resource, bool) {
	return controller.Resource{}, false
}
func (expandsOf) Conditional(string, string) (controller.Resource, bool) {
	return controller.Resource{}, false
}

// The levels a type serves are the capture's where the capture holds an expand, answered, that reaches them.
func TestReached(t *testing.T) {
	t.Parallel()
	typed := func(typ string) controller.Resource {
		return controller.Resource{Status: 200, Body: []byte(`{"@odata.type":"` + typ + `"}`)}
	}
	expand := func(path, query string, status int) controller.Queried {
		return controller.Queried{Path: path, Query: query, Answer: controller.Resource{Status: status}}
	}
	rules := map[string]profile.Value[profile.Expansion]{
		"Processor": manual(profile.Expansion{Levels: 2}), "Port": manual(profile.Expansion{Levels: 3}),
		"": manual(profile.Expansion{Levels: 1}),
	}
	resources := map[string]controller.Resource{
		"/p": typed("#Processor.v1_0_0.Processor"), "/q": typed("#Port.Port"), "/u": typed("#Unlisted.v1.Unlisted"),
		"/d":    {Status: 200, Defect: true, Body: []byte(`{"@odata.type":"#Processor.v1_0_0.Processor"}`)},
		"/none": {Status: 200, Body: []byte(`{"Id":"1"}`)},
		"/two":  {Status: 200, Body: []byte(`{"@odata.type":"#Port.Port","@odata.type":"#Processor.Processor"}`)},
		"/bare": typed("#"),
		"/num":  {Status: 200, Body: []byte(`{"@odata.type":7}`)},
	}
	for _, c := range []struct {
		name    string
		expands []controller.Queried
		want    map[string]profile.From
	}{
		{"none", nil, map[string]profile.From{"Processor": profile.Manual, "Port": profile.Manual, "": profile.Manual}},
		{"reaching its levels", []controller.Queried{expand("/p", "$expand=.($levels=2)", 200)},
			map[string]profile.From{"Processor": profile.Capture, "Port": profile.Manual, "": profile.Manual}},
		{"past its levels", []controller.Queried{expand("/p", "$expand=.($levels=3)", 200)},
			map[string]profile.From{"Processor": profile.Capture, "Port": profile.Manual, "": profile.Manual}},
		{"short of its levels", []controller.Queried{expand("/p", "$expand=.($levels=1)", 200)},
			map[string]profile.From{"Processor": profile.Manual, "Port": profile.Manual, "": profile.Manual}},
		{"a type, then another", []controller.Queried{expand("/p", "$expand=.($levels=2)", 200),
			expand("/q", "$expand=.($levels=3)", 204)},
			map[string]profile.From{"Processor": profile.Capture, "Port": profile.Capture}},
		{"refused", []controller.Queried{expand("/p", "$expand=.($levels=2)", 501), expand("/q", "$expand=.($levels=3)", 404)},
			map[string]profile.From{"Processor": profile.Manual, "Port": profile.Manual, "": profile.Manual}},
		{"no expand in the query", []controller.Queried{expand("/p", "$select=Id", 200), expand("/q", "only", 200)},
			map[string]profile.From{"Processor": profile.Manual, "Port": profile.Manual, "": profile.Manual}},
		{"a query that cannot be read", []controller.Queried{expand("/p", "$expand=.($levels=2", 200)},
			map[string]profile.From{"Processor": profile.Manual, "Port": profile.Manual, "": profile.Manual}},
		{"a resource that is no capture, or a defect", []controller.Queried{expand("/gone", "$expand=.($levels=2)", 200),
			expand("/d", "$expand=.($levels=2)", 200)},
			map[string]profile.From{"Processor": profile.Manual, "Port": profile.Manual, "": profile.Manual}},
		{"a type the rules do not name, or none, or two, or a number", []controller.Queried{
			expand("/u", "$expand=.($levels=2)", 200), expand("/none", "$expand=.", 200),
			expand("/two", "$expand=.($levels=3)", 200),
			expand("/num", "$expand=.($levels=3)", 200), expand("/bare", "$expand=.($levels=3)", 200)},
			map[string]profile.From{"Processor": profile.Manual, "Port": profile.Manual, "": profile.Manual}},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := reached(rules, expandsOf{resources: resources, expands: c.expands})
			for typ, from := range c.want {
				if got[typ].From != from || got[typ].V != rules[typ].V {
					t.Errorf("%s = %+v, want the same rule from %q", typ, got[typ], from)
				}
			}
			if len(got) != len(rules) {
				t.Errorf("%d rules, want %d", len(got), len(rules))
			}
			if rules["Processor"].From != profile.Manual {
				t.Errorf("the profile's rules were changed in place")
			}
		})
	}
}

// qryEdited is the machine's records as edit leaves its records, imported as its family.
func qryEdited(t *testing.T, edit func([]answerer.Record) []answerer.Record) *importer.Store {
	t.Helper()
	return qryImport(t, redumped(t, qryDump(t), edit))
}

// fanned is the reference capture with the system linking target n times, a pad of pad bytes beside, and target's
// body padded to its own size.
func fanned(t *testing.T, target string, n, pad, size int) *importer.Store {
	t.Helper()
	return qryEdited(t, func(recs []answerer.Record) []answerer.Record {
		if size > 0 {
			i := recordAt(t, recs, target)
			grow := `"TytoGrow":"` + strings.Repeat("g", max(size-len(recs[i].Body)-14, 0)) + `",`
			recs[i].Body = slices.Concat([]byte("{"), []byte(grow), recs[i].Body[1:])
		}
		i := recordAt(t, recs, qrySystem)
		refs := strings.TrimSuffix(strings.Repeat(`{"@odata.id":"`+target+`"},`, n), ",")
		fan := `"TytoPad":"` + strings.Repeat("p", pad) + `","TytoFan":[` + refs + "],"
		recs[i].Body = slices.Concat([]byte("{"), []byte(fan), recs[i].Body[1:])
		return recs
	})
}

// An expand of more references than the node looks up is refused though every body is small, and counted once.
func TestExpandBodiesBound(t *testing.T) {
	t.Parallel()
	deep := qryQueries(t, servedQueries(6), servedQueries(6))
	for _, c := range []struct {
		n       int
		refused bool
	}{{expandBodies / 2, false}, {expandBodies + 100, true}} {
		s := fanned(t, qryCPUs+"/1/ProcessorMetrics", c.n, 0, 0)
		r := replaying(t, s, deep)
		want := wantInlined(t, s, resourceAt(t, s, qrySystem).Body, 1)
		if len(want) > expandBytes {
			t.Fatalf("%d references come to %d bytes, past the bytes bound too", c.n, len(want))
		}
		got := r.fetch(t, "GET", qrySystem+"?"+levelsOne)
		if !c.refused {
			if got.Status != 200 || !bytes.Equal(got.Body, want) || divergences(r) != 0 {
				t.Errorf("%d references: GET = %d, %d divergences; want it served", c.n, got.Status, divergences(r))
			}
			continue
		}
		refusedAs(t, "GET past the bodies bound", got, r.profile.Errors, r.profile.Queries.Expand[""].V.Refusal)
		if d := divergences(r); d != 1 {
			t.Errorf("%d references: %d divergences listed, want 1", c.n, d)
		}
	}
}

// liveHeap is the heap the collector finds live, the most of tries collections.
func liveHeap(tries int) uint64 {
	sample := []metrics.Sample{{Name: "/gc/heap/live:bytes"}}
	most := uint64(0)
	for range tries {
		runtime.GC()
		metrics.Read(sample)
		most = max(most, sample[0].Value.Uint64())
	}
	return most
}

// Expands served at once hold the node's memory together to a few at a time, each until its answer is written. The
// clients read the heads and then stall, so that the heap is measured while the expansions hold it and nothing else
// allocates.
func TestServedExpandsTogether(t *testing.T) {
	const size, clients = 64 << 10, 16
	s := fanned(t, qryCPUs+"/1/ProcessorMetrics", 120, 0, size)
	r := replaying(t, s, qryQueries(t, servedQueries(6), servedQueries(6)))
	want := wantInlined(t, s, resourceAt(t, s, qrySystem).Body, 1)
	if len(want) < expandBytes*7/8 || len(want) > expandBytes {
		t.Fatalf("each expand comes to %d bytes, want near the bound of %d", len(want), expandBytes)
	}
	base := liveHeap(1)
	heads, release := make(chan struct{}, clients), make(chan struct{})
	sums := make([][32]byte, clients)
	var wg sync.WaitGroup
	for i := range clients {
		wg.Go(func() {
			c := wireClient(t, r.n.RedfishAddr().String())
			req := r.request("GET", qrySystem+"?"+levelsOne, nil)
			h := sha256.New()
			if resp, _, err := c.Do(context.Background(), req, func(_ *wire.Response, b io.Reader) error {
				heads <- struct{}{}
				<-release
				_, err := io.Copy(h, b)
				return err
			}); err == nil && resp.Status == 200 {
				copy(sums[i][:], h.Sum(nil))
			}
		})
	}
	for range expandSlots {
		nodetest.Within(t, heads)
	}
	held := liveHeap(10)
	close(release)
	nodetest.Joined(t, &wg)
	for i, sum := range sums {
		if sum != sha256.Sum256(want) {
			t.Errorf("parallel expand %d was not served whole", i)
		}
	}
	if grew := held - min(base, held); grew > 2*expandSlots*expandBytes {
		t.Errorf("%d expands of %d bytes served at once hold %d bytes", clients, len(want), grew)
	}
}
