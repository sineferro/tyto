// SPDX-License-Identifier: BSD-3-Clause

// Package vm is a backend that runs a computer's host as a virtual machine, a process of a program such as QEMU that it
// starts, watches and ends.
//
// Open proves its settings by starting the program once for real, as it will run the host, and ending it; what fails is
// one of the package's errors, which name the step and never quote a word of the program's or a file's. A VM holds a
// directory of its own, exclusively from Open to Close: the variables of the host's firmware, copied from a template the
// first time, and the guest's disks, one file for each serial Config gives, made sparse the first time, which a file that
// is there already is never changed to match (it is disk0.raw, disk1.raw and so on, so a user may put an image there
// first). Its monitor and its console are descriptors the child inherits, so
// no path is left to collide on or to leak.
//
// A start order launches a process stopped, then lets it go; a kill order ends it with a signal, never by asking it, and
// with it the rest of its process group, where a program that a script runs is. A launch whose program has not greeted yet ends
// as soon as Doom tells that a kill of it waits, and is no loss. A reset of a guest that runs is asked of
// the program, and one of a guest that is off or gone launches the process again. A press and an NMI reach a guest that
// runs and no other. An order of an older start than the one that runs does nothing, and a kill ends the running start if
// it is of that number or an older one.
//
// A pause order stops the guest that runs and a resume order lets it go, each only where it changes anything; a reset of a
// stopped guest leaves it going. A type order writes text to the console, which the guest reads as it will: what it has not
// read is held to a bound, past which a typing is dropped, and is taken back at a reset or kill.
//
// A reset order returns once the program tells that the guest was reset, or a second after it was asked if it tells of none.
// Until then the guest is in the boot before it, and its words carry the count of resets of that boot; from then on they carry
// the order's. A guest that turned off ahead of the reset is started again, since the machine takes that off for the old boot's.
//
// The console is the guest's first serial port, or its second where Config.SecondPort is set, the other leading nowhere,
// and is read as it comes. Its text is told as the guest's output, in pieces of a bound, the last of it held where
// Tell is away for long; and a lookout reads it for the firmware's word on the boot, which is told once for each boot: no
// bootable entry, the first handover, or the one and then the other. The console and the monitor are two streams with no order
// between them, so a reset or shutdown that the monitor reports is taken after the text the console holds at that moment, up to
// a bound, which then counts as of the old boot; a process that is killed has its console read to its end, within a bound,
// before it is given up.
//
// A start or reset order carries what the boot is given, which a launch puts in the variables, never while a process runs
// on them: the store is read, the entries and variables we put in before are taken out, and then the order that was written, the
// shell's place and the boot request go in, as a store that is written whole beside itself and renamed over, and only if its
// bytes differ. A request is the next boot, asked at each launch while it stands, and the setup is a bit that the firmware
// clears; neither changes the guest's order, since an installer that changed it meanwhile would make putting it back a guess.
// The order never goes by QEMU's bootindex, for which the firmware rewrites the guest's own and drops its entries that match
// no device given one. What a boot request names is a device of the VM, by the entry the firmware has for
// it or one that is made.
// A store that cannot be read, or has a write of the firmware's pending, is left as it is and the boot goes on without what it
// was asked, which Unmet says. A boot that finds nothing runs on a copy of the store, with no disk and no network, and
// nothing is put in the machine's. A reset takes the process the guest has only where its boot is given something that a process
// takes only as it starts, as Config.Identity and the address of a card are where they changed. The order that the guest's
// firmware has comes back as one of Config.Options, as the process ends, at its guest's reset and at its handover to a boot
// entry, and is told where it is not the one last told or given.
//
// Each order of a start, reset, media, cable or part carries what is attached. A port whose cable is out, or whose other end is
// down, is the link of its card, set down in the process, and a process that is new has the links as they are before its
// guest runs. Each image is fetched, on a goroutine of its own, to a file in the directory, within bounds of size, silence
// and time, and plugged as a read-only USB device on the controller mediaUSB, for a guest that runs and, before it is let
// go, for a new process; at most MaxMedia are held, a slot past them taking the first port that frees, and each that could
// not be is a word of Unmet for the slot, never quoting the address. No order waits for a fetch. A boot request that names
// media which is not there while an image is on its way makes the launch wait for the fetches, within a bound of the VM's
// clock, which a kill, a newer start or reset and Close end. While it waits there is no guest that runs: a press, an NMI and
// a typing reach nothing, and the guest is launched stopped if a pause was the last of a pause and a resume to come. An
// order of the boot options that names media whose image is not in is put in at the first launch that has it, and Unmet says
// so until then. A kill and Close drop every image, file and word.
//
// Config.Unlisted are cards that no resource of the machine stands for. They have the functions after those of the cards, so that
// none of these moves, and a boot entry that the firmware makes for one is as one of the user's own.
//
// The guest's network cards are Config.Cards, at most MaxCards, each a device of its own model at its own function of one slot
// with its own address, on a network that leads nowhere; Open refuses a card with an address that is not unicast or that another
// has.
// Config.Network sends the first card somewhere, and Card.Network any card: a tap that the user made, which Open must be able to
// open, a pair of unix sockets, or the program's own network, unrestricted, serving a directory by TFTP and a boot file, and
// with an address for an HTTP boot that the entry made for it holds. A pair of sockets carries frames and no state of a link:
// each end takes its own card's link down. The k-th network option and the k-th HTTP option stand for the k-th card. The cards
// past the room are listed among Unmet for as long as the VM lives.
//
// What the guest does of its own accord is told through Config.Tell, one word at a time and in the order it came: its
// shutdown or reset when it is the guest's own, and, when the process goes without any order of ours, that the host is
// lost. A process that does not answer within the monitor client's bound, or whose monitor breaks, is ended and lost, and
// so is a start that fails. A guest's shutdown followed by the process's end is one off, not a loss. An off that Tell
// refused because the computer was in a transition is told again after the next order is carried out, if the guest is then
// still off, which is not so after a reset; any other refusal ends the matter.
//
// A guest on the program's own network finds nothing at MetadataAddress, where the machine that runs the program may be given
// its credentials by a cloud, unless Network.Metadata says otherwise. Open asks the program for that, as it takes one with a
// rule for an address outside of the guest's network that leads to a unix socket. Without it the guest runs with the address
// open, and Config.Warn is told; a service of ours or of the user's at the address is refused then. The program connects to the
// socket of such a service for each of the guest's connections: to the user's own, or to one of ours, which is there from Open
// to Close.
//
// Each of Config.Slots gives the guest a root port at a place of its own on the root bus, and behind it the device that another
// program serves at the slot's socket; without them the guest has no port. The process that runs the host connects as it starts,
// and only that one: Open needs nobody at the sockets. At a start or reset that launches a process, a socket where no program
// listens has the start fail as any does, with a word of Unmet for the slot, and its path in the cause that the loss is told
// with. A program that goes while the guest runs leaves it a device that fails until the next launch; QEMU may end at a reset of
// that guest, which is a loss, and has the slot named the same way.
//
// The device of a slot may have virtual functions, each served at a socket of its own and given to the program with the physical
// one, on the one bus of the slot. They are there for the guest once its driver turns them on, and one that has no program at a
// start is named by its number. Open tries the program with one, from a socket of ours.
//
// The device of a slot that names a part of the machine is there while the orders have that part work, and is taken out and put
// in anew where the part has gone and come back. It goes as in an orderly removal: the guest is asked, by ACPI, and has a device
// that works until its operating system, or a reset, has let go of it. A card that is pulled from a running computer gives no
// such time, but a driver that finds its device gone may wait for it for minutes, and a guest that does not let go cannot power
// off. The program that serves it is let go of as the guest does, and only then can a new one come, by a new connection. No order
// waits for either: a goroutine of the process does, asks the guest again, and looks at a socket that no program is at until one
// is. It holds no lock that an order takes while the program waits for the one that serves a device. But the program's monitor
// takes one command at a time, so an order that has one, as a reset, a press, a pause, and a change of the media or the cables
// do, waits for that, and so do the orders after it; a kill has none. A start needs no program for a part that does not work.
// Unmet has a word for each slot whose guest has the old device after it was asked again, or whose part works and whose device
// is not there. A device with virtual functions goes the same way, and they with it, but QEMU keeps their connections until it
// ends, so that the device is back at the next launch. The guest is not shown the width that the part's link has, as QEMU copies
// that from the device; a part whose link is down is one that does not work.
//
// Slots that name one part have the devices of one card, which go and come together: none is put in until the guest has let go of
// all, and each has its program. One of them at most has a control socket, and stands for the part: where its program does not
// take the numbers, the host starts, or goes on, without any of them.
//
// The program of a slot that has a control socket is told the serial number, the part number and the addresses of the part, by an
// HTTP call, before each connection: ahead of the process that runs the host, and ahead of each device that is put in. What it is
// told is read then, so that it is never that of a part which is gone. A program that does not take it, or does not answer, gets
// no connection: the host starts, or goes on, with an empty port, Unmet says why, and the slot is tried again as one with no
// program is. All programs together have a few seconds of the VM's clock as a host starts, which Close ends and other orders
// wait for. One with virtual functions is told at a start alone, as it is given at no other time. Open tells nobody anything.
//
// Where Config.PCI is given the guest is shown the layout beside its own devices, none of which moves: the root buses, the
// ports and the switches, and for each endpoint a stand-in with its numbers, which has nothing behind them. What the program
// cannot show is left out, and Unmet counts it by reason. The guest has one PCI domain, so a root bus of another is shown at a
// bus number that has room, and so is one that cannot have its own, which Unmet counts. On a root bus that takes no stand-in an
// empty port is in the place of a function 0 that has ports beside it, which Unmet counts too. The settings are proved a second
// time with all of it.
//
// Where Config.State is set the guest has a virtio-serial port named StatePort, on which it reads the state of its machine:
// lines of JSON, all of it each time that the port is opened and then each change, with why the rest cannot be read, and what
// the roost states of it. A guest that does not read holds nothing up: what changes meanwhile is told as one change when it does.
// What the guest writes to the port is read and dropped.
//
// Where Config.Orders is set another program may order things of the computer while that is on, as a management card in it
// does. The VM asks the program at the socket for its last order, over HTTP, as the computer is first on for the number alone
// and whether the computer is to be held, and then each time for one with another number: the program holds that answer until
// it has one. A boot or a reset that comes while the computer is off is passed over, and so is a boot whose files are on their
// way as it goes off: the next start is from the disk. Each order takes the place of the one before, where that waits for its
// files or for the machine's reset still.
//
//   - A hold ends the process of the host. The machine is told nothing, and has the computer on. No guest runs until the program
//     orders a boot or a reset: a reset or a start that the machine orders for anybody else is carried out without one, and a
//     hold that comes while the computer is off is of its next start. A program that is away holds on. One that has begun anew,
//     which answers with another number and no order, and holds nothing has the machine reset the computer.
//   - A reset has the machine reset the computer, as Config.Tell takes machine.ResetWithin, and begins with the machine's
//     order of the same number. Another reset that is on its way is not taken for it, and none comes for it once a restore of
//     the machine's state has ended it, of which the machine's lapse tells.
//   - A boot fetches a kernel and an initramfs into the directory, within bounds, and is then a reset whose process has the
//     firmware start these, with the arguments of the order, in place of what the machine would boot. The firmware says
//     nothing of a kernel that it starts, so the handover is told at the first line that the console has of the kernel, and
//     never where it has none. A boot request and an order that is owed stay for the boot after. That process ends at its
//     guest's next reset, whoever asks for it, and the next one starts as any does. Where the process does not come up with
//     the files, or its firmware refuses the kernel or sees it crash before it said anything, the computer stands without a guest
//     until any reset, as the program holds it no more. A firmware that refuses one goes on to its boot entries with no pause,
//     so that boot asks it for its setup, which it opens in place of the disk, and which has the process ended.
//
// A program that is not there, goes away or answers what is no answer is asked again after a pause, and holds nothing up.
//
// The computer has its power from the machine, so the program is told as the machine loses its AC. That ends a hold, here and
// there, and every order of before: the next start is from the disk. As the AC is back the program is told once more if it holds
// the computer for what came while there was none. The two calls have a few seconds of the VM's clock, which the start waits for.
// A program that does not answer keeps no hold here, and is told once it answers if it has the computer held still. One that
// answers that it knows no such call is left alone, and its orders stand.
//
// Where Config.Console is set the guest has a console more, a virtio one, which is another program's: none of its text is the
// machine's, and the host's console is a serial port as ever. The process that runs the host connects to that program's socket,
// looks for one that is not there each second, and never waits for it. So are Config.Ports, which are no consoles: each is a
// virtio serial port that a program in the guest finds by its name.
//
// Where Config.RTC is set the process starts with its RTC at the time that gives, the clock of the host, or, where a
// reset launches it again within a start, at what the guest of that start last set. A change of the RTC that the guest
// makes is told as the offset the machine holds for it then: what the process started with and what it was moved by
// since. A change that is told while the one before it waits is told as the later alone.
//
// Tell may take as long as it likes: it is called from one goroutine of the VM's own, never from Do, and what waits for it
// is bounded, a guest's resets going first. Close does not wait for a call of Tell in progress, since the caller of Close
// may be what Tell waits on; it returns once the process and every other goroutine of the VM has ended, and the goroutine
// in Tell ends once that call returns, telling nothing more. A second Close returns as the first does, without waiting for
// that call.
package vm

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/files/dirlock"
	"github.com/sineferro/libhootl/pcie/pci"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/backend"
)

