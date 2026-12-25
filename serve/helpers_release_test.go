// SPDX-License-Identifier: BSD-3-Clause

//go:build !testhooks

package serve

import "testing"

// nodeStarts is none: only the hooks see a node start.
func nodeStarts(*testing.T) func() int32 { return nil }
