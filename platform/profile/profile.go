// SPDX-License-Identifier: BSD-3-Clause

package profile

import (
	"slices"
	"time"
)

// From is where a value came from.
type From string

const (
	Capture     From = "capture"
	Manual      From = "manual"
	Emulated    From = "emulated"
	Provisional From = "provisional"
)

// Value is one profile value and its source.
type Value[T any] struct {
	V    T    `yaml:"value"`
	From From `yaml:"from"`
}

// Form is the class of a not-found answer's body.
type Form int

const (
	Page    Form = iota + 1 // the web server's own HTML page
	Empty                   // no body
	Redfish                 // a Redfish error object
)

// String is the form as a family file names it, "none" for one it does not.
func (f Form) String() string {
	switch f {
	case Page:
		return "page"
	case Empty:
		return "empty"
	case Redfish:
		return "redfish"
	}
	return "none"
}

// Envelope is how a family writes a Redfish error body.
type Envelope int

const (
	// Wrapped is a GeneralError whose one extended entry is the message, keys in the family's order.
	Wrapped Envelope = iota + 1
	// Direct is the message's own code, keys sorted, as the relay re-serialises it.
	Direct
)

// String is the envelope as a family file names it.
func (e Envelope) String() string {
	if e == Wrapped {
		return "wrapped"
	}
	return "direct"
}

// Match is how a relay's not-ready answer is told in a capture. The zero value is the default, ByMessageID.
type Match int

const (
	// ByMessageID is a 503 Redfish error bearing the MessageId of the family's not-ready body.
	ByMessageID Match = iota
	// ByStatus is a 503 with no body, which is how a relayed controller answers while it is not ready.
	ByStatus
)

// String is the match as a family file names it.
func (m Match) String() string { return matchNames[m] }

// Errors are how one controller answers what it holds no capture for.
type Errors struct {
	NotFound Value[Form] `yaml:"notFound,omitempty" sourced:"not-found form"` // a path nothing was captured at
	// Members answer an unknown member of a collection, by the collection's type; a type not named leaves it to
	// NotFound.
	Members map[string]Value[Form] `yaml:"members,omitempty" sourced:"{key} member not-found form,omitzero,key=type"`
	// the not-found page where the capture holds none; zero for a controller with no page
	Page     Value[string]   `yaml:"page,omitempty" sourced:"not-found page,bytes"`
	Envelope Value[Envelope] `yaml:"envelope,omitempty" sourced:"error envelope"`
	Code     Value[string]   `yaml:"code,omitempty" sourced:"error code"` // what an error code's name follows: "Base.1.20."
	// MessageID is what an extended message id's name follows; a family file keys it messageId.
	MessageID Value[string] `yaml:"messageId,omitempty" sourced:"message id"`
	// NotAllowed is the message of the answer to a method the resource does not allow, but a DELETE.
	NotAllowed Value[string] `yaml:"notAllowedMessageId,omitempty" sourced:"method not allowed message"`
	// Heads are the head of an error answer in each form, its headers in order, where the capture holds no not-found
	// answer of that form to take it from. The Redfish one also heads the controller's other Redfish errors.
	Heads map[Form]Value[[][]string] `yaml:"heads,omitempty" sourced:"{key} error head"`
}

// Relay is how the exposing controller relays another's tree.
type Relay struct {
	// Skew is how far the relayed Date runs behind the relay's own.
	Skew    Value[time.Duration] `yaml:"skew,omitempty" sourced:"relay date skew"`
	Errors  Errors               `yaml:"errors,omitempty" sourced:"relayed "`  // the relayed controller's
	Queries Queries              `yaml:"queries,omitempty" sourced:"relayed "` // the relayed controller's
	Bodies  Bodies               `yaml:"bodies,omitempty" sourced:"relayed "`  // the relayed controller's
	// NotReady is the body the exposing controller answers the relayed paths with while the relay is shut.
	NotReady Value[string] `yaml:"notReady,omitempty" sourced:"relay not-ready form,fixed=503"`
	// NotReadyMatch is how a captured answer is told to be the relay's not-ready one.
	NotReadyMatch Value[Match] `yaml:"notReadyMatch,omitempty" sourced:"relay not-ready match"`
}

// Answer is an answer a controller gives whole, whatever was asked: its status, its head in order and its body.
type Answer struct {
	Status  int        `yaml:"status,omitempty"`
	Headers [][]string `yaml:"headers,omitempty"` // each [name, value]
	Body    string     `yaml:"body,omitempty"`
}

