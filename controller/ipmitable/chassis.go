// SPDX-License-Identifier: BSD-3-Clause

package ipmitable

import "github.com/sineferro/libhootl/ipmi"

// Device is what a managed system says it is, beside its firmware revision.
type Device struct {
	ID, Revision uint8 // the revision is of four bits
	Support      uint8 // bits 0 to 7: sensors, SDRs, SEL, FRU, IPMB receiver and generator, bridge and chassis
	Manufacturer uint32
	Product      uint16
	Auxiliary    *[4]byte // what it adds to its firmware revision, nil for nothing
}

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
	powerUp
	PowerCycle
	hardReset
	diagnosticInterrupt
	SoftShutdown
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

// Within says whether what o holds beside its flags is of parameters that served has a bit for, as a Set could have left them.
func (o BootOptions) Within(served uint8) bool {
	of := o.Invalid
	for parameter, set := range map[uint8]bool{ipmi.BootProgress: o.InProgress, ipmi.BootClearing: o.Clearing != 0,
		ipmi.BootAcknowledge: o.Acknowledged != 0} {
		if set {
			of |= 1 << parameter
		}
	}
	return of&^served == 0 && o.Clearing < 1<<5
}

// BootFlags are what the next boot is told, or each boot where they persist. Without Valid no boot takes the rest.
type BootFlags struct {
	Valid, Persistent, EFI bool
	Device                 uint8 // the selector of the device
	More                   BootMore
}

// The bits of the boot flags, in their first two bytes.
const (
	flagValid      = 1 << 7
	flagPersistent = 1 << 6
	flagEFI        = 1 << 5
	deviceMask     = 0x0f << 2
	flagClearCMOS  = 1 << 7 // of the second byte
)

// BootFlagsSize is the bytes that the flags of a boot option are.
const BootFlagsSize = 5

// DecodeBootFlags is the flags that the five bytes of the boot option are, and whether the option's bytes are all ones that
// a common controller takes: what is reserved is clear. The verbosity, the redirection and the mux setting are numbers, of which
// IPMI gives the last no meaning.
func DecodeBootFlags(b [BootFlagsSize]byte) (BootFlags, bool) {
	f := BootFlags{Valid: b[0]&flagValid != 0, Persistent: b[0]&flagPersistent != 0, EFI: b[0]&flagEFI != 0,
		Device: b[1] & deviceMask >> 2, More: BootMore{ClearCMOS: b[1]&flagClearCMOS != 0, Verbosity: b[2] >> 5 & 3}}
	redirection, mux := b[2]&3, b[3]&7
	return f, b[0]&^(flagValid|flagPersistent|flagEFI) == 0 && f.More.Verbosity < 3 && redirection < 3 && mux < 3 &&
		b[3] < 1<<4 && b[4] < 1<<5
}

// Bytes are the five bytes of the boot option that the flags are.
func (f BootFlags) Bytes() [BootFlagsSize]byte {
	out := [BootFlagsSize]byte{0, f.Device << 2, f.More.Verbosity << 5, 0, 0}
	for _, b := range []struct {
		on  bool
		at  int
		bit byte
	}{{f.Valid, 0, flagValid}, {f.Persistent, 0, flagPersistent}, {f.EFI, 0, flagEFI}, {f.More.ClearCMOS, 1, flagClearCMOS}} {
		if b.on {
			out[b.at] |= b.bit
		}
	}
	return out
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
