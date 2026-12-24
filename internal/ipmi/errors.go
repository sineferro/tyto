// SPDX-License-Identifier: BSD-3-Clause

package ipmi

import "errors"

// What is wrong with bytes read, or with a value to be written, here and in internal/rmcp.
var (
	// ErrMalformed refuses bytes that break a rule of their format.
	ErrMalformed = errors.New("ipmi: malformed")
	// ErrUnserved refuses what the specification defines, or leaves to others to define, and tyto does not speak:
	// an RMCP class or acknowledgement, an ASF message, an IPMI 1.5 session, a payload type or an algorithm.
	ErrUnserved = errors.New("ipmi: not served")
	// ErrValue refuses to write a value that its field or a datagram cannot carry, or that is not the caller's to set.
	ErrValue = errors.New("ipmi: value does not fit its field")
)
