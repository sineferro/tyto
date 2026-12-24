// SPDX-License-Identifier: BSD-3-Clause

package ipmitable

import "github.com/sineferro/tyto/internal/ipmi"

// NetFnChassis and NetFnTransport are the network functions of the chassis commands and of those of a channel's medium.
const (
	NetFnChassis   uint8 = 0x00
	NetFnTransport uint8 = 0x0c
)

// GroupOf is what the data of a request under the network function begins with to name whose command it is, as that of its answer
// does, none for a function that is of no groups. It is false for data too short to hold that.
func GroupOf(netFn uint8, data []byte) ([]byte, bool) {
	size := ipmi.GroupSize(netFn)
	if len(data) < size {
		return nil, false
	}
	return data[:size], true
}
