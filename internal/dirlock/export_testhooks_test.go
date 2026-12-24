// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package dirlock

// OnGranted calls f with the directory as each lock Lock waited on is granted. nil undoes it.
func OnGranted(f func(dir string)) {
	if f == nil {
		onGranted.Store(nil)
		return
	}
	onGranted.Store(&f)
}
