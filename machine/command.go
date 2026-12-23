// SPDX-License-Identifier: BSD-3-Clause

package machine

import (
	"maps"
	"slices"
	"time"

	"github.com/sineferro/tyto/machine/fw"
)

// Command is one write to machine state, from one source.
type Command struct {
	From Source
	Act  Act
}

// Source is who issued a command. ID names the controller or computer by its platform id, which the machine
// checks against that caller's wiring; the operator and the scheduler have none.
type Source struct {
	Kind SourceKind
	ID   string
}

// SourceKind is the class of a command's issuer.
type SourceKind string

const (
	Operator   SourceKind = "operator"
	Controller SourceKind = "controller"
	Computer   SourceKind = "computer"
	Scheduler  SourceKind = "scheduler"
)

// Act is what a command asks for. Only this package defines acts. An act is not changed once given to Do.
type Act interface{ act() }

// Result is how the machine answered a command. Constraint is the id of the hardware constraint that refused it.
type Result struct {
	Outcome    Outcome
	Constraint string
}

// Outcome is a command's result class; every outcome but Applied changed nothing.
type Outcome string

const (
	Applied     Outcome = "applied"
	Refused     Outcome = "refused"     // a request the hardware would not carry out
	Unreachable Outcome = "unreachable" // outside the caller's wiring or computer
	Invalid     Outcome = "invalid"     // an unknown target or a malformed argument
)

// Feed switches an external power feed: AC loss or restore.
type Feed struct {
	Feed string
	On   bool
}

// Power is a power request to a computer.
type Power struct {
	Computer string
	Op       PowerOp
}

// PowerOp is one power request. Shutdown and Restart ask the computer's OS, which may ignore them. A press of the power
// button turns a computer that is off on and, on one that runs, asks its OS as Shutdown does, where the computer has a
// host; one with none turns off. A hold of it turns the computer on if it is off and otherwise off at once.
type PowerOp string

const (
	On         PowerOp = "on"
	Off        PowerOp = "off"
	Button     PowerOp = "button"
	ButtonHold PowerOp = "button-hold"
	Shutdown   PowerOp = "shutdown"
	Restart    PowerOp = "restart"
	NMI        PowerOp = "nmi"
)

// Reset is a reset of one class to a computer, or to a controller for its own reset.
type Reset struct {
	Target string
	Class  ResetClass
	// Spares has a controller's own reset leave the applies of its parts under way, where the parts carry them out themselves.
	Spares bool `json:",omitempty"`
}

// ResetClass is a kind of reset; each firmware kind is realised by one.
type ResetClass string

const (
	HostReset       ResetClass = fw.HostReset
	DCCycle         ResetClass = fw.DCCycle
	ACCycle         ResetClass = fw.ACCycle
	ControllerReset ResetClass = fw.ControllerReset
)

// Reseat pulls a component and puts it back, with every part it carries that did not go out on its own. Under a board
// that is out, they go back on it and stay out until it comes back.
type Reseat struct{ Component string }

// Replace swaps a component for another of the same kind with a new serial, at Serial(Component), which the
// machine must hold. The new part is reseated well, and no fault of the old one stands on it: no misseat, condition,
// kept health, set link width, or hold, freeze or offset of its signals.
type Replace struct{ Component, Serial string }

// WriteSlot puts an image of one firmware kind of a component into one of its slots. A controller writes only
// the pending slot; the operator writes any, as a fixture several releases behind needs. An image of a kind no
// reset need realise lands in the active slot whichever is named.
type WriteSlot struct{ Component, Firmware, Slot, Version string }

// Flash is a controller writing images into the firmware of components, all of them or, refused, none. Each image is
// held in its part's applying slot for its For, and then lands in its pending slot, or in its active one where no
// reset need realise it. A part's apply is one transition, however many of its firmwares it writes: an image for a
// part already applying joins it, and the apply ends at the later of the two ends. A cut, or a reset that reaches the
// part, while it applies leaves what the firmware's rule says. An image of no time lands at once.
type Flash struct{ Images []FlashImage }

// FlashImage is the version a Flash writes into one firmware of a component, and how long the write takes.
type FlashImage struct {
	Component, Firmware, Version string
	For                          time.Duration
}

// Fault sets a named machine fault on a target, or clears it. Arg is the fault's parameter, such as the state
// a hung POST holds. A part taken out, absent, takes out every part it carries; one put back under a board that is out
// stays out until the board comes back.
type Fault struct {
	Target, Name, Arg string
	Clear             bool
}

