// SPDX-License-Identifier: BSD-3-Clause

package platform

import (
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/sineferro/tyto/internal/redfish"
)

// Header opens every platform file.
type Header struct {
	APIVersion string `yaml:"apiVersion" json:"apiVersion"`
	Kind       string `yaml:"kind" json:"kind"`
}

// Hardware is the machine: what it is made of, how its controllers are wired to it, and its statechart.
type Hardware struct {
	Header        `yaml:",inline"`
	SKU           string                  `yaml:"sku"`
	Computers     map[string]Computer     `yaml:"computers"`
	Components    map[string]Component    `yaml:"components"`
	Power         Power                   `yaml:"power"`
	Signals       map[string]Signal       `yaml:"signals"`
	Counters      map[string]CounterRow   `yaml:"counters"`
	Links         map[string]Link         `yaml:"links"`
	Faults        Faults                  `yaml:"faults"`
	Wiring        map[string]Wiring       `yaml:"wiring"`
	FirmwareRules map[string]FirmwareRule `yaml:"firmwareRules"`
	Statechart    map[string]Chart        `yaml:"statechart"`
	Hosts         map[string]Host         `yaml:"hosts"`
}

// Host is how the host of one computer, keyed by its id, boots and stops: its POST states, each held for its time,
// the state that completes the boot, the state a POST that finds nothing to boot ends at instead, how long its OS
// takes to honour a graceful request, how long the computer takes to power on or off, the part that holds its
// settings, and which of its serial ports its console is on, the one wired to the controller. A field not given takes
// the node's default; a host with no no-boot state cannot be left with nothing to boot.
type Host struct {
	Post         []PostStep     `yaml:"post"`
	Complete     string         `yaml:"complete"`
	NoBoot       string         `yaml:"noBoot"`
	ConsolePort  string         `yaml:"consolePort"`
	Settings     *HostSettings  `yaml:"settings"`
	ShutdownTime *time.Duration `yaml:"shutdownTime"`
	PowerTime    *time.Duration `yaml:"powerTime"`
}

// HostSettings names the firmware of a part that holds a host's settings: a change of the image active in it empties
// the settings staged for the host, unless Kept says they outlive it.
type HostSettings struct {
	Part     string `yaml:"part"`
	Firmware string `yaml:"firmware"`
	Kept     bool   `yaml:"kept"`
}

// PostStep is one state of a POST and how long it is held.
type PostStep struct {
	State string        `yaml:"state"`
	For   time.Duration `yaml:"for"`
}

// Computer is one computer of the node, keyed by its id. It has no keys of its own.
type Computer struct{}

// Component is one part. Class sets a part apart from others of its kind that carry their own firmware line.
// Board is the part that carries it, whose seating its own follows. Firmware lists its firmware kinds.
type Component struct {
	Kind     string   `yaml:"kind"`
	Class    string   `yaml:"class"`
	Board    string   `yaml:"board"`
	Firmware []string `yaml:"firmware"`
}

// Power is the power graph: the feeds, which parts each feeds, and the constraints on requests to the hardware,
// by id.
type Power struct {
	Sources     map[string]PowerSource `yaml:"sources"`
	Graph       map[string][]string    `yaml:"graph"`
	Constraints map[string]Constraint  `yaml:"constraints"`
}

// PowerSource is one feed; External marks a port the node does not control.
type PowerSource struct {
	External bool `yaml:"external"`
}

// Constraint gates a request: when When holds, Require must hold for the request named by For.
type Constraint struct {
	When    string `yaml:"when"`
	Require string `yaml:"require"`
	For     string `yaml:"for"`
}

// Signal is one node of the signal graph. One that is an Input takes its value from outside the machine, and reads From, a
// plain number, until it is given one.
type Signal struct {
	From  string `yaml:"from"`
	Input bool   `yaml:"input,omitempty"`
}

