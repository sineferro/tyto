// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package version

import (
	"sync/atomic"
)

// OnStamp makes v the version of this build, as a stamp at build time would. "" undoes it.
func OnStamp(v string) { overridden.Store(&v) }

var overridden atomic.Pointer[string]

func hooked(v string) string {
	if s := overridden.Load(); s != nil && *s != "" {
		return *s
	}
	return v
}