var (
	// ErrSettings is the refusal of settings or a configuration that cannot be used.
	ErrSettings = errors.New("vm: settings invalid")
	// ErrNoQEMU is the refusal of a program that is not there or cannot be run.
	ErrNoQEMU = errors.New("vm: program not found or not runnable")
	// ErrFirmware is the refusal of firmware files that are not there or cannot be read.
	ErrFirmware = errors.New("vm: firmware not readable")
	// ErrDirectory is the refusal of a directory that cannot be made, or that, or a file in it, cannot be read or written.
	ErrDirectory = errors.New("vm: directory cannot be read or written")
	// ErrLongDirectory is the refusal of a directory whose path leaves no room for that of a socket in it.
	ErrLongDirectory = errors.New("vm: directory too long for a socket in it")
	// ErrInUse is the refusal of a directory that another VM has open.
	ErrInUse = errors.New("vm: directory in use")
	// ErrDisks is the refusal of more disks than the VM has room for.
	ErrDisks = errors.New("vm: more disks than the machine holds")
	// ErrCards is the refusal of more cards than the VM has room for, where some are unlisted.
	ErrCards = errors.New("vm: more network cards than the machine holds")
	// ErrAddress is the refusal of an unlisted card at the address of another card, or at one that is no card's.
	ErrAddress = errors.New("vm: an unlisted network card at an address that it cannot have")
	// ErrShared is the refusal of two devices, cards, functions of slots, a console or a port, on one tap or with one socket.
	ErrShared = errors.New("vm: one tap or socket for two devices")
	// ErrNoSlots is the refusal of slots by a program that has no vfio-user device.
	ErrNoSlots = errors.New("vm: program without vfio-user")
	// ErrNoFunctions is the refusal of virtual functions by a program whose vfio-user device cannot be one.
	ErrNoFunctions = errors.New("vm: program without vfio-user virtual functions")
	// ErrNoMetadata is the refusal of a service at MetadataAddress by a program that cannot lead a guest there.
	ErrNoMetadata = errors.New("vm: program without rules that lead an address outside of the guest's network to a socket")
	// ErrNoLayout is the refusal of a PCI layout of which nothing can be shown.
	ErrNoLayout = errors.New("vm: nothing of the PCI layout can be shown")
	// ErrNoPCI is the refusal of a PCI layout by a program that lacks a device it takes.
	ErrNoPCI = errors.New("vm: program without a device of the PCI layout")
	// ErrNoKVM is the refusal of settings that state KVM where this user cannot open its device.
	ErrNoKVM = errors.New("vm: kvm not usable")
	// ErrForeignKVM is the refusal of settings that state KVM for another architecture than the computer's.
	ErrForeignKVM = errors.New("vm: kvm is for the computer's own architecture")
	// ErrSandbox is the refusal of a sandbox on a system whose program has none.
	ErrSandbox = errors.New("vm: sandbox only on linux")
	// ErrStart is the failure of the program to start and greet as the settings have it.
	ErrStart = errors.New("vm: program did not start")
	// ErrLate is the ErrStart of a program that ran and did not greet in time, or then did not answer in time.
	ErrLate = fmt.Errorf("%w in time", ErrStart)
)

