// SPDX-License-Identifier: BSD-3-Clause

//go:build !testhooks

package command

import (
	"context"

	"github.com/sineferro/tyto/emulated/probe"
	"github.com/sineferro/tyto/internal/roostcheck"
)

// probeRun runs a probe.
func probeRun(ctx context.Context, cfg probe.Config) (*probe.Report, error) {
	return probe.Run(ctx, cfg)
}

// checkRoost is the check roost check runs.
func checkRoost(ctx context.Context, dir string) ([]string, error) {
	return roostcheck.CheckRoost(ctx, dir)
}
