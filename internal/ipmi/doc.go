// SPDX-License-Identifier: BSD-3-Clause

// Package ipmi holds what a controller and the surface that serves it over IPMI say to each other, as the IPMI v2.0
// specification (revision 1.1) numbers it: the device and the chassis, the users and the access of a channel, the LAN
// parameters, the settings of serial over LAN, the readings of sensors, the cipher suites and their algorithms, the
// privilege levels, the OEM rows, and the refusals of those commands. None of these holds the state of a managed system:
// a controller does. The datagrams of IPMI over LAN and the crypto of a session are in internal/rmcp.
//
// The network functions, and the commands asked before a session, are in command.go, and what requests an OEM row is of
// in oem.go. The rest is in chassis.go, users.go, lan.go, sensors.go, sol.go and suite.go, and the errors of the package
// in errors.go.
//
// Every refusal is one of the package's errors, in fixed words: it holds no byte and no number of what was refused.
package ipmi
