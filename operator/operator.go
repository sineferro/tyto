// SPDX-License-Identifier: BSD-3-Clause

package operator

import (
	"net"
	"time"

	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/belief"
	"github.com/sineferro/tyto/controller/pins"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/view/fault"
)

// Validity is the run-validity block: what makes a run's results mean less than they appear to.
type Validity struct {
	Mode         Mode           `json:"mode"`
	Unvalidated  []Unvalidated  `json:"unvalidated"`
	Pins         []pins.Pin     `json:"pins"`
	Source       []Sourced      `json:"source"`
	Warnings     []string       `json:"warnings"` // the import's warnings, in fixed words
	Unknown      int            `json:"unknown"`  // answers no fingerprint of the family names, served as the BMC's
	Exposure     bool           `json:"exposure"`
	Uncalibrated []Uncalibrated `json:"uncalibrated,omitempty"`
	Fixtures     []Fixture      `json:"fixtures,omitempty"`           // a modelled node's alone
	Unmodelled   []Unmodelled   `json:"unmodelledWrite,omitempty"`    // a modelled node's alone
	Unlisted     int            `json:"unmodelledUnlisted,omitempty"` // unmodelled writes the list had no room for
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
	ScheduleFailed int          `json:"scheduleFailed,omitempty"`
	Divergences    []Divergence `json:"divergences,omitempty"` // none listed until one occurs
	Failures       []Failure    `json:"failures,omitempty"`    // none listed until one occurs
}

