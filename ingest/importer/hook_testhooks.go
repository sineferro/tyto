// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package importer

import "github.com/sineferro/tyto/internal/format/capdir"

// The caps on the service root's links that a package test lowers.
var maxRootLinks, maxRootBytes = linkCap, linkByteCap

// defaults are the stated limits, which a test lowers.
var defaults = stated

// toolBounds are the capture tool's bounds on a directory, which a test lowers.
var toolBounds = capdir.CaptureBounds
