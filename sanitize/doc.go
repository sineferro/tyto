// SPDX-License-Identifier: BSD-3-Clause

// Package sanitize makes raw output safe to share: tyto capture sanitize, tyto capture verify and tyto record sanitize.
//
// Main and Paired rewrite a capture directory, a recorded trace or an exporter's metrics file, with rule files that class
// each property by name, so that identifiers get one stable pseudonym across the files of a run, and write a report beside
// the output. The output stays marked UNSANITIZED until the residual scan, which Verify runs alone on any finished output,
// finds nothing; a finding is reported by location and class, never by value. A key and the identity map hold the
// originals and stay with the operator.
package sanitize