const (
	defaultMemory     = 2048
	defaultProcessors = 2
	defaultDisk       = 1024
	maxDiskMiB        = 1 << 20 // a TiB, which a sparse file may be
	maxTold           = 64      // what waits for Tell, past which a guest's resets are dropped
	busy              = "transition"
	resetWait         = time.Second // for the program's word that a reset asked of it has happened
	proofStart        = 0           // the start of the run that proves the settings: a host's are numbered from 1
	maxSet            = int64(machine.MaxClockOffset / time.Second)
)

// Settings is what a user chooses of the virtual machine.
type Settings struct {
	QEMU         string // the program: a path, or a name looked up on the path
	Code, Vars   string // the firmware's code and its variables' template, both or neither; beside the program by default
	Architecture string // ArchitectureX86, meant where it is empty, or ArchitectureArm
	Memory       int    // MiB; 2048 if zero
	Processors   int    // 2 if zero
	Disk         int    // MiB of each disk made, 1024 if zero; a disk that is there already is as it is
	// Accelerator is AcceleratorKVM, without which the program does not run, or AcceleratorTCG; empty, it is the best that the
	// program can have here.
	Accelerator string
	NoSandbox   bool // runs the program outside its seccomp sandbox, which only Linux's program has

	processor string // the one that the program is asked for
}

