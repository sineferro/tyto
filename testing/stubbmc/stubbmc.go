// SPDX-License-Identifier: BSD-3-Clause

package stubbmc

import (
	"crypto/tls"
	"time"

	"github.com/sineferro/tyto/internal/wire"
)

// Script is everything a stub does.
// Server.Start checks it, and an invalid one is refused there; a Script is not to be changed once New has taken it.
type Script struct {
	Tree        string // a DMTF mockup directory; empty serves no tree, so every unmatched request is a 404
	Auth        *Auth  // nil takes every request without credentials
	Rules       []Rule // the first that matches answers
	Connections []ConnRule
	Refuse      []Window    // while one is open, connections are refused
	Sessions    *Sessions   // nil leaves the session collection to the rules and the tree; needs Auth
	TLS         *TLS        // nil presents one self-signed certificate made for the run
	TreeDelay   []DelayFrom // its From values must rise
	Host        string      // the loopback address it listens on; empty takes one of its own
}

// DelayFrom holds back the status line of each tree answer by Delay, from From after Start on the
// injected clock until the next entry's From.
type DelayFrom struct{ From, Delay time.Duration }

// TLS chooses the certificates the stub presents. Clients are not expected to verify a generated one.
type TLS struct {
	Cert *tls.Certificate // nil: self-signed per run
	Swap *Swap
}

// Swap presents Cert to each connection whose handshake starts once Ordinal-1 requests are in the
// log, or at or after At on the injected clock; exactly one of the two is set.
type Swap struct {
	Cert    *tls.Certificate // nil: a second self-signed certificate
	Ordinal int
	At      time.Duration
}

// EventKind names a connection event.
type EventKind string

// The connection events, in the order a connection meets them.
const (
	EventOpen      EventKind = "open"
	EventHandshake EventKind = "handshake"
	EventClose     EventKind = "close"
)

// Side is the end of a connection that closed it.
type Side string

// The ends that can close a connection. Close ending the server counts as the stub.
const (
	SideClient Side = "client"
	SideStub   Side = "stub"
)

// ConnEvent is one entry in the connection-event log, stamped by the injected clock. The fields marked for a kind are
// empty for the others.
type ConnEvent struct {
	ConnID      int
	Kind        EventKind
	At          time.Time
	SNI         string // handshake; empty when the client sent none
	Fingerprint string // handshake; lowercase hex SHA-256 of the presented leaf
	By          Side   // close
}

// Auth is the Basic-auth account the stub accepts. A live session token from the session service is accepted too.
type Auth struct{ User, Password string }

// Fault replaces or cuts short a rule's response. Hang and Reset take no Respond in their rule; the others need one.
type Fault string

const (
	FaultHang              Fault = "hang"                // read the request, never answer
	FaultReset             Fault = "reset"               // reset before the status line
	FaultResetMidBody      Fault = "reset-mid-body"      // the head and the first half of the body (rounded down), then a reset
	FaultCloseAfterHeaders Fault = "close-after-headers" // the head, then a clean close
	FaultCloseInHead       Fault = "close-in-head"       // the head without its blank line, then a clean close
	FaultHangInHead        Fault = "hang-in-head"        // the head without its blank line, then nothing
)

// ConnFault happens to a connection before any request is read, in place of the TLS handshake.
type ConnFault string

const (
	ConnReset   ConnFault = "reset"    // reset right after accept
	ConnTLSFail ConnFault = "tls-fail" // a non-TLS reply to the handshake
	ConnSilent  ConnFault = "silent"   // accept, then nothing
	// ConnTLSAlert answers the hello with a fatal handshake_failure alert, then closes.
	ConnTLSAlert ConnFault = "tls-alert"
	// ConnCloseInHandshake reads the hello, then closes cleanly.
	ConnCloseInHandshake ConnFault = "close-in-handshake"
)

// ConnRule gives the connection accepted Ordinal-th (from 1) a fault.
type ConnRule struct {
	Ordinal int
	Fault   ConnFault
}

// Window is a span of injected-clock time, From after Start, lasting For, in which the stub refuses connections.
// Connections already open are not touched.
type Window struct{ From, For time.Duration }

