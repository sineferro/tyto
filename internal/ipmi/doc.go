// SPDX-License-Identifier: BSD-3-Clause

// Package ipmi reads and writes the datagrams of IPMI over LAN, as the IPMI v2.0 specification (revision 1.1) lays them
// out, and holds the crypto of an RMCP+ session. A managed system and a remote console share it: both read with Decode.
//
// Decode takes a datagram apart as far as it can without a key. A datagram of a session is then opened by the Cipher
// that the session's Handshake gave. Of IPMI 1.5 only the framing of a message outside a session is here, since a console
// asks for a channel's authentication capabilities that way before it opens an RMCP+ session; a 1.5 session is not.
//
// Every read is bounded by its input, which Decode bounds in turn, and a length that does not account for every byte is
// refused. Reserved bits and fields are written as zero and ignored when read. Every refusal wraps one of the package's
// errors and may name the rule that was broken, in fixed words: it holds no byte and no number of the input, since the
// input may hold a credential. Keys never show in an error or a printed value.
//
// The package reads no clock and no source of randomness. The caller gives each random number, initialization vector and
// session id, so the same inputs make the same bytes.
package ipmi

import (
	"errors"
	"fmt"
)

var (
	// ErrTooLong refuses a datagram longer than the limit it is read under.
	ErrTooLong = errors.New("ipmi: datagram over the limit")
	// ErrMalformed refuses bytes that break a rule of their format.
	ErrMalformed = errors.New("ipmi: malformed")
	// ErrUnserved refuses what the specification defines, or leaves to others to define, and this package does not speak:
	// an RMCP class or acknowledgement, an ASF message, an IPMI 1.5 session, a payload type or an algorithm.
	ErrUnserved = errors.New("ipmi: not served")
	// ErrNameLength refuses a user name longer than the specification allows, or than the length stated for it.
	ErrNameLength = errors.New("ipmi: user name length")
	// ErrKeyLength refuses a password or BMC key longer than the specification allows.
	ErrKeyLength = errors.New("ipmi: key too long")
	// ErrProtection refuses a packet that is not authenticated and encrypted exactly as its session's cipher suite says.
	ErrProtection = errors.New("ipmi: packet not protected as its session")
	// ErrIntegrity refuses an authentication code that is not the one the keys give.
	ErrIntegrity = errors.New("ipmi: authentication code does not match")
	// ErrSequence refuses a session sequence number that is outside the window, was seen before, is zero, or has no
	// window to be judged by.
	ErrSequence = errors.New("ipmi: sequence number refused")
	// ErrValue refuses to write a value that its field or a datagram cannot carry, or that is not the caller's to set.
	ErrValue = errors.New("ipmi: value does not fit its field")
)

// malformed and unserved name the rule broken, in fixed words that never come from the input.
func malformed(rule string) error { return fmt.Errorf("%w: %s", ErrMalformed, rule) }

func unserved(what string) error { return fmt.Errorf("%w: %s", ErrUnserved, what) }
