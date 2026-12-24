// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package dirlock_test

import (
	"errors"
	"fmt"
	"syscall"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/dirlock"
)

func TestLockGivenUp(t *testing.T) {
	for _, exclusive := range []bool{false, true} {
		t.Run(fmt.Sprintf("exclusive %v: a lock granted after its wait was given up is let go of", exclusive),
			func(t *testing.T) {
				dir := t.TempDir()
				other := heldElsewhere(t, dir, true)
				late := make(chan struct{})
				dirlock.OnGranted(func(at string) {
					if at == dir {
						close(late)
					}
				})
				t.Cleanup(func() { dirlock.OnGranted(nil) })
				clk := onClock()
				got := asked(clk, dir, exclusive)
				waiting(t, clk, got)
				clk.Advance(time.Second)
				if err := <-got; !errors.Is(err, syscall.EWOULDBLOCK) {
					t.Fatalf("a held lock gave %v, want it refused as held", err)
				}
				other.Close()
				<-late
				dirlock.OnGranted(nil)
				select {
				case err := <-asked(onClock(), dir, true):
					if err != nil {
						t.Fatal(err)
					}
				case <-time.After(time.Minute):
					t.Fatal("a lock granted after its wait was given up still holds the directory")
				}
			})
	}
}
