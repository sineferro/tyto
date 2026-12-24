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
// with it the rest of its process group, where a program that a script runs is. A reset of a guest that runs is asked of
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
// The console is the guest's first serial port, or its second where Config.SecondPort is set, the first then leading nowhere,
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
// clears; neither changes the guest's order. What a boot request names is a device of the VM, by the entry the firmware has for
// it or one that is made.
// A store that cannot be read, or has a write of the firmware's pending, is left as it is and the boot goes on without what it
// was asked, which Unmet says. A boot that finds nothing runs on a copy of the store, with no disk and no network, and
// nothing is put in the machine's. A reset takes the process the guest has only where its boot is given something that a process
// takes only as it starts. The order that the guest's firmware has comes back as one of Config.Options, as the process
// ends, at its guest's reset and at its handover to a boot entry, and is told where it is not the one last told or given.
//
// Each order of a start, reset, media or cable carries what is attached. A port whose cable is out, or whose other end is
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
// The guest's network cards are Config.Cards, at most MaxCards, each a virtio device at its own function of one slot with its
// own address, on a network that leads nowhere; Open refuses a card with an address that is not unicast or that another has.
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
// Where Config.State is set the guest has a virtio-serial port named StatePort, on which it reads the state of its machine:
// lines of JSON, all of it each time that the port is opened and then each change. A guest that does not read holds nothing
// up: what changes meanwhile is told as one change once it reads. What the guest writes to the port is read and dropped.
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
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/tyto/internal/qemu"
	"github.com/sineferro/tyto/internal/qemu/qmp"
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
	// ErrInUse is the refusal of a directory that another VM has open.
	ErrInUse = errors.New("vm: directory in use")
	// ErrDisks is the refusal of more disks than the VM has room for.
	ErrDisks = errors.New("vm: more disks than the machine holds")
	// ErrShared is the refusal of two cards on one tap or with one socket.
	ErrShared = errors.New("vm: one tap or socket for two cards")
	// ErrSandbox is the refusal of a sandbox on a system whose program has none.
	ErrSandbox = errors.New("vm: sandbox only on linux")
	// ErrStart is the failure of the program to start and greet as the settings have it.
	ErrStart = errors.New("vm: program did not start")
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
	QEMU       string // the program: a path, or a name looked up on the path
	Code, Vars string // the firmware's code and its variables' template, both or neither; beside the program by default
	Memory     int    // MiB; 2048 if zero
	Processors int    // 2 if zero
	Disk       int    // MiB of each disk made, 1024 if zero; a disk that is there already is as it is
	NoSandbox  bool   // runs the program outside its seccomp sandbox, which only Linux's program has
}

// Config is what the node that holds a VM gives it.
type Config struct {
	Directory string // the VM's own, made if it is not there
	Computer  string // the computer whose host runs here, named in every word told of its guest
	Clock     clock.Clock
	Log       io.Writer // takes the start of what the program writes to its standard error; nil takes none
	Tell      func(machine.Act) machine.Result
	Identity  Identity // what the guest's firmware tells of the machine
	Disks     []string // the serial of each disk the guest has, in order: at most MaxDisks
	// Cards are the guest's network cards in order, each with an address of its own. The first MaxCards are given, and Unmet says
	// of the rest. A guest with none has no network.
	Cards []Card
	// Network is where the first card leads, unless the card says; nil leaves it on a network that leads nowhere, as every card
	// is that says nothing. The entry made for an HTTP boot of any card that says nothing holds its address.
	Network *Network
	// IPMI gives the guest an interface to a controller of its own; nil gives it none.
	IPMI *IPMI
	// State reads what the guest is told of its machine, a text by each key, and gives a channel that closes once that may be
	// another; it is called on a goroutine of the VM's own, while the guest has the port open. Nil gives the guest no port.
	State func() (state map[string]string, changed <-chan struct{})
	// SecondPort puts the console on the second of the guest's two serial ports, the first leading nowhere; without it the
	// guest has the console's port alone.
	SecondPort bool
	// Redirects are the sockets of the USB ports that another program exports, each joined at its own port of a controller
	// of their own, the first at port 1.
	Redirects []string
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
	cards []Card  // the guest's cards, at most MaxCards
	short bool    // more cards were given than the VM holds
	lock  *os.File
	once  sync.Once // ends the lock

	ord   chan struct{} // one order at a time, which a launch that waited for its images takes too
	logMu sync.Mutex

	lim     limits
	base    context.Context // ends at Close, with every fetch
	endBase context.CancelFunc
	dev     sync.Mutex // one device given or taken at a time; before mu
	slots   map[string]*slot
	cables  map[string]bool // the ports that are not up, by their ids
	pend    *pending        // a launch that waits for its images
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
	held    int // the bytes of console text that wait in the queue

	// rtc is how far ahead of the node's time the guest of the start rtcOf last set its RTC, which the machine may not have
	// heard yet when a reset launches a process of that start again.
	rtc   time.Duration
	rtcOf uint64
}

