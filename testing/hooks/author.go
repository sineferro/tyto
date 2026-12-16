// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package hooks

import "context"

var scaffoldStep slot[func(ctx context.Context, step string)]

// OnScaffoldStep calls f each time a scaffold has done one step of its read and plan, named step, with the context it
// runs under, before it asks whether that context has ended. nil undoes it.
func OnScaffoldStep(f func(ctx context.Context, step string)) { scaffoldStep.set(f) }

// ScaffoldStep is what a scaffold calls once a step of its read and plan is done.
func ScaffoldStep(ctx context.Context, step string) {
	if f := scaffoldStep.get(); f != nil {
		f(ctx, step)
	}
}

var scaffoldSignals slot[int]

// OnScaffoldSignals sets the most signals a scaffold binds, so that a test leaves measures unbound with a capture of few.
// 0 undoes it.
func OnScaffoldSignals(n int) { scaffoldSignals.set(n) }

// ScaffoldSignals is the bound a scaffold binds signals within where a test sets one, else 0.
func ScaffoldSignals() int { return scaffoldSignals.get() }
