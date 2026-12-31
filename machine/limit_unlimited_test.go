// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"bytes"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/sineferro/libhootl/testing/update"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
)

// TestUnlimited holds a machine whose hardware has neither limits nor alarms to the batches and the snapshot that such a
// machine had before there were any.
func TestUnlimited(t *testing.T) {
	m, clk := driven(t, rigOpts{hw: variedHardware(), state: sigOn(), seed: 7,
		delays: map[string]machine.Delays{"host": {On: 2 * time.Second, Off: time.Second}}})
	for _, act := range []machine.Act{
		machine.SetSignal{Quantity: "gpu1.temp", Text: "95.5"},
		machine.Condition{Component: "gpu1", Health: statekey.HealthCritical},
		machine.Offset{Quantity: "psu1.out", By: "-3.5"},
		machine.SetSignal{Quantity: "gpu1.temp"},
		machine.Fault{Target: "gpu1", Name: statekey.FaultAbsent},
		machine.Freeze{Quantity: "fan1.rpm"},
		machine.Fault{Target: "gpu1", Name: statekey.FaultAbsent, Clear: true},
		machine.Condition{Component: "gpu1", Health: statekey.HealthOK},
		machine.Power{Computer: "host", Op: machine.Off},
		machine.Power{Computer: "host", Op: machine.On},
		machine.Feed{Feed: "feed-a"},
		machine.Feed{Feed: "feed-a", On: true},
	} {
		mustDo(t, m, cmd(operator, act), machine.Applied)
		clk.Advance(3 * time.Second)
	}
	var out bytes.Buffer
	for _, b := range allBatches(t, m) {
		fmt.Fprintf(&out, "%s %s %+v\n", stampAt(b.At), b.Cause.From.Kind, b.Cause.Act)
		for _, e := range b.Events {
			fmt.Fprintf(&out, "  %d %s {Text:%s Validity:%s} gone=%v\n", e.Seq, e.Key, e.Value.Text, e.Value.Validity,
				e.Gone)
		}
	}
	out.Write(append(saved(t, m), '\n'))
	const golden = "testdata/unlimited.txt"
	if update.Asked() {
		if err := os.WriteFile(golden, out.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil || !bytes.Equal(out.Bytes(), want) {
		t.Errorf("the machine does otherwise than %s says (%v): git diff shows how after -update", golden, err)
	}
}
