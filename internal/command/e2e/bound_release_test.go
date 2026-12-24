// SPDX-License-Identifier: BSD-3-Clause

//go:build !testhooks

package e2e_test

import "testing"

// bindable is the most signals a scaffold binds for the test.
func bindable(*testing.T) int { return 1024 }