// CounterRow is one row of the counter reset table: the counters it holds, by signal pattern; where they live, the
// machine or a controller by its id; and the events that reset them as they reach a counter's part, each as the part's
// chart takes it, or ac-loss or reseat, which reach a part whatever its chart. A counter living in a controller also
// resets when that controller boots. A counter no row holds never resets.
type CounterRow struct {
	Signals []string `yaml:"signals"`
	Lives   string   `yaml:"lives"`
	ResetOn []string `yaml:"resetOn,omitempty"`
}

// InMachine is where a counter lives that no controller's boot resets.
const InMachine = "machine"

// Link is the link one part, keyed by its id, trains on its bus: the width, in lanes, it trains at seated well, and the
// most it trains at while it or a part carrying it sits badly, half its width rounded down where not given.
type Link struct {
	Width     int  `yaml:"width"`
	Misseated *int `yaml:"misseated,omitempty"`
}

// MaxWidth is the widest link a part may state.
const MaxWidth = 64

// Faults says how the machine's faults end. PoweredReseat is what a reseat of a part with power leaves: ReseatClears, the
// default, as a reseat without power does; ReseatMisseats, the part badly seated afresh; or ReseatUnchanged. A condition
// on a part ends at each event of ConditionClearedOn as it reaches the part, beside the operator's clear and a replace;
// the health a resource keeps after its condition ends falls back to the part's at each event of KeptClearedOn, beside
// a replace. Each event is one Events names.
type Faults struct {
	PoweredReseat      string   `yaml:"poweredReseat,omitempty"`
	ConditionClearedOn []string `yaml:"conditionClearedOn,omitempty"`
	KeptClearedOn      []string `yaml:"keptClearedOn,omitempty"`
}

// The outcomes of a reseat of a part with power.
const (
	ReseatClears    = "clear"
	ReseatMisseats  = "misseat"
	ReseatUnchanged = "unchanged"
)

// Events are the events a part goes through: those a statechart takes from its parent, a guard gates, and a counter
// resets on.
var Events = []string{"ac-loss", "ac-restore", "standby", "power-on", "power-off", "perst", "host-reset", "dc-cycle",
	"ac-cycle", "controller-reset", "reseat"}

// Wiring is what one controller can reach: sensors, power, and the flashes it writes, whose slots it reports; and
// how long it boots after its reset or the return of AC, the node's default where not given.
type Wiring struct {
	Sensors []string       `yaml:"sensors"`
	Power   string         `yaml:"power"`
	Flash   []string       `yaml:"flash"`
	Boot    *time.Duration `yaml:"boot"`
}

// FirmwareRule says which reset class realises a pending image of one firmware kind, how long a flash of it takes
// where the update's own time is not the one to use, and what a cut or a reset that reaches the part leaves while it
// is flashing: the other image kept (fallback, the default), the part answering as its recovery does with Recovery
// the version its active slot then reads, or the part dark. Recovery is given exactly when Interrupted is recovery.
type FirmwareRule struct {
	RealisedBy  string        `yaml:"realisedBy"`
	ApplyFor    time.Duration `yaml:"applyFor,omitempty"`
	Interrupted string        `yaml:"interrupted,omitempty"`
	Recovery    string        `yaml:"recovery,omitempty"`
}

// The outcomes a flash interrupted may leave.
const (
	Fallback = "fallback"
	Recovery = "recovery"
	Dark     = "dark"
)

// MaxApply is the longest a flash may take.
const MaxApply = time.Hour

const maxRecovery = 256

// Check says whether the rule's outcome keys are well formed.
func (r FirmwareRule) Check() bool {
	switch r.Interrupted {
	case "", Fallback, Dark:
		if r.Recovery != "" {
			return false
		}
	case Recovery:
		if r.Recovery == "" || len(r.Recovery) > maxRecovery || !utf8.ValidString(r.Recovery) ||
			strings.ContainsFunc(r.Recovery, unicode.IsControl) {
			return false
		}
	default:
		return false
	}
	return r.ApplyFor >= 0 && r.ApplyFor <= MaxApply
}

