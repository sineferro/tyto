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

// What is wrong with a request of the user, channel, chassis and OEM commands, beyond its form.
var (
	ErrEnded        = errors.New("ipmi: the session that asks has ended")
	ErrLevel        = errors.New("ipmi: the session that asks is below the level of the command")
	ErrBusy         = errors.New("ipmi: the controller takes no write now")
	ErrState        = errors.New("ipmi: refused in the present state")
	ErrGone         = errors.New("ipmi: what would hold the value is gone")
	ErrRange        = errors.New("ipmi: no such user id")
	ErrNoUser       = errors.New("ipmi: no user of that id")
	ErrLength       = errors.New("ipmi: a value of another size")
	ErrField        = errors.New("ipmi: a value that the controller does not take")
	ErrSamePassword = errors.New("ipmi: the password is the one the user has")
	ErrPassword     = errors.New("ipmi: not the password of the user")
	ErrPasswordSize = errors.New("ipmi: not the size that the password was set with")
	ErrInProgress   = errors.New("ipmi: parameters are being set already")
	ErrFull         = errors.New("ipmi: the event log is full")
	// ErrGuard refuses an act of an OEM command while the host is not as the command needs it.
	ErrGuard = errors.New("ipmi: the host is not in the state that the command is for")
)
