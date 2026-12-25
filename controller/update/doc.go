// SPDX-License-Identifier: BSD-3-Clause

// Package update is what a simulated controller does with a firmware image: it reads one as it streams, pushed, in a form or
// fetched, judges it by what its digest names, and runs the update that sets its versions. A Runner is of one controller. The
// Ledger is of the node, for the operator to read and to arm, and outlives the controllers' lives.
//
// A firmware update hashes its image as it streams and keeps none of it. Where its set states phases, an update that
// sets versions runs them on the node clock: the transfer is the request itself, the verify takes its stated time, the
// machine then flashes every image in one act, all or none, and the new images wait for the reset that realises them. A
// second update is refused in the busy form from the first's transfer to the end of its apply. What else is refused
// from the verify to the end of the apply is the set's lock, roost data: its own Manager reset, every other write, both
// or neither, since the Redfish standard requires no lock. The lock judges only requests; an operator's reset of the
// controller stands for one nothing can refuse. Whether an apply survives is the machine's to say: it ends early only
// where a power change or a reset reaches the part it writes, as the machine's chart states. A reset of the controller
// loses its Tasks and abandons the updates still verifying, and reaches the parts it flashes as any reset does.
//
// An update's Task is running until that reset, and then completed. Where the set says so, it is completed as soon as every
// image is applied, and the reset is left to the client, whose update goes on in the ledger alone: whatever becomes of an
// image that waits, the Task stays as it is. That shows what one updater expects, which waits for the Task before it resets
// anything, and which a Task lost with the controller's memory in that reset would leave with a failure. It is not what every
// BMC does.
//
// Where the set says so, the controller makes that reset by itself, its computer's before its own, as many controllers restart
// after their update. It takes no other update until it has, and waits for a transition of the computer to end. A reset is made
// once: where the machine refuses it for another reason, or the computer is off, the image waits for another's. A controller
// reset meanwhile has forgotten that it was to make one, as has one restored from a snapshot; one that was down and comes up
// again with no reset has not, and makes it then.
//
// A set can have a fetched image come after the answer: the Task is there first, and the claim that keeps another update out
// holds until the image has arrived. What ends the controller's life or its machine ends the fetch, for no client waits for it.
// A set can also have the Task completed once the image has arrived and is not refused, as a device does that hands its image on
// to a computer and hears no more of it. The run in the ledger follows the image to its end.
//
// An image that sets firmware of the part that installs the controller's computer is given to the machine as an install, by
// whatever way it came: Runner.Judge says what an image sets, and Runner.deliver is the one way from there to the machine.
// Its update is followed to its end in a set of no phases too, from the apply on: the install holds the computer for as long as
// its hardware says, and only the machine knows how it ends.
//
// The catalogue may name an image by its first bytes, so that a site may join a text of its own to the end, as some images are
// configured: the hash is then read at each size stated as the bytes pass. The text may hold a password, so of it nothing is kept
// or shown but the digest of the whole.
//
// An operator's stall holds an update in the phase it names, the phase's effect on the machine held back with it, so
// that a test can meet a BMC whose update hangs. A clear runs the held phase whole from then; a reset of the controller
// or a crash abandons an update held before its activate, and ends a stall in activate, whose update goes on. A stall in
// activate holds back the reset that the controller makes by itself.
//
// Where the platform states firmware steps, an update that sets versions is judged against them at acceptance, after
// the image's own rules, on what the machine would hold once everything staged is active, the slots it writes and the
// images pending or applying included. It is judged from the one bundle the active slots match, else from the node's. A
// result that is one bundle's is taken where that bundle may follow; any other is judged only by what it changes, so a
// part off every bundle that the update leaves alone never blocks it (machine/fw's Allowed).
package update
