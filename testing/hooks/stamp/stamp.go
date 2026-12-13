// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package stamp

import "sync"

var (
	mu      sync.Mutex
	version string
)

// OnVersion makes v the version of this build, as a stamp at build time would. "" undoes it.
func OnVersion(v string) {
	mu.Lock()
	defer mu.Unlock()
	version = v
}

// Version is the version of this build: the one given to OnVersion, else real.
func Version(real string) string {
	mu.Lock()
	defer mu.Unlock()
	if version == "" {
		return real
	}
	return version
}
