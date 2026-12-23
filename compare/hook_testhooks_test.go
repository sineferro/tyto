// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package compare

import (
	"context"
	"strings"
	"testing"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/testing/hooks"
	"github.com/sineferro/tyto/testing/machines"
)

// A signal that lands once a set has been compared, before its result is reported, still has it reported.
func TestRunInterruptedOnceCompared(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	hooks.OnCompareSet(func(string) { cancel() })
	defer hooks.OnCompareSet(nil)
	var out strings.Builder
	err := Run(ctx, machines.Own(t), []string{"boot/bmc/L1"}, &out, clock.Real())
	if code := exit.Code(err); code != int(ExitInterrupted) || out.String() != "boot/bmc/L1: same\n" {
		t.Errorf("Run = %v (exit %d), out %q; want interrupted with the set reported", err, code, out.String())
	}
}
