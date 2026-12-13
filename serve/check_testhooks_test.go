// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package serve

import (
	"errors"
	"strings"
	"testing"

	"github.com/sineferro/tyto/admission"
	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/testing/hooks"
	"github.com/sineferro/tyto/testing/machines"
)

// A node's start that fails for no reason of the input is no refusal of a machine: the check ends as the tool's own
// failure, quoting none of it, and a refusal in the same place is still the machine's.
func TestCheckRoostInternalError(t *testing.T) {
	const canary = "zq9canary"
	inject := func(err error) {
		hooks.OnNodeStart(func() error { return err })
		t.Cleanup(func() { hooks.OnNodeStart(nil) })
	}
	t.Run("an error that is no refusal", func(t *testing.T) {
		inject(errors.New(canary))
		if _, err := CheckRoost(machines.Own(t)); !errors.Is(err, ErrInternal) || strings.Contains(err.Error(), canary) {
			t.Errorf("CheckRoost = %v, want the check failed of itself, quoting nothing", err)
		}
	})
	t.Run("a refusal", func(t *testing.T) {
		inject(admission.Refuse(admission.KindModel, errors.New(canary)))
		_, err := CheckRoost(machines.Own(t))
		var e *exit.Error
		if !refusedAs(err, admission.KindModel) || errors.As(err, &e) || strings.Contains(err.Error(), canary) {
			t.Errorf("CheckRoost = %v, want the machine refused as the model, quoting nothing", err)
		}
	})
}