// Sessions are how a controller authenticates its clients and keeps their sessions.
type Sessions struct {
	Cap Value[int] `yaml:"cap,omitempty" sourced:"session cap"` // the most live sessions
	// Timeout is how long a session may idle where the capture holds no usable SessionTimeout.
	Timeout Value[time.Duration] `yaml:"timeout,omitempty" sourced:"session timeout where none is captured"`
	// missing, bad or expired credentials
	Unauthorized Value[Answer] `yaml:"unauthorized,omitempty" sourced:"unauthorised form"`
	// a session create with wrong credentials
	LoginRefused Value[Answer] `yaml:"loginRefused,omitempty" sourced:"login refusal form"`
	// a session create while the table is full
	Full Value[Answer] `yaml:"full,omitempty" sourced:"session table full form"`
	// a request body that is not what the request needs
	Malformed Value[Answer] `yaml:"malformed,omitempty" sourced:"malformed body form"`
	// a request the credentials' role may not make
	Forbidden Value[Answer] `yaml:"forbidden,omitempty" sourced:"forbidden form"`
	// DeleteOwnAccount lets an account be deleted by a request that is logged in as it, which is refused with the forbidden
	// form where it is not set.
	DeleteOwnAccount Value[bool] `yaml:"deleteOwnAccount,omitempty" sourced:"own account deletable"`
	// NotFound answers a session that is not live; zero answers it as any path not found.
	NotFound Value[Answer] `yaml:"notFound,omitempty" sourced:"session not-found form"`
	Logout   Value[Answer] `yaml:"logout,omitempty" sourced:"logout form"`       // a session logged out
	Session  Value[Named]  `yaml:"session,omitempty" sourced:"session resource"` // what a session resource is typed and named
	Token    Value[Token]  `yaml:"token,omitempty" sourced:"token form"`         // how a token is printed
	// Collection is the session collection's body where the capture holds none, its members left to the live list.
	Collection Value[string] `yaml:"collection,omitempty" sourced:"session collection where none is captured,bytes"`
}

// Named is a resource's @odata.type and Name.
type Named struct{ Type, Name string }

// Token is the printed form of a session token: Length characters of Alphabet.
type Token struct {
	Alphabet string `yaml:"alphabet,omitempty"`
	Length   int    `yaml:"length,omitempty"`
}

// Listener bounds what a listener's clients can hold; a zero value takes the listener's own default.
type Listener struct {
	// open connections
	Conns Value[int] `yaml:"conns,omitempty" sourced:"listener connection cap,zero=left out"`
	// how long a socket may wait on its client
	Guard Value[time.Duration] `yaml:"guard,omitempty" sourced:"listener socket guard,zero=left out"`
}

// Profile is one controller level's protocol profile.
type Profile struct {
	Errors  Errors  `yaml:"errors,omitempty"`
	Queries Queries `yaml:"queries,omitempty"`
	// Relays are how the exposing controller relays each other controller's tree, by the relayed controller's id.
	Relays   map[string]Relay `yaml:"relays,omitempty" sourced:",controller"`
	Sessions Sessions         `yaml:"sessions,omitempty"`
	Listener Listener         `yaml:"listener,omitempty"`
	Writes   Writes           `yaml:"writes,omitempty"`
	Bodies   Bodies           `yaml:"bodies,omitempty"`
	IPMI     IPMI             `yaml:"ipmi,omitempty" sourced:"IPMI "`
}

// Key selects a profile: the family, and the parts of its BMC image's name that the family's key names. Line is
// the image's line, Channel its build channel and Version its version. A part the family's key does not name is empty.
type Key struct{ Family, Line, Channel, Version string }

// has says whether k gives exactly the parts named, each in the shape of a token.
func (k Key) has(parts []string) bool {
	for name, v := range map[string]string{partLine: k.Line, partChannel: k.Channel, partVersion: k.Version} {
		if in := slices.Contains(parts, name); in && !token.MatchString(v) || !in && v != "" {
			return false
		}
	}
	return true
}

// Table is the profiles a build knows: each family's defaults, a profile per key, and each family's rules.
type Table struct {
	Defaults map[string]Profile
	Images   map[Key]Profile
	Rules    map[string]CaptureRules
	Origins  map[string]string // where each family came from: Embedded or Roost
}

// Select is the profile for k, matched part for part as text, and whether one is held for it; a key with none
// gets its family's defaults.
func (t Table) Select(k Key) (Profile, bool) {
	if p, ok := t.Images[k]; ok {
		return p, true
	}
	return t.Defaults[k.Family], false
}

// Has says whether the table holds family.
func (t Table) Has(family string) bool {
	_, ok := t.Defaults[family]
	return ok
}
