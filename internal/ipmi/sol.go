// SPDX-License-Identifier: BSD-3-Clause

package ipmi

// SOLSettings are how a controller serves serial over LAN.
type SOLSettings struct {
	InProgress bool // the parameters are being set
	Enabled    bool // it may be activated
	// Level is the lowest level of a session that may activate it, from user to OEM.
	Level Privilege
	// Accumulate is how long characters wait for more before they are sent, in SOLAccumulateUnit and never 0, unless they are
	// Threshold, which is not 0 either.
	Accumulate, Threshold uint8
	// Retries is how often a packet that is not acknowledged is sent again, up to MaxSOLRetries, and RetryInterval how long each
	// time waits, in SOLRetryUnit.
	Retries, RetryInterval uint8
}

// The units of the times of SOLSettings, in nanoseconds as time.Duration has them, and the most of its retries.
const (
	SOLAccumulateUnit = 5_000_000
	SOLRetryUnit      = 10_000_000
	MaxSOLRetries     = 7
)

// Valid says whether a controller may serve it so.
func (s SOLSettings) Valid() bool {
	return s.Level >= PrivilegeUser && s.Level <= PrivilegeOEM && s.Accumulate != 0 && s.Threshold != 0 &&
		s.Retries <= MaxSOLRetries
}