// Failure is one implementation failure: a panic recovered at a node's boundary, which the node's log names by the
// same crash marker, a socket that could not be listened on again, or a host that was lost. It never carries what the
// panic held, which may be a client's bytes.
type Failure struct {
	Kind   string    `json:"kind"`   // what failed: "panic", "listen" where a socket could not be listened on again, or "host"
	Unit   string    `json:"unit"`   // where: "redfish", "admin", "accept", "restart", a controller's id, or a host's computer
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

// Unmodelled is one write refused because no model stands behind it, and how often it came.
type Unmodelled struct {
	Method   string `json:"method"`
	Path     string `json:"path"`
	Property string `json:"property"`
	Count    int    `json:"count"`
}

// ExpandBounds is the divergence of an expand refused at tyto's own bounds, where the platform would answer it.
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

// Request is a request of either log. Times are on the node clock.
type Request struct {
	Method string    `json:"method"`
	Path   string    `json:"path"`
	Query  string    `json:"query"`
	Auth   string    `json:"auth"`
	Status int       `json:"status"`
	At     time.Time `json:"at"`
	Done   time.Time `json:"done"`
	Fault  string    `json:"fault,omitempty"`  // the protocol fault applied to it
	Pinned bool      `json:"pinned,omitempty"` // a pin changed the answer
	// IPMI is set for a request that came over IPMI, whose method, path, query and auth are empty and whose status is 0.
	IPMI *IPMIRequest `json:"ipmi,omitempty"`
}

// IPMIRequest is a request that came over IPMI, with nothing of the data in it or in its answer: the session it came in and
// that session's privilege level, both 0 where it came in none, the completion code it was answered with, how many bytes of
// data it held and the kind of the fault that applied to it, if one did. The code is nil where the fault left it neither
// carried out nor answered.
type IPMIRequest struct {
	Channel   uint8  `json:"channel"`
	Session   uint32 `json:"session"`
	Privilege uint8  `json:"privilege"`
	NetFn     uint8  `json:"netFn"`
	Command   uint8  `json:"command"`
	Code      *uint8 `json:"code,omitempty"`
	Length    int    `json:"length"`
	Fault     string `json:"fault,omitempty"`
}

// IPMILogged is an entry of the log of the requests over IPMI. Times are on the node clock.
type IPMILogged struct {
	At   time.Time `json:"at"`
	Done time.Time `json:"done"`
	IPMIRequest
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
	Validity       func() Validity
	Seed           string                       // the seed every draw of the node derives from, in hex, which status reports
	Requests       func() ([]Request, error)    // the requests of every surface, in the order they came
	RedfishLog     func() ([]Request, error)    // those over Redfish
	IPMILog        func() ([]IPMILogged, error) // those over IPMI
	Clock          Clock
	SessionTimeout func(time.Duration) error        // overrides the unit's session idle timeout
	Faults         FaultTable                       // the protocol faults of every surface
	Pin            func(pins.Pin) error             // pins a value until it is cleared
	Unpin          func(pins.Target) error          // clears a pin
	Act            func(machine.Act) machine.Result // a physical act on the node's machine, by the operator
	Console        func(string) ([]byte, error)     // takes what was typed to a computer's console
	Controller     func(id string, c Call) error    // a call on the controller id names
	Desync         Desyncs                          // what the controllers hold out of step with the machine
	Updates        Updates                          // the firmware updates the controllers took, and the images expected
	Surfaces       Surfaces                         // the life of each surface of the controllers
	Attestation    Attestation                      // the symptoms armed on the parts the controllers attest
	Snapshot       func() ([]byte, error)           // the node's snapshot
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

	// Power is each computer of the node's machine, by name, and whether it has power.
	Power func() []ComputerPower
	// Machine is the state of the node's machine, and Changes what changed in it after an event, at most MaxChanges of them.
	Machine func() MachineState
	Changes func(after uint64) MachineChanges
	// Clocks is the time on each controller's own clock, by name, but for one whose firmware keeps it.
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

// MaxChanges is the most changes one read answers.
const MaxChanges = 4096

// MachineState is every key of the machine at an instant. Seq is the last event that it includes, from which its changes
// are read on, and Life the count of the node's lives: events are numbered within one life.
type MachineState struct {
	Now   time.Time      `json:"now"`
	Life  int            `json:"life"`
	Seq   uint64         `json:"seq"`
	State []MachineValue `json:"state"`
}

// MachineValue is one key and its value, or why it cannot be read.
type MachineValue struct {
	Key      string  `json:"key"`
	Value    *string `json:"value,omitempty"`
	Validity string  `json:"validity,omitempty"`
}

// MachineChanges is what changed after an event, in order. Seq is the event to read on from. Whole is false where events
// between were dropped or never were, and the state is to be read again.
type MachineChanges struct {
	Now     time.Time       `json:"now"`
	Life    int             `json:"life"`
	Seq     uint64          `json:"seq"`
	Whole   bool            `json:"whole"`
	Changes []MachineChange `json:"changes"`
}

// MachineChange is a key's new value, or that the machine no longer holds it.
type MachineChange struct {
	Seq uint64    `json:"seq"`
	At  time.Time `json:"at"`
	MachineValue
	Gone bool `json:"gone,omitempty"`
}

// ControllerClock is the time a controller shows.
type ControllerClock struct {
	Controller string    `json:"controller"`
	Now        time.Time `json:"now"`
}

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

// Updates is the node's firmware updates as the operator states what its images are and reads what ran. Expect answers
// ErrConflict for a node none of whose controllers takes updates, and for expectations it cannot hold more of or a digest
// it already holds, and any other error for one it refuses. ClearExpect and ClearExpects answer ErrConflict for a node
// none of whose controllers takes updates.
type Updates interface {
	Expect(e controller.Expectation) (int, error)
	ClearExpect(id int) error
	ClearExpects() error
	// Refuse arms a refusal of the updates it names, and the others answer as the expectations do: ErrConflict for a node
	// none of whose controllers takes updates, and for refusals it cannot hold more of.
	Refuse(a controller.Arming) (int, error)
	ClearRefuse(id int) error
	ClearRefuses() error
	// Stall arms a stall of the updates it names, and the others answer as the refusals do; ErrConflict also for a node
	// none of whose controllers runs its updates in phases.
	Stall(s controller.Stalling) (int, error)
	ClearStall(id int) error
	ClearStalls() error
	Report() controller.UpdateReport
	Counts() controller.UpdateCounts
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
	if v.Source == nil {
		v.Source = []Sourced{}
	}
	if v.Unvalidated == nil {
		v.Unvalidated = []Unvalidated{}
	}
	if v.Warnings == nil {
		v.Warnings = []string{}
	}
	if v.Pins == nil {
		v.Pins = []pins.Pin{}
	}
	return v
}
