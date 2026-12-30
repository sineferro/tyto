// SPDX-License-Identifier: BSD-3-Clause

package endpoint

import (
	"context"
	"errors"
	"net"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/qemu/devices/i2c"
)

// redialAfter is how long the wire waits before it connects again where it let a connection go.
const redialAfter = 100 * time.Millisecond

var (
	errRefused = errors.New("a frame the controller refused")
	errSlow    = errors.New("a frame the controller did not answer in time")
	errLost    = errors.New("the connection to the bus was lost")
)

// Wire writes frames to the controller as another master of its bus, over the socket of the emulator's controller device. It
// is for one goroutine, and keeps its connection between frames.
type Wire struct {
	Clock clock.Clock
	Dial  func(context.Context) (net.Conn, error)
	To    uint8

	bus   *i2c.Controller
	pause time.Duration // owed before the next dial
}

// Send writes one frame. A frame that is not taken is dropped: what is above sends again.
func (w *Wire) Send(ctx context.Context, frame []byte) error {
	if w.bus == nil {
		w.bus = &i2c.Controller{Dial: w.dial, Clock: w.Clock}
	}
	n, err := w.bus.Send(ctx, w.To, frame)
	switch {
	case err != nil:
		w.pause = redialAfter
		if errors.Is(err, i2c.ErrSlow) {
			return errSlow
		}
		return errLost
	case n < len(frame):
		return errRefused
	}
	return nil
}

func (w *Wire) dial(ctx context.Context) (net.Conn, error) {
	if w.pause > 0 {
		if err := clock.Wait(ctx, w.Clock, w.pause); err != nil {
			return nil, err
		}
		w.pause = 0
	}
	return w.Dial(ctx)
}

// Close lets the connection go, which frees the bus.
func (w *Wire) Close() {
	if w.bus != nil {
		w.bus.Close()
	}
}
