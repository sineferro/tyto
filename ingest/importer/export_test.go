// SPDX-License-Identifier: BSD-3-Clause

package importer

import "github.com/sineferro/tyto/internal/format/capdir"

// LowerDefaults sets the defaults to l until the func it returns restores them.
func LowerDefaults(l Limits) (restore func()) {
	saved := defaults
	defaults = l
	return func() { defaults = saved }
}

// LowerRootCaps sets the importer's own caps on the service root's links to links and bytes until the func it returns
// restores them.
func LowerRootCaps(links int, bytes int64) (restore func()) {
	saved := rootCaps
	rootCaps.links, rootCaps.bytes = links, bytes
	return func() { rootCaps = saved }
}

// DirBounds are the bounds an import of a capture directory recording c opens it under.
func DirBounds(c capdir.Capture, lim Limits) capdir.Bounds { return dirBounds(c, lim) }

const AnswerCost = answerCost

// StrictBody is the check of one body against the fault a declaration that covers it names, if any.
var StrictBody = strictBody

// Covering is the declaration that covers an answer.
var Covering = covering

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
