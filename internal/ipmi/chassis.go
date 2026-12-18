// SPDX-License-Identifier: BSD-3-Clause

package ipmi

// Device is what a managed system says it is, beside its firmware revision.
type Device struct {
	ID, Revision uint8 // the revision is of four bits
	Support      uint8 // bits 0 to 7: sensors, SDRs, SEL, FRU, IPMB receiver and generator, bridge and chassis
	Manufacturer uint32
	Product      uint16
	Auxiliary    *[4]byte // what it adds to its firmware revision, nil for nothing
}

// Revision is a firmware revision as Get Device ID gives it: a major of seven bits, and a minor in BCD.
type Revision struct{ Major, Minor uint8 }

// ChassisState is what Get Chassis Status tells of a chassis.
type ChassisState struct {
	On       bool
	Restore  RestorePolicy
	ByIPMI   bool // it was last put on over IPMI
	ACFailed bool // it last went off with its AC
	Identify IdentifyState
}

// RestorePolicy is what a chassis does when its AC comes back.
type RestorePolicy uint8

// The restore policies. The zero one is not known.
const (
	RestoreUnknown RestorePolicy = iota
	RestoreOff
	RestoreLast
	RestoreOn
)

// IdentifyState is how a chassis shows itself.
type IdentifyState uint8

// The identify states, as IPMI numbers them.
const (
	IdentifyOff IdentifyState = iota
	IdentifyTimed
	IdentifyForced
)

// ChassisControl is what Chassis Control asks for.
type ChassisControl uint8

// The controls, as IPMI numbers them.
const (
	PowerDown ChassisControl = iota
	PowerUp
	PowerCycle
	HardReset
	DiagnosticInterrupt
	SoftShutdown
)

// The boot options that a chassis may have, by their parameters in Set and Get System Boot Options.
const (
	BootProgress    uint8 = 0 // whether options are being set
	BootClearing    uint8 = 3 // what does not clear the valid bit of the flags
	BootAcknowledge uint8 = 4 // who has handled the boot information
	BootFlagsOption uint8 = 5
)

// KeepsUncontrolled is the bit of BootOptions.Clearing that has the flags stay valid though no Chassis Control comes in time.
const KeepsUncontrolled uint8 = 1 << 3

// BootOptions are the boot options of a chassis. Served and Invalid have a bit for each parameter.
type BootOptions struct {
	Served       uint8
	Invalid      uint8 // those marked invalid, which is all that the mark does
	InProgress   bool
	Clearing     uint8
	Acknowledged uint8
	Flags        BootFlags
}

// Serves says whether there is an option of the parameter.
func (o BootOptions) Serves(parameter uint8) bool { return o.Served>>parameter&1 != 0 }

// BootFlags are what the next boot is told, or each boot where they persist. Without Valid no boot takes the rest.
type BootFlags struct {
	Valid, Persistent, EFI bool
	Device                 uint8 // the selector of the device
	More                   BootMore
}

// BootMore is what else boot flags ask of the boot and have kept. tyto has no model of it.
type BootMore struct {
	ClearCMOS bool
	Verbosity uint8 // 0 to 2
}

// BootChange is what a Set System Boot Options changes: the mark of one parameter, and its value too, in its own fields of
// Value, unless that is nil. Mask are the bits of Acknowledged that are to change.
type BootChange struct {
	Parameter uint8
	Invalid   bool
	Mask      uint8
	Value     *BootOptions
}
