// SPDX-License-Identifier: BSD-3-Clause

package endpoint

import (
	"context"
	"errors"
	"io"
	"net"
	"time"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/tyto/internal/nodeclock"
)

const (
	// answerIn is how long the wire waits for an answer to one byte: the emulator never gives up on its own.
	answerIn = 2 * time.Second
	// redialAfter is how long it waits before it connects again where it let a connection go.
	redialAfter = 100 * time.Millisecond
)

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

	conn  net.Conn
	pause time.Duration // owed before the next dial
}

// Send writes one frame. A frame that is not taken is dropped: what is above sends again.
func (w *Wire) Send(ctx context.Context, frame []byte) error {
	if w.conn == nil {
		if w.pause > 0 {
			if err := nodeclock.Wait(ctx, w.Clock, w.pause); err != nil {
				return err
			}
		}
		conn, err := w.Dial(ctx)
		if err != nil {
			w.pause = redialAfter
			return errLost
		}
		w.conn, w.pause = conn, 0
	}
	ok, err := w.op(ctx, 'W', w.To)
	for i := 0; ok && err == nil && i < len(frame); i++ {
		ok, err = w.op(ctx, 'w', frame[i])
	}
	if err == nil {
		_, err = w.op(ctx, 'p', 0)
	}
	if err == nil && !ok {
		err = errRefused
	}
	return err
}

// Close lets the connection go, which frees the bus.
func (w *Wire) Close() {
	if w.conn != nil {
		w.conn.Close()
		w.conn = nil
	}
}

func (w *Wire) lose(err error) error {
	w.Close()
	w.pause = redialAfter
	return err
}

// op sends one request, and says whether the controller took it where it answers.
func (w *Wire) op(ctx context.Context, op, v byte) (bool, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	conn := w.conn
	// Armed before the byte goes, so that whoever sees it may wait on it.
	var slow bool
	stopped := make(chan struct{})
	timer := w.Clock.AfterFunc(answerIn, func() {
		slow = true
		_ = conn.SetDeadline(time.Unix(1, 0))
		close(stopped)
	})
	release := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Unix(1, 0)) })
	var b [1]byte
	_, err := conn.Write([]byte{op, v})
	if err == nil && op != 'p' {
		_, err = io.ReadFull(conn, b[:])
	}
	release()
	if !timer.Stop() {
		<-stopped
	}
	switch {
	case slow:
		return false, w.lose(errSlow)
	case err != nil:
		return false, w.lose(errLost)
	}
	return b[0] == 0, nil
}
