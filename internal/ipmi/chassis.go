// SPDX-License-Identifier: BSD-3-Clause

package ipmi

// Device is what a managed system says it is, beside its firmware revision.
type Device struct {
	ID, Revision uint8 // the revision is of four bits
	SDRs         bool  // it holds sensor data records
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
