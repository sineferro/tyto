// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package capture

import (
	"context"
	"net"
	"sync/atomic"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/wire"
)

// OnKill calls f at each point capture names where a kill would leave its directory as it
// stands: "body" once request seq's body file is written and before its line, "line" once its line is
// written and before the journal, "journal" once the journal after line seq is written, and "probe"
// once the journal records a probe about to be sent after line seq. f may end the run there. nil
// undoes it.
func OnKill(f func(event string, seq int)) { killing.Store(&f) }

var killing atomic.Pointer[func(event string, seq int)]

func killHook(event string, seq int) {
	if f := killing.Load(); f != nil && *f != nil {
		(*f)(event, seq)
	}
}

// OnClock makes the capture command read c in place of the real clock. nil undoes it.
func OnClock(c clock.Clock) { clocked.Store(&c) }

var clocked atomic.Pointer[clock.Clock]

func clockHook(real clock.Clock) clock.Clock {
	if c := clocked.Load(); c != nil && *c != nil {
		return *c
	}
	return real
}

// OnDial makes the capture command open its connections with f in place of a TCP dial, so a
// test can serve it over an in-memory network. nil undoes it.
func OnDial(f func(ctx context.Context, network, addr string) (net.Conn, error)) {
	dialing.Store(&f)
}

var dialing atomic.Pointer[func(ctx context.Context, network, addr string) (net.Conn, error)]

func dialHook(tcp func(ctx context.Context, network, addr string) (net.Conn, error)) func(ctx context.Context,
	network, addr string) (net.Conn, error) {
	if f := dialing.Load(); f != nil && *f != nil {
		return *f
	}
	return tcp
}

// OnHeaders makes capture send the headers f returns in place of each request's own, above its
// guard, so a test can make it attempt what the guard must refuse. nil undoes it.
func OnHeaders(f func(method, target string, headers []wire.Header) []wire.Header) { heading.Store(&f) }

var heading atomic.Pointer[func(method, target string, headers []wire.Header) []wire.Header]

func headerHook(method, target string, headers []wire.Header) []wire.Header {
	if f := heading.Load(); f != nil && *f != nil {
		return (*f)(method, target, headers)
	}
	return headers
}

// OnSend makes capture send what f returns in place of each request it is about to send,
// above its guard, so a test can make it attempt what the guard must refuse. nil undoes it.
func OnSend(f func(method, target string) (string, string)) { sending.Store(&f) }

var sending atomic.Pointer[func(method, target string) (string, string)]

func hook(method, target string) (string, string) {
	if f := sending.Load(); f != nil && *f != nil {
		return (*f)(method, target)
	}
	return method, target
}

// OnLink makes capture fail to write each link to links.jsonl that f returns an error for, as
// a failed write would. nil undoes it.
func OnLink(f func(capdir.Link) error) { linkFailing.Store(&f) }

var linkFailing atomic.Pointer[func(capdir.Link) error]

func linkHook(l capdir.Link) error {
	if f := linkFailing.Load(); f != nil && *f != nil {
		return (*f)(l)
	}
	return nil
}

// OnVolatile makes capture fail to write volatile.json when f returns an error for it, as a
// failed write would. nil undoes it.
func OnVolatile(f func(capdir.Volatile) error) { volatileFailing.Store(&f) }

var volatileFailing atomic.Pointer[func(capdir.Volatile) error]

func volatileHook(v capdir.Volatile) error {
	if f := volatileFailing.Load(); f != nil && *f != nil {
		return (*f)(v)
	}
	return nil
}

// OnFirst calls f with each resource whose first-pass answer capture keeps for its second pass,
// and what it keeps. nil undoes it.
func OnFirst(f func(url string, kept any)) { keeping.Store(&f) }

var keeping atomic.Pointer[func(url string, kept any)]

func firstHook(url string, a answer) {
	if f := keeping.Load(); f != nil && *f != nil {
		(*f)(url, a)
	}
}

// OnPhase calls f as a run that sanitizes begins its sanitize phase: the capture complete, its logout done and
// its directory still held. nil undoes it.
func OnPhase(f func()) { phasing.Store(&f) }

var phasing atomic.Pointer[func()]

func phaseHook() {
	if f := phasing.Load(); f != nil && *f != nil {
		(*f)()
	}
}
