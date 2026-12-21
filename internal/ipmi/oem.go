// SPDX-License-Identifier: BSD-3-Clause

package ipmi

import "bytes"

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
