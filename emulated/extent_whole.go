// SPDX-License-Identifier: BSD-3-Clause

//go:build !linux && !darwin && !freebsd

package emulated

import "os"

// extent is all of [from, to): this system does not tell a file's holes from its data.
func extent(_ *os.File, from, to int64) (start, end int64) { return from, to }
