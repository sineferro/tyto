// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package clients

import "testing"

// OnSourcesHashed runs f between the hash of a tool's sources and the build's copy of them, for the rest of the test.
func OnSourcesHashed(t testing.TB, f func()) {
	onSourcesHashed = f
	t.Cleanup(func() { onSourcesHashed = nil })
}
