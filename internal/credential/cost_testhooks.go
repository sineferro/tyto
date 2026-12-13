// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package credential

func init() { scryptCost = 1 << 4 }
