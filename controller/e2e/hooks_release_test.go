// SPDX-License-Identifier: BSD-3-Clause

//go:build !testhooks

package e2e_test

import (
	"context"
	"net"
	"testing"

	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/update"
)

const needsHook = "the controller options and fetch dial a test sets are only linked with the test hooks"

// managing skips a test that names the manager resource.
func managing(t testing.TB, _ string) controller.Option {
	t.Helper()
	t.Skip(needsHook)
	return nil
}

// preconditioned skips a test that sets the family's answer to a stale If-Match.
func preconditioned(t testing.TB, _ profile.Value[profile.Refusal]) controller.Option {
	t.Helper()
	t.Skip(needsHook)
	return nil
}

// dialing is never reached: a test that dials through its own function skips first, by needsHooks.
func dialing(*update.Fetch, func(ctx context.Context, network, addr string) (net.Conn, error)) {}

// needsHooks skips a test whose fetches dial through a function of its own.
func needsHooks(t testing.TB) {
	t.Helper()
	t.Skip(needsHook)
}
