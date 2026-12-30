// SPDX-License-Identifier: BSD-3-Clause

package ipmitable

import (
	"github.com/sineferro/libhootl/net/rmcp"
	"github.com/sineferro/roost/ipmi"
)

// SOLSettings are how a controller serves serial over LAN.
type SOLSettings struct {
	InProgress bool // the parameters are being set
	Enabled    bool // it may be activated
	// Level is the lowest level of a session that may activate it, from user to OEM.
	Level rmcp.Privilege
	// Accumulate is how long characters wait for more before they are sent, in ipmi.SOLAccumulateUnit and never 0, unless they
	// are Threshold, which is not 0 either.
	Accumulate, Threshold uint8
	// Retries is how often a packet that is not acknowledged is sent again, up to ipmi.MaxSOLRetries, and RetryInterval how
	// long each time waits, in ipmi.SOLRetryUnit.
	Retries, RetryInterval uint8
}

// Valid says whether a controller may serve it so.
func (s SOLSettings) Valid() bool {
	return s.Level >= rmcp.PrivilegeUser && s.Level <= rmcp.PrivilegeOEM && s.Accumulate != 0 && s.Threshold != 0 &&
		s.Retries <= ipmi.MaxSOLRetries
}
