// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package generate

import (
	"cmp"

	"github.com/sineferro/tyto/testing/hooks"
)

func rowBound() int { return cmp.Or(hooks.StatedRows(), maxRows) }
