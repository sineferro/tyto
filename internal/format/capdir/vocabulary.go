// SPDX-License-Identifier: BSD-3-Clause

package capdir

import (
	"slices"

	"github.com/sineferro/tyto/internal/exit"
)

// Phase is what a request line was sent for.
type Phase string

const (
	PhaseSession Phase = "session" // the login, the logout and the session collection
	PhaseHost    Phase = "host"    // the host's power state
	PhaseCrawl   Phase = "crawl"
	PhaseProbe   Phase = "probe"
	PhaseHealth  Phase = "health" // a read to learn whether the BMC is well, or still takes the credentials
	PhasePass2   Phase = "pass2"  // the second pass
)

var phases = []Phase{PhaseSession, PhaseHost, PhaseCrawl, PhaseProbe, PhaseHealth, PhasePass2}

// Action is what the crawl did with a link.
type Action string

const (
	ActionFetched   Action = "fetched"
	ActionAlias     Action = "alias" // another spelling of a key already fetched
	ActionFragment  Action = "fragment"
	ActionExternal  Action = "external"
	ActionSkipped   Action = "skipped" // for a Rule
	ActionCapped    Action = "capped"
	ActionUnfetched Action = "unfetched" // queued, and the run stopped first
)

var actions = []Action{ActionFetched, ActionAlias, ActionFragment, ActionExternal, ActionSkipped, ActionCapped,
	ActionUnfetched}

// Rule is why a skipped link was skipped.
type Rule string

const (
	RuleAction     Rule = "action"
	RuleSSE        Rule = "sse"
	RuleUpload     Rule = "upload"
	RuleAttachment Rule = "attachment"
	RuleImage      Rule = "image"
	RuleURI        Rule = "uri"
	RuleSession    Rule = "session"
	RuleOutside    Rule = "outside"
	RuleRedacted   Rule = "redacted" // read back from a body as written, it holds a redaction: a resume cannot know it
)

var rules = []Rule{RuleAction, RuleSSE, RuleUpload, RuleAttachment, RuleImage, RuleURI, RuleSession, RuleOutside,
	RuleRedacted}

// Outcome is how a probe went.
type Outcome string

const (
	OutcomeSent          Outcome = "sent"
	OutcomeNotApplicable Outcome = "not-applicable" // the BMC offered nothing to aim it at
	OutcomeUnsent        Outcome = "unsent"         // the run stopped first
	OutcomeInterrupted   Outcome = "interrupted"    // a run was killed with it in flight
)

var outcomes = []Outcome{OutcomeSent, OutcomeNotApplicable, OutcomeUnsent, OutcomeInterrupted}

// ProbeID names a catalogue probe. The catalogue's order is ProbeIDs'.
type ProbeID string

const (
	ProbeSelectID          ProbeID = "select-id"
	ProbeTopSkip           ProbeID = "top-skip"
	ProbeOnly              ProbeID = "only"
	ProbeUnknownPath       ProbeID = "unknown-path"
	ProbeUnknownChassis    ProbeID = "unknown-chassis"
	ProbeNoCredentials     ProbeID = "no-credentials"
	ProbeInvalidToken      ProbeID = "invalid-token"
	ProbeRootNoCredentials ProbeID = "root-no-credentials" //nolint:gosec // a probe name, no credential
	ProbeRootIfNoneMatch   ProbeID = "root-if-none-match"
	ProbeSensorsExpand1    ProbeID = "sensors-expand-1"
	ProbePortsExpand2      ProbeID = "ports-expand-2"
	ProbeProcessorExpand3  ProbeID = "processor-expand-3"
)

var probeIDs = []ProbeID{ProbeSelectID, ProbeTopSkip, ProbeOnly, ProbeUnknownPath, ProbeUnknownChassis, ProbeNoCredentials,
	ProbeInvalidToken, ProbeRootNoCredentials, ProbeRootIfNoneMatch, ProbeSensorsExpand1, ProbePortsExpand2,
	ProbeProcessorExpand3}

// ProbeIDs is the probe catalogue in the order it is sent, which is the order of probes.jsonl.
func ProbeIDs() []ProbeID { return slices.Clone(probeIDs) }

// Stop is how a run ended.
type Stop string

const (
	StopComplete      Stop = "complete"
	StopMaxRequests   Stop = "max-requests"
	StopMaxRuntime    Stop = "max-runtime"
	StopSignal        Stop = "signal"
	StopWriteError    Stop = "write-error" // the output could not be written
	StopMaxLinks      Stop = "max-links"
	StopMaxLog        Stop = "max-log"    // requests.jsonl reached its line bound
	StopMaxBodies     Stop = "max-bodies" // the capture's bodies reached their bound in total
	StopMaxLine       Stop = "max-line"   // an answer's head would take its line past the line bound
	StopUnreachable   Stop = "unreachable"
	StopPin           Stop = "pin" // the leaf certificate was refused: not the one pinned, or not trusted
	StopAuth          Stop = "auth"
	StopPolicy        Stop = "policy"
	StopUnhealthy     Stop = "unhealthy"      // health checks failed in a row
	StopUnhealthyTime Stop = "unhealthy-time" // the BMC was unhealthy for too long in all
)

// StopKilled marks, in a journal's run list, a run that never wrote its stop. No run gives it, so capture.json
// never holds it and its exit is Internal.
const StopKilled Stop = "killed"

// The exit codes a capture adds to the shared ones (package exit).
const (
	ExitPartial exit.Kind = 10 // the capture stopped before it was whole, for any stop but those below
	ExitAuth    exit.Kind = 11 // the BMC refused the credentials
	ExitLogout  exit.Kind = 12 // a session was left behind, or its logout was not confirmed
)

// stopExit is the one table from a stop to the exit code it gives. A run whose output cannot be written before its
// login ends Internal, not as write-error says.
var stopExit = map[Stop]exit.Kind{
	StopComplete: exit.OK, StopMaxRequests: ExitPartial, StopMaxRuntime: ExitPartial, StopSignal: ExitPartial,
	StopWriteError: ExitPartial, StopMaxLinks: ExitPartial, StopMaxLog: ExitPartial, StopMaxBodies: ExitPartial,
	StopMaxLine: ExitPartial, StopUnreachable: exit.Unreachable, StopPin: exit.Unreachable, StopAuth: ExitAuth,
	StopPolicy: exit.Policy, StopUnhealthy: ExitPartial, StopUnhealthyTime: ExitPartial,
}

// stopOrder lists the stops as the format lists them.
var stopOrder = []Stop{StopComplete, StopMaxRequests, StopMaxRuntime, StopSignal, StopWriteError, StopMaxLinks, StopMaxLog,
	StopMaxBodies, StopMaxLine, StopUnreachable, StopPin, StopAuth, StopPolicy, StopUnhealthy, StopUnhealthyTime}

// Stops lists every stop a run gives.
func Stops() []Stop { return slices.Clone(stopOrder) }

// known says whether s is a stop a run gives.
func (s Stop) known() bool {
	_, ok := stopExit[s]
	return ok
}

// Exit is the exit code of a run that stopped as s says. A word that is no stop is Internal.
func (s Stop) Exit() exit.Kind {
	if k, ok := stopExit[s]; ok {
		return k
	}
	return exit.Internal
}
