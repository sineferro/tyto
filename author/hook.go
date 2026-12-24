// SPDX-License-Identifier: BSD-3-Clause

//go:build !testhooks

package author

import "context"

// stepHook is called once each step of a scaffold's read and plan is done, before the scaffold asks whether ctx has
// ended.
func stepHook(context.Context, string) {}

// signalBound is the most signals a scaffold binds.
func signalBound() int { return maxSignals }

// decodeBody is object, whose calls a test counts.
func decodeBody(body []byte) (Map, bool) { return object(body) }
