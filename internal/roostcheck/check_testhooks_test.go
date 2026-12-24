// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package roostcheck

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/sineferro/roost/characterize/admission"
	"github.com/sineferro/roost/characterize/quantity"
	"github.com/sineferro/roost/program/exit"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/node"
)

// A node's start that fails for no reason of the input is no refusal of a machine: the check ends as the tool's own
// failure, quoting none of it, and a refusal in the same place is still the machine's.
func TestCheckRoostInternalError(t *testing.T) {
	const canary = "zq9canary"
	inject := func(err error) {
		node.OnStart(func() error { return err })
		t.Cleanup(func() { node.OnStart(nil) })
	}
	t.Run("an error that is no refusal", func(t *testing.T) {
		inject(errors.New(canary))
		_, err := CheckRoost(t.Context(), machines.Own(t))
		if !errors.Is(err, ErrInternal) || strings.Contains(err.Error(), canary) {
			t.Errorf("CheckRoost = %v, want the check failed of itself, quoting nothing", err)
		}
	})
	t.Run("a refusal", func(t *testing.T) {
		inject(admission.Refuse(admission.KindModel, errors.New(canary)))
		_, err := CheckRoost(t.Context(), machines.Own(t))
		var e *exit.Error
		if !refusedAs(err, admission.KindModel) || errors.As(err, &e) || strings.Contains(err.Error(), canary) {
			t.Errorf("CheckRoost = %v, want the machine refused as the model, quoting nothing", err)
		}
	})
}

// Rows over the bound on stated rows together are refused naming the bound, and no row.
func TestCheckRoostRowsOver(t *testing.T) {
	t.Run("T-ROOST-118", func(t *testing.T) {
		quantity.OnRowBound(64)
		defer quantity.OnRowBound(0)
		const power = `  - {at: "/redfish/v1/Systems/1#/PowerState", source: host.power}` + "\n"
		rows := power
		for i := range 64 {
			rows += fmt.Sprintf(`  - {at: "/redfish/v1/Systems/1#/P%d", source: "q:p%d"}`+"\n", i, i)
		}
		dir := holding(t, "stage")
		if err := machines.Replace(setOf("stage"), "stated:\n"+power, "stated:\n"+rows)(dir); err != nil {
			t.Fatal(err)
		}
		const want = "platforms/stage/bundles/b1.yaml with the capture stagecap is refused: the platform cannot model " +
			"the capture: the stated rows are more than the bound"
		if _, err := CheckRoost(t.Context(), dir); !refusedAs(err, admission.KindModel) || err.Error() != want {
			t.Errorf("CheckRoost = %v, want %q", err, want)
		}
	})
}