// told is what waits for Tell: a word of the guest, or, where act is nil, console text of the process.
type told struct {
	act  machine.Act
	text []byte
	p    *proc
}

var _ backend.Backend = (*VM)(nil)

func (s Settings) resolve() (Settings, error) {
	if s.Memory < 0 || s.Processors < 0 || s.Disk < 0 || s.Disk > maxDiskMiB || (s.Code == "") != (s.Vars == "") {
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
		s.Code, s.Vars = filepath.Join(share, "edk2-x86_64-code.fd"), filepath.Join(share, "edk2-i386-vars.fd")
	}
	return s, nil
}

// Open makes the VM's directory and proves the settings by running the program. The VM keeps the directory locked until
// Close.
func Open(s Settings, c Config) (*VM, error) { return open(s, c, runtime.GOOS) }

// open is Open on the system goos names, so that what only Linux has is tested on every system.
func open(s Settings, c Config, goos string) (*VM, error) {
	s, err := s.resolve()
	if err != nil {
		return nil, err
	}
	if c.Directory == "" || c.Clock == nil || c.Tell == nil {
		return nil, ErrSettings
	}
	if c.Log == nil {
		c.Log = io.Discard
	}
	if len(c.Disks) > MaxDisks {
		return nil, ErrDisks
	}
	if !c.IPMI.valid(c.Directory) {
		return nil, ErrSettings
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
	if err := checkNetwork(c); err != nil {
		return nil, err
	}
	v := &VM{set: s, cfg: c, cards: c.Cards[:min(len(c.Cards), MaxCards)], short: len(c.Cards) > MaxCards,
		ord: make(chan struct{}, 1), lim: defaultLimits, slots: map[string]*slot{}, deleted: map[string]chan struct{}{}}
	v.base, v.endBase = context.WithCancel(context.Background())
	v.cond = sync.NewCond(&v.mu)
	if err := v.prepare(); err != nil {
		v.endBase()
		return nil, err
	}
	v.st = newStore(v.vars, c.Options, c.Order, len(v.disks), v.cards, httpOf(c.Network), len(c.Redirects))
	p, err := v.spawn(proofStart, 0, backend.Boot{})
	if err != nil {
		v.endBase()
		v.lock.Close()
		return nil, ErrStart
	}
	v.end(p)
	v.wait()
	v.goroutine(v.teller)
	return v, nil
}

// checkNetwork refuses cards whose addresses cannot be, or that repeat one, and a network that cannot be used, whose tap cannot
// be opened or whose socket cannot be made, or that has the tap or the socket of another card.
func checkNetwork(c Config) error {
	seen := map[[6]byte]bool{}
	for _, card := range c.Cards {
		if !ValidMAC(card.MAC) || seen[card.MAC] {
			return ErrSettings
		}
		seen[card.MAC] = true
	}
	if c.Network != nil {
		if err := c.Network.Check(); err != nil {
			return err
		}
	}
	held := map[string]bool{}
	for i, card := range c.Cards[:min(len(c.Cards), MaxCards)] {
		n := networkOf(i, card, c.Network)
		if n == nil {
			continue
		}
		if err := n.Check(); err != nil {
			return err
		}
		own := n.Tap // a path has a slash, which a tap's name has not
		if n.Socket != "" {
			own = filepath.Clean(n.Socket)
		}
		if own != "" {
			if held[own] {
				return ErrShared
			}
			held[own] = true
		}
		if err := n.open(); err != nil {
			return err
		}
	}
	return nil
}

func httpOf(n *Network) string {
	if n == nil {
		return ""
	}
	return n.HTTP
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

// goroutine runs f on a goroutine that Close waits for.
func (v *VM) goroutine(f func()) {
	v.mu.Lock()
	v.active++
	v.mu.Unlock()
	go func() {
		f()
		v.mu.Lock()
		v.active--
		v.cond.Broadcast()
		v.mu.Unlock()
	}()
}

// wait returns once no goroutine of the VM runs but the teller in Tell.
func (v *VM) wait() {
	v.mu.Lock()
	for v.active > 0 && (v.active > 1 || !v.telling) {
		v.cond.Wait()
	}
	v.mu.Unlock()
}

// Do carries out one order, and returns once it has been. It is for one caller at a time, and does nothing once the VM
// is closed.
func (v *VM) Do(o backend.Order) {
	v.ord <- struct{}{}
	defer func() { <-v.ord }()
	if v.isClosed() {
		return
	}
	switch o.Op {
	case backend.Start:
		v.begin(o.Start, o.Boot, o.Attached)
	case backend.Kill:
		v.stop(o.Start)
	case backend.Reset:
		v.reset(o.Start, o.Resets, o.Boot, o.Attached)
	case backend.Media, backend.Cable:
		if v.current(o.Start) {
			v.attach(o.Attached)
		}
	case backend.Press:
		v.ask(o.Start, "system_powerdown")
	case backend.NMI:
		v.ask(o.Start, "inject-nmi")
	case backend.Pause:
		v.hold(o.Start, true)
	case backend.Resume:
		v.hold(o.Start, false)
	case backend.Type:
		v.typeText(o.Start, o.Data)
	}
	v.mu.Lock()
	v.orders++
	if o := v.owed; o != nil {
		v.owed = nil
		v.push(*o)
	}
	v.mu.Unlock()
}

func (v *VM) isClosed() bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.closed
}

// current says whether start is the one that runs, or the last that was killed.
func (v *VM) current(start uint64) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	return start == v.number
}