// Config is what the node that holds a VM gives it.
type Config struct {
	Directory string // the VM's own, made if it is not there
	Computer  string // the computer whose host runs here, named in every word told of its guest
	Clock     clock.Clock
	Log       io.Writer // takes the start of what the program writes to its standard error; nil takes none
	Tell      func(machine.Act) machine.Result
	Disks     []string // the serial of each disk the guest has, in order: at most MaxDisks
	// Identity reads what the guest's firmware tells of the machine, as a process starts or a reset is ordered, and must not wait
	// for the machine. Nil tells nothing.
	Identity func() Identity
	// Cards are the guest's network cards in order, each with an address of its own. The first MaxCards are given, and Unmet says
	// of the rest. A guest with none has no network.
	Cards []Card
	// Unlisted are cards that the machine shows nothing of, after those of Cards, each at the end of a cable: no cable act, boot
	// option or word of Unmet is of one. The guest has all of them or Open refuses them.
	Unlisted []Card
	// Address reads the address that a card, by its ID, has as a process that runs the host starts or a reset is ordered, and
	// whether there is one to read; the card keeps the one it had where there is none. It must not wait for the machine. Nil
	// reads none.
	Address func(card string) (mac [6]byte, ok bool)
	// Network is where the first card leads, unless the card says; nil leaves it on a network that leads nowhere, as every card
	// is that says nothing. The entry made for an HTTP boot of any card that says nothing holds its address.
	Network *Network
	// Setup answers what the guest asks at MetadataAddress on the card whose Network has a Setup, of which there may be one.
	Setup http.Handler
	// Warn is told, as the VM opens, what the guest has that it should not, or lacks, in one line of fixed words; nil tells
	// nobody.
	Warn func(words string)
	// IPMI gives the guest an interface to a controller of its own; nil gives it none.
	IPMI *IPMI
	// State reads what the guest is told of its machine, and gives a channel that closes once that may be another; it is called
	// on a goroutine of the VM's own, while the guest has the port open. Nil gives the guest no port.
	State func() (state State, changed <-chan struct{})
	// Orders is the unix socket at which another program has orders for the computer; "" is none.
	Orders string
	// Console is the unix socket at which another program listens for a console of the guest beside the serial ports, a virtio
	// one; "" gives it none. The program may come and go: what the guest writes while it is away is lost.
	Console string
	// Ports are virtio serial ports of the guest, each of which has another program at its other end in the same way.
	Ports []Port
	// SecondPort puts the console on the second of the guest's two serial ports, the first leading nowhere; without it the
	// second does. An Arm machine's is always on the first, the only one that its firmware uses.
	SecondPort bool
	// Redirects are the sockets of the USB ports that another program exports, each joined at its own port of a controller
	// of their own, the first at port 1.
	Redirects []string
	Slots     Slots
	// PartIdentity reads what a part is known by now, the part that is in the machine and not one before it, for a slot with a
	// control socket, before each connection to its device. It must not wait for the machine.
	PartIdentity func(part string) PartIdentity
	// PCI is the layout of the computer's PCI functions, which the guest is shown as far as the program can; nil shows none.
	PCI []platform.PCIFunction
	// Boards is the part that carries each part of the machine that one does. A part that a slot has is not shown, nor what it
	// carries.
	Boards map[string]string
	// Gone are the functions of PCI that the computer does not find, as a process that runs the host starts, each with all that
	// is behind it and, for a function 0, the rest of its device. It must not wait for the machine. Nil has it find them all.
	Gone func() map[pci.Address]bool
	// Options are the boot options the computer shows, in the order it lists them, and the device of the VM each stands for. The
	// order of their entries in the guest's variables is read back as an order of these.
	Options []BootOption
	// Order is the boot order the computer shows, by the references of its options, some of which Options may lack: the one that
	// the guest's is read back as a change of. Options that it lacks are no part of what is read back, and with none nothing is.
	Order []string
	// RTC reads the machine clock for the launch of a process: the node's time now, and how far ahead of it the machine
	// holds the host's RTC. It is called from the goroutine of the order that launches, and from Open's for the run that
	// proves the settings, and must not wait for the machine. A process starts its RTC at the sum, or as far ahead as the
	// guest of the same start last set it, and a set of it by the guest is told as an offset from the node's time. With none
	// the program keeps its own clock, and the guest's sets are not told.
	RTC func() (at time.Time, offset time.Duration)
	seams
}

