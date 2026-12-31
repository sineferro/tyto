// SPDX-License-Identifier: BSD-3-Clause

// Package backend is the port through which something outside the machine runs a computer's host.
//
// # Orders
//
// A machine gives a backend its orders one at a time and in order, on a goroutine that serves that backend alone: Do may
// take as long as it likes, and may call the machine, which never waits for it. A start is the computer's power coming on,
// numbered from 1 for each computer, and every order carries the number of the start it is of; a kill, that of the start it
// ends. A backend that can end a start that is still under way is told of a kill as soon as it waits, as a Doomer. An order
// carries too how many resets the machine has ordered of that start, a reset order itself the last of them, and that
// count tells a guest's word from before a reset from one after it.
//
// # Bounds
//
// Only so many orders wait for a backend that is slow. Past them a press, an NMI and a typing are dropped, a reset takes the
// place of all that wait but starts and kills, and a kill takes the place of all that wait, a start and an earlier kill among
// them. So neither is lost, the count of a reset may go up by more than one, and a kill may name a start the backend was never
// given, and it ends whatever still runs of any start up to its own. Of the pauses and resumes that wait past the bound only
// the last is kept, since it alone matters; and what is typed and waits goes with the kill or reset that comes after it, as a
// guest that lost its power or was reset reads none of it.
//
// # What an order asks
//
// A press asks the guest's OS to shut down or to restart, and the backend does not tell which: the machine itself powers
// the computer on again once the guest of a restart has turned off. A press is given at once, or after the delay the
// OS has, and none where the OS ignores it. A computer may be powered when its backend is attached to it or handed on to
// a new machine, and then it is given a start, or a kill where the computer is off and a start runs, or has no host.
// Orders the machine it replaces gave come first, in order, and what falls due in the handing on is ordered once.
//
// A pause stops the guest where it is, and a resume lets it go again; a reset of a guest that is paused leaves it going, and
// a resume of one that is not paused changes nothing. A typing is text the guest's console is to be given, in order. A backend
// holds only so much of what the guest has not read, and drops, untold, a typing that it has no room for.
//
// # What a start and a reset carry
//
// A start and a reset carry what the boot they begin is given: the boot request, the order of the boot options last written, and
// whether the boot finds nothing. Each carries all of it, as the machine holds it once the act that brings the order is over, so
// that what an order that a kill replaced was to give is given by the next. The order the guest's firmware has comes back
// as the list of the boot options in the rank it gives them, and is told only where it differs from the one last given or told.
//
// A start and a reset carry too what is attached to the computer: the image each of its virtual media slots holds, which of
// its network ports are not up, and which of the parts work that a Parts backend names. A media, a cable and a part order tell of
// a change while a start runs, and a computer that is off is told at its start. Each carries all of it, not the change, so that
// a backend keeps no memory of it, and one that a kill left unheard of the changes is right at its next start. Of the media,
// cable and part orders that wait only the last of each matters: a newer takes the place of the one that waits, when no start,
// kill or reset follows that one, and past the bound it takes the place of all of its op that wait, as a pause and a resume do.
// A machine that takes over a computer's backend, or has its state replaced, tells it what it holds where that is not what the
// backend was last told.
//
// A part works while it is in, has power, is not dark, and has a link that is up where it has one. It is told with the number of
// times that it has gone since the backend was attached, so that one which went and came back in one act, as a reseat has it, or
// while an order waited, is seen to have gone.
//
// # The machine's AC
//
// A Mains backend is told as the machine loses its AC and as it has it again, whether or not its computer's host ran: a dark
// comes after the kill of a host that did, and a lit ahead of the start of one that comes on then. An AC cycle gives both. Of
// those that wait only the last dark, and the lit after it, matter: a newer dark takes the place of both, and no kill or reset
// does.
//
// # A reset that was asked for from within
//
// A backend may ask for its computer's reset, for a device that it has in it. The reset order that serves the asking carries
// its number, by which the backend knows it from a client's that was ordered before. One that was under way as the machine's
// state was put back never comes, which a lapse says. A kill ends any.
//
// # A backend with no firmware
//
// A Software backend runs what a host's firmware hands over to, and no firmware. The machine then walks the POST to its end by
// its timers, takes the boot request itself, and gives a handover once the boot is complete, which is when the backend's
// software begins. A start and a reset only say that none runs any more. A POST that hangs or that finds nothing to boot
// gives no handover, so a pause and a resume say nothing to such a backend, and it has no word of a boot to tell. One attached to
// a computer that is on with its boot complete is given the start and the handover together.
//
// # Words
//
// A backend tells the machine what its guest does of its own accord. An off refused because the computer is in a transition
// is followed by the reset or the kill that ends it, and a reset starts a guest that is off; a backend whose guest is still
// off after the next order tells of it again. A guest that is gone though nothing told it to go is told as an off that is
// lost, which no restart follows. It tells too what its guest writes to the console, of any start the machine has had, even
// one that has ended; and where its guest's firmware got in its boot, as having nothing to boot, once for each boot at most,
// and as a handover to what it boots, which may follow that where a person picks an entry; and its setting its clock.
//
// A word of the guest carries the start it is of and, but for what it writes and its setting its clock, the count of the
// resets ordered of that start that the guest has been through. The machine takes none of an older count, nor, but for what
// it writes and the order it has, of a start that does not run: what the guest did before the reset is no part of the boot
// after it, where a clock stays as it was set. So a backend goes over to an order's count only once the reset has happened,
// and a guest that turned off before it did is started again, as any that is off when a reset comes.
package backend

