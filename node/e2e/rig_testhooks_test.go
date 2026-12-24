// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"testing"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/admission"
	"github.com/sineferro/tyto/testing/admitted"
)

// assembled is the start of a rig whose families a test has edited, from the parts it holds.
func assembled(t testing.TB, c rig, from origin) (*admission.Resolved, error) {
	t.Helper()
	var pl *platform.Platform
	if c.Platform != "" {
		var err error
		if pl, err = admitted.PlatformIn(c.roost, c.Platform, c.Bundle); err != nil {
			t.Fatal(err)
		}
	}
	return admission.Assembled(admission.Given{Store: c.Capture, Report: from.report, Table: c.Profiles, Platform: pl,
		Pin: c.PinWrites})
}

// needsHooks is nothing: the hooks are linked.
func needsHooks(testing.TB) {}