// Host is what a node holds of the VM that runs a computer's host: the computer's backend, which it ends with the node.
type Host interface {
	backend.Backend
	Close()
	// Unmet is what the VM could not give, in fixed words: of the last launch's boot, of the cards, and of the images.
	Unmet() []string
}

// VM is the backend of one computer's host.
type VM struct {
	set   Settings
	cfg   Config
	vars  string  // the firmware's variables
	st    *store  // what is in them, and what the machine and the guest know of it
	disks []drive // the guest's disks, made
	// closing says that the program can keep the guest from MetadataAddress, once it has been asked.
	closing bool
	// unclosed says that it should and cannot.
	unclosed bool
	cards    []Card // the guest's cards, at most MaxCards
	short    bool   // more cards were given than the VM holds
	// layout is what is shown of Config.PCI, none until the program has been asked whether it has the devices.
	layout pciLayout
	lock   *dirlock.Held
	once   sync.Once // ends the lock

	ord   chan struct{} // one order at a time, which a launch that waited for its images takes too
	logMu sync.Mutex

	launching launches

	lim     limits
	base    context.Context // ends at Close, with every fetch
	endBase context.CancelFunc
	dev     sync.Mutex // one device given or taken at a time; before mu
	slots   map[string]*slot
	cables  map[string]bool   // the ports that are not up, by their ids
	parts   map[string]uint64 // the parts of the slots that work, and how many times each has gone
	pend    *pending          // a launch that waits for its images
	naming  sync.Mutex        // held while programs of slots are told which part they are; of the orders only a launch takes it
	// deleted are the devices that a process was asked to delete and has not said are gone, which wait for the word.
	deleted map[string]chan struct{}

	mu      sync.Mutex
	cond    *sync.Cond // wakes the teller, and whoever waits for the goroutines to end
	closed  bool
	active  int  // goroutines that run, the teller among them
	telling bool // the teller is in Tell, which Close does not wait for
	cur     *proc
	number  uint64 // the start that runs, or the last that was killed
	orders  int    // orders carried out
	owed    *told  // the off Tell refused for a transition
	queue   []told
	waits   int // the bytes of console text that wait in the queue

	powered context.Context // while the computer is on, and ended as it goes off or starts anew; nil while it is off
	unpower context.CancelFunc
	held    bool         // the computer is on and has no host, for an order of another program
	holds   bool         // that program has the computer held, whoever resets or powers it, until it or a loss of AC ends that
	want    *wantedReset // that the machine is asked for
	asks    uint64       // how many times it was asked for one

	// era is the time since the machine last lost its AC or got it back, and ends as it does so again: what the program answered
	// in one is of no use in another.
	era    context.Context
	endEra context.CancelFunc
	untold bool // the program did not answer as it was told of a loss of AC

	// rtc is how far ahead of the node's time the guest of the start rtcOf last set its RTC, which the machine may not have
	// heard yet when a reset launches a process of that start again.
	rtc   time.Duration
	rtcOf uint64
}

