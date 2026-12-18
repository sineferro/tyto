// SPDX-License-Identifier: BSD-3-Clause

package ipmi

import (
	"bytes"
	"errors"
)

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

// ErrGuard refuses an act of an OEM command while the host is not as the command needs it.
var ErrGuard = errors.New("ipmi: the host is not in the state that the command is for")

// OEMMatch is the requests that a row of the OEM and group-extension commands is of.
type OEMMatch struct {
	NetFn, Command uint8
	// Group is what the data begins with to name the group whose command it is, as that of the answer does; none for a network
	// function that is the vendor's own.
	Group []byte
	// Length is how many bytes follow the group, below zero for any.
	Length int
	// Data is what those bytes begin with.
	Data []byte
}

// Takes says whether a request is one of m's.
func (m OEMMatch) Takes(netFn, command uint8, data []byte) bool {
	rest, ours := bytes.CutPrefix(data, m.Group)
	return ours && netFn == m.NetFn && command == m.Command && bytes.HasPrefix(rest, m.Data) &&
		(m.Length < 0 || m.Length == len(rest))
}

// Covers says whether m takes every request that o does. Rows of fewer than 256 take between them all that one does only where
// one of them alone does: each names one value of a byte, or one length.
func (m OEMMatch) Covers(o OEMMatch) bool {
	return m.NetFn == o.NetFn && m.Command == o.Command && bytes.Equal(m.Group, o.Group) && bytes.HasPrefix(o.Data, m.Data) &&
		(m.Length < 0 || m.Length == o.Length)
}
