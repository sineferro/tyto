// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package dirlock

import "sync/atomic"

// onGranted is called with the directory as a lock Lock waited on is granted, whether or not Lock still waits for it.
var onGranted atomic.Pointer[func(dir string)]

func granted(dir string) {
	if f := onGranted.Load(); f != nil {
		(*f)(dir)
	}
}
