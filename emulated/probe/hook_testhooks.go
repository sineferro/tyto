// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package probe

import "github.com/sineferro/tyto/emulated"

// The calls of a controller that a test stands in for: its opening, its stop and a request over an in-band interface.
var (
	open    = emulated.Open
	stopRun = (*emulated.Controller).Close
	askOver = (*emulated.Controller).AskOver
)
