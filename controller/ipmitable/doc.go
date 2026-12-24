// SPDX-License-Identifier: BSD-3-Clause

// Package ipmitable holds what the table that a controller keeps for IPMI and the surface that serves it say to each other,
// as the IPMI v2.0 specification (revision 1.1) numbers it: the device and the chassis, the users and the access of a
// channel, the LAN parameters, the settings of serial over LAN, the readings of sensors, the event log, and the refusals of the
// commands that read and write them. None of these holds the state of a managed system: a controller does.
//
// Every refusal is one of the package's errors, in fixed words: it holds no byte and no number of what was refused.
package ipmitable
