// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/machinetest"
)

// copied is what a stale surface that s is alone on reads of snap.
func copied(s *Sim, snap machine.Instant) View {
	return View{Machine: snap, Copy: &Copy{Memories: map[string]*Memory{s.id: s.Memory()}}}
}

// collections is a capture of one empty collection, tagged, at every path.
type collections struct{}

var collection = Resource{Status: 200, Body: []byte(`{"Members":[],"Members@odata.count":0}`),
	Header: []wire.Header{{Name: "ETag", Value: `"captured"`}}}

func (collections) Captured(string) (Resource, bool)        { return collection, true }
func (collections) Query(_, _ string) (Resource, bool)      { return Resource{}, false }
func (collections) Example(_ profile.Form) (Resource, bool) { return Resource{}, false }
func (collections) Head() []wire.Header                     { return nil }

// Each body the controller changes goes on under the tag it had for a reader of the memory, through a reset that has the
// controller draw its seeded tags anew.
func TestMemoryKeepsItsTags(t *testing.T) {
	clk := clock.NewDriven(time.Unix(0, 0))
	m := machinetest.New(clk, map[statekey.Key]machine.Value{"count": {Text: "3", Validity: machine.Valid}})
	s, err := New(collections{}, profile.Errors{}, m, clk, WithTagSeed([]byte("seed")), WithBinding(Binding{
		At: func(path string) []BoundProperty {
			if path == "/queried" {
				return []BoundProperty{{Pointer: "/Members@odata.count", Key: "count"}}
			}
			return nil
		},
		ETag: func(string) profile.ETag { return profile.ETag{Digits: 12, Seeded: true} }}))
	if err != nil {
		t.Fatal(err)
	}
	s.book = &logbook{m: m, clk: clk, logs: []*grown{{EventLog: EventLog{Entries: "/log"}, shell: collection.Body,
		added: []AppendedEntry{{ID: 1}}, next: 2}}, sent: &sender{svc: &Events{Subscriptions: "/subscriptions"},
		shell: collection.Body, subs: []*subscription{{id: 1}}}}
	tagAt := func(path string, view View) string {
		if path == "/queried" {
			tag, _ := header(s.rendered(path, collection, view).Header, "ETag")
			return tag
		}
		a := s.Answer(context.Background(), &Request{Method: http.MethodGet, Path: path}, view)
		tag, _ := header(a.Header, "ETag")
		return tag
	}
	s.lives.Add(1) // tags drawn anew already, so not under the key they began with
	held := copied(s, m.View())
	paths := []string{"/log", "/subscriptions", "/queried"}
	was := map[string]string{}
	for _, p := range paths {
		was[p] = tagAt(p, Live(m.View()))
	}
	s.lives.Add(1)
	for _, p := range paths {
		if got := tagAt(p, held); got != was[p] {
			t.Errorf("after a reset the memory's %s is tagged %s, want the %s it had", p, got, was[p])
		}
		if got := tagAt(p, Live(m.View())); got == was[p] || got == "" {
			t.Errorf("after a reset %s is tagged %q, want it drawn anew", p, got)
		}
	}
}

// What the machine did before a memory is taken is in it, though the logs have yet to take it.
func TestMemoryTakesTheEventsBefore(t *testing.T) {
	model := platform.LogModel{Capacity: 8, Full: "wrap", Entries: map[string]platform.LogEntry{
		"out": {On: []platform.LogTrigger{{Key: "f:p.absent"}}}}}
	clk := clock.NewDriven(time.Unix(0, 0))
	h := &history{whole: true, batches: []machine.Batch{{At: clk.Now(), Events: []machine.Event{
		{Seq: 1, Change: machine.Change{Key: "f:p.absent"}}}}}}
	s := &Sim{clk: clk, book: &logbook{m: h, clk: clk,
		logs: []*grown{{EventLog: EventLog{Name: "sel", Entries: "/e", Model: model}, next: 1}}}}
	if _, held, _ := resourceOf(s.Memory().logs, "/e/1"); !held {
		t.Error("the memory lacks the entry of an event before it")
	}
}

func TestMemoryKeepsEachSettingToItsResource(t *testing.T) {
	m := machinetest.New(clock.NewDriven(time.Unix(0, 0)), nil)
	s := &Sim{clk: clock.NewDriven(time.Unix(0, 0)), m: m, store: []StoredValue{{Place{"/a", "/Set"}, json.RawMessage("1")},
		{Place{"/b", "/Set"}, json.RawMessage("2")}}}
	held := copied(s, m.View())
	for path, want := range map[string]string{"/a": `{"Set":1}`, "/b": `{"Set":2}`, "/c": "{}"} {
		if got, _, _, _ := s.asServed(path, Resource{Status: 200, Body: []byte("{}")}, held); string(got.Body) != want {
			t.Errorf("the memory's %s reads %s, want %s", path, got.Body, want)
		}
	}
}

// A report entry shows the sample that a stale surface took of it, though it was refreshed since, and one that the surface took
// none of its quantity as the view has it. An answer on what goes on is dated by the clock, and its machine stands still.
func TestCopyShowsItsSamples(t *testing.T) {
	clk := clock.NewDriven(time.Unix(0, 0))
	valid := func(text string) machine.Value { return machine.Value{Text: text, Validity: machine.Valid} }
	m := machinetest.New(clk, map[statekey.Key]machine.Value{"q": valid("3")})
	s := &Sim{clk: clk, m: m, binding: &Binding{
		At: func(string) []BoundProperty {
			return []BoundProperty{{Pointer: "/In/Value", Key: "q", Entry: "taken"},
				{Pointer: "/Out/Value", Key: "q", Entry: "past"}}
		},
		Report: func(string) (machine.Value, time.Time, bool) { return valid("9"), clk.Now(), true }}}
	stale := View{Machine: Ongoing(m.View(), clk), Copy: &Copy{Samples: map[string]Sample{"taken": {Value: valid("5")}}}}
	const body = `{"In":{"Value":1},"Out":{"Value":1}}`
	for want, view := range map[string]View{`{"In":{"Value":5},"Out":{"Value":3}}`: stale,
		`{"In":{"Value":9},"Out":{"Value":9}}`: Live(m.View())} {
		if got := s.withReadings("/a", []byte(body), view, nil); string(got) != want {
			t.Errorf("the entries read %s, want %s", got, want)
		}
	}
	clk.Advance(time.Hour)
	if got := s.Time(stale); !got.Equal(clk.Now()) {
		t.Errorf("a stale answer is made at %v, want the clock's %v", got, clk.Now())
	}
}
