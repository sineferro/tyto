// SPDX-License-Identifier: BSD-3-Clause

// Package ipmiclient is a remote console of IPMI over LAN for tests: it opens RMCP+ sessions, runs commands in them and
// outside them, and breaks the protocol where a test asks it to. It shares its codec, internal/rmcp, with the server it
// tests, so testing/clients/goipmi holds it to a server that does not.
//
// Nothing is sent that a test did not ask for. A Login is the Open Session Request and RAKP Messages 1 and 3 alone, the
// last of them an error where the password is wrong; a console of the field asks for the Capabilities and the CipherSuites
// first, and for a privilege level with SetPrivilege after, since a session starts at the level of a user.
//
// A test misbehaves in one of three ways. The steps of a Setup can be left out, repeated, or given another Handshake
// between two of them, and a step goes on from where the last one left off even when that failed. Outgoing sees each
// datagram on its way out and says what is sent in its place. Send and Receive carry any bytes at all, and a Session
// seals a payload for Send under the ID and the Sequence that the test sets.
//
// What the server refuses is told apart: a StatusError in a session setup, a CompletionError from a command, ErrSilent when
// nothing comes, and the connection's own error, such as syscall.ECONNREFUSED, when the port is closed. The answer is given
// beside the first two.
//
// Silence is best told by a Fence. The call then sends a ping after its datagrams, and the pong ends it: ErrSilent when
// nothing came first, and an error when the request was answered twice. That rests on a server that answers in the order
// of arrival, so it is off until a test that has such a server sets it. Send and Receive can do the same by hand. With
// Prompt an answered call leaves its pong, which a server that the command has go down never sends.
//
// Without a fence, or without its pong, silence is a wait on the Client's clock. On a clock.Driven the test advances it
// while the call runs on a goroutine of its own, and an answer that is on its way through the kernel by then passes for
// silence. Give the Client a clock of its own, not the server's: BlockUntil on a clock they share sees the server's
// timers, and to wait out a silence there would age the server's sessions. The context bounds a call whatever the clock
// does.
//
// Activate has a session take up serial over LAN. Its packets come at any time, so those that come during another call wait for
// the payload's own Next, Type and Read. Read and Type keep to the protocol as a console of the field does, but for sending
// nothing again by themselves, and Send and Next carry packets as a test makes them.
//
// Every random number, initialization vector, session id and tag derives from the seed and the count of those drawn
// before it, so the same calls, met by the same answers, send the same bytes.
package ipmiclient
