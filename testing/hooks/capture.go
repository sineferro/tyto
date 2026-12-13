// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package hooks

import (
	"context"
	"net"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/wire"
)

type dialFunc = func(ctx context.Context, network, addr string) (net.Conn, error)

var (
	captureSend  slot[func(method, target string) (string, string)]
	captureLink  slot[func(capdir.Link) error]
	captureVol   slot[func(capdir.Volatile) error]
	captureHead  slot[func(method, target string, headers []wire.Header) []wire.Header]
	captureDial  slot[dialFunc]
	captureFirst slot[func(url string, kept any)]
	captureKill  slot[func(event string, seq int)]
	captureClock slot[clock.Clock]
	capturePhase slot[func()]
)

// OnCaptureKill calls f at each point capture names where a kill would leave its directory as it
// stands: "body" once request seq's body file is written and before its line, "line" once its line is
// written and before the journal, "journal" once the journal after line seq is written, and "probe"
// once the journal records a probe about to be sent after line seq. f may end the run there. nil
// undoes it.
func OnCaptureKill(f func(event string, seq int)) { captureKill.set(f) }

// CaptureKill is what capture calls at each point OnCaptureKill names.
func CaptureKill(event string, seq int) {
	if f := captureKill.get(); f != nil {
		f(event, seq)
	}
}

// OnCaptureClock makes the capture command read c in place of the real clock. nil undoes it.
func OnCaptureClock(c clock.Clock) { captureClock.set(c) }

// CaptureClock is the clock the capture command reads: the one given to OnCaptureClock, else real.
func CaptureClock(real clock.Clock) clock.Clock {
	if c := captureClock.get(); c != nil {
		return c
	}
	return real
}

// OnCaptureDial makes the capture command open its connections with f in place of a TCP dial, so a
// test can serve it over an in-memory network. nil undoes it.
func OnCaptureDial(f func(ctx context.Context, network, addr string) (net.Conn, error)) {
	captureDial.set(f)
}

// CaptureDial is the dial the capture command uses: the one given to OnCaptureDial, else tcp.
func CaptureDial(tcp func(ctx context.Context, network, addr string) (net.Conn, error)) func(ctx context.Context,
	network, addr string) (net.Conn, error) {
	if f := captureDial.get(); f != nil {
		return f
	}
	return tcp
}

// OnCaptureHeaders makes capture send the headers f returns in place of each request's own, above its
// guard, so a test can make it attempt what the guard must refuse. nil undoes it.
func OnCaptureHeaders(f func(method, target string, headers []wire.Header) []wire.Header) {
	captureHead.set(f)
}

// CaptureHeaders is what capture calls with the headers of each request it is about to send.
func CaptureHeaders(method, target string, headers []wire.Header) []wire.Header {
	if f := captureHead.get(); f != nil {
		return f(method, target, headers)
	}
	return headers
}

// OnCaptureSend makes capture send what f returns in place of each request it is about to send,
// above its guard, so a test can make it attempt what the guard must refuse. nil undoes it.
func OnCaptureSend(f func(method, target string) (string, string)) { captureSend.set(f) }

// CaptureSend is what capture calls with each request it is about to send.
func CaptureSend(method, target string) (string, string) {
	if f := captureSend.get(); f != nil {
		return f(method, target)
	}
	return method, target
}

// OnCaptureLink makes capture fail to write each link to links.jsonl that f returns an error for, as
// a failed write would. nil undoes it.
func OnCaptureLink(f func(capdir.Link) error) { captureLink.set(f) }

// CaptureLink is what capture calls with each link before it writes it.
func CaptureLink(l capdir.Link) error {
	if f := captureLink.get(); f != nil {
		return f(l)
	}
	return nil
}

// OnCaptureVolatile makes capture fail to write volatile.json when f returns an error for it, as a
// failed write would. nil undoes it.
func OnCaptureVolatile(f func(capdir.Volatile) error) { captureVol.set(f) }

// CaptureVolatile is what capture calls with volatile.json before it writes it.
func CaptureVolatile(v capdir.Volatile) error {
	if f := captureVol.get(); f != nil {
		return f(v)
	}
	return nil
}

// OnCaptureFirst calls f with each resource whose first-pass answer capture keeps for its second pass,
// and what it keeps. nil undoes it.
func OnCaptureFirst(f func(url string, kept any)) { captureFirst.set(f) }

// CaptureFirst is what capture calls with each first-pass answer it keeps.
func CaptureFirst(url string, kept any) {
	if f := captureFirst.get(); f != nil {
		f(url, kept)
	}
}

// OnCapturePhase calls f as a run that sanitizes begins its sanitize phase: the capture complete, its logout done and
// its directory still held. nil undoes it.
func OnCapturePhase(f func()) { capturePhase.set(f) }

// CapturePhase is what capture calls as its sanitize phase begins.
func CapturePhase() {
	if f := capturePhase.get(); f != nil {
		f()
	}
}
