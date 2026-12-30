// SPDX-License-Identifier: BSD-3-Clause

// Package lifetest builds surfaces for the tests of what serves them, which name no platform type themselves.
package lifetest

import (
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/view/life"
)

// Trigger is a trigger of a surface, as the tests of its listener write it.
type Trigger = platform.SurfaceTrigger

// New is a surface that is up on clk, with the restart time and triggers given.
func New(clk clock.Clock, restart time.Duration, triggers ...Trigger) *life.Surface {
	return life.New(clk, platform.Surface{Restart: restart, Triggers: triggers}, nil, nil)
}

// Slowed is a surface that is up on clk, with the restart time given, and slow by delay from its first connection on.
func Slowed(clk clock.Clock, restart, delay time.Duration) *life.Surface {
	none := 0
	return life.New(clk, platform.Surface{Restart: restart}, nil, &life.Ladder{Of: &platform.Ladder{
		Slow: &platform.LadderStep{When: &platform.SurfaceWhen{Connections: &none}, Delay: delay}}})
}

// Requests is the trigger that puts the surface in state on the request that makes more than n within a window of node time.
func Requests(n int, within time.Duration, state string) Trigger {
	return Trigger{When: &platform.SurfaceWhen{Requests: &n, Within: &within}, State: state}
}

// Connections is the trigger that puts the surface in state on the connection that makes more than n open.
func Connections(n int, state string) Trigger {
	return Trigger{When: &platform.SurfaceWhen{Connections: &n}, State: state}
}
