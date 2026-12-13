// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/ingest/generate"
	"github.com/sineferro/tyto/machine"
)

func TestShownKeys(t *testing.T) {
	t.Parallel()
	t.Run("each controller compares the keys its own bodies show, and the absent and dark faults of each part shown",
		func(t *testing.T) {
			power, temp := machine.Region("host", machine.PowerRegion), machine.Quantity("temp")
			mo := &model{b: generate.Binding{Rows: []generate.Row{
				{Controller: "bmc", Source: generate.Source(power.String())},
				{Controller: "bmc", Source: "c:fan1"},
				{Controller: "sat", Source: generate.Source(temp.String())},
			}}}
			want := []machine.Key{machine.Faulted("fan1", machine.FaultAbsent), machine.Faulted("fan1", machine.FaultDark), power}
			slices.SortFunc(want, cmp.Compare[machine.Key])
			if got := mo.shownKeys("bmc"); !slices.Equal(got, want) {
				t.Errorf("the BMC compares %v, want %v", got, want)
			}
			if got := mo.shownKeys("sat"); !slices.Equal(got, []machine.Key{temp}) {
				t.Errorf("the relay compares %v, want only %v", got, temp)
			}
			if got := mo.shownKeys("none"); len(got) != 0 {
				t.Errorf("a controller with no bodies compares %v", got)
			}
		})
}

func TestSamples(t *testing.T) {
	t.Parallel()
	t.Run("a copy keeps the entries it may, each within its bytes", func(t *testing.T) {
		var held []controller.Held
		for i := range maxSamples + 5 {
			held = append(held, controller.Held{ID: strconv.Itoa(i), Value: machine.Value{Text: "1"}})
		}
		wide := controller.Held{ID: "wide", Value: machine.Value{Text: strings.Repeat("9", maxSampleText+1)}}
		held = append([]controller.Held{wide}, held...)
		held[1].Value.Text = strings.Repeat("9", maxSampleText)
		got := samplesOf(held)
		if len(got) != maxSamples {
			t.Errorf("%d samples, want %d", len(got), maxSamples)
		}
		if _, ok := got["wide"]; ok {
			t.Error("a value past its bytes was kept")
		}
		if _, ok := got["0"]; !ok {
			t.Error("a value of exactly the bytes was dropped")
		}
	})
}
