// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package record

import "github.com/sineferro/tyto/internal/format/trace"

// LimitTrace sets the limits a run's trace is held to, and returns what puts them back.
func LimitTrace(lim trace.Limits) func() {
	was := traceLimits
	traceLimits = lim
	return func() { traceLimits = was }
}

// LimitConns sets how many client connections a run serves at once, and returns what puts it back.
func LimitConns(n int) func() {
	was := maxConns
	maxConns = n
	return func() { maxConns = was }
}