// Sessions configures the built-in session service, which the script's Auth gates: a create takes that account's
// UserName and Password and answers a token, and a rule that matches a session request takes it first.
type Sessions struct {
	Idle     time.Duration // a session unused for this long, on the injected clock, is gone; 0 never expires
	Cap      *int          // nil is no cap; else at least 1, and Refusal is required
	Location SessionLocation
	Refusal  *Respond // the answer to a create past Cap; it takes no timing
	Delete   SessionDelete
}

// SessionLocation is the form of a new session's Location header.
type SessionLocation string

// The forms of a Location header: the path alone, or an https URL on the stub's own address.
const (
	LocationPath     SessionLocation = "path"
	LocationAbsolute SessionLocation = "absolute"
)

// SessionDelete is how the service answers a DELETE of a live session.
type SessionDelete string

// The answers to a DELETE of a live session.
const (
	DeleteOK   SessionDelete = "ok"   // 204, session removed
	DeleteFail SessionDelete = "fail" // 500, session kept
	DeleteHang SessionDelete = "hang" // never answered
)

// Trickle sends a body Bytes at a time: the first piece with the head, then one every Every on the injected clock.
type Trickle struct {
	Bytes int
	Every time.Duration
}

// Rule scripts the answer to the requests that match. It holds a Respond, which a Fault may cut short; or a Fault of
// Hang or Reset alone, which takes no Respond; or a Raw; or a Func. The loader and Server.Start refuse any other mix.
type Rule struct {
	Match   Match
	Respond Respond
	Fault   Fault
	Raw     *Raw // set from Go alone: a script cannot hold arbitrary bytes
	// Func answers each request the rule takes, in place of Respond, from the request as logged. It is set from Go
	// alone, takes no Respond, Raw or Fault, and runs outside the server's lock, so it may drive the injected clock. It
	// runs on the request's connection, and so concurrently for requests on several: it must be safe for that.
	Func   func(Entry) Respond
	NoAuth bool // answer without credentials
}

// Raw is an answer sent byte for byte, which a Respond cannot be: the wire writer refuses a malformed
// head. The stub cannot know where such an answer ends, so End says what follows it.
type Raw struct {
	Bytes []byte
	End   RawEnd
}

// RawEnd is what a raw answer's connection does once its bytes are sent.
type RawEnd string

const (
	RawKeep    RawEnd = "keep"    // serves the next request
	RawClose   RawEnd = "close"   // a clean close
	RawReset   RawEnd = "reset"   // a reset
	RawHang    RawEnd = "hang"    // nothing more, until the client hangs up
	RawEndless RawEnd = "endless" // the bytes again and again, until the client hangs up
)

// Match selects requests. An empty Method, Path or Query matches any. Path is a path.Match pattern against the
// target's path, so * does not cross a slash; Method and Query match exactly. Ordinal, from 1, selects the nth request
// the rule matches that the credentials let in, and 0 any. The assertion helpers ignore Ordinal, and refuse a Path that
// is not a valid pattern, which would match nothing and let an assertion hold for nothing.
type Match struct {
	Method, Path, Query string
	Ordinal             int
	Headers             []wire.Header // each must be present: name without case, value exact
}

// Respond is sent byte for byte. Status is required, and the wire writer refuses a malformed head; Raw sends one the
// writer would not. YAML gives the body as body or bodyFile, never both.
type Respond struct {
	Status  int
	Reason  string
	Headers []wire.Header
	Body    []byte
	Delay   time.Duration // before the status line, waited on the injected clock
	Trickle *Trickle
	Repeat  time.Duration // send the body again every Repeat, until the client hangs up or the server closes
}

// Entry is one logged request, refused ones included. The body fields grow while the client is still sending, and a
// snapshot from Log holds what had arrived when it was taken.
type Entry struct {
	ConnID     int
	Method     string
	Target     string // the request target as sent, query included
	Headers    []wire.Header
	BodyLen    int
	BodySHA256 string    // set once the body has been read
	Arrived    time.Time // when the head arrived
	FirstByte  time.Time // when the first body byte arrived; BodyLen grows from then
}

// Req is one expected request for Exactly: method and raw target, the query included.
type Req struct{ Method, Target string }
