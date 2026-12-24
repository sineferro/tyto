// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package compare

import "github.com/sineferro/tyto/testing/hooks"

func setCompared(set string) { hooks.CompareSet(set) }