var _ backend.Doomer = (*VM)(nil)

func (s Settings) resolve() (Settings, error) {
	if s.Memory < 0 || s.Processors < 0 || s.Disk < 0 || s.Disk > maxDiskMiB || (s.Code == "") != (s.Vars == "") ||
		!slices.Contains([]string{"", AcceleratorKVM, AcceleratorTCG}, s.Accelerator) {
		return s, ErrSettings
	}
	s.Architecture = cmp.Or(s.Architecture, ArchitectureX86)
	arch, ok := architectures[s.Architecture]
	if !ok {
		return s, ErrSettings
	}
	if s.Disk == 0 {
		s.Disk = defaultDisk
	}
	if s.Memory == 0 {
		s.Memory = defaultMemory
	}
	if s.Processors == 0 {
		s.Processors = defaultProcessors
	}
	q, err := exec.LookPath(s.QEMU)
	if err == nil {
		q, err = filepath.Abs(q)
	}
	if err != nil {
		return s, ErrNoQEMU
	}
	s.QEMU = q
	if s.Code == "" {
		share := filepath.Join(filepath.Dir(q), "..", "share", "qemu")
		s.Code, s.Vars = filepath.Join(share, arch.code), filepath.Join(share, arch.vars)
	}
	return s, nil
}

// Open makes the VM's directory and proves the settings by running the program. The VM keeps the directory locked until
// Close.
func Open(s Settings, c Config) (*VM, error) {
	return open(s, c, runtime.GOOS, runtime.GOARCH, kvmDevice)
}

