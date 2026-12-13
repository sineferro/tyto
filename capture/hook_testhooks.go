// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package capture

import (
	"context"
	"net"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/testing/hooks"
)

func hook(method, target string) (string, string) { return hooks.CaptureSend(method, target) }

func headerHook(method, target string, headers []wire.Header) []wire.Header {
	return hooks.CaptureHeaders(method, target, headers)
}

func linkHook(l capdir.Link) error { return hooks.CaptureLink(l) }

func volatileHook(v capdir.Volatile) error { return hooks.CaptureVolatile(v) }

func firstHook(url string, a answer) { hooks.CaptureFirst(url, a) }

func killHook(event string, seq int) { hooks.CaptureKill(event, seq) }

func phaseHook() { hooks.CapturePhase() }

func clockHook(real clock.Clock) clock.Clock { return hooks.CaptureClock(real) }

func dialHook(tcp func(ctx context.Context, network, addr string) (net.Conn, error)) func(ctx context.Context,
	network, addr string) (net.Conn, error) {
	return hooks.CaptureDial(tcp)
}