// next takes the process that runs out of the VM, for the order that ends or replaces it, and the launch that waits.
func (v *VM) next() *proc {
	p := v.cur
	if p != nil {
		p.out = true
	}
	v.cur, v.owed = nil, nil
	if v.pend != nil {
		close(v.pend.stop)
		v.pend = nil
	}
	return p
}

func (v *VM) begin(start uint64, b backend.Boot, att backend.Attached) {
	v.mu.Lock()
	if start <= v.number {
		v.mu.Unlock()
		return
	}
	v.number = start
	old := v.next()
	v.mu.Unlock()
	if old != nil {
		v.end(old)
	}
	v.attach(att)
	v.boot(start, 0, b)
}

func (v *VM) stop(start uint64) {
	v.mu.Lock()
	if start < v.number {
		v.mu.Unlock()
		return
	}
	v.number = start
	old := v.next()
	v.mu.Unlock()
	if old != nil {
		v.end(old)
	}
	v.dropAll()
}

// reset resets the guest of start, which then has been through resets of them. It returns once the program tells that it has,
// so that no other order comes between the two, or once the wait for that is up, after which the reset is taken to have
// happened: a program that tells of none must not have its guest's words refused for good. A guest whose boot is given what
// the process it has was not given is run by a new process: the program takes its variables and its devices only as it starts.
func (v *VM) reset(start, resets uint64, b backend.Boot, att backend.Attached) {
	if v.current(start) {
		v.attach(att)
	}
	written := v.st.given()
	v.mu.Lock()
	if start != v.number {
		v.mu.Unlock()
		return
	}
	p := v.cur
	if p != nil && !p.off && !p.replaced(b, written) {
		stopped, turned := p.stopped, make(chan struct{})
		p.stopped, p.ordered, p.turning, p.ungiven = false, resets, turned, false
		v.mu.Unlock()
		p.typed.clear()
		v.exec(p, "system_reset")
		t := v.cfg.Clock.NewTimer(resetWait)
		select {
		case <-turned:
		case <-p.client.Done():
		case <-t.C():
		}
		t.Stop()
		p.settle(make([]byte, readBuffer), func(b []byte) { v.output(p, b) }, func() {
			v.mu.Lock()
			defer v.mu.Unlock()
			if p.turning != nil {
				v.turn(p)
			}
		})
		v.mu.Lock()
		if !p.off || p.resets == resets {
			v.mu.Unlock()
			if stopped {
				v.exec(p, "cont")
			}
			return
		}
	}
	v.next()
	v.mu.Unlock()
	if p != nil {
		v.end(p)
	}
	v.boot(start, resets, b)
}

