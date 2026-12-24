// SPDX-License-Identifier: BSD-3-Clause

// Package clients drives a node with the clients its consumers use, built at pinned versions, and with a roost's own
// tools.
//
// A roost's own tool runs in a process group of its own. Its timeout or the caller's cancellation kills the group
// whole, and so does the run's end, so that a child the tool left behind dies with it. A process that leaves the group
// with setsid is not stopped. What a tool or its build writes to disk is bounded by its time alone.
package clients
