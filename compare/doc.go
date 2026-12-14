// SPDX-License-Identifier: BSD-3-Clause

// Package compare is tyto roost compare: it serves the primary capture of each set of a roost as tyto serve serves it,
// but with the node's time held at the instant the capture shows, captures the served node with tyto's own capture, and
// holds what that capture read to the capture the node was built from. That instant is the capture's start, or the
// latest metric report entry Timestamp it holds where that is later. It proves that what tyto serves equals what was
// captured, and nothing about the hardware.
//
// Diff is the comparison, the one the node's own round-trip tests use. A difference names a resource's path, a class and,
// for a header or a body, the header's name or a JSON pointer; it never carries a value of either side.
package compare
