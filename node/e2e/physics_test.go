// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/operator"
)

const heatSensors = "/redfish/v1/Chassis/1/Sensors/"

func sensed(t *testing.T, r *replay, sensor string) (reading float64) {
	t.Helper()
	var got struct{ Reading *float64 }
	testkit.Must(t, json.Unmarshal(r.Fetch(t, "GET", heatSensors+sensor).Body, &got))
	if got.Reading == nil {
		t.Fatalf("%s has no reading", sensor)
	}
	return *got.Reading
}

func signalGiven(t *testing.T, r *replay, signal, value string) {
	t.Helper()
	operated(t, r.n, "input", `{"signal":"`+signal+`","value":"`+value+`"}`)
}

// The status lists what is invented of the physics, and how long they were past what their equations are meant for.
func TestPhysicsValidity(t *testing.T) {
	r := modelServed(t, levelRig(t, "gpu-node"))
	rows := map[string]string{}
	for _, s := range r.n.Validity().Source {
		if s.From == "provisional" {
			rows[s.Name] = fmt.Sprint(s.Value)
		}
	}
	for name, has := range map[string]string{"physics of the air": "upper", "physics of the parts": "gpu8",
		"physics of the fans and pumps": "fan10", "physics of the supplies": "psu6"} {
		if !strings.Contains(rows[name], has) {
			t.Errorf("%s is %q, want %s in it", name, rows[name], has)
		}
	}
	beyond := func() int {
		all := r.n.Validity().Divergences
		if i := slices.IndexFunc(all, func(d operator.Divergence) bool { return d.Kind == operator.OutOfRange }); i >= 0 {
			return all[i].Count
		}
		return 0
	}
	if n := beyond(); n != 0 {
		t.Errorf("%d seconds are out of range at the start", n)
	}
	signalGiven(t, r, "chassis.inlet", "900")
	r.clk.Advance(20 * time.Second)
	if n := beyond(); n < 15 || n > 20 {
		t.Errorf("%d of 20 seconds at 900 C are out of range", n)
	}
}
