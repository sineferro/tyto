// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package trace

import (
	"sync/atomic"
)

// OnWrite calls f before each write of n bytes to a trace's files, with the file's name in its directory
// (trace.jsonl, bodies/3.req). The disk takes as many of the bytes as f grants, from 0 to n, and fails the rest
// with the error f returns, as a filling disk would; f may block, as a slow disk does. nil undoes it.
func OnWrite(f func(file string, n int) (int, error)) { granting.Store(&f) }

var granting atomic.Pointer[func(file string, n int) (int, error)]

func grant(file string, n int) (int, error) {
	if f := granting.Load(); f != nil && *f != nil {
		return (*f)(file, n)
	}
	return n, nil
}
