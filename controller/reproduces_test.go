// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"encoding/json/jsontext"
	"testing"
)

// reproductions are a body built and a body captured, and whether the capture is the build.
var reproductions = []struct {
	built, later string
	same         bool
}{
	{`{"a":1}`, `{"a":1}`, true},
	{`{"RXBytes":10,"TXBytes":20}`, `{"RXBytes":10,"TXBytes":20}`, true},
	{`{"RXBytes":10,"TXBytes":20}`, `{"RXBytes":11,"TXBytes":200}`, true},
	{`{"M":[{"RXBytes":9},{"RXBytes":0}]}`, `{"M":[{"RXBytes":10},{"RXBytes":7}]}`, true},
	{`{"RXBytes":10}`, `{"RXBytes":9}`, false},
	{`{"RXBytes":10}`, `{"RXBytes":010}`, false},
	{`{"RXBytes":10}`, `{"RXBytes":10.5}`, false},
	{`{"RXBytes":10.0}`, `{"RXBytes":11.0}`, false},
	{`{"Reading":10}`, `{"Reading":11}`, false},
	{`{"RXBytes":10}`, `{"RXBytes":10 }`, false},
	{`{"RXBytes":10}`, `{"RXBytes":10}x`, false},
	{`{"RXBytes":10,"a":1}`, `{"RXBytes":11,"a":2}`, false},
	{`{"a":"RXBytes"}`, `{"a":"RXBytes"}`, true},
}

func TestReproduces(t *testing.T) {
	for _, c := range reproductions {
		if got := reproduces([]byte(c.built), []byte(c.later)); got != c.same {
			t.Errorf("Reproduces(%s, %s) = %v, want %v", c.built, c.later, got, c.same)
		}
	}
}

func FuzzReproduces(f *testing.F) {
	for _, c := range reproductions {
		f.Add([]byte(c.built), []byte(c.later))
	}
	f.Fuzz(func(t *testing.T, built, later []byte) {
		if jsontext.Value(built).IsValid() && !reproduces(built, built) {
			t.Fatalf("%.80q does not reproduce itself", built)
		}
		if reproduces(built, later) && len(later) < len(built) {
			t.Fatalf("%.80q reproduced by the shorter %.80q", built, later)
		}
	})
}
