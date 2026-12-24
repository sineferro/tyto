// SPDX-License-Identifier: BSD-3-Clause

package recorded

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/testing/fixtures"
	"github.com/sineferro/roost/testing/machines"
)

// The machine with two relayed controllers, near and far.
const (
	nearID = "near"
	farID  = "far"
)

// notReadyFor is the not-ready body the family gives the relayed controller id.
func notReadyFor(t *testing.T, m *machines.M, id string) []byte {
	t.Helper()
	p, _ := m.Families(t).Select(profile.Key{Family: m.Machine.Family})
	body := p.Relays[id].NotReady.V
	if body == "" {
		t.Fatalf("the family gives %s no not-ready answer", id)
	}
	return []byte(body)
}

// A captured 503 bearing the MessageId of any relay's not-ready body is that relay's answer, which an expand inlines as it
// is; one bearing another MessageId is no relay's. An empty 503 is a relay's not-ready answer only under the tree of a
// relay told by status, answered as that relay's body.
func TestReaderPair(t *testing.T) {
	m := machines.Named(t, "pair")
	near, far := notReadyFor(t, m, nearID), notReadyFor(t, m, farID)
	third := bytes.Replace(near, []byte("NearNotReady"), []byte("ThirdNotReady"), 1)
	if bytes.Equal(third, near) {
		t.Fatal("the near body bears no MessageId to vary")
	}
	const nearTree, farTree = "/redfish/v1/Systems/Near_0", "/redfish/v1/Systems/Far_0"
	planted := map[string][]byte{nearTree + "/TytoNear": near, farTree + "/TytoFar": far, nearTree + "/TytoThird": third,
		nearTree + "/TytoEmpty": nil, farTree + "/TytoEmpty": nil}
	s := importedAs(t, redumped(t, m.Capture(t, fixtures.CrawlDir, m.Tree(t)), func(recs []answerer.Record) []answerer.Record {
		for p, body := range planted {
			from := nearTree
			if strings.HasPrefix(p, farTree) {
				from = farTree
			}
			head := slices.Clone(recs[recordAt(t, recs, from)].Headers)
			recs = append(recs, answerer.Record{Path: p, Status: 503, Headers: head, Body: body})
		}
		return recs
	}), m.Machine.Family, m.Families(t))
	tr := New(extra{Store: s})
	forms := map[answerer.ID]NotReady{nearID: {near, profile.ByMessageID}, farID: {far, profile.ByMessageID}}
	for _, c := range []struct {
		name, path string
		reader     answerer.ID
		want       bool
	}{
		{"near's, read by the BMC", nearTree + "/TytoNear", answerer.BMC, true},
		{"far's, read by the BMC", farTree + "/TytoFar", answerer.BMC, true},
		{"near's, read by near", nearTree + "/TytoNear", nearID, true},
		{"far's, read by far", farTree + "/TytoFar", farID, true},
		{"a third's, read by the BMC", nearTree + "/TytoThird", answerer.BMC, false},
		{"a third's, read by near", nearTree + "/TytoThird", nearID, false},
		{"near's, read by far", nearTree + "/TytoNear", farID, false},
		{"an empty one under near, both told by MessageId", nearTree + "/TytoEmpty", answerer.BMC, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			if _, ok := tr.Reader(c.reader, forms).NotReady(c.path); ok != c.want {
				t.Errorf("NotReady(%s) read by %q = %v, want %v", c.path, c.reader, ok, c.want)
			}
		})
	}
	t.Run("near told by status and far by MessageId", func(t *testing.T) {
		mixed := map[answerer.ID]NotReady{nearID: {near, profile.ByStatus}, farID: {far, profile.ByMessageID}}
		bmc := tr.Reader(answerer.BMC, mixed)
		if got, ok := bmc.NotReady(nearTree + "/TytoEmpty"); !ok || !bytes.Equal(got, near) {
			t.Errorf("an empty 503 under near = %v %.80s, want near's body", ok, got)
		}
		if _, ok := bmc.NotReady(farTree + "/TytoEmpty"); ok {
			t.Error("an empty 503 under far is read as a not-ready answer, want far's told only by its MessageId")
		}
		if _, ok := bmc.NotReady(farTree + "/TytoFar"); !ok {
			t.Error("far's MessageId is not read beside near's status")
		}
	})
}
