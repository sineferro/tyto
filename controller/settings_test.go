// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"encoding/json"
	"testing"
)

func TestLands(t *testing.T) {
	const body = `{"A":["p"],"B":{"C":{"D":1}}}`
	for pointer, want := range map[string]bool{"/A/0": true, "/A/1": false, "/B/C/D": true, "/B/C/New": true,
		"/B/New/D": false, "/B/C/D/E": false} {
		if got := lands([]byte(body), pointer); got != want {
			t.Errorf("lands(%q) = %v, want %v", pointer, got, want)
		}
	}
}

// Members added to an object and to one inside it are both served.
func TestSplicedNestedMembers(t *testing.T) {
	got, changed := spliced([]byte(`{"A":{"B":{}}}`), []StoredValue{
		{Place: Place{Pointer: "/A/New"}, Value: json.RawMessage("1")},
		{Place: Place{Pointer: "/A/B/New"}, Value: json.RawMessage("2")},
	}, nil)
	if want := `{"A":{"B":{"New":2},"New":1}}`; !changed || string(got) != want {
		t.Errorf("spliced = %s %v, want %s", got, changed, want)
	}
}