// Outcome is what an interrupted flash leaves: Fallback where none is stated.
func (r FirmwareRule) Outcome() string {
	if r.Interrupted == "" {
		return Fallback
	}
	return r.Interrupted
}

// Chart is the statechart of one computer or component: its regions, its guards, and what it does with each
// parent event: "propagate" it, or transform it into the event named. A parent event it does not list, it
// ignores. Parent is the node when empty.
type Chart struct {
	Parent       string            `yaml:"parent"`
	Regions      []string          `yaml:"regions"`
	ParentEvents map[string]string `yaml:"parentEvents"`
	Guards       map[string]string `yaml:"guards"`
}

// Topology is the node's controllers and their joins.
type Topology struct {
	Header      `yaml:",inline"`
	Controllers map[string]Controller `yaml:"controllers"`
	Joins       []Join                `yaml:"joins"`
}

// Controller is one controller, keyed by its id. A controller exposed on no network is seen only through a
// join, and has no family of its own: the exposing controller's family says how it answers. Levels are its firmware
// levels, oldest first: the only order levels have.
type Controller struct {
	Family  string   `yaml:"family,omitempty"`
	Exposed []string `yaml:"exposed"`
	Levels  []string `yaml:"levels"`
}

// JoinMode is how a join reaches the controller behind it.
type JoinMode string

// Redirect is the one join mode: the exposing controller redirects a path to the controller behind it.
const Redirect JoinMode = "redirect"

// Readiness is when a join's relayed controller answers: once the host has booted, or always.
type Readiness string

// The readiness words of a join.
const (
	HostBootComplete Readiness = "host-boot-complete"
	Always           Readiness = "always"
)

// Join is how one controller reaches another.
type Join struct {
	From      string    `yaml:"from"`
	To        string    `yaml:"to"`
	Mode      JoinMode  `yaml:"mode"`
	Readiness Readiness `yaml:"readiness"`
}

// Bundle assigns a level to every controller and a version to each component firmware, keyed by
// "<kind>[/<class>].<firmware>".
type Bundle struct {
	Header      `yaml:",inline"`
	Controllers map[string]string `yaml:"controllers"`
	Components  map[string]string `yaml:"components"`
}

// Steps says which bundle may follow which: a bundle's list is the bundles a move from it may take the node to, and a move
// to the bundle the node is at is always allowed. A tree with no steps lets every bundle follow every other. Refusal names
// the form, among those a set's firmware update states, that refuses an update the steps do not allow; it is given when
// a set of the tree takes updates, and only then.
type Steps struct {
	Header  `yaml:",inline"`
	Refusal string              `yaml:"refusal,omitempty"`
	Next    map[string][]string `yaml:"next"`
}

// Follows says whether a node at bundle from may be moved to bundle to. A nil Steps allows every move.
func (s *Steps) Follows(from, to string) bool {
	return s == nil || from == to || slices.Contains(s.Next[from], to)
}

// ControllerSet is one controller's data at one level, and where its templates come from: its own capture, the
// exposing controller's capture it was seen in, or a stand-in set of the same controller. It holds the capabilities the
// set runs and its hand-written binding rows.
type ControllerSet struct {
	Header `yaml:",inline"`
	// Key is read only on a set of an exposed controller whose family reads the image's name, and given only there.
	Key           *Key   `yaml:"key,omitempty"`
	CapturedIn    string `yaml:"capturedIn"`
	TemplatesFrom string `yaml:"templatesFrom"`
	// Captures are the captures this set holds, the first its primary: the one a start answers from when it names none.
	Captures     []Capture    `yaml:"captures,omitempty"`
	Capabilities Capabilities `yaml:"capabilities"`
	// IPMI is there where the controller serves IPMI over LAN. Only a set of an exposed controller may state it.
	IPMI *IPMI `yaml:"ipmi,omitempty"`
	// Stated are hand-written binding rows; one wins over a generated row at the same place.
	Stated []StatedRow `yaml:"stated"`
}

