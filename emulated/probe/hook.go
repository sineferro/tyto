// SPDX-License-Identifier: BSD-3-Clause

//go:build !testhooks

package probe

import (
	"context"
	"time"

	"github.com/sineferro/tyto/emulated"
)

// The calls of a controller that a test stands in for: its opening, its stop and a request over an in-band interface.

func open(cfg emulated.Config) (*emulated.Controller, error) { return emulated.Open(cfg) }

func stopRun(c *emulated.Controller) { c.Close() }

func askOver(c *emulated.Controller, ctx context.Context, kcs int, patience time.Duration,
	rq emulated.Request) (emulated.Reply, error) {
	return c.AskOver(ctx, kcs, patience, rq)
}
