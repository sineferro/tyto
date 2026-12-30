// SPDX-License-Identifier: BSD-3-Clause

package forward

import (
	"context"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/testing/await"
	"github.com/sineferro/roost/testing/testkit"
)

const bound = 10 * time.Second

// piped runs Pipe between a pipe's end and what dial opens, and gives the near end and Pipe's return.
func piped(t *testing.T, clk clock.Clock, dial Dial, forth, back time.Duration) (near net.Conn, done chan struct{}) {
	t.Helper()
	near, far := net.Pipe()
	done = make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() {
		defer close(done)
		Pipe(ctx, clk, far, dial, forth, back)
	}()
	t.Cleanup(func() { near.Close() })
	return near, done
}

func over(t *testing.T, done <-chan struct{}) {
	t.Helper()
	await.Within(t, done, "the end of the pipe")
}

func TestPipe(t *testing.T) {
	t.Run("a stream is spliced to the peer", func(t *testing.T) {
		t.Run("it dials at the first byte, carries both ways untouched, and ends both ends at either's", func(t *testing.T) {
			peer, theirs := net.Pipe()
			dialled := make(chan struct{}, 1)
			near, done := piped(t, clock.Real(), func(context.Context) (net.Conn, error) {
				dialled <- struct{}{}
				return theirs, nil
			}, bound, bound)
			select {
			case <-dialled:
				t.Fatal("dialled before a byte")
			default:
			}
			const sent = "GET /\x00\xff"
			go func() { _, _ = io.WriteString(near, sent) }()
			got := make([]byte, len(sent))
			if _, err := io.ReadFull(peer, got); err != nil || string(got) != sent {
				t.Fatalf("the peer read %q, %v", got, err)
			}
			go func() { _, _ = io.WriteString(peer, "answer") }()
			if _, err := io.ReadFull(near, got[:6]); err != nil || string(got[:6]) != "answer" {
				t.Fatalf("the near end read %q, %v", got[:6], err)
			}
			peer.Close()
			over(t, done)
			if _, err := near.Read(got); err != io.EOF {
				t.Errorf("the near end = %v, want its end", err)
			}
		})
		t.Run("a peer that cannot be dialled ends the stream", func(t *testing.T) {
			near, done := piped(t, clock.Real(), func(context.Context) (net.Conn, error) { return nil, errors.New("no") },
				bound, bound)
			_, _ = io.WriteString(near, "x")
			over(t, done)
		})
		for _, end := range []struct {
			name        string
			forth, back time.Duration
		}{{"the peer", bound, 2 * bound}, {"the near end", 2 * bound, bound}} {
			t.Run("a stream ends once "+end.name+" has taken nothing for its own bound, and not before", func(t *testing.T) {
				peer, theirs := net.Pipe()
				defer peer.Close()
				clk := clock.NewDriven(time.Unix(0, 0))
				near, done := piped(t, clk, func(context.Context) (net.Conn, error) { return theirs, nil }, end.forth, end.back)
				go func() { _, _ = io.WriteString(near, "x") }()
				go func() { _, _ = io.WriteString(peer, "answer") }()
				testkit.Must(t, clk.BlockUntil(2, time.Minute))
				clk.Advance(bound - 1)
				if clk.Waiters() != 2 {
					t.Fatal("the stream ended before the bound")
				}
				clk.Advance(1)
				over(t, done)
			})
		}
	})
}
