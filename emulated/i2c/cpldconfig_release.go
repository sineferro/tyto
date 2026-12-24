// SPDX-License-Identifier: BSD-3-Clause

//go:build !testhooks

package i2c

// cpldSeams is what a test waits on of a configuration port: nothing in a release.
type cpldSeams struct{}

func (*CPLDConfig) hookWritten() {}
