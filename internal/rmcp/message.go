// SPDX-License-Identifier: BSD-3-Clause

package rmcp

import "github.com/sineferro/tyto/internal/ipmi"

// Message is an IPMI message as a LAN carries it, a request or a response.
type Message struct {
	// To is the address the message goes to and ToLUN the logical unit there; From and FromLUN are where it comes from. A
	// request goes to the responder and its response goes back to the requester.
	To, ToLUN     uint8
	From, FromLUN uint8
	// NetFn is even in a request and odd in its response.
	NetFn uint8
	// Sequence is the requester's, which the response repeats.
	Sequence uint8
	Command  uint8
	// Completion is a response's completion code. A request has none.
	Completion uint8
	Data       []byte
}

// checksum is the byte that makes the bytes it follows sum to zero, so that it is zero over bytes that end in theirs.
func checksum(b []byte) byte {
	var sum byte
	for _, c := range b {
		sum -= c
	}
	return sum
}

// ParseMessage reads a message whose two checksums hold. Data may share b's memory.
func ParseMessage(b []byte) (Message, error) {
	const header = 6 // the bytes before the data of a request
	if len(b) < header+1 {
		return Message{}, malformed("short message")
	}
	if checksum(b[:3]) != 0 || checksum(b[3:]) != 0 {
		return Message{}, malformed("checksum")
	}
	m := Message{To: b[0], ToLUN: b[1] & 3, NetFn: b[1] >> 2, From: b[3], FromLUN: b[4] & 3, Sequence: b[4] >> 2,
		Command: b[5], Data: b[header : len(b)-1]}
	if m.NetFn&1 != 0 {
		if len(m.Data) == 0 {
			return Message{}, malformed("response without a completion code")
		}
		m.Completion, m.Data = m.Data[0], m.Data[1:]
	}
	return m, nil
}

// MarshalBinary writes the message and its checksums.
func (m Message) MarshalBinary() ([]byte, error) {
	response := m.NetFn&1 != 0
	if m.NetFn > 0x3f || m.Sequence > 0x3f || m.ToLUN > 3 || m.FromLUN > 3 || !response && m.Completion != 0 {
		return nil, ipmi.ErrValue
	}
	b := []byte{m.To, m.NetFn<<2 | m.ToLUN}
	b = append(b, checksum(b), m.From, m.Sequence<<2|m.FromLUN, m.Command)
	if response {
		b = append(b, m.Completion)
	}
	b = append(b, m.Data...)
	return append(b, checksum(b[3:])), nil
}
