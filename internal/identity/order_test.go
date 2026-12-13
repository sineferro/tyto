// SPDX-License-Identifier: BSD-3-Clause

package identity

import (
	"slices"
	"testing"
)

// The order of the table settles nothing a draw reads: the same values under the same key draw the same, whatever
// order the classes are listed in.
func TestTableOrderChangesNoDraw(t *testing.T) {
	values := []Original{
		{Class: Serial, Value: "S-PLANTED-0001"}, {Class: UUID, Value: "5f1a6c3e-9b2d-4e7f-8a01-c2d3e4f5a6b7"},
		{Class: MAC, Value: "02:00:00:A1:B2:C3"}, {Class: IP, Value: "203.0.113.17"}, {Class: IP, Value: "fe80::1"},
		{Class: Name, Value: "host.example"}, {Class: Account, Value: "planted-operator"},
		{Class: Timestamp, Value: "2026-03-14T15:09:26Z"}, {Class: Session, Value: "PLANTEDSESSION01"},
		{Class: Secret, Value: "planted-community"}, {Class: Freetext, Value: "words"},
	}
	key := []byte("0123456789abcdef0123456789abcdef")
	draw := func() []string {
		out, err := Pseudonyms(key, values, Options{})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	want, order := draw(), Classes()
	was, wasIndex := table, byClass
	defer func() { table, byClass = was, wasIndex }()
	table = slices.Clone(was)
	slices.Reverse(table)
	byClass = make(map[Class]*info, len(table))
	for i := range table {
		byClass[table[i].class] = &table[i]
	}
	if slices.Equal(Classes(), order) {
		t.Fatal("the table was not reordered")
	}
	if got := draw(); !slices.Equal(got, want) {
		t.Errorf("a reordered table drew %q, want %q", got, want)
	}
	for _, m := range []string{ShapeMAC, ShapeIPv4, ShapeIPv6, ShapeUUID, ShapeHex} {
		c, ok := OfShape(m)
		if !ok || !slices.Contains(byClass[c].shapes, m) {
			t.Errorf("OfShape(%s) = %q, %v after reordering", m, c, ok)
		}
	}
}
