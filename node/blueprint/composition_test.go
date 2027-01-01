// SPDX-License-Identifier: BSD-3-Clause

package blueprint

import (
	"slices"
	"testing"

	"github.com/sineferro/roost/platform/physics"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/node/nodetest"
)

// expandsOf is a capture's reads that hold only the expands asked of resources.
type expandsOf struct {
	resources map[string]controller.Resource
	expands   []controller.QueryAnswer
}

func (e expandsOf) Resource(path string) (controller.Resource, bool) {
	r, ok := e.resources[path]
	return r, ok
}

func (expandsOf) NotReady(string) ([]byte, bool) { return nil, false }

func (e expandsOf) Expands() []controller.QueryAnswer { return e.expands }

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
	expand := func(path, query string, status int) controller.QueryAnswer {
		return controller.QueryAnswer{Path: path, Query: query, Answer: controller.Resource{Status: status}}
	}
	rules := map[string]profile.Value[profile.Expansion]{
		"Processor": nodetest.Manual(profile.Expansion{Levels: 2}), "Port": nodetest.Manual(profile.Expansion{Levels: 3}),
		"": nodetest.Manual(profile.Expansion{Levels: 1}),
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
		expands []controller.QueryAnswer
		want    map[string]profile.From
	}{
		{"none", nil, map[string]profile.From{"Processor": profile.Manual, "Port": profile.Manual, "": profile.Manual}},
		{"reaching its levels", []controller.QueryAnswer{expand("/p", "$expand=.($levels=2)", 200)},
			map[string]profile.From{"Processor": profile.Capture, "Port": profile.Manual, "": profile.Manual}},
		{"past its levels", []controller.QueryAnswer{expand("/p", "$expand=.($levels=3)", 200)},
			map[string]profile.From{"Processor": profile.Capture, "Port": profile.Manual, "": profile.Manual}},
		{"short of its levels", []controller.QueryAnswer{expand("/p", "$expand=.($levels=1)", 200)},
			map[string]profile.From{"Processor": profile.Manual, "Port": profile.Manual, "": profile.Manual}},
		{"a type, then another", []controller.QueryAnswer{expand("/p", "$expand=.($levels=2)", 200),
			expand("/q", "$expand=.($levels=3)", 204)},
			map[string]profile.From{"Processor": profile.Capture, "Port": profile.Capture}},
		{"refused", []controller.QueryAnswer{expand("/p", "$expand=.($levels=2)", 501),
			expand("/q", "$expand=.($levels=3)", 404)},
			map[string]profile.From{"Processor": profile.Manual, "Port": profile.Manual, "": profile.Manual}},
		{"no expand in the query", []controller.QueryAnswer{expand("/p", "$select=Id", 200), expand("/q", "only", 200)},
			map[string]profile.From{"Processor": profile.Manual, "Port": profile.Manual, "": profile.Manual}},
		{"a query that cannot be read", []controller.QueryAnswer{expand("/p", "$expand=.($levels=2", 200)},
			map[string]profile.From{"Processor": profile.Manual, "Port": profile.Manual, "": profile.Manual}},
		{"a resource that is no capture, or a defect", []controller.QueryAnswer{expand("/gone", "$expand=.($levels=2)", 200),
			expand("/d", "$expand=.($levels=2)", 200)},
			map[string]profile.From{"Processor": profile.Manual, "Port": profile.Manual, "": profile.Manual}},
		{"a type the rules do not name, or none, or two, or a number", []controller.QueryAnswer{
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

// The depth a captured expand reaches is the capture's, unless the expanded resource is a defect, whose type is unread.
func TestCapturedDefectReached(t *testing.T) {
	t.Parallel()
	rules := map[string]profile.Value[profile.Expansion]{"Thing": {V: profile.Expansion{Levels: 1}, From: profile.Manual}}
	for defect, want := range map[bool]profile.From{false: profile.Capture, true: profile.Manual} {
		thing := expandsOf{map[string]controller.Resource{"/d": {Status: 200, Defect: defect,
			Body: []byte(`{"@odata.type":"#Thing.v1_0_0.Thing","Name":"a","Name":"b"}`)}},
			[]controller.QueryAnswer{{Path: "/d", Query: "$expand=.", Answer: controller.Resource{Status: 200}}}}
		if got := reached(rules, thing); got["Thing"].From != want {
			t.Errorf("defect %v: the depth is from %v, want %v", defect, got["Thing"].From, want)
		}
	}
}

// What a hardware file leaves out of numbers that were published is named beside its part, and all of a part that was invented is
// by the part alone.
func TestInventedPhysics(t *testing.T) {
	published := physics.Source{From: "published"}
	some := physics.Source{From: "published", Filled: []string{"toAir", "within"}}
	d := &physics.Device{Air: physics.Air{Source: published}, Parts: []physics.Part{{Name: "gpu1", Source: some},
		{Name: "gpu2", Source: published}, {Name: "gpu3", Source: physics.Source{From: "invented"}}}}
	want := []profile.Sourced{{Name: "physics of the parts", Value: "gpu1 (toAir within), gpu3", From: profile.Provisional}}
	if got := inventedPhysics(d); !slices.Equal(got, want) {
		t.Errorf("the status names %+v, want %+v", got, want)
	}
	// Of a block that the machine passes over, nothing is made up.
	d.Silent = true
	if got := inventedPhysics(d); got != nil {
		t.Errorf("of a silent block the status names %+v", got)
	}
}
