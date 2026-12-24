// SPDX-License-Identifier: BSD-3-Clause

package rmcp

import (
	"errors"
	"fmt"

	"github.com/sineferro/tyto/internal/ipmi"
)

// What is wrong with a datagram, or with the values and keys that one is made of, beside what internal/ipmi refuses.
var (
	// ErrTooLong refuses a datagram longer than the limit it is read under.
	ErrTooLong = errors.New("ipmi: datagram over the limit")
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
)

// malformed and unserved name the rule broken, in fixed words that never come from the input.
func malformed(rule string) error { return fmt.Errorf("%w: %s", ipmi.ErrMalformed, rule) }

func unserved(what string) error { return fmt.Errorf("%w: %s", ipmi.ErrUnserved, what) }
