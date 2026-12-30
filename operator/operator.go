// SPDX-License-Identifier: BSD-3-Clause

package operator

import (
	"context"
	"encoding/json"
	"net"
	"time"

	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/belief"
	"github.com/sineferro/tyto/controller/pins"
	"github.com/sineferro/tyto/controller/update"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/view/fault"
)

// Validity is the run-validity block: what makes a run's results mean less than they appear to.
type Validity struct {
	Mode         Mode                         `json:"mode"`
	Unvalidated  []Unvalidated                `json:"unvalidated"`
	Pins         []pins.Pin                   `json:"pins"`
	Source       []Sourced                    `json:"source"`
	Warnings     []string                     `json:"warnings"` // the import's, and what the node does without
	Unknown      int                          `json:"unknown"`  // answers no fingerprint of the family names, served as the BMC's
	Exposure     bool                         `json:"exposure"`
	Uncalibrated []Uncalibrated               `json:"uncalibrated,omitempty"`
	Fixtures     []Fixture                    `json:"fixtures,omitempty"`           // a modelled node's alone
	Unmodelled   []controller.UnmodelledWrite `json:"unmodelledWrite,omitempty"`    // a modelled node's alone
	Unlisted     int                          `json:"unmodelledUnlisted,omitempty"` // unmodelled writes the list had no room for
	// Dark are the controllers a level the node was at served and its level now does not: the node holds each one's
	// durable state aside, for a level that serves it again.
	Dark []string `json:"dark,omitempty"`
	// Dropped is how many requests the log of those over Redfish gave way to newer ones, so a client's own may be among them.
	Dropped int `json:"requestsDropped,omitempty"`
	// IPMIDropped is as many of the log of the requests over IPMI.
	IPMIDropped int `json:"ipmiRequestsDropped,omitempty"`
	// SOLLost is how many characters that a host wrote while serial over LAN was active reached no console that said so.
	SOLLost uint64 `json:"solCharactersLost,omitempty"`
	// ScheduleFailed is how many scheduled acts the node refused or could not carry out, which a schedule that is clean
	// has none of.
	ScheduleFailed int `json:"scheduleFailed,omitempty"`
	// Placement is what the node shows at each place its platform declares, which a node whose BMC is emulated has none of.
	Placement   []Placed     `json:"placement,omitempty"`
	Divergences []Divergence `json:"divergences,omitempty"` // none listed until one occurs
	Failures    []Failure    `json:"failures,omitempty"`    // none listed until one occurs
}