// replaced says whether the boot b needs a new process of the guest p runs in, the VM's lock held: a request is to be put in the
// store, or an order that it has not got, or what the process lacks or has too much of; or what an earlier request put in the
// store stands there still, as the firmware has not been seen to take it.
func (p *proc) replaced(b backend.Boot, written uint64) bool {
	return b.Target != "" || b.Written != written || b.Nothing != p.nothing || p.asked && !p.taken
}

// turn has p be in the boot that its reset began, the lock held: the lookout looks afresh, and the guest's words are of that
// boot. A guest that turned off ahead of the reset is in no boot, and the order that asked the reset starts it again.
func (v *VM) turn(p *proc) {
	p.look.arm()
	if p.turning == nil {
		return
	}
	close(p.turning)
	p.turning = nil
	if !p.off {
		p.resets = p.ordered
	}
}

// ask gives a guest that runs a command that does something only to a guest that runs.
func (v *VM) ask(start uint64, command string) {
	v.mu.Lock()
	p := v.cur
	ok := start == v.number && p != nil && !p.off
	v.mu.Unlock()
	if ok {
		v.exec(p, command)
	}
}

// hold stops the guest that runs, or lets it go, and does nothing where it is as asked. A launch that waits for its images
// launches its guest as the last of these asked.
func (v *VM) hold(start uint64, stop bool) {
	v.mu.Lock()
	p := v.cur
	if start == v.number && p == nil && v.pend != nil {
		v.pend.stopped = stop
	}
	ok := start == v.number && p != nil && !p.off && p.stopped != stop
	if ok {
		p.stopped = stop
	}
	v.mu.Unlock()
	if ok {
		v.exec(p, map[bool]string{true: "stop", false: "cont"}[stop])
	}
}

// typeText has the guest that runs read text at its console, as far as it reads.
func (v *VM) typeText(start uint64, text string) {
	v.mu.Lock()
	p := v.cur
	ok := start == v.number && p != nil && !p.off && p.typed != nil
	v.mu.Unlock()
	if ok {
		p.typed.add(text)
	}
}

// exec runs a command of the monitor. What it fails with is not the order's to answer: a monitor that broke is a loss, which
// watch tells, and one that refused leaves the guest as it was.
func (v *VM) exec(p *proc, command string) {
	v.mu.Lock()
	c := p.client
	v.mu.Unlock()
	if c != nil {
		_ = c.Execute(command)
	}
}

// launch runs a process for start, let go once it has greeted unless it is to stay stopped.
func (v *VM) launch(start, resets uint64, b backend.Boot, stopped bool) {
	p, err := v.spawn(start, resets, b)
	if err != nil {
		return
	}
	v.give(p)
	if stopped {
		v.mu.Lock()
		p.stopped = true
		v.mu.Unlock()
		return
	}
	if err := p.client.Execute("cont"); err != nil {
		p.client.Close()
	}
}

var errShut = errors.New("vm: closed")

