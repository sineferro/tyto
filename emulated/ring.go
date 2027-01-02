// SPDX-License-Identifier: BSD-3-Clause

package emulated

import "github.com/sineferro/libhootl/qemu/child"

// ringSize is how much of the console's text is kept.
const ringSize = 64 << 10

// ring keeps the newest ringSize bytes written to it.
type ring struct{ *child.Tail }

func newRing() *ring { return &ring{child.NewTail(ringSize)} }

// text is a copy of what is kept, oldest first.
func (r *ring) text() []byte { return r.Text() }
