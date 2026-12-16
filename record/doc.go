// SPDX-License-Identifier: BSD-3-Clause

// Package record is tyto record: a recording proxy that relays a client's Redfish traffic to a BMC and writes what
// passed, in the trace format, into a marked output directory.
//
// Main serves the proxy on a loopback address until it is stopped; the trace is raw, marked UNSANITIZED, and goes
// through the sanitizer before it leaves the machine. Bodies, upload targets, identifiers, queues, client connections
// and the trace itself are bounded, so a BMC that misbehaves cannot exhaust a run, and a stop drains requests in flight
// under a deadline. A line's room in the trace is held once its place in the queue is taken, so the bodies of answers
// after it cannot spend it; at the trace's limit the lines after are lost, counted, and their bodies removed. Verify
// and Summarize check and describe a finished trace, and Shim records the calls of an ipmitool run.
package record
