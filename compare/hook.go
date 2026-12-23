// SPDX-License-Identifier: BSD-3-Clause

//go:build !testhooks

package compare

// setCompared is called once a set has been compared, whatever came of it, before the run asks whether a signal ended it.
func setCompared(string) {}
