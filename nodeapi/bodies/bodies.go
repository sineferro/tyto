// SPDX-License-Identifier: BSD-3-Clause

// Package bodies is the bodies of the operator API that the server and its client both have, as JSON has them. A program that
// uses the client needs none of them, as nodeapi gives what is in them in types of its own.
package bodies

import (
	"encoding/json"
	"encoding/json/jsontext"
	"time"
)

// Refused is the body of a refusal that gives a reason, and of one that is about a number of the hardware, where that is.
// Of an alarm that was sent it is At, a JSON pointer in that, and Why in words.
type Refused struct {
	Reason   string `json:"reason"`
	Part     string `json:"part,omitempty"`
	Resource string `json:"resource,omitempty"`
	Name     string `json:"name,omitempty"`
	At       string `json:"at,omitempty"`
	Why      string `json:"why,omitempty"`
}

// ReasonForm is what a reason is, as a regular expression: a short lower-case word, hyphenated.
const ReasonForm = `[a-z0-9][a-z0-9-]{0,47}`

// Origin is what a node was started from: the content digest of its roost, the label of that, and the roost's sanitized captures
// that the node has served, in that order. It is a part of the status.
type Origin struct {
	RoostDigest   string     `json:"roostDigest,omitempty"`
	RoostRevision string     `json:"roostRevision,omitempty"`
	Captures      []Captured `json:"captures,omitempty"`
}

// Captured is one sanitized capture of the roost a node served: its name, and the digest of its content.
type Captured struct {
	Name   string `json:"name"`
	Digest string `json:"digest"`
}

// Emulated is a controller of the node that runs its firmware's own image in an emulator: the SHA-256 of the image, the level
// that its emulation file is held to, and the version of the emulator.
type Emulated struct {
	Controller string `json:"controller"`
	Image      string `json:"image"`
	Level      string `json:"level"`
	Emulator   string `json:"emulator"`
}

// MachineState is every key of the machine at an instant. Seq is the last event that it includes, from which its changes
// are read on, and Life the count of the node's lives: events are numbered within one life. StructureDigest is the digest of
// what the machine is made of, and PresentationDigest that of how it is shown, each the same for every node that these are the
// same for. Firmware may change the second, and only as a life begins.
type MachineState struct {
	Now                time.Time      `json:"now"`
	Life               int            `json:"life"`
	Seq                uint64         `json:"seq"`
	StructureDigest    string         `json:"structureDigest"`
	PresentationDigest string         `json:"presentationDigest"`
	State              []MachineValue `json:"state"`
}

// MachineValue is one key and its value, or why it cannot be read.
type MachineValue struct {
	Key      string  `json:"key"`
	Value    *string `json:"value,omitempty"`
	Validity string  `json:"validity,omitempty"`
}

// MachineChanges is what changed after an event, in order. Seq is the event to read on from, and More says that there are
// others after it. The changes never end inside an instant: all that has changed by now at the time of the last is there. Whole
// is false where events between were dropped or never were, or where the next instant alone has more than nodeapi.MaxChanges, and
// the state is to be read again. Seed is the node's, as status reports it: one that is not the seed read before tells of another
// run, of a node that draws its own. The digests are as MachineState has them.
type MachineChanges struct {
	Now                time.Time `json:"now"`
	Life               int       `json:"life"`
	Seq                uint64    `json:"seq"`
	StructureDigest    string    `json:"structureDigest"`
	PresentationDigest string    `json:"presentationDigest"`
	Whole              bool      `json:"whole"`
	More               bool      `json:"more"`
	Seed               string    `json:"seed"`
	// Mark differs whenever the run of the node, its life or RunValidity does. A wait that is given it ends where the node's
	// is another.
	Mark    string          `json:"mark"`
	Changes []MachineChange `json:"changes"`
	// RunValidity is what has gone wrong in the node's run so far: the members of the same names of a status's.
	RunValidity Wrong `json:"runValidity"`
}

// Wrong is the members of a node's validity that count or list what went wrong in its run, those that have nothing left out.
type Wrong struct {
	Failures       []Failure `json:"failures,omitempty"`
	ScheduleFailed int       `json:"scheduleFailed,omitempty"`
	SOLLost        uint64    `json:"solCharactersLost,omitempty"`
}

// Failure is one implementation failure: a panic recovered at a node's boundary, which the node's log names by the
// same crash marker, a socket that could not be listened on again, or a host that was lost. It never carries what the
// panic held, which may be a client's bytes.
type Failure struct {
	Kind   string    `json:"kind"`   // what failed: "panic", "listen" where a socket could not be listened on again, or "host"
	Unit   string    `json:"unit"`   // where: a unit of the node's such as "redfish", a controller's id, or a host's computer
	Marker string    `json:"marker"` // the marker of the log line that tells of it
	At     time.Time `json:"at"`     // on the node clock
}

// MachineChange is a key's new value, or that the machine no longer holds it.
type MachineChange struct {
	Seq uint64    `json:"seq"`
	At  time.Time `json:"at"`
	MachineValue
	Gone bool `json:"gone,omitempty"`
}

// ScheduleEntry is one entry of a node's schedule: an act of the operator API, given ahead of time with when it falls due.
// Times are on the node clock; Status and At are none until the entry has fired.
type ScheduleEntry struct {
	ID     int             `json:"id"`
	Act    string          `json:"act"`
	Body   json.RawMessage `json:"body"`
	Due    time.Time       `json:"due"`
	State  string          `json:"state" enum:"pending,fired,failed,cancelled"`
	Status int             `json:"status,omitempty"` // what the act answered
	Reason string          `json:"reason,omitempty"` // the reason it gave, where it was refused and gave one
	At     *time.Time      `json:"at,omitempty"`     // when it fired
}

// Schedule is a node's schedule as the API lists it: by due, then id; the entries finished beyond what the node keeps
// are counted in Dropped.
type Schedule struct {
	Now     time.Time       `json:"now"`
	Entries []ScheduleEntry `json:"entries"`
	Dropped int             `json:"dropped"`
}

// AddSchedule is an entry as the operator adds it, with one of After and At.
type AddSchedule struct {
	After *string        `json:"after,omitempty" minLength:"1"`
	At    *time.Time     `json:"at,omitempty"`
	Act   string         `json:"act" minLength:"1"`
	Body  jsontext.Value `json:"body"`
}

// ScheduleAdded is the answer to an add: the id its entry is cleared by, and when it falls due.
type ScheduleAdded struct {
	ID  int       `json:"id"`
	Due time.Time `json:"due"`
}

// Clear is which of several to clear: one by its id, or all.
type Clear struct {
	ID  *int  `json:"id,omitempty"`
	All *bool `json:"all,omitempty"`
}
