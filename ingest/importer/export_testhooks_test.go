// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package importer

import "github.com/sineferro/tyto/internal/format/capdir"

// LowerRootCaps sets the importer's own caps on the service root's links to links and bytes until the func it returns
// restores them.
func LowerRootCaps(links int, bytes int64) (restore func()) {
	l, b := maxRootLinks, maxRootBytes
	maxRootLinks, maxRootBytes = links, bytes
	return func() { maxRootLinks, maxRootBytes = l, b }
}

// LowerLinks sets the links an import reads of a capture directory to n until the func it returns restores them.
func LowerLinks(n int) (restore func()) {
	saved := toolBounds
	toolBounds = func(c capdir.Capture, total int64) capdir.Bounds {
		b := saved(c, total)
		b.Links = n
		return b
	}
	return func() { toolBounds = saved }
}

// LowerDefaults sets the defaults to l until the func it returns restores them.
func LowerDefaults(l Limits) (restore func()) {
	saved := defaults
	defaults = func() Limits { return l }
	return func() { defaults = saved }
}