// spawn runs the program with the full command line and returns it once its monitor has greeted. A process that is to run
// the host, rather than prove the settings, is the VM's current one from the moment it is made, so that Close reaches it,
// and is lost, and no longer current, if it fails to start.
func (v *VM) spawn(start, resets uint64, b backend.Boot) (*proc, error) {
	host := start != proofStart
	var args []string
	var g given
	switch {
	case host && b.Nothing:
		// A copy, since the firmware strips the entries of devices that are not there from the variables it runs on. Where the
		// copy fails the program is given a file it cannot open, and is lost as any program that does not start is.
		none := filepath.Join(v.cfg.Directory, noneFile)
		v.st.mu.Lock()
		v.st.unmet = nil
		_ = v.st.copyTo(none)
		v.st.mu.Unlock()
		args = commandLine(runtime.GOOS, v.set.Code, none, nil, v.set.Memory, v.set.Processors, !v.set.NoSandbox)
	default:
		if host {
			g = v.provision(start, b)
		}
		args = append(commandLine(runtime.GOOS, v.set.Code, v.vars, v.disks, v.set.Memory, v.set.Processors,
			!v.set.NoSandbox),
			networkArgs(v.cards, v.cfg.Network)...)
		args = append(args, redirectArgs(v.cfg.Redirects, host)...)
	}
	if v.cfg.SecondPort {
		// The program numbers the ports in the order they are given.
		args = append([]string{"-serial", "null"}, args...)
	}
	args = append(append(args, identityArgs(v.cfg.Identity)...), ipmiArgs(v.cfg.IPMI, v.cfg.Directory)...)
	var offset time.Duration
	if v.cfg.RTC != nil {
		var at time.Time
		at, offset = v.cfg.RTC()
		v.mu.Lock()
		if host && v.rtcOf == start {
			offset = v.rtc
		}
		v.mu.Unlock()
		args = append(args, rtcArgs(at, offset)...)
	}
	var port *report
	var inherited []*os.File
	var unmade error
	if v.cfg.State != nil {
		args = append(args, reportArgs()...)
		port, inherited, unmade = newReport()
	}
	p, children := newProc(v.set.QEMU, args, qemu.Capped(&v.logMu, v.cfg.Log, maxStderr), start, inherited...)
	p.report = port
	if unmade != nil {
		p.Err = unmade
	}
	p.offset = offset
	p.resets, p.ordered = resets, resets
	p.nothing, p.asked, p.setup, p.ungiven, p.noOrder = b.Nothing, g.asked, g.setup, g.ungiven, g.noOrder
	v.mu.Lock()
	if v.closed {
		v.mu.Unlock()
		for _, f := range children {
			f.Close()
		}
		p.HangUp()
		port.close()
		return nil, errShut
	}
	if host {
		v.cur = p
	}
	v.mu.Unlock()
	v.goroutine(func() { p.Run(children) })
	if port != nil {
		v.goroutine(func() { <-p.Exited; port.close() })
		if host {
			v.goroutine(func() { port.tell(v.cfg.State, p.Exited) })
			v.goroutine(port.drop)
		}
	}
	fail := func() (*proc, error) {
		if host {
			v.lose(p)
		}
		v.end(p)
		v.mu.Lock()
		if v.cur == p {
			v.cur = nil
		}
		v.mu.Unlock()
		return nil, ErrStart
	}
	if <-p.Started; p.Err != nil {
		return fail()
	}
	rc, err := p.console.(syscall.Conn).SyscallConn()
	if err != nil {
		return fail()
	}
	v.mu.Lock()
	p.rc = rc
	if host {
		p.look.arm()
		p.typed = newTyping(p.theirs, v.tapTyped)
		p.drained = make(chan struct{})
	}
	v.mu.Unlock()
	if host {
		v.goroutine(func() { v.typeTo(p) })
	}
	v.goroutine(func() {
		v.read(p)
		if host {
			close(p.drained)
		}
	})
	c, err := qmp.New(v.tapConn(p), v.cfg.Clock, func(e qmp.Event) { v.event(p, e) })
	if err != nil {
		return fail()
	}
	v.mu.Lock()
	p.client = c
	ours := p.ours
	v.mu.Unlock()
	if ours {
		c.Close()
		<-c.Done()
		return nil, errShut
	}
	if host {
		v.goroutine(func() { v.watch(p) })
		if v.cfg.IPMI != nil {
			v.bridge(p)
		}
	}
	return p, nil
}

