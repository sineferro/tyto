// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"testing"
)

// needsHooks is nothing: the hooks are linked.
func needsHooks(testing.TB) {}
