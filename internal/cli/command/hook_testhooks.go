// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package command

import (
	"github.com/sineferro/tyto/emulated/probe"
	"github.com/sineferro/tyto/internal/roostcheck"
)

// The probe and the roost check the commands run, which a test replaces.
var (
	probeRun   = probe.Run
	checkRoost = roostcheck.CheckRoost
)
