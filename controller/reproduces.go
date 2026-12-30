// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"bytes"
	"encoding/json/jsontext"
	"io"
)

// reproduces says whether later is built, byte for byte, but for the integer values of RXBytes and TXBytes, which
// are counters and may have advanced: each must be digits alone in both and no lower in later.
func reproduces(built, later []byte) bool {
	dec := jsontext.NewDecoder(bytes.NewReader(built), jsontext.AllowDuplicateNames(true))
	at := 0 // built[:at] is matched, later[:seen] with it
	seen := 0
	for {
		tok, err := dec.ReadToken()
		if err != nil {
			return err == io.EOF && bytes.Equal(built[at:], later[seen:])
		}
		if tok.Kind() != '0' {
			continue
		}
		end := int(dec.InputOffset())
		start := end - len(tok.String())
		if last := dec.StackPointer().LastToken(); last != "RXBytes" && last != "TXBytes" || !digits(built[start:end]) {
			continue
		}
		if !bytes.HasPrefix(later[seen:], built[at:start]) {
			return false
		}
		from := seen + start - at
		to := from
		for to < len(later) && later[to] >= '0' && later[to] <= '9' {
			to++
		}
		if !digits(later[from:to]) || !noLower(built[start:end], later[from:to]) {
			return false
		}
		at, seen = end, to
	}
}

// digits says whether b is an integer written in digits alone, with no leading zero.
func digits(b []byte) bool {
	return len(b) > 0 && (b[0] != '0' || len(b) == 1) && !bytes.ContainsFunc(b, func(r rune) bool { return r < '0' || r > '9' })
}

// noLower says whether the digits to are no lower a number than the digits from.
func noLower(from, to []byte) bool {
	return len(to) > len(from) || len(to) == len(from) && bytes.Compare(to, from) >= 0
}
