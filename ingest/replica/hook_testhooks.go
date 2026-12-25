// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package replica

import "github.com/sineferro/roost/identity"

// draw draws pseudonyms; a test may stand in for it.
var draw = identity.Pseudonyms
