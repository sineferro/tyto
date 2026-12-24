// SPDX-License-Identifier: BSD-3-Clause

// Package rmcp reads and writes the datagrams of IPMI over LAN, as the IPMI v2.0 specification (revision 1.1) lays them
// out, and holds the crypto of an RMCP+ session. A managed system and a remote console share it: both read with Decode.
// The numbers and words that the datagrams carry and a controller knows too are in internal/ipmi. The Window of a
// session is its caller's to keep.
//
// Decode takes a datagram apart as far as it can without a key. A datagram of a session is then opened by the Cipher
// that the session's Handshake gave. Of IPMI 1.5 only the framing of a message outside a session is here, since a console
// asks for a channel's authentication capabilities that way before it opens an RMCP+ session; a 1.5 session is not.
//
// The datagram and the session are in datagram.go, message.go, cipher.go, handshake.go and setup.go, the payload of
// serial over LAN in sol.go, and the errors of the package in errors.go.
//
// Every read is bounded by its input, which Decode bounds in turn, and a length that does not account for every byte is
// refused. Reserved bits and fields are written as zero and ignored when read. Every refusal wraps one of the errors of
// this package or of internal/ipmi and may name the rule that was broken, in fixed words: it holds no byte and no number
// of the input, since the input may hold a credential. Keys never show in an error or a printed value.
//
// The package reads no clock and no source of randomness. The caller gives each random number, initialization vector and
// session id, so the same inputs make the same bytes.
package rmcp
