// SPDX-License-Identifier: BSD-3-Clause

//go:build !testhooks

package capture

import (
	"context"
	"net"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/wire"
)

func hook(method, target string) (string, string) { return method, target }

func headerHook(_, _ string, headers []wire.Header) []wire.Header { return headers }

func linkHook(capdir.Link) error { return nil }

func volatileHook(capdir.Volatile) error { return nil }

func firstHook(string, answer) {}

func killHook(string, int) {}

func phaseHook() {}

func clockHook(real clock.Clock) clock.Clock { return real }

func dialHook(tcp func(ctx context.Context, network, addr string) (net.Conn, error)) func(ctx context.Context,
	network, addr string) (net.Conn, error) {
	return tcp
}
