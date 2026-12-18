// SPDX-License-Identifier: BSD-3-Clause

package ipmi

// The limits of what a managed system may be configured with, which the view that serves it and the reader of its
// configuration both hold to.
const (
	// MaxChannel is the highest number a LAN channel may have. The lowest is 1.
	MaxChannel = 11
	// MaxSessions is the most sessions that Get Session Info can count.
	MaxSessions = 63
)

// The channel and its limit where the configuration states none.
const (
	DefaultChannel uint8 = 1
	DefaultLimit         = PrivilegeAdministrator
)

// The network functions of the group extensions and of the OEM groups, whose commands share their numbers: the request's
// body says which group's it is.
const (
	NetFnGroup    uint8 = 0x2c
	NetFnOEMGroup uint8 = 0x2e
)

// NetFnChassis and NetFnTransport are the network functions of the chassis commands and of those of a channel's medium.
const (
	NetFnChassis   uint8 = 0x00
	NetFnTransport uint8 = 0x0c
)

// The network function of the commands a console asks before it has a session, and their numbers.
const (
	NetFnApp                          uint8 = 0x06
	CommandAuthenticationCapabilities uint8 = 0x38
	CommandCipherSuites               uint8 = 0x54
)

// Sessionless says whether a console asks the command before it has a session, so that it can need no level.
func Sessionless(netFn, command uint8) bool {
	return netFn == NetFnApp && (command == CommandAuthenticationCapabilities || command == CommandCipherSuites)
}

// IsRequest says whether a network function is one that a request has: of six bits, and even.
func IsRequest(netFn uint8) bool { return netFn <= 0x3f && netFn&1 == 0 }
