// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"context"
	"testing"
)

func TestUpdatingHold(t *testing.T) {
	stopped := func() (context.Context, context.CancelFunc) { return context.WithCancel(context.Background()) }
	t.Run("a reset ends the fetches held in the life it ends, and not one let go", func(t *testing.T) {
		u := newUpdating()
		held, stopHeld := stopped()
		let, stopLet := stopped()
		u.hold(0, stopHeld)
		u.hold(0, stopLet)()
		u.lose()
		if held.Err() == nil {
			t.Error("a reset left a fetch it overtook to go on")
		}
		if let.Err() != nil {
			t.Error("a reset ended a fetch that was done")
		}
	})
	t.Run("a fetch begun in a life a reset ended is ended at once", func(t *testing.T) {
		u := newUpdating()
		u.lose()
		late, stop := stopped()
		u.hold(0, stop)
		if late.Err() == nil {
			t.Error("a fetch begun after the reset that overtook its update was let go on")
		}
		later, stopLater := stopped()
		u.hold(1, stopLater)
		if later.Err() != nil {
			t.Error("a fetch of the controller's current life was ended")
		}
	})
}

func TestUpdatingClaim(t *testing.T) {
	t.Run("a run lets go only of the claim it holds", func(t *testing.T) {
		u := newUpdating()
		u.claim(1)
		u.release(1)
		if _, ok := u.claim(2); !ok {
			t.Fatal("a claim let go of was still held")
		}
		u.release(1)
		if _, ok := u.claim(3); ok {
			t.Error("a run let go of a claim another run holds")
		}
	})
}
