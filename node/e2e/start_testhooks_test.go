// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"errors"
	"testing"

	"github.com/sineferro/tyto/testing/hooks"

	"github.com/sineferro/tyto/admission"
	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/node"
	"github.com/sineferro/tyto/testing/machines"
)

// A refusal forced at a node's start is the refusal the start, the bind and the check all give, with the cause the hook gave.
func TestForcedStartRefusal(t *testing.T) {
	cause := errors.New("forced")
	cfg := capturedCfg(t, machines.Named(t, "plain"))
	if err := cfg.Check(t); err != nil {
		t.Fatalf("Check with no hook = %v", err)
	}
	hooks.OnNodeStart(func() error { return admission.Refuse(admission.KindModel, cause) })
	t.Cleanup(func() { hooks.OnNodeStart(nil) })
	_, started := cfg.New(t, clock.NewDriven(epoch))
	_, bound := cfg.Bind(t, node.Replicas{Count: 1}, clock.NewDriven(epoch))
	for name, err := range map[string]error{"New": started, "Bind": bound, "Check": cfg.Check(t)} {
		if refusalKind(err) != admission.KindModel || !errors.Is(err, cause) {
			t.Errorf("%s = %v, want the model refused for the hook's cause", name, err)
		}
	}
}
