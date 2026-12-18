// SPDX-License-Identifier: BSD-3-Clause

package ipmi

// SOL is a packet of the serial over LAN payload, in either direction.
type SOL struct {
	Sequence uint8 // 1 to 15, and 0 for a packet that is not acknowledged
	// Acked is the sequence number of the packet that this one answers, 0 for none, and Accepted how many of its characters
	// were taken.
	Acked, Accepted uint8
	// Status is SOLNACK with the bits of a status from the controller, or with those of an operation from a console.
	Status uint8
	Data   []byte
}

// SOLNACK is the bit of SOL.Status that refuses the packet of the number Acked, in whole or past the characters accepted.
const SOLNACK uint8 = 1 << 6

// The bits of SOL.Status in a packet from the controller.
const (
	SOLUnavailable  uint8 = 1 << 5 // the host takes no characters, as it is off
	SOLDeactivating uint8 = 1 << 4
	SOLOverrun      uint8 = 1 << 3 // characters before this packet's were lost
)

// The bits of SOL.Status in a packet from a console that the controller has a use for. The others are of lines that the
// host's console does not have: its ring indicator, a break, CTS, DCD with DSR, and what was typed and is not sent yet.
const SOLFlushOutbound uint8 = 1 << 0

const (
	solHeader = 4
	// MaxSOL is the most bytes of a SOL payload, of which MaxSOLData are characters: both are told in one byte.
	MaxSOL     = 0xff
	MaxSOLData = MaxSOL - solHeader
)

// ParseSOL reads a payload. What it gives shares the memory of b. It takes no notice of the reserved bits.
func ParseSOL(b []byte) (SOL, error) {
	if len(b) < solHeader {
		return SOL{}, malformed("SOL payload length")
	}
	return SOL{Sequence: b[0] & 0x0f, Acked: b[1] & 0x0f, Accepted: b[2], Status: b[3], Data: b[solHeader:]}, nil
}

// MarshalBinary writes the payload.
func (p SOL) MarshalBinary() ([]byte, error) {
	if p.Sequence > 0x0f || p.Acked > 0x0f {
		return nil, ErrValue
	}
	return append([]byte{p.Sequence, p.Acked, p.Accepted, p.Status}, p.Data...), nil
}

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
