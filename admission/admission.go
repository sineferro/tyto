// SPDX-License-Identifier: BSD-3-Clause

// Package admission holds why a node cannot start: one closed set of kinds, each with fixed words and an exit.
package admission

import (
	"errors"

	"github.com/sineferro/roost/program/exit"
)

// Kind is a reason a node refuses to start.
type Kind string

// The kinds of refusal a start makes: those of what it is asked to start on, and those a node makes at its own.
const (
	KindRoost    Kind = "roost"
	KindPlatform Kind = "platform"
	KindBundle   Kind = "bundle"
	KindCapture  Kind = "capture"
	KindFamily   Kind = "family"
	KindRelays   Kind = "relays"
	KindJoin     Kind = "join"
	KindLimits   Kind = "limits"
	KindWrites   Kind = "writes"
	KindModel    Kind = "model"
	KindPin      Kind = "pin"
	// KindScenario is an operator step or scheduled entry of a scenario that names an act the operator API lacks, a body
	// it refuses, or a status it does not answer.
	KindScenario Kind = "scenario"
	// KindReference is a capture the tree lists that does not hold, KindKey a capture that is not the one the
	// tree's sets are keyed by, and KindTemplates a capture that leaves a selected controller's set no answer to model.
	KindReference Kind = "reference"
	KindKey       Kind = "key"
	KindTemplates Kind = "templates"
	// KindTags is a capture whose entry's tags do not hold: its host power or its states are not what the capture shows.
	KindTags Kind = "tags"
	// KindUsers is a tree whose bundles that serve IPMI differ in whose its users are, for a *UsersError.
	KindUsers Kind = "users"
)

// reasons are each kind's words and exit: the one table every refusal is printed and exited from.
var reasons = map[Kind]struct {
	words string
	exit  exit.Kind
}{
	KindRoost:    {"the roost's families do not load", exit.Policy},
	KindPlatform: {"the platform tree does not load", exit.Policy},
	KindBundle:   {"the tree has several bundles: name one", exit.Usage},
	KindCapture:  {"the capture it names is missing or refused", exit.Policy},
	KindJoin:     {"a join's readiness needs a host that boots", exit.Policy},
	KindFamily:   {"the capture's family is not among the profiles", exit.Policy},
	KindRelays: {"the family's profile relays a controller the node does not serve, or none the capture relays",
		exit.Policy},
	KindLimits: {"the family's profile has a negative limit, or a surface trigger or load step waits for more connections " +
		"or sessions than it allows", exit.Policy},
	KindWrites: {"the family's profile gives no form for a write the node must answer", exit.Policy},
	KindModel:  {"the platform cannot model the capture", exit.Policy},
	KindPin:    {"a modelled node judges writes as its family does, so it cannot pin them", exit.Usage},
	KindScenario: {"names an act the operator API does not have, a body it refuses, or a status it does not answer",
		exit.Policy},
	KindReference: {"a capture the platform tree lists does not hold", exit.Policy},
	KindKey:       {"the capture is not the one the tree's sets are keyed by", exit.Policy},
	KindTemplates: {"the capture holds no answer of a controller whose set the tree selects", exit.Policy},
	KindTags:      {"a capture's tags do not hold", exit.Policy},
	KindUsers:     {"the tree's bundles that serve IPMI differ in the ipmi.users of their family", exit.Policy},
}

// Refusal is a refusal to start. Its words are its kind's alone and quote nothing; Unwrap gives the cause. Where is the
// path in the roost's layout that is refused, or empty where it is none.
type Refusal struct {
	Kind  Kind
	Where string
	cause error
}

// Refuse is the refusal of kind k, for cause, which may be nil.
func Refuse(k Kind, cause error) *Refusal { return &Refusal{Kind: k, cause: cause} }

// Error is the kind's words, and "refused" for a kind outside the set.
func (r *Refusal) Error() string {
	if w, ok := reasons[r.Kind]; ok {
		return w.words
	}
	return "refused"
}

// Unwrap is the cause.
func (r *Refusal) Unwrap() error { return r.cause }

// Exit is the exit of a kind: internal for one outside the set.
func (k Kind) Exit() exit.Kind {
	if w, ok := reasons[k]; ok {
		return w.exit
	}
	return exit.Internal
}

// KindOf is the kind of the first refusal in err's chain.
func KindOf(err error) (Kind, bool) {
	var r *Refusal
	if errors.As(err, &r) {
		return r.Kind, true
	}
	return "", false
}
