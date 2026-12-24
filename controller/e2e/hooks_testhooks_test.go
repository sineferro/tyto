// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"context"
	"net"
	"testing"

	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/update"
)

// managing names the manager resource whose reset action restarts the controller.
func managing(_ testing.TB, path string) controller.Option { return controller.WithManager(path) }

// preconditioned sets the family's answer to a PATCH under a stale If-Match.
func preconditioned(_ testing.TB, f profile.Value[profile.Refusal]) controller.Option {
	return controller.WithPrecondition(f)
}

// dialing has f open its connections by dial.
func dialing(f *update.Fetch, dial func(ctx context.Context, network, addr string) (net.Conn, error)) {
	f.SetDial(dial)
}

// needsHooks is nothing: the hooks are linked.
func needsHooks(testing.TB) {}
