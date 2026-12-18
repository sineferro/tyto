// SPDX-License-Identifier: BSD-3-Clause

// Package ipmi is the IPMI over LAN view: the managed system's end of RMCP+, which opens and keeps the sessions and hands
// each command to the one that serves it. An Engine takes a datagram and gives the one that answers it, so it opens no
// socket, and it arms no timer: what has run out by the clock is gone the next time the engine is asked anything.
//
// A login is an Open Session Request and RAKP Messages 1 and 3. Until the last of them holds it is a setup, which takes no
// session's slot. At most 64 setups are kept, and none for longer than the inactivity timeout. A new one takes the place of
// the oldest that is over, or else of the oldest. A message of a setup that comes again, the same in every byte and from the
// same address, is given the same answer again and changes nothing; an Open Session Request does so until its login is
// over, and then begins another.
//
// A setup is over at the first RAKP Message 3 that follows an accepted RAKP Message 1, whether it holds or not. A RAKP
// Message 3 that reports an error ends the setup at any step, and is not answered. After an accepted RAKP Message 1 it is a
// failed login.
//
// A session starts at the level of a user, or lower where its limit is. The limit is the least of the level asked for in RAKP
// Message 1, the user's, the channel's and the cipher suite's: the level in the Open Session Response does not bind the one
// that RAKP Message 1 asks for, within the last two. A session is found by its id alone, so a console whose address changes
// keeps it.
//
// A request gets one answer, in the framing it came in. A datagram that breaks a rule of the protocol gets none, and is
// counted under the reason. No answer, error or count holds a byte of a password.
package ipmi
