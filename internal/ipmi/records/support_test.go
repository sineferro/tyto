// SPDX-License-Identifier: BSD-3-Clause

package records

import (
	"encoding/hex"
	"errors"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/ipmi"
)

// fromHex is the bytes that s spells in hexadecimal, white space aside.
func fromHex(s string) []byte {
	b, err := hex.DecodeString(strings.Join(strings.Fields(s), ""))
	if err != nil {
		panic(err)
	}
	return b
}

// wantMisfit checks that err refuses the value of a field by the field's name.
func wantMisfit(t testing.TB, err error, field string) {
	t.Helper()
	wantRefusal(t, err, ipmi.ErrValue)
	if want := ipmi.ErrValue.Error() + ": " + field; err != nil && err.Error() != want {
		t.Errorf("error %q, want %q", err, want)
	}
}

// wantRefusal checks that err is the refusal want and no other, in words that hold no number and no quotation.
func wantRefusal(t testing.TB, err, want error) {
	t.Helper()
	if err == nil {
		t.Errorf("not refused, want %v", want)
		return
	}
	for _, r := range []error{ipmi.ErrMalformed, ipmi.ErrUnserved, ipmi.ErrValue, ErrConversion} {
		if errors.Is(err, r) != (r == want) {
			t.Errorf("error %v, want %v alone", err, want)
			return
		}
	}
	odd := func(r rune) bool { return r < ' ' || r > '~' || strings.ContainsRune("0123456789\"`[", r) }
	if strings.ContainsFunc(err.Error(), odd) {
		t.Errorf("error %q is not in fixed words", err)
	}
}