// open is Open on the system and the architecture that goos and goarch name, with KVM's device at kvm, so that what only Linux or
// some machines have is tested on every one.
func open(s Settings, c Config, goos, goarch, kvm string) (*VM, error) {
	s, err := s.resolve()
	if err != nil {
		return nil, err
	}
	if c.Directory == "" || c.Clock == nil || c.Tell == nil || len(c.Slots.Controls()) != 0 && c.PartIdentity == nil {
		return nil, ErrSettings
	}
	if c.Log == nil {
		c.Log = io.Discard
	}
	if len(c.Disks) > MaxDisks {
		return nil, ErrDisks
	}
	if !c.IPMI.valid() {
		return nil, ErrSettings
	}
	if c.IPMI != nil && len(filepath.Join(c.Directory, ipmiSocket)) > maxSocket ||
		c.Slots.functions() && len(filepath.Join(c.Directory, probeSocket)) > maxSocket {
		return nil, ErrLongDirectory
	}
	for _, f := range []string{s.Code, s.Vars} {
		if !opens(f, os.O_RDONLY) {
			return nil, ErrFirmware
		}
	}
	if slices.ContainsFunc(c.Options, func(o BootOption) bool {
		return !slices.Contains([]Device{"", DeviceDisk, DeviceNetwork, DeviceHTTP, DeviceCD, DeviceUSB}, o.Device)
	}) {
		return nil, ErrSettings
	}
	if !s.NoSandbox && goos != "linux" { // it is seccomp's, which no other system's program has
		return nil, ErrSandbox
	}
	arch := architectures[s.Architecture]
	if s.Accelerator == AcceleratorKVM {
		if goarch != arch.native {
			return nil, ErrForeignKVM
		}
		if goos != "linux" || !writable(kvm) {
			return nil, ErrNoKVM
		}
	}
	s.Accelerator = cmp.Or(s.Accelerator, arch.accelerators(goos, goarch))
	s.processor = arch.processor(s.Accelerator, goarch)
	c.SecondPort = c.SecondPort && !arch.onePort
	if err := checkNetwork(c); err != nil {
		return nil, err
	}
	noBus := s.Architecture == ArchitectureArm && c.IPMI != nil && c.IPMI.Address != 0
	if noBus {
		c.IPMI = nil
	}
	layout := layoutOf(c.PCI, ownDevices{cards: len(c.Cards) + len(c.Unlisted), disks: len(c.Disks), slots: c.Slots,
		boards: c.Boards, redirects: len(c.Redirects) != 0, ports: c.State != nil || c.Console != "" || len(c.Ports) != 0})
	if c.PCI != nil && len(layout.devices) == 0 {
		return nil, ErrNoLayout
	}
	v := &VM{set: s, cfg: c, cards: c.Cards[:min(len(c.Cards), MaxCards)], short: len(c.Cards) > MaxCards,
		ord: make(chan struct{}, 1), lim: defaultLimits, slots: map[string]*slot{}, deleted: map[string]chan struct{}{}}
	v.base, v.endBase = context.WithCancel(context.Background())
	v.era, v.endEra = context.WithCancel(v.base)
	v.cond = sync.NewCond(&v.mu)
	if err := v.prepare(); err != nil {
		v.endBase()
		return nil, err
	}
	v.st = newStore(v.vars, c.Options, c.Order, len(v.disks), v.cards, httpOf(c.Network), len(c.Redirects))
	err = v.prove()
	if err == nil && c.PCI != nil { // apart, as the program ends at a device that it lacks
		v.layout = layout
		err = v.prove()
	}
	if err == nil {
		err = v.serveMetadata()
	}
	if err != nil {
		v.endBase()
		v.wait()
		v.lock.Close()
		return nil, err
	}
	if v.unclosed && c.Warn != nil {
		c.Warn(unclosedWords)
	}
	if noBus && c.Warn != nil {
		c.Warn(noBusWords)
	}
	if c.Warn != nil && arch.noE1000E && c.bootsE1000E() {
		c.Warn(noBootWords)
	}
	v.goroutine(v.teller)
	if c.Orders != "" {
		v.goroutine(v.followOrders)
	}
	return v, nil
}

