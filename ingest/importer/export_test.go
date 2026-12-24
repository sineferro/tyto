// SPDX-License-Identifier: BSD-3-Clause

package importer

import "github.com/sineferro/tyto/internal/format/capdir"

// DirBounds are the bounds an import of a capture directory recording c opens it under.
func DirBounds(c capdir.Capture, lim Limits) capdir.Bounds { return dirBounds(c, lim) }

const AnswerCost = answerCost

// RootLinks and RootLinkBytes are the importer's own caps on the service root's links.
const RootLinks, RootLinkBytes = linkCap, linkByteCap

// StrictBody is the check of one body against the fault a declaration that covers it names, if any.
var StrictBody = strictBody

// Covering is the declaration that covers an answer.
var Covering = covering
