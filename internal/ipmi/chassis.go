// SPDX-License-Identifier: BSD-3-Clause

package ipmi

// Revision is a firmware revision as Get Device ID gives it: a major of seven bits, and a minor in BCD.
type Revision struct{ Major, Minor uint8 }

// The boot options that a chassis may have, by their parameters in Set and Get System Boot Options.
const (
	BootProgress    uint8 = 0 // whether options are being set
	BootClearing    uint8 = 3 // what does not clear the valid bit of the flags
	BootAcknowledge uint8 = 4 // who has handled the boot information
	BootFlagsOption uint8 = 5
)
