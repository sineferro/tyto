// SPDX-License-Identifier: BSD-3-Clause

package ipmi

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

// BodyRedfish is the defining body of a group extension whose commands hand out credentials for Redfish, which are for the
// system interface alone.
const BodyRedfish = 0x52

// GroupOf is what the data of a request under the network function begins with to name whose command it is, as that of its answer
// does, none for a function that is of no groups. It is false for data too short to hold that.
func GroupOf(netFn uint8, data []byte) ([]byte, bool) {
	size := GroupSize(netFn)
	if len(data) < size {
		return nil, false
	}
	return data[:size], true
}

// GroupSize is how many bytes name a group under the network function: the code of a defining body or the number of a
// manufacturer, and none for a function that is of no groups.
func GroupSize(netFn uint8) int {
	switch netFn {
	case NetFnGroup:
		return 1
	case NetFnOEMGroup:
		return 3
	}
	return 0
}
