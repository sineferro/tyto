// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"testing"

	"github.com/sineferro/tyto/capture"
	"github.com/sineferro/tyto/internal/format/capdir"
)

// TestPass2ComparesLikeForLike pins that the second pass compares a body holding a secret with its first answer as
// both stand once scrubbed, whatever the token: an unchanged body holds no change, and a changed one its change.
func TestPass2ComparesLikeForLike(t *testing.T) {
	const sensor = "/redfish/v1/Chassis/1/Sensors/Temp"
	holding := func(text string) string {
		return `{"@odata.id":"` + sensor + `","@odata.type":"` + sensorKind + `","Description":"` + text + `"}`
	}
	sensed := func(t *testing.T, token, second string) []capdir.Change {
		t.Helper()
		rules := append(issuing("7", token), at(coll+"/7", odata(coll+"/7")), secondly(sensor, holding(second)),
			at(sensor, holding(password)))
		b := scriptedRoot(t, rootLinking(sensor), rules...)
		r := passing(t, b, capture.Pass2Default)
		clean(t, driven(t, r, b))
		e := entryFor(t, readOut(t, r.Out), sensor)
		if !e.Compared {
			t.Fatalf("volatile.json %+v, want %s compared", e, sensor)
		}
		return e.Changes
	}
	for _, token := range []string{"tokenB7f2c9LqWx4z"} {
		t.Run(token, inBubble(func(t *testing.T) {
			if got := sensed(t, token, password); len(got) != 0 {
				t.Errorf("the unchanged body holds changes %v", got)
			}
		}))
		t.Run(token+", changed", inBubble(func(t *testing.T) {
			if got := sensed(t, token, "fake-pasS"); len(got) != 1 || got[0].Pointer != "/Description" {
				t.Errorf("the changed body holds changes %v, want /Description", got)
			}
		}))
	}
}
