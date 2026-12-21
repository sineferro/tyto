// SPDX-License-Identifier: BSD-3-Clause

// Package ipmi reads and writes the datagrams of IPMI over LAN, as the IPMI v2.0 specification (revision 1.1) lays them
// out, and holds the crypto of an RMCP+ session. A managed system and a remote console share it: both read with Decode.
// It also holds what a controller and the surface that serves it say to each other: the device and the chassis, the users
// and the access of a channel, the LAN parameters, the settings of serial over LAN, the readings of sensors, the OEM rows,
// and the refusals of those commands. None of these holds the state of a managed system: a controller does. The Window of a
// session is its caller's to keep.
//
// Decode takes a datagram apart as far as it can without a key. A datagram of a session is then opened by the Cipher
// that the session's Handshake gave. Of IPMI 1.5 only the framing of a message outside a session is here, since a console
// asks for a channel's authentication capabilities that way before it opens an RMCP+ session; a 1.5 session is not.
//
// The datagram and the session are in datagram.go, message.go, cipher.go, handshake.go, setup.go and suite.go, the payload and
// the settings of serial over LAN in sol.go, and the errors of the package in errors.go. The network functions, and the
// commands asked before a session, are in command.go, and what requests an OEM row is of in oem.go. The rest of what a
// controller and its surface say to each other is in chassis.go, users.go, lan.go and sensors.go.
//
// Every read is bounded by its input, which Decode bounds in turn, and a length that does not account for every byte is
// refused. Reserved bits and fields are written as zero and ignored when read. Every refusal wraps one of the package's
// errors and may name the rule that was broken, in fixed words: it holds no byte and no number of the input, since the
// input may hold a credential. Keys never show in an error or a printed value.
//
// The package reads no clock and no source of randomness. The caller gives each random number, initialization vector and
// session id, so the same inputs make the same bytes.
package ipmi
