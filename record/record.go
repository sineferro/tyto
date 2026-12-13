// SPDX-License-Identifier: BSD-3-Clause

package record

import (
	"context"
	"crypto/x509"
	"io"
	"net"
	"net/url"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/atrest"
)

// Limits bound what a run stores of the bodies it relays; a zero field takes its DefaultLimits value. They
// never bound what is relayed.
type Limits struct {
	Body   int64 // the most bytes stored of one body
	Stored int64 // the most body bytes stored over the run
}

// DefaultLimits are a run's limits when none are given. Whatever they are, the trace and its sidecars together are
// held to what verify takes.
var DefaultLimits = Limits{Body: 64 << 20, Stored: 4 << 30}

const (
	// MaxUploadURIs is how many upload targets a run learns from the service's answers.
	MaxUploadURIs = 16
	// MaxTokens is how many identifiers a run numbers; one past them is templated {id}, unnumbered.
	MaxTokens = 1 << 16
	// DefaultMaxAuthFailures is how many refused logins a run lets through when none is given.
	DefaultMaxAuthFailures = 2
	// MaxRoleMembers is how many account members the role read fetches before it gives up.
	MaxRoleMembers = 64
	// MaxRoleBody is the most bytes the role read takes of one answer.
	MaxRoleBody = 1 << 20
	// DefaultDrain is how long a stop lets requests in flight run when no drain is given.
	DefaultDrain = 300 * time.Second
	// DefaultQueue is how many lines may wait for the writer when no queue is given.
	DefaultQueue = 1024
	// WriterGrace is how long the writer is given, past the drain's deadline or the cut, to finish the trace.
	WriterGrace = 5 * time.Second
)

// Mode is how a run treats what it relays. Only local is built; service is refused at start.
type Mode string

const (
	ModeLocal   Mode = "local"
	ModeService Mode = "service"
)

// Intent is what the operator declares a run will do to the BMC.
type Intent string

const (
	IntentReadOnly Intent = "read-only"
	IntentWrite    Intent = "write"
)

// Proxy is one recording run in local mode: a loopback listener relaying to Upstream, recording into Out.
type Proxy struct {
	Listen   string   // host:port on loopback; port 0 takes a free one
	Upstream *url.URL // https://host[:port] of the BMC
	Label    string
	Clock    clock.Clock
	Out      atrest.Dir
	// RootCAs verify the upstream's certificate; nil is the system store.
	RootCAs *x509.CertPool
	// InsecureUpstream takes the upstream's certificate unverified.
	InsecureUpstream bool
	// Dial opens every upstream connection; nil dials TCP.
	Dial func(ctx context.Context, network, addr string) (net.Conn, error)
	// PathRules are patterns a path segment is templated by, besides the default ones.
	PathRules []string
	Limits    Limits
	// Mode is empty or ModeLocal; anything else is refused at start.
	Mode Mode
	// Intent must be given.
	Intent Intent
	// MaxAuthFailures is how many refused logins end the forwarding of credentials; zero is
	// DefaultMaxAuthFailures.
	MaxAuthFailures int
	// Drain is how long requests in flight may run on once the run is told to stop; zero is DefaultDrain.
	Drain time.Duration
	// Cut, once closed, ends at once what the drain has left, as a second signal does.
	Cut <-chan struct{}
	// Abort, once closed after Cut, ends the run at once, as a third signal does, whatever it still waits for.
	Abort <-chan struct{}
	// Log is where the run writes its own log; nil discards it.
	Log io.Writer
	// Queue is how many lines may wait for the writer; zero is DefaultQueue.
	Queue int
	// Debug writes a debug log, DebugFile, into Out: an event for each exchange recorded, by seq, conn and status.
	Debug bool
}

// DebugFile is the debug log's name in the output directory.
const DebugFile = "debug.jsonl"
