// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"testing"

	"github.com/sineferro/tyto/internal/format/trace"
	"github.com/sineferro/tyto/record"
)

// limitTrace sets the limits a run's trace is held to, and returns what puts them back.
func limitTrace(_ testing.TB, lim trace.Limits) func() { return record.LimitTrace(lim) }

// limitConns sets how many client connections a run serves at once, and returns what puts it back.
func limitConns(_ testing.TB, n int) func() { return record.LimitConns(n) }