// end ends a process that was ours to end, and returns once it and its monitor's handler are gone.
func (v *VM) end(p *proc) {
	v.mu.Lock()
	p.ours = true
	c := p.client
	v.mu.Unlock()
	p.Kill()
	if c != nil {
		c.Close()
		<-c.Done() // a handler still in an event may read the variables, which are another VM's once Close frees the directory
	}
	v.lastWordsOf(p)
	p.HangUp()
	v.mu.Lock()
	asked, taken := p.asked, p.taken
	for _, s := range v.slots {
		if s.at == p {
			s.at = nil
		}
	}
	v.mu.Unlock()
	if p.start != proofStart {
		if asked {
			v.st.took(taken)
		}
		v.readBack(p.start)
	}
}

// watch ends a process whose monitor has broken, and tells that it is lost unless it was ours to end. The monitor breaks
// when the process goes, and when it stops answering, which leaves the process there to end.
func (v *VM) watch(p *proc) {
	<-p.client.Done()
	p.Kill()
	v.lastWordsOf(p)
	p.console.Close()
	v.lose(p)
}

func (v *VM) lose(p *proc) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if p.ours || p.off {
		return
	}
	p.off, p.resets = true, p.ordered // a reset under way ends with the process
	v.push(told{act: machine.GuestOff{Computer: v.cfg.Computer, Start: p.start, Resets: p.resets, Lost: true}, p: p})
}

// event takes an event of the monitor of p. A reset or a shutdown is taken after all the text that the console holds now, which
// came before it, and a reset has the lookout look afresh for what comes after: the two streams have no order between them, and
// this is the one that the VM gives them. Text of the new boot that came ahead of the event is counted as the old boot's, so
// that a handover that is readable before the event is taken would be missed, which a firmware is far too slow for.
//
// While a reset that the machine ordered is under way, the first reset told, whoever's, is taken as it: the program tells of
// one where a guest resets itself in the same moment, and where it tells of both the second only has the lookout look again.
//
// The run that proves the settings is held stopped, so an event of its monitor is a malfunction, and is dropped.
func (v *VM) event(p *proc, e qmp.Event) {
	if p.start == proofStart {
		return
	}
	if p.rc == nil || e.Name != "RESET" && e.Name != "SHUTDOWN" {
		v.handle(p, e)
		return
	}
	p.settle(make([]byte, readBuffer), func(b []byte) { v.output(p, b) }, func() {
		if e.Name == "RESET" {
			v.mu.Lock()
			ordered := p.turning != nil
			v.turn(p)
			v.mu.Unlock()
			if ordered {
				return
			}
		}
		v.handle(p, e)
	})
}

