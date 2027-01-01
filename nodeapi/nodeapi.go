// SPDX-License-Identifier: BSD-3-Clause

// Package nodeapi is the client of a node's operator API, for the programs that run nodes. It imports nothing of what a node is
// made of, so that a program that links it links no simulator. An answer with a member of a wrong type is refused whole, also
// where the member is one of nodeapi/bodies that the client does not read.
package nodeapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/sineferro/libhootl/clock"

	"github.com/sineferro/tyto/nodeapi/bodies"
)

// Ask makes one request of a node, which has limit by c to answer it. The error is an ErrNoAnswer where that or a deadline of
// ctx ran out, and not where ctx was cancelled, which says nothing of the node.
func Ask[T any](ctx context.Context, c clock.Clock, limit time.Duration, request func(context.Context) (T, error)) (T, error) {
	limited, cancel := clock.WithTimeout(ctx, c, limit)
	defer cancel()
	v, err := request(limited)
	if errors.Is(err, context.DeadlineExceeded) {
		err = errLate
	}
	return v, err
}

// Tell is Ask for a request whose answer holds nothing.
func Tell(ctx context.Context, c clock.Clock, limit time.Duration, request func(context.Context) error) error {
	_, err := Ask(ctx, c, limit, func(ctx context.Context) (struct{}, error) { return struct{}{}, request(ctx) })
	return err
}

// Node is one node's operator API. Every instant in it is of the node's own clock. It is safe for concurrent use.
type Node interface {
	// Suits says whether the node has the calls that the program needs, by their operation ids, none of which is a read. The
	// ErrTooOld for one that has not says which it lacks.
	Suits(ctx context.Context, calls ...string) error
	Status(ctx context.Context) (Status, error)
	Clock(ctx context.Context) (Clock, error)
	Machine(ctx context.Context) (Machine, error)
	// Changes is what changed in the machine after the change numbered after, within the life Machine gave.
	Changes(ctx context.Context, after uint64) (Changes, error)
	// ChangesWait is Changes, but where there is no change to tell it answers only once there is one, once Wrong is another,
	// once a restore is done or a new life begins, once the node stops, or once wait has passed, in real time. With the Mark of
	// the last answer as mark, it answers at once where the node's is another, so that nothing that happened between the two
	// calls waits; "" compares nothing. A wait below 0 or above MaxWait is refused, and a node whose tyto cannot wait is
	// ErrTooOld.
	ChangesWait(ctx context.Context, after uint64, mark string, wait time.Duration) (Changes, error)
	// Alarms are the alarms of the machine, by name, and what each stands by. A change at an alarm's key, as statekey has them,
	// says that they are to be read again. A node that has none to give is a Refusal of 404.
	Alarms(ctx context.Context) ([]bodies.Alarm, error)
	Do(ctx context.Context, a Act) error
	// DoAnswered is Do for an act that Answers, and gives the answer as the node wrote it.
	DoAnswered(ctx context.Context, a Act) (json.RawMessage, error)
	// Answers says whether an act is answered with more than that it was done. The schedule keeps no answer.
	Answers(ctx context.Context, act string) (bool, error)
	// Read is the answer to a read of the API by its operation id, as the node wrote it.
	Read(ctx context.Context, id, query string) (json.RawMessage, error)
	// ReadAsReader is Read by the token of the node's that may only read, so that the node decides what is told by it. What it is
	// not enough for is a Refusal. Without such a token it is ErrNoReadToken, and the node is not asked.
	ReadAsReader(ctx context.Context, id, query string) (json.RawMessage, error)
	// QuestionAsReader is DoAnswered of the act Question with a body, by the token of ReadAsReader and with its errors.
	QuestionAsReader(ctx context.Context, body json.RawMessage) (json.RawMessage, error)
	// Schedule has the node do a at an instant. The entry it answers is due later than at where that had passed.
	Schedule(ctx context.Context, at time.Time, a Act) (Entry, error)
	Entries(ctx context.Context) ([]Entry, error)
	Cancel(ctx context.Context, id int) error
	// Snapshot is the state of the node's machine and controllers. It holds secrets, and the instant that it is of, to which a
	// Restore does not set the clock. It has nothing of the schedule.
	Snapshot(ctx context.Context) (json.RawMessage, error)
	// Taken is the snapshot that the last SnapshotTake took, by the name in that. The node keeps it until the next.
	Taken(ctx context.Context, name string) (json.RawMessage, error)
	// Restorable judges a snapshot as Restore would now, with its refusals, and changes nothing. It waits for no request.
	Restorable(ctx context.Context, snapshot json.RawMessage) error
	// Restore makes a snapshot the node's state, whole, or refuses and changes nothing. What was pending in it keeps the time
	// that it had left. It waits for the requests that the node has under way, and may be done after its answer was given up.
	// The client sends a snapshot, here and to Restorable, as compact JSON: its spaces may go, and nothing that it says.
	Restore(ctx context.Context, snapshot json.RawMessage) error
}

// Question is the one act that changes nothing, a question in GraphQL.
const Question = "graphql"

// ErrNoAnswer is a node that did not answer, or not as its API does. What the node sent is never quoted.
var ErrNoAnswer = errors.New("nodeapi: the node gave no answer")

// ErrTooBig is an answer of more than MaxAnswer. It is an ErrNoAnswer too.
var ErrTooBig = fmt.Errorf("nodeapi: the answer is too big: %w", ErrNoAnswer)

// ErrToken is a node that does not take the token. It is an ErrNoAnswer too, as such a node does nothing that it is asked for and
// says nothing of itself.
var ErrToken = fmt.Errorf("nodeapi: the node refuses the token: %w", ErrNoAnswer)

