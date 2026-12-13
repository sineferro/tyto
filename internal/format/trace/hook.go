// SPDX-License-Identifier: BSD-3-Clause

//go:build !testhooks

package trace

// grant says how many of the n bytes about to be written to file the disk takes, and the error for the rest.
func grant(_ string, n int) (int, error) { return n, nil }
