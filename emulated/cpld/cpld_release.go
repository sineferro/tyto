// SPDX-License-Identifier: BSD-3-Clause

//go:build !testhooks

package cpld

// seams is what a test waits on of a configuration port: nothing in a release.
type seams struct{}

func (*Port) hookWritten() {}
