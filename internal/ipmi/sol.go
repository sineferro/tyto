// SPDX-License-Identifier: BSD-3-Clause

package ipmi

// The units of the times of serial over LAN, in nanoseconds as time.Duration has them, and the most of its retries.
const (
	SOLAccumulateUnit = 5_000_000
	SOLRetryUnit      = 10_000_000
	MaxSOLRetries     = 7
)
