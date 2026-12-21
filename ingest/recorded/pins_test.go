// SPDX-License-Identifier: BSD-3-Clause

package recorded

import (
	"bytes"
	"strings"
	"testing"

	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/platform/answerer"
	"github.com/sineferro/tyto/testing/fixtures"
	"github.com/sineferro/tyto/testing/machines"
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