// Placed is the value a node shows at a place its platform declares, by name.
type Placed struct {
	Name  string          `json:"name"`
	Value json.RawMessage `json:"value"`
	From  string          `json:"from"` // "start" for a value given as the node started, "capture" for the captured one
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

// Divergence is one way the run answers otherwise than the platform would: one seen in the run, and how often, or
// one the platform's register states, where and what it is and where it came from.
type Divergence struct {
	Kind  string `json:"kind"`
	Count int    `json:"count,omitempty"`
	Where string `json:"where,omitempty"`
	What  string `json:"what,omitempty"`
	From  string `json:"from,omitempty"`
}

// Uncalibrated is one controller whose profile's capacity values no capture calibrated, and which they are.
type Uncalibrated struct {
	Controller string   `json:"controller"`
	Values     []string `json:"values"`
}

// Fixture is the capture one controller's set was taken from: its firmware level, when, and its age on the node
// clock.
type Fixture struct {
	Controller string    `json:"controller"`
	Level      string    `json:"level"`
	Taken      time.Time `json:"taken"`
	Age        string    `json:"age"`
}

// ExpandBounds is the divergence of an expand, or a log of whole entries, refused at tyto's own bounds, where the platform would
// answer it.
const ExpandBounds = "expand-bounds"

// SettingsEmptied is the divergence of the settings staged for a host, Where, emptied by an image change of the part
// What that holds them, as the platform states it does, which no capture shows. It is machine state: a restore
// carries the record its snapshot holds, and drops one it does not.
const SettingsEmptied = "settings-emptied"

// NoIPMILogin is the divergence of an account, Where, that cannot log in over IPMI though the node serves it: its path, or its
// user id where IPMI's users are a table of their own. What says whether IPMI cannot take its name or its password, or a
// restore did not bring the password back.
const NoIPMILogin = "no-ipmi-login"

// IPMIOnly is the divergence of what IPMI alone shows, What, where a platform would show it at a place of its Redfish tree too:
// the identify state, of a set that names no place for it.
const IPMIOnly = "ipmi-only"

// HostBoot is the divergence of what the host's last boot was asked for and could not be given, What, as the virtual machine that
// runs the computer, Where, says it in fixed words: a boot target or boot options with no device there, or variables that were
// unusable.
const HostBoot = "host-boot"

// Unvalidated is one controller running on no profile of its own: the key it has, or none, and what it runs on.
type Unvalidated struct {
	Controller string `json:"controller"`
	Key        string `json:"key"`
	Why        string `json:"why"`
}

// Mode is the run mode.
type Mode struct {
	Run string `json:"run"`
}

// Sourced is one value in use that no capture of the platform supplied, and where it came from. Value is text, or a
// list of text where the row is a list.
type Sourced struct {
	Controller string `json:"controller"`
	Name       string `json:"name"`
	Value      any    `json:"value"`
	From       string `json:"from"`
}

// Clock is the node clock as the operator drives it.
type Clock interface {
	Now() time.Time
	Scale() float64
	Advance(d time.Duration) error
	SetScale(f float64) error
}

// Backend is the node the operator API reads and acts on. A part it leaves nil is a route the API does not hold.
//
// An error a part returns is a refusal, 400, unless it wraps ErrConflict (409) or ErrUnavailable (500). Conflict and Invalid
// give the refusal its reason.
type Backend struct {
	Validity func() Validity
	// Seed is the seed every draw of the node derives from, in hex, which status reports.
	Seed           string
	Requests       func() ([]controller.LogEntry, error)     // the requests of every surface, in the order they came
	RedfishLog     func() ([]controller.LogEntry, error)     // those over Redfish
	IPMILog        func() ([]controller.IPMILogEntry, error) // those over IPMI
	Clock          Clock
	SessionTimeout func(time.Duration) error        // overrides the unit's session idle timeout
	Faults         FaultTable                       // the protocol faults of every surface
	Pin            func(pins.Pin) error             // pins a value until it is cleared
	Unpin          func(pins.Target) error          // clears a pin
	Act            func(machine.Act) machine.Result // a physical act on the node's machine, by the operator
	// Replace puts a new part in the place of one, a physical act too. Resources are the numbers given for what the controller
	// that it is shows, by the paths and names of Numbers. A part that is a controller may come without a serial number.
	Replace     func(a machine.Replace, resources map[string]map[string]string) error
	Console     func(string) ([]byte, error)  // takes what was typed to a computer's console
	Controller  func(id string, c Call) error // a call on the controller id names
	Desync      Desyncs                       // what the controllers hold out of step with the machine
	Updates     *Updates                      // the firmware updates the controllers took, and the images expected
	Surfaces    Surfaces                      // the life of each surface of the controllers
	Attestation Attestation                   // the symptoms armed on the parts the controllers attest
	Snapshot    func() ([]byte, error)        // the node's snapshot
	// Log appends the entry its model names entry to the log named log of the controller id names, with no cause.
	Log func(id, log, entry string) error
	// ApplyFails arms the next apply of the settings the controller id names stages to fail, showing the message its
	// set states as message; one it does not state is a refusal, 400. A host clear of the fault disarms it.
	ApplyFails func(id, message string) error
	// Level moves the node to the bundle named, of its platform tree, so that it is at that bundle when it returns, or
	// changes nothing. A bundle the tree lacks, or one the node's roost cannot serve, is a refusal, 400; one that cannot
	// hold the node's state wraps ErrConflict, and any other failure ErrUnavailable.
	Level func(bundle string) error
	// Schedule is the node's schedule of operator acts. It is held by a node that replays too.
	Schedule Schedule
	// Restore restores a snapshot of the node, whole, or changes nothing. The bytes it is given are the API's own
	// buffer, valid only during the call.
	Restore func([]byte) error
	// RestoreCheck is what Restore would answer for a snapshot now. It changes nothing.
	RestoreCheck func([]byte) error

	// Power is each computer of the node's machine, by name, and whether it has power.
	Power func() []ComputerPower
	// Numbers are the numbers of the machine's hardware as they are now, all that may be changed, and Renumber gives it others:
	// all that it is given or none. It gives those of the parts and the resources named as they are then.
	Numbers  func() Numbers
	Renumber func(Numbers) (Numbers, error)
	// Machine is the state of the node's machine, and Changes what changed in it after an event, up to the end of
	// an instant and at most MaxChanges of them.
	Machine func() MachineState
	Changes func(after uint64) MachineChanges
	// Structure is what the machine is made of, with its state, and Presentation how it is shown.
	Structure    func() MachineStructure
	Presentation func() MachinePresentation
	// Ask answers a question in GraphQL about the machine, as graph.Ask does; nil where questions are turned off, which a node
	// with a machine then says.
	Ask func(ctx context.Context, text, operation string, variables map[string]any) (json.RawMessage, Moment, error)
	// Clocks is the time on each controller's own clock, by name, but for one that is in whose firmware keeps it.
	Clocks func() []ControllerClock

	// RestoreBytes is the most bytes a restore's body may hold. ReadGuard is how long any body may take to arrive.
	// Both must be positive when the part that takes a body is held.
	RestoreBytes int
	ReadGuard    time.Duration

	// RoostDigest and RoostRevision name the roost the node was started from, which status reports; empty for none.
	RoostDigest, RoostRevision string
	// Captures are the roost's sanitized captures the node has served, which status reports; nil for none.
	Captures func() []Captured
}

// ComputerPower is one computer of the machine and its power, in the words of its power region: on, off, or a change under way.
type ComputerPower struct {
	Computer string `json:"computer"`
	Power    string `json:"power"`
}

// MaxChanges is the most changes one read answers. It answers fewer where the next instant's do not all fit.
const MaxChanges = 4096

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
// is false where events between were dropped or never were, or where the next instant alone has more than MaxChanges, and the
// state is to be read again. Seed is the node's, as status reports it: one that is not the seed read before tells of another
// run, of a node that draws its own. The digests are as MachineState has them.
type MachineChanges struct {
	Now                time.Time       `json:"now"`
	Life               int             `json:"life"`
	Seq                uint64          `json:"seq"`
	StructureDigest    string          `json:"structureDigest"`
	PresentationDigest string          `json:"presentationDigest"`
	Whole              bool            `json:"whole"`
	More               bool            `json:"more"`
	Seed               string          `json:"seed"`
	Changes            []MachineChange `json:"changes"`
}

// MachineChange is a key's new value, or that the machine no longer holds it.
type MachineChange struct {
	Seq uint64    `json:"seq"`
	At  time.Time `json:"at"`
	MachineValue
	Gone bool `json:"gone,omitempty"`
}

// ControllerClock is the time a controller shows, or why it shows none: ClockAbsent.
type ControllerClock struct {
	Controller string    `json:"controller"`
	Now        time.Time `json:"now,omitzero"`
	Reason     string    `json:"reason,omitempty" enum:"absent"`
}

// ClockAbsent is the reason of a controller that is out of the machine.
const ClockAbsent = "absent"

// Captured is one sanitized capture of the roost a node served: its name, and the digest of its content.
type Captured struct {
	Name   string `json:"name"`
	Digest string `json:"digest"`
}

// FaultTable is the protocol faults of a node's surfaces, as the operator changes them.
type FaultTable interface {
	Add(f fault.Fault) (fault.Listed, error)
	List() []fault.Listed
	Clear(id int) error
	ClearAll()
}

// Desyncs is the node's controllers as the operator arms their desync and reads it. Arm and Clear answer ErrConflict
// for a controller that cannot desync, and any other error for a request they refuse.
type Desyncs interface {
	Arm(controller string, a belief.Arm) (int, error)
	Clear(id int) error
	ClearAll()
	// Report is the report of each controller that can desync, none where none can.
	Report() []belief.Report
}

// Armed is a table of numbered entries that the operator arms and clears, by id or all of them. Each call answers
// ErrConflict for a node none of whose controllers could use an entry, and an arm for an entry there is no room for; any
// other error is a request refused.
type Armed[A any] interface {
	Arm(a A) (id int, err error)
	Clear(id int) error
	ClearAll() error
}

// Updates is the node's firmware updates as the operator states what its images are and reads what ran. An expectation of a
// digest already held is a conflict, as is a stall where no controller runs its updates in phases.
type Updates struct {
	Expected Armed[update.Expectation]
	Refusals Armed[update.Arming]
	Stalls   Armed[update.Stalling]
	Report   func() update.Report
	Counts   func() update.Counts
}

// Exposed reports whether a listener bound to a could be reached from outside this host.
func Exposed(a net.Addr) bool {
	switch a := a.(type) {
	case *net.UnixAddr:
		return false
	case *net.TCPAddr:
		return !a.IP.IsLoopback()
	}
	return true
}

// Present is v as status serves it, each empty row present and empty, not absent: the form a test report's header
// carries too.
func Present(v Validity) Validity {
	v.Source, v.Unvalidated, v.Warnings, v.Pins = some(v.Source), some(v.Unvalidated), some(v.Warnings), some(v.Pins)
	return v
}

// some is rows, empty where there are none: the API lists nothing as [], never as null.
func some[T any](rows []T) []T {
	if rows == nil {
		return []T{}
	}
	return rows
}
