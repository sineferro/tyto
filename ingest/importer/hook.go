// SPDX-License-Identifier: BSD-3-Clause

//go:build !testhooks

package importer

import "github.com/sineferro/tyto/internal/format/capdir"

// The caps on the service root's links that a package test lowers.
const maxRootLinks, maxRootBytes = linkCap, linkByteCap

// defaults are the stated limits.
func defaults() Limits { return stated() }

// toolBounds are the capture tool's bounds on a directory.
func toolBounds(c capdir.Capture, total int64) capdir.Bounds { return capdir.CaptureBounds(c, total) }
