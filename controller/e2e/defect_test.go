// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/redfish"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine/null"
)

// A captured defect is answered as captured to a GET of it, and every other read of it finds no JSON there.
func TestCapturedDefect(t *testing.T) {
	const chassis = "/redfish/v1/Chassis"
	typed := `{"@odata.type":"#ChassisCollection.ChassisCollection",`
	parents := map[string]controller.Resource{
		"strict":   {Status: 200, Body: []byte(typed + `"Name":"a"}`)},
		"not JSON": {Status: 200, Body: []byte("not json")},
		"a defect": {Status: 200, Body: []byte(typed + `"Name":"a","Name":"b"}`), Defect: true},
	}
	notFound := map[string]controller.Answer{}
	for name, parent := range parents {
		s, _ := sim(held{answers: map[string]controller.Resource{chassis: parent}, head: own}, wrapped)
		notFound[name] = ask(s, "GET", chassis+"/Nope")
		if got := ask(s, "GET", chassis); name == "a defect" && !bytes.Equal(got.Body, parent.Body) {
			t.Errorf("GET the defect = %d %q, want its captured bytes", got.Status, got.Body)
		}
	}
	t.Run("a missing member of a defect is not found as one of a collection that is not JSON", func(t *testing.T) {
		if got, want := notFound["a defect"], notFound["not JSON"]; got.Status != 404 || !bytes.Equal(got.Body, want.Body) {
			t.Errorf("under a defect: %d %q; under a body that is not JSON: %d %q", got.Status, got.Body, want.Status,
				want.Body)
		}
		if strict, other := notFound["strict"], notFound["not JSON"]; bytes.Equal(strict.Body, other.Body) {
			t.Fatalf("the member form %q is the not-found form too: the case proves nothing", strict.Body)
		}
	})
	t.Run("a defect the root names as its session collection is not one", func(t *testing.T) {
		for _, defect := range []bool{false, true} {
			tree, r := namedTree(true)
			if defect {
				c := tree[namedSessions]
				c.Body = bytes.Replace(c.Body, []byte(`{`), []byte(`{"Name":"a","Name":"b",`), 1)
				c.Defect = true
				tree[namedSessions] = c
			}
			rg := riggedWith(t, rulesA, tree, "defect", reads(r))
			got := rg.do("POST", namedSessions, loginBody(admin))
			if took := got.Status == 201 && strings.HasPrefix(valueOf(got, "Location"), namedSessions+"/"); took == defect {
				t.Errorf("defect %v: POST %s = %d %v", defect, namedSessions, got.Status, got.Header)
			}
		}
	})
}

// marked is a reader whose answers at the paths in defects are declared defects, and which holds the captured expands.
type marked struct {
	reader
	defects map[string]bool
	expands []controller.QueryAnswer
}

func (m marked) Resource(path string) (controller.Resource, bool) {
	r, ok := m.reader.Resource(path)
	r.Defect = m.defects[path]
	return r, ok
}

func (m marked) Expands() []controller.QueryAnswer { return m.expands }

// An expand reads no member out of a defect, inlined or as the evidence a checked expand is served on.
func TestCapturedDefectExpanded(t *testing.T) {
	const thing = `"@odata.type":"#Thing.v1_0_0.Thing"`
	member := func(id string) string { return `{"@odata.id":"` + id + `"}` }
	bodies := map[string]string{
		"/c":   `{` + thing + `,"Members":[` + member("/c/1") + `,` + member("/c/2") + `]}`,
		"/c/1": `{"@odata.id":"/c/1","V":1}`,
		"/c/2": `{"@odata.id":"/c/2","Name":"first","Name":"second"}`,
		"/d":   `{` + thing + `,"Name":"x","Name":"y","Members":[` + member("/c/1") + `]}`,
	}
	src := held{answers: map[string]controller.Resource{}, head: own}
	for p, b := range bodies {
		src.answers[p] = controller.Resource{Status: 200, Body: []byte(b), Defect: p == "/c/2" || p == "/d"}
	}
	rebuilt := `{` + thing + `,"Members":[{"@odata.id":"/c/1","V":1}]}`
	expands := []controller.QueryAnswer{{Path: "/d", Query: "$expand=.", Answer: controller.Resource{Status: 200,
		Body: []byte(rebuilt)}}}
	ask := func(t *testing.T, checked bool, expands []controller.QueryAnswer, path string) controller.Answer {
		t.Helper()
		rd := marked{reader{bodies: bodies}, map[string]bool{"/c/2": true, "/d": true}, expands}
		clk := clock.NewDriven(epoch)
		s, err := controller.New(src, wrapped, null.New(clk), clk, controller.WithQueries(controller.Reads{From: rd,
			Bounds: redfish.ExpandLimits{Bodies: 64, Bytes: 1 << 20}, Bounded: func() {},
			Queries: profile.Queries{Expand: map[string]profile.Value[profile.Expansion]{"": {V: profile.Expansion{Levels: 1,
				Checked: checked, Refusal: profile.Refusal{Status: 501}}}}}}))
		if err != nil {
			t.Fatal(err)
		}
		a := s.Do(context.Background(), &controller.Request{Method: "GET", Path: path, RawQuery: "$expand=."})
		a.Body = bytes.Join(append([][]byte{a.Body}, a.Parts...), nil)
		return a
	}
	t.Run("a defect member is left as its reference, and the others are inlined", func(t *testing.T) {
		got := ask(t, false, nil, "/c")
		if got.Status != 200 || !strings.Contains(string(got.Body), `"V":1`) || strings.Contains(string(got.Body), "second") ||
			!strings.Contains(string(got.Body), member("/c/2")) {
			t.Errorf("expand = %d %s, want /c/1 inlined and /c/2 left as its reference", got.Status, got.Body)
		}
	})
	t.Run("a captured expand of a defect is no evidence against a checked expand", func(t *testing.T) {
		good := controller.QueryAnswer{Path: "/e", Query: "$expand=.", Answer: controller.Resource{Status: 200,
			Body: []byte(rebuilt)}}
		bodies["/e"] = `{` + thing + `,"Members":[` + member("/c/1") + `]}`
		src.answers["/e"] = controller.Resource{Status: 200, Body: []byte(bodies["/e"])}
		if got := ask(t, true, []controller.QueryAnswer{good}, "/e"); got.Status != 200 {
			t.Fatalf("expand with the strict evidence alone = %d %s: the case proves nothing", got.Status, got.Body)
		}
		if got := ask(t, true, append([]controller.QueryAnswer{good}, expands...), "/e"); got.Status != 200 ||
			!strings.Contains(string(got.Body), `"V":1`) {
			t.Errorf("expand beside a defect's = %d %s, want it served", got.Status, got.Body)
		}
	})
}