// ErrNoReadToken is a node of which there is no token that may only read.
var ErrNoReadToken = errors.New("nodeapi: there is no token of the node's that may only read")

// Why a node gave no answer, for people. Each is an ErrNoAnswer, which nothing tells apart by them.
var (
	errUnreachable = fmt.Errorf("nodeapi: the node cannot be reached at its address: %w", ErrNoAnswer)
	errLate        = fmt.Errorf("nodeapi: the time for it ran out: %w", ErrNoAnswer)
	errNotAPI      = fmt.Errorf("nodeapi: what answered is not as a node's API: %w", ErrNoAnswer)
)

// Refusal is a request that the node refused: its status, and the word it gave for a reason, "" for none.
type Refusal struct {
	Status int
	Reason string
}

// Error leaves out Reason, which is the node's own word: many errors have the text of this one in theirs.
func (r *Refusal) Error() string { return "nodeapi: the node refused" }

// Calls that not every tyto has.
const (
	// MachineLinks sets links, all of them or none.
	MachineLinks = "machine-links"
	// MachineInputs gives input signals their values or takes them back, all of them or none.
	MachineInputs = "machine-inputs"
	SnapshotTake  = "snapshot-take"
	// MachineIdentity gives the hardware that is in other numbers.
	MachineIdentity = "machine-identity"
	// RestoreCheck is Restorable's, and no act.
	RestoreCheck = "restore-check"
)

// What the body of a MachineLinks may have.
const (
	MaxLinks     = 256
	MaxLinksBody = 16 << 10
)

// What the body of a MachineInputs may have.
const (
	MaxInputs     = 256
	MaxInputsBody = 16 << 10
)

// Acts on the alarms of a machine.
const (
	AlarmsSet    = "alarms-set"
	AlarmsClear  = "alarms-clear"
	AlarmsEnable = "alarms-enable"
	// MaxAlarmBody is the most bytes that the body of an AlarmsSet has.
	MaxAlarmBody = 16 << 10
)

// Acts on the limits of a machine's signals, which its alarms have in their list.
const (
	LimitsSet   = "limits-set"
	LimitsClear = "limits-clear"
)

// MaxChanges is the most changes that one Changes has. It has fewer where those of the next instant do not all fit.
const MaxChanges = 4096

// MaxWait is the longest that ChangesWait holds its answer.
const MaxWait = time.Minute

// Act is an act of the operator API by its operation id, as machine-ac-loss, and its body.
type Act struct {
	Name string
	Body any
}

// Numbers are numbers of the machine's hardware by their names: those of its parts, by the part, and those that the resources of
// its controllers show and no part has, by the path of the resource. Waiting has, of a controller that runs its firmware, the
// names of the numbers that it gets at its next start, by the controller and the path: it states nothing where it is given.
type Numbers struct {
	Parts     map[string]map[string]string   `json:"parts,omitempty"`
	Resources map[string]map[string]string   `json:"resources,omitempty"`
	Waiting   map[string]map[string][]string `json:"waiting,omitempty"`
}

// Status is what a node says of itself. Seed tells one run of a node from another. Validity is the run's validity block as the
// node wrote it. Roost is the digest of the roost that it serves from, and Captures that of each capture which it served, by
// name. Emulated has each controller that runs its firmware's own image in an emulator, by the controller.
type Status struct {
	Seed     string
	Validity json.RawMessage
	Roost    string
	Captures map[string]string
	Emulated map[string]Emulated
}

// Emulated is what a controller runs of its own: the SHA-256 of its firmware image in hex, the firmware level that the roost's
// emulation file runs it as, and the version of the emulator.
type Emulated struct{ Image, Level, Emulator string }

// Clock is a node's clock and how fast it goes, 0 while it stands.
type Clock struct {
	Now   time.Time `json:"now"`
	Scale float64   `json:"scale"`
}

// ControllerClock is the date that a controller of the node shows, or in Reason why it shows none, which is ClockAbsent or a word
// of a later tyto. Now is zero then.
type ControllerClock struct {
	Controller string    `json:"controller"`
	Now        time.Time `json:"now,omitzero"`
	Reason     string    `json:"reason,omitempty" enum:"absent"`
}

const (
	BMC         = "bmc"    // the controller that is a node's BMC, by the name that every node has for it
	ClockAbsent = "absent" // the controller is out of the machine
)

// Machine is everything that the node's machine holds. Changes are numbered within a life.
type Machine struct {
	Now   time.Time
	Life  int
	Seq   uint64
	State map[string]Value
}

// Value is what a key holds, or in Validity why it cannot be read.
type Value struct{ Text, Validity string }

// Changes is what changed, in order, and never ends inside an instant. Seq is the number to read on from, and More says that
// there are others after it. Whole is false where some are lost, or where the next instant alone has more than MaxChanges, and
// the machine is to be read again.
type Changes struct {
	Seed    string // Status's
	Mark    string // differs whenever the run, Life or Wrong does, for ChangesWait; none of a tyto that does not tell it
	Now     time.Time
	Life    int
	Seq     uint64
	Whole   bool
	More    bool
	Changes []Change
	Wrong   map[string]uint64 // as Status.Wrong gives it, of the same read; none of a tyto that does not tell it here
}

// Change is a key's new value, or that the machine no longer holds the key.
type Change struct {
	Seq   uint64
	At    time.Time
	Key   string
	Value Value
	Gone  bool
}

// The states of an Entry.
const (
	Pending   = "pending"
	Fired     = "fired"
	Failed    = "failed"
	Cancelled = "cancelled"
)

// Entry is an act of the node's schedule. At, Status and Reason are of one that was done.
type Entry struct {
	ID     int
	Act    string
	Due    time.Time
	State  string
	At     time.Time
	Status int
	Reason string
}