// Capture is a capture a set holds: a roost machine's, with the switches the machine is on in when it was taken, or a
// sanitized capture the roost holds, by name. HostPower, Levels, States and Unit are the conditions it shows: the level of
// each controller it relays, the host's power, the named states of the platform's register, and the unit it is of. It may
// declare the defects the capture holds on purpose.
type Capture struct {
	Machine   string            `yaml:"machine,omitempty"`
	Sanitized string            `yaml:"sanitized,omitempty"`
	On        []string          `yaml:"on,omitempty"`
	Levels    map[string]string `yaml:"levels,omitempty"`
	HostPower HostPower         `yaml:"hostPower,omitempty"`
	States    []string          `yaml:"states,omitempty"`
	Unit      string            `yaml:"unit,omitempty"`
	Defects   []Defect          `yaml:"defects,omitempty"`
}

// StartsAt says whether the bundle has the relays at the levels c shows.
func (c Capture) StartsAt(b *Bundle) bool {
	for id, level := range c.Levels {
		if b.Controllers[id] != level {
			return false
		}
	}
	return true
}

// The serial ports a host's console may be on: its first and its second.
const (
	FirstPort  = "ttyS0"
	SecondPort = "ttyS1"
)

// HostPower is the host's power a capture shows, when it is not on: none is on.
type HostPower string

// PowerOff is the host off.
const PowerOff HostPower = "off"

// Defect is the answers at a path the capture holds that strict JSON refuses: their path, and the one way they break. A
// path with a query names the one answer to that query, as a parent's expand that inlines a broken member.
type Defect struct {
	Path   string        `yaml:"path"`
	Breaks redfish.Fault `yaml:"breaks"`
}

// The bounds on the captures a set lists, on a capture's switches, levels and defects, and on the states a tree declares.
const (
	maxCaptures   = 16
	maxRefEntries = 64
	maxStates     = 64
)

// Key identifies a controller set by the name of the BMC image it runs.
type Key struct {
	Image Image `yaml:"image"`
}

// Image is the parts of a BMC image's name that its family's key names: the image's line and build channel, where it
// has them, and its version. A part the family's key does not name is empty.
type Image struct {
	Line    string `yaml:"line,omitempty"`
	Channel string `yaml:"channel,omitempty"`
	Version string `yaml:"version"`
}

// StatedRow is one hand-written binding row.
type StatedRow struct {
	At string `yaml:"at"`
	// Stated is true of every row: a hand-written row says nothing of it, and a generated one is set by its maker.
	Stated    bool   `yaml:"-"`
	Source    string `yaml:"source"`
	Transform string `yaml:"transform"`
	Form      string `yaml:"form"`
	// Shared lets the row's name stand at the authoritative places of several quantities, which then share it.
	Shared bool `yaml:"shared,omitempty"`
}

// Divergences is the platform's register of stated differences from the hardware.
type Divergences struct {
	Header  `yaml:",inline"`
	Entries map[string]Divergence `yaml:"entries"`
}

// Divergence is one stated difference.
type Divergence struct {
	Path string `yaml:"path"`
	What string `yaml:"what"`
	From string `yaml:"from"`
}

// Images is the tree's catalogue of the firmware images an update service takes, each by the SHA-256 of its bytes.
type Images struct {
	Header  `yaml:",inline"`
	Entries []ImageEntry `yaml:"images"`
}

// ImageEntry is one image: the versions it sets, by firmware key as a bundle's components give them, or the refusal it is
// refused with, by the name a controller set states.
type ImageEntry struct {
	SHA256 string            `yaml:"sha256"`
	Sets   map[string]string `yaml:"sets,omitempty"`
	Refuse string            `yaml:"refuse,omitempty"`
}

// States is the platform's register of the named states its captures show.
type States struct {
	Header  `yaml:",inline"`
	Entries map[string]State `yaml:"entries"`
}

// State is one named state: a part of the hardware degraded, or a configuration, that a capture shows.
type State struct {
	What string `yaml:"what"`
}
