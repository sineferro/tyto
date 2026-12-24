// SPDX-License-Identifier: BSD-3-Clause

// Package facts holds what the rules, the residual scan and the sanitizer know of a class of identifiers beyond what package
// identity does: how short a value is no identifier, whether an identity map carries the class, and which scan shapes find
// it. A class not in the table has no entry: asking for a fact of one panics, so no answer of "no" can stand for a class
// nobody classified.
package facts

import (
	"slices"

	"github.com/sineferro/tyto/internal/identity"
)

// The names of the shapes the residual scan finds, which are the matchers of a finding. They are on disk in the
// sanitize report, and the scan names its other matchers itself.
const (
	ShapeMAC  = "mac"
	ShapeIPv4 = "ipv4"
	ShapeIPv6 = "ipv6"
	ShapeUUID = "uuid"
	ShapeHex  = "hex"
)

type floor int

// The floors. The zero floor is the strictest.
const (
	floorShort       floor = iota // a placeholder, or under four letters and digits
	FloorPlaceholder              // a placeholder alone: the shape is the class's own
	FloorNone                     // nothing: a secret is never skipped
)

// info is the facts of a class, every one optional.
type info struct {
	floor floor
	// exempt says a value under four letters and digits is not listed as too short to draw.
	exempt bool
	// carried says an identity map holds the class.
	carried bool
	// shapes are the scan matchers whose findings are of the class, named here since the scan imports this package;
	// shadows says a kept original of the class is also what a scan finding of one of them is.
	shapes  []string
	shadows bool
	// named says an original of the class is a name a person chose: found as a case-folded word, never as a shape.
	named bool
	// twinned says the class's originals are collected twice, by a rule and by the shape scan, as originals that
	// differ in Shaped, of which the rule's wins.
	twinned bool
}

var table = map[identity.Class]*info{
	identity.Serial: {carried: true, shapes: []string{ShapeHex}, twinned: true},
	identity.UUID:   {floor: FloorPlaceholder, exempt: true, carried: true, shapes: []string{ShapeUUID}, shadows: true},
	identity.MAC:    {floor: FloorPlaceholder, exempt: true, carried: true, shapes: []string{ShapeMAC}, shadows: true},
	identity.IP:     {floor: FloorPlaceholder, carried: true, shapes: []string{ShapeIPv4, ShapeIPv6}, shadows: true},
	identity.Name:   {carried: true, named: true}, identity.Account: {carried: true, named: true},
	identity.Cert: {exempt: true}, identity.Freetext: {exempt: true}, identity.Timestamp: {exempt: true},
	identity.Session: {carried: true, twinned: true},
	identity.Secret:  {floor: FloorNone, exempt: true},
}

func of(c identity.Class) *info {
	if s, ok := table[c]; ok {
		return s
	}
	panic("identity: a class that is not in the table")
}

// Floor is how little of a value of the class is no identifier.
func Floor(c identity.Class) floor { return of(c).floor }

// ListsShort says a value of the class under four letters and digits is kept where it stands and listed, as too
// short to draw.
func ListsShort(c identity.Class) bool { return !of(c).exempt }

// Carried says an identity map holds the class.
func Carried(c identity.Class) bool { return of(c).carried }

// Named says an original of the class is a name a person chose: found as a case-folded word, never as a shape.
func Named(c identity.Class) bool { return of(c).named }

// Twinned says the class's originals are collected twice, by a rule and by the shape scan, the rule's winning.
func Twinned(c identity.Class) bool { return of(c).twinned }

// Shadows says a kept original of the class is also what a scan finding of the matcher is.
func Shadows(c identity.Class, matcher string) bool {
	s := of(c)
	return s.shadows && slices.Contains(s.shapes, matcher)
}

// OfShape is the class whose originals the scan's matcher finds.
func OfShape(matcher string) (identity.Class, bool) {
	for c, s := range table {
		if slices.Contains(s.shapes, matcher) {
			return c, true
		}
	}
	return "", false
}
