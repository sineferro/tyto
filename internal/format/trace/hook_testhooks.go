// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package trace

import "github.com/sineferro/tyto/testing/hooks"

func grant(file string, n int) (int, error) { return hooks.TraceWrite(file, n) }
