// SPDX-License-Identifier: BSD-3-Clause

package ipmi

import (
	"time"

	"github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/view/fault"
)

// FaultKind is what a protocol fault does to a request it applies to.
type FaultKind string

const (
	FaultLatency FaultKind = "ipmi-latency" // the request waits for Delay, and is then carried out and answered
	FaultDrop    FaultKind = "ipmi-drop"    // it is carried out, and its answer is lost
	FaultCode    FaultKind = "ipmi-code"    // it is not carried out: the answer is Code and no data
	// FaultTruncate carries it out, and cuts its answer after Bytes bytes of data, or short of its completion code where it
	// has no data. The message that is left has a checksum of its own and goes in a packet like any other.
	FaultTruncate FaultKind = "ipmi-truncate"
	// FaultExpire ends the session that the request came in, so that it is neither carried out nor answered. It matches no
	// request outside a session.
	FaultExpire FaultKind = "ipmi-expire"
)

// Fault is one protocol fault: what it does and what it matches. It matches a request, which the messages of a login and a
// ping are not.
type Fault struct {
	Kind FaultKind
	// NetFn is a request's network function, and Command its command of that function; nil matches any.
	NetFn, Command *uint8
	Probability    float64 // of a match applying, in (0, 1]
	Count          int     // the most times it applies; 0 for no limit
	// After and For are its window, from when it was added; For 0 leaves it open.
	After, For time.Duration
	Delay      time.Duration // FaultLatency
	Code       uint8         // FaultCode
	Bytes      int           // FaultTruncate
}

// Rule is when f applies.
func (f Fault) Rule() fault.Rule {
	return fault.Rule{Probability: f.Probability, Count: f.Count, After: f.After, For: f.For}
}

// Clone is f with numbers of its own.
func (f Fault) Clone() fault.Fault {
	own := func(n *uint8) *uint8 {
		if n == nil {
			return nil
		}
		return new(*n)
	}
	f.NetFn, f.Command = own(f.NetFn), own(f.Command)
	return f
}

// Valid says whether f is one the engine can apply: each field in range, and only its own kind's set. A command is one of a
// network function, so that it is matched only with that.
func (f Fault) Valid() bool {
	if !f.Rule().Valid() || f.NetFn != nil && !ipmi.IsRequest(*f.NetFn) || f.NetFn == nil && f.Command != nil ||
		f.Kind != FaultLatency && f.Delay != 0 || f.Kind != FaultCode && f.Code != 0 ||
		f.Kind != FaultTruncate && f.Bytes != 0 {
		return false
	}
	switch f.Kind {
	case FaultLatency:
		return f.Delay > 0 && f.Delay <= fault.MaxDelay
	case FaultTruncate:
		return f.Bytes >= 0 && f.Bytes <= maxData
	case FaultDrop, FaultCode, FaultExpire:
		return true
	}
	return false
}

// Matches says whether f matches a request of the command, which came in a session or in none.
func (f Fault) Matches(c Command, inSession bool) bool {
	return (inSession || f.Kind != FaultExpire) &&
		(f.NetFn == nil || *f.NetFn == c.NetFn) && (f.Command == nil || *f.Command == c.Number)
}
