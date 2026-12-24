// SPDX-License-Identifier: BSD-3-Clause

// Package machine is the machine API: what every machine offers its observers.
//
// A machine holds the truth of one node: power, resets, boot settings, firmware slots and signals. Every surface and
// controller reads and changes it through this API, and none keeps a copy of its own but the one a stale surface
// answers reads from, which writes never touch.
//
// Core has one writer. It applies each command, and each transition that falls due, whole, and publishes a view that
// never changes once published, so a reader sees the machine before a step or after it, never inside one. A Hook runs
// on the same writer for one controller: it may answer a command as applied without the machine taking it, and land
// what it held back inside a later step, so that no reader, a snapshot included, sees the machine between a step and
// what the step lands. An operator's physical act is never refused, but a write to a computer's console is its
// host's act, refused while the host does not run. A request from a controller passes the machine's guards and may be
// refused.
//
// A computer has a serial console, which is no state of the machine: no view, event or snapshot holds it. What its host
// writes is a stream that a reader follows from a position, and what is typed to the host waits for the host to read it.
// Each is bounded, and neither a reader that falls behind nor one that types too fast ever holds the machine up. Whether the
// host runs, which it must to write and to be typed to, is told there too: a reset may hold it while its power stays on.
//
// A computer's host is run by the timers that walk its POST and answer its OS's graceful requests, or, once Attach has
// given it one, by a backend outside the machine, which is given orders for the moments of its life and tells the machine
// what its guest does of its own accord. An order reaches a backend only once readers see the step it came of, and the writer
// never waits for a backend. No reader can tell which runs a host, but for what the backend itself does with it. A backend
// is attached to a computer in any state, and is given a start at once where the computer is powered; TakeBackends hands
// the backends of a machine to the one that replaces it, with the orders that wait for them and a restart asked for.
//
// A computer's host may wait for its BIOS: where AttachBIOS gave it one, the host's start at each power-on and each host reset is
// held, its guest's own reset included, for at most BIOSWait, and the BIOS is asked, off the writer, for the computer's boot
// request. Its controller answers with a Boot that carries the ask, which sets the request and starts the host, an empty one
// setting none; a hold that ends unanswered starts it with no request, and an answer after that, or of an earlier hold, is
// refused. A guest that runs when the hold ends is reset, once, into the start. Powering off ends a hold; a reset in one,
// the guest's own too, leaves it, unless the reset takes time, after which the POST holds anew; its firmware's handover in
// one is refused, and a graceful request in one is taken to no effect, as no OS is up.
//
// A backend's guest has the serial console: its text is the computer's output, which no reader or operator can write to, and
// what is typed reaches it as orders, held to a bound and dropped at a reset or kill. Its firmware's handover to a boot
// entry ends the POST: the timers walk the states to the last before boot complete and wait there, the handover passes the
// rest at once and consumes a one-time boot request, and a firmware with nothing to boot gives the platform's no-boot state,
// from which a handover still completes the boot. A word of a start that is not the one running, or from before the last reset
// the machine ordered of it, changes nothing, but for text the guest wrote, which is always in order. A POST hang has the
// backend stop its guest where the walk reaches the state or at the handover, whichever is first, and the machine holds the
// handover until the hang is cleared or moved to a state the walk has passed.
//
// A backend's start and reset carry what the boot they begin is given: the boot request, the order of boot entries written
// since the backend was attached, and whether the boot finds nothing. A boot consumes only the request it was given, so one
// written after it began waits for the next, and the setup that a request asked for consumes it where the firmware opens it. A
// guest that resets itself is given a reset of the machine's where its boot has something to be given, and is left as it is
// otherwise. The firmware's own order comes back to the machine, and is the machine's unless an order was written since.
//
// A backend is told too what is attached to its computer: a start and a reset carry the image of each virtual media slot and
// which network cables are out, and a computer that runs is given a media or a cable order when either changes, each with all
// of it, so that the backend keeps no memory. A computer that is off is told at its start. A machine that takes over the
// backend, and one whose state is restored, tell it what they hold where that is not what it was last told.
//
// A machine that another is to replace is at rest from SaveAtRest, and the other from InstallAtRest to TakeBackends: time
// stands still for it, so that a transition or tick that falls due meanwhile happens once, on the machine that goes on,
// which is the old one where Resume ends its rest. Neither blocks anyone: a machine at rest answers and takes commands.
//
// The power button of a computer that is off turns it on, and on one that runs asks its OS as a graceful shutdown does,
// which a computer with no host cannot, so it turns off. Its hold turns a computer that runs off at once. Of a backend's
// OS the machine gives the press at once, after the OS's delay or never, as the OS answers; the backend's guest then
// turns the computer off by itself. A graceful restart there is a press, the guest's off within five minutes of it, and
// a power-on of the computer once its power-off has ended, through the guards and constraints of any power-on.
//
// A computer's RTC is the machine's own clock for it: an offset from the node's clock, set by what the guest's RTC does,
// and held with the computer's other regions, so that it outlives its power, a loss of AC, a snapshot and a restore.
// A change of under two seconds from the offset held is no set. Each date that the machine stamps holds what the offset was
// then, where there was any.
//
// A snapshot is taken between steps, once every transition due by then is applied. Restoring one is two calls: Prepare
// reads and checks it within fixed bounds, changing nothing, and Install then makes it the state as one step, failing
// only on a machine that has stopped. A caller checks everything else it restores alongside between the two, so that a
// refusal anywhere leaves the machine as it was.
package machine
