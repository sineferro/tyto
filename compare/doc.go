// SPDX-License-Identifier: BSD-3-Clause

// Package compare is tyto roost compare: it serves the primary capture of each set of a roost as tyto serve serves it,
// but with the node's time held at the first whole second past the instant the capture shows, captures the served node
// with tyto's own capture, and holds what that capture read to the capture the node was built from. The instant is the
// capture's start, or the latest metric report entry Timestamp it holds where that is later. On that second the machine
// has sampled every signal the tree states, once: a node that has sampled none shows what was captured whatever the
// tree states. What only a draw or the time moves is stilled for that sample: a signal that draws, and one that reads
// it, reads as captured, and a count stands. A draw whose range cannot give what was captured is a difference of its own.
// It proves that what tyto serves equals what was captured, and nothing about the hardware.
//
// Diff is the comparison, the one the node's own round-trip tests use. A difference names a resource's path, a class and,
// for a header or a body, the header's name or a JSON pointer; it never carries a value of either side. Outside alone
// names the tree's hardware file, and the definition in it.
package compare
