// SPDX-License-Identifier: BSD-3-Clause

// Package capture is tyto capture: it crawls a BMC's Redfish service into a capture directory, read-only toward the BMC,
// and sanitizes the result.
//
// Main runs one capture from the flags it is given. The crawl is bounded by caps on requests, runtime, bodies, links and
// log pages, and a run that hits one ends partial, which a later run resumes. The raw capture is written marked UNSANITIZED
// where git ignores it and is never served; the sanitizer takes the marker off only when its scan finds nothing. The
// run logs out on every exit path. Exits are the shared codes plus those in Exits, as the command's help lists them.
package capture