const (
	FaultAbsent   = "absent"
	FaultPostHang = "post-hang"
	FaultMisseat  = "misseat"
	faultHold     = "hold"
	faultOffset   = "offset"
	// FaultDark is a part a flash left dead until it is replaced, and FaultFallback a part whose last flash was
	// interrupted and left it on its other image until a flash completes or it is replaced. Neither is set by a Fault.
	FaultDark     = "dark"
	FaultFallback = "fallback"
)

// The faults a host takes besides a hung POST, each until it is cleared: its POST leaves the settings staged for it
// unapplied, the next boot that consumes a boot request boots the default device instead (a fault spent by that boot),
// or its POST finds nothing to boot and ends at the host's no-boot state.
const (
	FaultUnconsumed     = "settings-unconsumed"
	FaultIgnoreOverride = "override-ignored-once"
	FaultNoBoot         = "no-bootable-device"
)

// FaultApplyFails is a host's next POST that has settings staged failing to apply them, a fault spent by that POST. Its
// Arg is the id of the message the failure shows, one of those its host states; a clear names none.
const FaultApplyFails = "settings-apply-fails"

// HostFaults are the faults a host takes, a hung POST first.
var HostFaults = []string{FaultPostHang, FaultUnconsumed, FaultIgnoreOverride, FaultNoBoot}

// SetSignal holds a signal at a value the operator chose. With no text it releases the signal, to be sampled again at
// the next tick: from its hold or freeze where one stands, and else from its offset. An offset set under a hold shows
// once a release ends the hold.
type SetSignal struct{ Quantity, Text string }

// Freeze holds a signal at the reading it last had, as a sensor that stops updating does: valid, and read by
// everything derived from it.
type Freeze struct{ Quantity string }

// Offset adds By, decimal text, to each reading the model gives a signal from the next tick, as a sensor reading out of
// its range does; what reads the signal follows it. A counter takes none, and nor does a signal the offset could drive
// past the range a number can be written in, from the value it was given where it is an input given one.
type Offset struct{ Quantity, By string }

// SetInput gives an input signal the value something outside the machine has it at, decimal text, to read from the next
// tick until it is given another. It is no fault, and a hold, a freeze or an offset stands over it. It takes no value
// that the signal's offset would drive past the range a number can be written in.
type SetInput struct{ Quantity, Text string }

// Link sets the width, in lanes, a component's link trains at, as a layer driving its bus would; 0 is a link down. It
// holds until a reseat trains the link at its width again. What the link shows is the width set, capped by the faults
// standing on the part: none while it is out, its width seated badly while it sits badly.
type Link struct {
	Component string
	Width     int
}

// Misseat leaves a component badly seated: its link and that of every part it carries train at most at their width
// seated badly, as the platform states it, half their width where it does not, until a reseat seats it.
type Misseat struct{ Component string }

// Condition sets a condition on a component, with the health it gives the part, HealthWarning or HealthCritical, or
// ends the part's condition with HealthOK. A part whose condition is critical is not healthy to a power constraint.
type Condition struct{ Component, Health string }

// The health words of a part.
const (
	HealthOK       = "ok"
	HealthWarning  = "warning"
	HealthCritical = "critical"
)

// Boot is the boot request a computer consumes at its next boot: a target and mode, opaque to the machine,
// and the boot entry a one-time next-boot target names. An empty Target clears the request, and an empty Mode
// the mode; a request that is not Continuous is consumed at boot complete, its mode kept. A Disabled request holds
// its target and mode, and no boot consumes it. One that Lapses is the end that a controller gives a request of its own accord,
// which no write asked it for. A computer that a backend runs consumes only the request its boot was given, so one written
// after the boot began waits for the next.
type Boot struct {
	Computer, Target, Mode, Next string
	Continuous, Disabled, Lapses bool
	// Ask is the hold of the computer's start for its BIOS that the request answers, from its controller: the request is
	// taken, an empty one meaning none, and the host starts. An answer to a hold that is over is refused.
	Ask   uint64
	Order []string // the boot order written with the request; nil leaves it
}

// BootOrder is the boot entry order a computer's firmware reads.
type BootOrder struct {
	Computer string
	Entries  []string
}

// Media attaches an image to a virtual media slot of a computer; an empty Image detaches it.
type Media struct{ Computer, Slot, Image string }

