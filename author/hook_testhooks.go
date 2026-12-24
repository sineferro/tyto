// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package author

import (
	"cmp"
	"context"
	"sync/atomic"
)

// OnStep calls f each time a scaffold has done one step of its read and plan, named step, with the context it
// runs under, before it asks whether that context has ended. nil undoes it.
func OnStep(f func(ctx context.Context, step string)) { stepping.Store(&f) }

var stepping atomic.Pointer[func(ctx context.Context, step string)]

func stepHook(ctx context.Context, step string) {
	if f := stepping.Load(); f != nil && *f != nil {
		(*f)(ctx, step)
	}
}

// OnSignalBound sets the most signals a scaffold binds, so that a test leaves measures unbound with a capture of few.
// 0 undoes it.
func OnSignalBound(n int) { signalled.Store(int64(n)) }

var signalled atomic.Int64

func signalBound() int { return cmp.Or(int(signalled.Load()), maxSignals) }

// decodeBody is object, whose calls a test counts.
var decodeBody = object
