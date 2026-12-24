// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"context"
	"testing"
)

func TestTurn(t *testing.T) {
	bg := context.Background()
	noop := func() {}
	t.Run("a free turn is taken without queueing", func(t *testing.T) {
		var tu turn
		if !tu.take(bg, func() { t.Error("queued on a free turn") }) {
			t.Fatal("a free turn was not taken")
		}
	})
	t.Run("a held turn goes to the waiters in arrival order", func(t *testing.T) {
		var tu turn
		tu.take(bg, noop)
		const n = 8
		got := make(chan int, n)
		for i := range n {
			lined := make(chan struct{})
			go func() {
				tu.take(bg, func() { close(lined) })
				got <- i
				tu.give()
			}()
			<-lined
		}
		tu.give()
		for i := range n {
			if g := <-got; g != i {
				t.Fatalf("waiter %d took the turn at place %d, want arrival order", g, i)
			}
		}
	})
	t.Run("a waiter whose context ends leaves the line and the next takes the turn", func(t *testing.T) {
		var tu turn
		tu.take(bg, noop)
		ctx, cancel := context.WithCancel(bg)
		lined := make(chan struct{})
		gone := make(chan bool)
		go func() { gone <- tu.take(ctx, func() { close(lined) }) }()
		<-lined
		next := make(chan bool)
		behind := make(chan struct{})
		go func() { next <- tu.take(bg, func() { close(behind) }) }()
		<-behind
		cancel()
		if <-gone {
			t.Fatal("a canceled waiter took the turn")
		}
		tu.give()
		if !<-next {
			t.Fatal("the waiter behind a canceled one did not take the turn")
		}
		tu.give()
		if !tu.take(bg, func() { t.Error("queued: the turn leaked") }) {
			t.Fatal("the turn was not free after every holder gave it back")
		}
	})
	t.Run("a context already ended takes no turn that is held", func(t *testing.T) {
		var tu turn
		tu.take(bg, noop)
		ctx, cancel := context.WithCancel(bg)
		cancel()
		if tu.take(ctx, noop) {
			t.Fatal("a canceled waiter took a held turn")
		}
		if len(tu.waiters) != 0 {
			t.Fatalf("a canceled waiter stayed in line: %d", len(tu.waiters))
		}
	})
	t.Run("a turn handed over as the waiter's context ends is not lost", func(t *testing.T) {
		// Which of the two the waiter sees first is left to the runtime, so it is tried many times.
		for range 200 {
			var tu turn
			tu.take(bg, noop)
			ctx, cancel := context.WithCancel(bg)
			if tu.take(ctx, func() { tu.give(); cancel() }) {
				tu.give()
			}
			if tu.held {
				t.Fatal("the turn is held by nobody")
			}
		}
	})
}
