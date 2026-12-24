// SPDX-License-Identifier: BSD-3-Clause

// Package ipmi holds what platform data and what serves it both say of IPMI, as the IPMI v2.0 specification (revision 1.1)
// numbers it: the firmware revision, the boot options, the LAN parameters and the JSON values they are, the units of serial
// over LAN, the ids of sensors, the cipher suites and their algorithms, the privilege levels and the OEM rows. It holds no
// datagram of IPMI over LAN, and nothing of a session.
//
// The network functions, and the commands asked before a session, are in command.go, and what requests an OEM row is of
// in oem.go. The rest is in chassis.go, privilege.go, lan.go, sensors.go, sol.go and suite.go, and the errors of the
// package in errors.go.
//
// Every refusal is one of the package's errors, in fixed words: it holds no byte and no number of what was refused.
package ipmi