// errHeld is an ErrStart for a disk, or the variables, that another process has a lock on.
var errHeld = fmt.Errorf("%w: another process holds a disk or the variables", ErrStart)

const (
	heldWait  = 2 * time.Second // for the program of a VM that was killed to end, which it does after the VM
	heldPause = 50 * time.Millisecond
)

// prove runs the program as the settings have it, and asks it for the devices that not every program has.
func (v *VM) prove() error {
	for until := time.Now().Add(heldWait); ; time.Sleep(heldPause) {
		if err := v.proveOnce(); !errors.Is(err, errHeld) || time.Now().After(until) {
			return err
		}
	}
}

func (v *VM) proveOnce() error {
	p, err := v.spawn(proofStart, 0, backend.Boot{}, nil)
	if err != nil {
		return err
	}
	err = v.lacks(p)
	v.end(p)
	v.wait()
	return err
}

// lacks is the refusal of the first thing that the settings need and the program that p runs has not. One that ended or did not
// answer as it was asked is told as that, as it has said nothing of what it has.
func (v *VM) lacks(p *proc) error {
	var err error
	switch {
	case len(v.cfg.Slots) != 0 && !p.has(v.base, slotDevice):
		err = ErrNoSlots
	case v.cfg.Slots.functions():
		err = v.takesFunctions(p)
	}
	if err == nil {
		err = v.askMetadata(p)
	}
	if err == nil && v.cfg.PCI != nil && slices.ContainsFunc(layoutDevices, func(d string) bool { return !p.has(v.base, d) }) {
		err = ErrNoPCI
	}
	switch {
	case err == nil || !p.client.Broken():
		return err
	case p.client.Unanswered():
		return ErrLate
	}
	return ErrStart
}

// opens says whether path is a regular file that opens by flag, for reading alone or for writing too.
func opens(path string, flag int) bool {
	f, err := os.OpenFile(path, flag, 0)
	if err != nil {
		return false
	}
	defer f.Close()
	fi, err := f.Stat()
	return err == nil && fi.Mode().IsRegular()
}

// writable says whether path, a device or a file, opens for reading and writing.
func writable(path string) bool {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return false
	}
	f.Close()
	return true
}

// goroutine runs f on a goroutine that Close waits for.
func (v *VM) goroutine(f func()) {
	v.mu.Lock()
	v.active++
	v.mu.Unlock()
	go func() {
		f()
		v.ended()
	}()
}

// ended is the end of a goroutine that Close waits for.
func (v *VM) ended() {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.active--
	v.cond.Broadcast()
}

// wait returns once no goroutine of the VM runs but the teller in Tell.
func (v *VM) wait() {
	v.mu.Lock()
	for v.active > 0 && (v.active > 1 || !v.telling) {
		v.cond.Wait()
	}
	v.mu.Unlock()
}

func (v *VM) isClosed() bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.closed
}

// Close ends the process and every goroutine of the VM but one that is in Tell, and unlocks the directory. It is safe to
// call again and from any goroutine, and a Do that is in progress ends with it.
func (v *VM) Close() {
	v.mu.Lock()
	v.closed = true
	v.unwant()
	p := v.next()
	v.cond.Broadcast()
	v.mu.Unlock()
	v.endBase()
	if p != nil {
		v.end(p)
	}
	v.ord <- struct{}{} // an order in progress may be at the variables still, which are another VM's once the directory is free
	defer func() { <-v.ord }()
	v.wait()
	v.once.Do(func() {
		v.dropAll()
		_ = os.Remove(filepath.Join(v.cfg.Directory, noneFile))
		_ = os.Remove(filepath.Join(v.cfg.Directory, ipmiSocket))
		v.lock.Close()
	})
}
