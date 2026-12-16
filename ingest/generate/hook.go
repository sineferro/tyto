// SPDX-License-Identifier: BSD-3-Clause

//go:build !testhooks

package generate

// rowBound is the most stated rows one binding reads.
func rowBound() int { return maxRows }