import "encoding/json"

// Backend runs the host of one computer.
type Backend interface {
	Do(Order)
}

// Software is a Backend that has no firmware of its own.
type Software interface {
	Backend
	NoFirmware()
}

// Parts is a Backend that has devices of the machine's parts, and says which parts, if any. It names the same ones each time.
type Parts interface {
	Backend
	Parts() []string
}

// Mains is a Backend that may have a use for the machine's AC, and says whether it does. It says the same each time.
type Mains interface {
	Backend
	FollowsAC() bool
}

// Doomer is a Backend whose start may take long, and which can end it sooner. Doom says that a kill of start waits for Do to
// return from an order before it, and Do is given that kill all the same. It must not wait, and comes on another goroutine than
// Do's: at any time, after the kill too, and of a start that Do was never given.
type Doomer interface {
	Backend
	Doom(start uint64)
}

// Order is one thing a backend is told to do to its host, of the start numbered Start, of which the machine has ordered
// Resets resets. Data is the text of a typing.
type Order struct {
	Op     Op
	Start  uint64
	Resets uint64
	Data   string
	Boot   Boot   // of a start and a reset only
	Asked  uint64 // the asking from within that a reset serves, or that lapses; 0 for none

	// Attached is what is attached to the computer, of a start, a reset, and a media, a cable and a part order.
	Attached Attached
}

// Attached is what is attached to a computer, which is all comparable: the image each virtual media slot holds, the network
// ports whose link is not up, as their cable is out or their other end is down, and the parts that work of those that the
// backend names. It is whole, not what changed.
type Attached struct {
	Media  string // the slots and their images, as a JSON object; "" where none holds one
	Cables string // the ports whose link is not up, in order, as a JSON list; "" where all are
	Parts  string // the parts that work and how often each has gone, as a JSON object; "" for a backend that names none
}

// Boot is what a boot is given, which is all comparable. A request that a boot ignores is not given: its Target is empty.
type Boot struct {
	Target  string // what the boot request names, "" for none
	Next    string // the boot option a next-boot target names
	Entries string // the order of the boot options last written, as EntriesText has it; "" where none was
	Written uint64 // how many orders were written since the backend was attached
	Nothing bool   // the boot finds nothing to boot
}

// EntriesText is an order of boot options as it goes between a machine and a backend: a JSON list.
func EntriesText(entries []string) string {
	b, _ := json.Marshal(entries)
	return string(b)
}

// ParseEntries is the order that text holds, and whether it is a JSON list of strings, or null. It checks no entry.
func ParseEntries(text string) ([]string, bool) {
	var entries []string
	if json.Unmarshal([]byte(text), &entries) != nil {
		return nil, false
	}
	return entries, true
}

// Op is what an order asks of a host.
type Op string

const (
	Start Op = "start" // power came on to the computer
	Kill  Op = "kill"  // its power went
	Reset Op = "reset" // a host reset ended
	Press Op = "press" // a graceful shutdown or restart is asked of its OS
	NMI   Op = "nmi"   // a non-maskable interrupt reached it

	Handover Op = "handover" // the machine's POST ended, of a Software backend alone: its software begins

	Pause  Op = "pause"  // its guest is stopped where it is
	Resume Op = "resume" // its guest goes on from where it was stopped
	Type   Op = "type"   // text is typed at its serial console

	Media Op = "media" // what is attached changed, in its media
	Cable Op = "cable" // what is attached changed, in the ports that are up
	Part  Op = "part"  // what is attached changed, in the parts that work

	Lapse Op = "lapse" // the reset that was asked for from within will not come

	Dark Op = "dark" // the machine lost its AC, of a Mains backend alone
	Lit  Op = "lit"  // it has it again
)
