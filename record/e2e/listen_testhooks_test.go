// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"sync/atomic"
	"testing"

	"github.com/sineferro/tyto/testing/hooks"
)

// bindCounter counts the binds runs attempt from now until t ends.
func bindCounter(t *testing.T) func() int {
	var n atomic.Int32
	hooks.OnRecordListen(func() { n.Add(1) })
	t.Cleanup(func() { hooks.OnRecordListen(nil) })
	return func() int { return int(n.Load()) }
}