// handle takes an event of a process's monitor: its guest's own shutdown or reset, or its setting its RTC, and no other.
func (v *VM) handle(p *proc, e qmp.Event) {
	switch e.Name {
	case "RTC_CHANGE":
		v.clockSet(p, e.Data)
		return
	case "DEVICE_DELETED":
		v.deletedEvent(e.Data)
		return
	case "VSERPORT_CHANGE":
		p.report.event(e.Data)
		return
	}
	var data struct{ Guest bool }
	if json.Unmarshal(e.Data, &data) != nil || !data.Guest {
		return
	}
	if e.Name == "RESET" {
		v.readBack(p.start)
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if p.ours || p.off {
		return
	}
	switch e.Name {
	case "SHUTDOWN":
		p.off = true
		v.push(told{act: machine.GuestOff{Computer: v.cfg.Computer, Start: p.start, Resets: p.resets}, p: p})
	case "RESET":
		p.typed.clear()
		v.push(told{act: machine.GuestReset{Computer: v.cfg.Computer, Start: p.start, Resets: p.resets}, p: p})
	}
}

// push queues a word for Tell, the lock held. Past the bound a reset goes: the guest that resets in a loop while the
// machine is away has nothing more to say with the later ones. So does a word of the firmware's boot, but the oldest of them,
// for the last is the one of the boot that goes on. The console text that waits is no word and is bounded on its own. A
// set of the clock takes the place of one still waiting from the same process, which it says all of, and an order of the
// boot read back takes the place of one still waiting of the same start, as the store holds only the last.
func (v *VM) push(t told) {
	full := v.words() >= maxTold
	switch t.act.(type) {
	case machine.GuestReset:
		if full {
			return
		}
	case machine.GuestBoot:
		if full {
			i := slices.IndexFunc(v.queue, func(w told) bool { _, boot := w.act.(machine.GuestBoot); return boot })
			if i < 0 {
				return
			}
			v.queue = slices.Delete(v.queue, i, i+1)
		}
	}
	switch a := t.act.(type) {
	case machine.GuestClock:
		v.queue = slices.DeleteFunc(v.queue, func(w told) bool {
			_, again := w.act.(machine.GuestClock)
			return again && w.p == t.p
		})
	case machine.GuestOrder:
		v.queue = slices.DeleteFunc(v.queue, func(w told) bool {
			was, again := w.act.(machine.GuestOrder)
			return again && was.Start == a.Start
		})
	}
	v.queue = append(v.queue, t)
	v.cond.Broadcast()
}

// words is how many words of the guest wait for Tell, the lock held.
func (v *VM) words() int {
	n := 0
	for _, t := range v.queue {
		if t.act != nil {
			n++
		}
	}
	return n
}

// teller is the one goroutine that calls Tell, so that words reach the machine in the order they came.
func (v *VM) teller() {
	v.mu.Lock()
	defer v.mu.Unlock()
	for {
		for len(v.queue) == 0 && !v.closed {
			v.cond.Wait()
		}
		if v.closed {
			return
		}
		t := v.queue[0]
		if t.act == nil {
			v.say1(t)
			continue
		}
		v.queue = v.queue[1:]
		seen := v.orders
		r := v.tell(t.act)
		if _, off := t.act.(machine.GuestOff); !off || r.Outcome != machine.Refused || r.Constraint != busy {
			continue
		}
		switch {
		case t.p.out: // an order ended the process while Tell was away
		case v.orders != seen: // an order carried out meanwhile has not seen this word
			v.push(t)
		default:
			v.owed = &t
		}
	}
}

// say1 tells the machine the first of the text at the front of the queue, as much of it as one word holds, which it takes
// out, and returns with the lock held again.
func (v *VM) say1(t told) {
	n := min(len(t.text), maxWrote)
	text := string(t.text[:n])
	if n == len(t.text) {
		v.queue = v.queue[1:]
	} else {
		v.queue[0].text = t.text[n:]
	}
	v.held -= n
	v.tell(machine.GuestWrote{Computer: v.cfg.Computer, Start: t.p.start, Text: text})
}

// tell tells the machine act, with the lock let go meanwhile.
func (v *VM) tell(act machine.Act) machine.Result {
	v.telling = true
	v.cond.Broadcast()
	v.mu.Unlock()
	r := v.cfg.Tell(act)
	v.mu.Lock()
	v.telling = false
	v.cond.Broadcast()
	return r
}

// Close ends the process and every goroutine of the VM but one that is in Tell, and unlocks the directory. It is safe to
// call again and from any goroutine, and a Do that is in progress ends with it.
func (v *VM) Close() {
	v.mu.Lock()
	v.closed = true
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

// clockSet takes an RTC_CHANGE of a process's monitor, whose data say how far the new RTC is from the one the process was
// started with, and tells the machine how far it is from the node's time. What is not a whole number of seconds within the
// bound is no set.
func (v *VM) clockSet(p *proc, data json.RawMessage) {
	var d struct{ Offset *int64 }
	if v.cfg.RTC == nil || json.Unmarshal(data, &d) != nil || d.Offset == nil ||
		*d.Offset < -maxSet || *d.Offset > maxSet {
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if p.ours || p.off {
		return
	}
	v.rtcOf, v.rtc = p.start, p.offset+time.Duration(*d.Offset)*time.Second
	v.push(told{act: machine.GuestClock{Computer: v.cfg.Computer, Start: p.start, Offset: v.rtc}, p: p})
}
