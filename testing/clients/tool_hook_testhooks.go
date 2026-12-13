// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package clients

// onSourcesHashed runs, where a test sets it, between the hash of a tool's sources and the build's copy of them.
var onSourcesHashed func()

func sourcesHashed() {
	if onSourcesHashed != nil {
		onSourcesHashed()
	}
}
