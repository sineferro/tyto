// SPDX-License-Identifier: BSD-3-Clause

package forward

import (
	"bytes"
	"context"
	"io"
	"net"
	"sync"
	"time"

	"github.com/sineferro/libhootl/clock"
)

// Pipe carries c to the connection dial opens and back, byte for byte, until either end ends, ctx does, the far end takes
// nothing for forth or c nothing for back, and closes both. It dials at c's first byte, so that a c that is only held open
// holds no connection of the far end's.
func Pipe(ctx context.Context, clk clock.Clock, c net.Conn, dial Dial, forth, back time.Duration) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		mu   sync.Mutex
		ends = []net.Conn{c}
		done bool
	)
	closeAll := func() {
		mu.Lock()
		defer mu.Unlock()
		done = true
		for _, e := range ends {
			_ = e.Close()
		}
	}
	defer closeAll()
	defer context.AfterFunc(ctx, closeAll)()
	buf := make([]byte, 32<<10)
	n, err := c.Read(buf)
	if n == 0 || err != nil {
		return
	}
	far, err := dial(ctx)
	if err != nil {
		return
	}
	mu.Lock()
	ends = append(ends, far)
	ended := done
	mu.Unlock()
	if ended {
		_ = far.Close()
		return
	}
	var wg sync.WaitGroup
	defer wg.Wait()
	wg.Go(func() {
		defer closeAll()
		_ = towards(clk, c, far, back, closeAll)
	})
	defer closeAll()
	// The near end is the emulator's, whose machine stops while nothing takes what it writes.
	_ = towards(clk, far, io.MultiReader(bytes.NewReader(buf[:n]), c), forth, closeAll)
}
