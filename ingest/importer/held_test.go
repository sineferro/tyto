// SPDX-License-Identifier: BSD-3-Clause

package importer

import (
	"errors"
	"slices"
	"testing"

	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/platform/answerer"
)

// A record gives its headers up to the resource made of it, so they are held once.
func TestHeadersHeldOnce(t *testing.T) {
	recs := []answerer.Record{
		{Path: "/redfish/v1", Status: 200, Body: []byte("{}"), Headers: []answerer.Header{
			{Name: "Content-Type", Value: "application/json; charset=UTF-8"}, {Name: "Content-Length", Value: "2"}}},
		{Path: "/redfish/v1/Systems", Status: 200, Body: []byte("{}"), Headers: []answerer.Header{
			{Name: "Allow", Value: "GET"}, {Name: "Content-Length", Value: "2"}}}}
	var given [][]answerer.Header
	b := builder{family: "marked", lim: DefaultLimits()}
	for i := range recs {
		given = append(given, slices.Clone(recs[i].Headers))
		b.answers = append(b.answers, answer{rec: &recs[i]})
	}
	s, _, err := b.build()
	if err != nil {
		t.Fatal(err)
	}
	for i, r := range recs {
		kept, ok := s.Resource(r.Path)
		if !ok || !slices.Equal(kept.Headers, given[i]) {
			t.Errorf("%s: headers %q (found %v), want %q", r.Path, kept.Headers, ok, given[i])
		}
		if r.Headers != nil {
			t.Errorf("%s: the record still holds its %d headers beside the resource's", r.Path, len(r.Headers))
		}
	}
}

// An answer is charged its path, its body and each header's name and value, with a fixed cost for it and for each
// header, whether it is a record or a directory's line, whose body is charged by the length it records.
func TestHeldCharge(t *testing.T) {
	rec := answer{rec: &answerer.Record{Path: "/redfish/v1", Body: []byte("{}"),
		Headers: []answerer.Header{{Name: "A", Value: "bc"}}}}
	line := answer{req: &capdir.Request{URL: "/redfish/v1/Systems", Body: &capdir.Body{Len: 9},
		RespHeaders: [][2]string{{"De", "f"}, {"G", ""}}}}
	want := int64(answerCost+len("/redfish/v1")+2+headerCost+3) +
		int64(answerCost+len("/redfish/v1/Systems")+9+2*headerCost+4)
	both := []answer{rec, line}
	if err := heldWithin(Limits{Held: want}, both); err != nil {
		t.Errorf("answers holding exactly the bound: %v", err)
	}
	if err := heldWithin(Limits{Held: want - 1}, both); !errors.Is(err, ErrLimit) {
		t.Errorf("answers holding one byte past the bound: %v, want ErrLimit", err)
	}
}
