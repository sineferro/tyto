// SPDX-License-Identifier: BSD-3-Clause

//go:build !testhooks

package e2e_test

import "testing"

// bindCounter cannot see binds without the hooks; -1 says so.
func bindCounter(*testing.T) func() int { return func() int { return -1 } }
