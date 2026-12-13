// SPDX-License-Identifier: BSD-3-Clause

// Package clients sends what the consumers of a node send, from tyto's own client code: the bound request list,
// command by command, each in its own session.
//
// A roost's own tool runs in a process group of its own. Its timeout or the caller's cancellation kills the group
// whole, and so does the run's end, so that a child the tool left behind dies with it. A process that leaves the group
// with setsid is not stopped. What a tool or its build writes to disk is bounded by its time alone.
package clients
