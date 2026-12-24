// SPDX-License-Identifier: BSD-3-Clause

package recorded

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/characterize/importer"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/testing/fixtures"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/pins"
	"github.com/sineferro/tyto/node/nodetest"
)

const namedSessions = "/redfish/v1/Sessions"

// namedSessionsStore is m's capture with its root naming namedSessions as its session collection, typed as one where
// typed is set.
func namedSessionsStore(t *testing.T, m *machines.M, typed bool) *importer.Store {
	t.Helper()
	dump := redumped(t, m.Capture(t, fixtures.CrawlDir, m.Tree(t)), func(recs []answerer.Record) []answerer.Record {
		i := recordAt(t, recs, "/redfish/v1")
		was := []byte(`"` + nodetest.SessionsAt + `"`)
		if bytes.Count(recs[i].Body, was) != 1 {
			t.Fatalf("the root names %s %d times, want once", nodetest.SessionsAt, bytes.Count(recs[i].Body, was))
		}
		recs[i].Body = bytes.Replace(recs[i].Body, was, []byte(`"`+namedSessions+`"`), 1)
		typ := ""
		if typed {
			typ = `"@odata.type":"#SessionCollection.SessionCollection",`
		}
		c := recs[recordAt(t, recs, nodetest.SessionsAt)]
		c.Path = namedSessions
		c.Body = []byte(`{` + typ + `"@odata.id":"` + namedSessions + `","Members":[],"Members@odata.count":0}`)
		return append(recs, c)
	})
	return importedAs(t, dump, m.Machine.Family, m.Families(t))
}

// A resource is pinnable where the capture holds it and a controller answers it, but not the collection the root names for
// sessions where that collection is typed as one, which the live sessions own; a collection no type makes a session
// collection is pinnable.
func TestPinnable(t *testing.T) {
	machines.Each(t, nil, func(t *testing.T, m *machines.M) {
		for typed, want := range map[bool]bool{true: false, false: true} {
			tr := New(namedSessionsStore(t, m, typed))
			kept, owner, body, ok := tr.Pinnable(namedSessions)
			if ok != want || ok && (kept != namedSessions || owner != string(answerer.BMC) || len(body) == 0) {
				t.Errorf("typed %v: the collection the root names = %q, %q, %d bytes, %v; want pinnable %v", typed, kept, owner,
					len(body), ok, want)
			}
		}
		tr := New(storeOf(t, m, fixtures.CaptureDir))
		if kept, owner, body, ok := tr.Pinnable("/redfish/v1"); !ok || strings.TrimSuffix(kept, "/") != "/redfish/v1" ||
			owner != string(answerer.BMC) || len(body) == 0 {
			t.Errorf("the root = %q, %q, %d bytes, %v; want it pinnable by the BMC", kept, owner, len(body), ok)
		}
		if _, _, _, ok := tr.Pinnable("/redfish/v1/TytoAbsent"); ok {
			t.Error("a path the capture holds nothing at is pinnable")
		}
	})
}

// A write of a property nested in objects, alone or beside another, is pinned; one that reaches through an array or a
// value that is no object is not.
func TestPinWrite(t *testing.T) {
	const at, nested = "/redfish/v1/TytoNested", `{"Boot":{"X":1},"Oem":{"V":{"Y":2,"L":[{"Z":3}]}}}`
	machines.Each(t, nil, func(t *testing.T, m *machines.M) {
		dump := redumped(t, m.Capture(t, fixtures.CrawlDir, m.Tree(t)), func(recs []answerer.Record) []answerer.Record {
			c := recs[recordAt(t, recs, nodetest.SessionsAt)]
			c.Path, c.Body = at, []byte(nested)
			return append(recs, c)
		})
		tr := New(importedAs(t, dump, m.Machine.Family, m.Families(t)))
		set := func(pointers ...string) (out []controller.Property) {
			for _, p := range pointers {
				out = append(out, controller.Property{Pointer: p, Value: json.RawMessage("7")})
			}
			return out
		}
		for _, c := range []struct {
			what string
			set  []controller.Property
			want string
		}{
			{"a deep property", set("/Oem/V/Y"), strings.Replace(nested, `"Y":2`, `"Y":7`, 1)},
			{"a deep property and a shallow one", set("/Boot/X", "/Oem/V/Y"),
				strings.NewReplacer(`"X":1`, `"X":7`, `"Y":2`, `"Y":7`).Replace(nested)},
			{"a property through an array", set("/Boot/X", "/Oem/V/L/0/Z"), nested},
			{"a property under a number", set("/Boot/X/W"), nested},
		} {
			x := tr.Pins(pins.NewPins(func() time.Time { return machines.Crawled }))
			ok := x.Write(at, c.set)
			got, _ := x.Over(at, []byte(nested))
			if ok != (c.want != nested) || string(got) != c.want {
				t.Errorf("%s: pinned %v, served %s; want %s", c.what, ok, got, c.want)
			}
		}
	})
}