// Cable pulls the network cable out of a computer's port, or with Out unset puts it back. It is physical: only the operator
// makes it, and it holds through the computer's power, resets and AC. Which ports a computer has the machine does not
// know; whoever carries the act names them.
type Cable struct {
	Computer, Port string
	Out            bool
}

// Stage queues settings a computer applies at its next POST, or applies them now where Now is set. A setting named
// BootEntries or BootMode is the boot order or mode the mailbox takes then.
type Stage struct {
	Computer string
	Settings map[string]string
	Now      bool
}

// Progress is a computer's boot progress reaching a state, as its host reports it. The machine issues it
// as the cause of a POST step; Do takes it from no one.
type Progress struct{ Computer, State string }

// owned is c with its own copy of every slice and map its act holds, so that no one outside the machine can
// change a command once given, nor one read from the history.
func owned(c Command) Command {
	switch a := c.Act.(type) {
	case Stage:
		a.Settings = maps.Clone(a.Settings)
		c.Act = a
	case BootOrder:
		a.Entries = slices.Clone(a.Entries)
		c.Act = a
	case Boot:
		a.Order = slices.Clone(a.Order)
		c.Act = a
	case Flash:
		a.Images = slices.Clone(a.Images)
		c.Act = a
	}
	return c
}

// GuestOff is the guest of a computer's start turning itself off, as only a computer with a backend does. The computer
// takes it from its own Source, for the start that runs and of no boot before the last reset that the machine ordered of
// it: Resets is how many the guest had been through, as the orders to its backend count them. Lost is the guest gone though
// nothing told it to go: the computer turns off as it does for any guest's off, and a restart asked of its OS is forgotten.
type GuestOff struct {
	Computer string
	Start    uint64
	Resets   uint64
	Lost     bool
}

// GuestReset is the guest of a computer's start resetting itself: the reset is over when the machine is told, and
// the host's POST begins at once. Resets is as in GuestOff.
type GuestReset struct {
	Computer string
	Start    uint64
	Resets   uint64
}

// GuestBoot is the firmware of a computer's start telling where its boot got: it handed over to what it boots (Found), or found
// nothing to boot. The machine takes it while the boot has states left to walk, and a handover also from the no-boot state,
// where a person picked what to boot, and no other time. Resets is as in GuestOff. Setup is the firmware opening the setup that
// the boot request asked for: the request is consumed, and the boot stays where it is until a handover. Ungiven is a boot
// that could not be given its request, which the machine keeps for the next, and OrderUngiven one that could not be given the
// order written last, which is given again.
type GuestBoot struct {
	Computer string
	Start    uint64
	Resets   uint64
	Found    bool
	Setup    bool
	Ungiven  bool

	OrderUngiven bool
}

// GuestOrder is the guest of a computer's start telling the order of boot entries its firmware has, in Entries as a JSON
// list, and Written how many orders it had been given when it read it, as the orders to its backend count them. The computer
// takes it from its own Source for any start it has had, unless an order was written since: the order is then the machine's.
type GuestOrder struct {
	Computer string
	Start    uint64
	Entries  string
	Written  uint64
}

// GuestWrote is the guest of a computer's start writing Text, any bytes, to its serial console. It is no state of the machine
// and no event, and the computer takes it from its own Source for any start it has had, whether that runs or not.
type GuestWrote struct {
	Computer string
	Start    uint64
	Text     string
}

// Tick is the scheduler's 1 s tick, the cause of the batch that samples the signals.
type Tick struct{}

// OS sets how a computer's OS answers a graceful request from now on: Delay is the time a delaying one takes.
type OS struct {
	Computer string
	Response Response
	Delay    time.Duration
}

func (Feed) act()       {}
func (Power) act()      {}
func (Reset) act()      {}
func (Reseat) act()     {}
func (Replace) act()    {}
func (WriteSlot) act()  {}
func (Flash) act()      {}
func (Fault) act()      {}
func (SetSignal) act()  {}
func (Freeze) act()     {}
func (Offset) act()     {}
func (SetInput) act()   {}
func (Link) act()       {}
func (Misseat) act()    {}
func (Condition) act()  {}
func (Boot) act()       {}
func (BootOrder) act()  {}
func (Media) act()      {}
func (Cable) act()      {}
func (Stage) act()      {}
func (Progress) act()   {}
func (Tick) act()       {}
func (OS) act()         {}
func (GuestOff) act()   {}
func (GuestReset) act() {}
func (GuestBoot) act()  {}
func (GuestOrder) act() {}
func (GuestWrote) act() {}
