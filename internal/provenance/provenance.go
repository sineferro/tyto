// SPDX-License-Identifier: BSD-3-Clause

// Package provenance names the content of a roost that something was served, checked or judged on: its digest, and beside it
// an opaque label of its revision.
package provenance

import "strings"

// maxRevision is the most bytes of a revision label.
const maxRevision = 128

// ValidRevision says whether label may stand beside a roost's digest as its revision label: at most 128 bytes of
// printable ASCII, with no space. The empty label is none. Nothing is read into it.
func ValidRevision(label string) bool {
	return len(label) <= maxRevision && !strings.ContainsFunc(label, func(c rune) bool { return c <= ' ' || c > '~' })
}

// Line is the line that names a roost's content: its digest, and its revision label after it where it has one.
func Line(digest, revision string) string {
	if revision == "" {
		return "roost " + digest
	}
	return "roost " + digest + " revision " + revision
}
