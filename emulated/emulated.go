// SPDX-License-Identifier: BSD-3-Clause

// Package emulated runs a controller's own firmware image in an emulator: its storage built from the image, its boot
// environment kept, its process, its console, its readiness, its reset and its loss. It tells the controller's words one
// at a time. None of the firmware's text is in an error, a word or the log: the console's last text is kept in the file
// console.log of the controller's directory, which the log names.
package emulated

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/files/dirlock"
	"github.com/sineferro/libhootl/qemu/devices/espi"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/emulated/ubootenv"
)

// The failures of Open, each a fixed word.
var (
	ErrNoQEMU     = errors.New("emulated: the emulator cannot be run")
	ErrStart      = errors.New("emulated: the emulator did not start")
	ErrLate       = fmt.Errorf("%w in time", ErrStart)
	ErrDirectory  = errors.New("emulated: the directory cannot be used")
	ErrSocketPath = fmt.Errorf("%w: a socket's path in it would be too long", ErrDirectory)
	ErrStorage    = errors.New("emulated: the storage files cannot be written")
	ErrInUse      = errors.New("emulated: the directory is in use")
	ErrImage      = errors.New("emulated: the image cannot be read")
	ErrImageSize  = errors.New("emulated: the image does not fit the storage")
	ErrWriteBound = errors.New("emulated: the drives would write past the bound on what one build writes")
	ErrSettings   = errors.New("emulated: the settings are unusable")
	ErrForward    = errors.New("emulated: the emulator could not set up a forward")
	ErrDefaults   = errors.New("emulated: the image's default boot environment cannot be read")
	ErrVersion    = errors.New("emulated: a part's flash cannot be built to hold the version the machine has")
)

// Kind is what a word says.
type Kind int

// The words a controller tells.
const (
	Ready        Kind = iota + 1 // the service answered
	NotReady                     // the service did not answer within the recipe's bound
	Lost                         // the process ended or its monitor broke, without our order
	Unstarted                    // a start was not made: the boot environment could not be written
	PowerOut                     // the firmware asserted its power line: the press has begun
	PowerOutHeld                 // it still holds the line a hold limit after it began, with the controller's own clock
	PowerRaised                  // it asserted a power line that is a level: the computer is to have power
	PowerDropped                 // it released that line: the computer is to have none
	ResetOut                     // it asserted its reset line
	NMIOut                       // it asserted its NMI line
	Unbuilt                      // the storage could not be built again from the image
	Silent                       // the service answered, the firmware reset, and it did not answer again within the bound
	Restarted                    // the firmware reset the board of its own, which no Reset asked for
	StartedOver                  // the process was ended for another of the same start, at a reset, whoever asked for that
)

// Word is what a controller tells: its kind, the run it is of, by the number Start gave, and the restarts the firmware made
// of the start for Ready, NotReady and Silent, as they were when the service answered or the bound passed.
type Word struct {
	Kind     Kind
	Run      uint64
	Restarts int
}

// Config is what a controller is opened with.
type Config struct {
	QEMU      string           // the emulator program
	NoSandbox bool             // runs it outside its seccomp sandbox, which only Linux's program has
	Directory string           // the controller's own, made if missing and locked from Open to Close
	Image     string           // the firmware image
	Recipe    *platform.Recipe // how it is run
	// MACs is the address of each port of the recipe's network, as it is now. Each start has those of its time, and a reset by
	// the operator or the firmware is one where they changed. It is called from goroutines that Close waits for.
	MACs       func() map[string][6]byte
	PacketAddr string // host:port the serving port's UDP service (623) is forwarded from; empty for none
	TraceI2C   bool   // has the emulator write its unanswered I2C starts to TraceFile; it must list the event
	Forwards   []int  // further TCP services of the serving port, each forwarded from a socket; 443 not among them
	Clock      clock.Clock
	// Version is the version that a flash which holds a part's firmware is built to hold: the one active in that firmware
	// of the part. It is asked only while such a flash is built.
	Version func(component, firmware string) string
	// Time is what the firmware's clock is to read now, and TimeSet is given a time the firmware set it to. Both are called
	// from goroutines that Close waits for, and while a clock chip holds the emulator up, so neither waits on the monitor.
	// With Time nil, or a recipe with no clock and no clock chip, the firmware is given no date.
	Time    func() time.Time
	TimeSet func(time.Time)
	Log     io.Writer // the emulator's own messages and the controller's lines; never an error
	Console io.Writer // given the console's text as it is read, which it must not hold up; nil for none
	// Tell is given the controller's words, one at a time, from a goroutine of the controller's own that Close waits for:
	// it must not wait on whoever calls Close.
	Tell func(Word)
	// Typed is given the text the firmware writes to its host-console port, in the order it wrote it, from a goroutine of the
	// firmware's run that Close waits for; it must not wait on whoever calls Close. nil drops the text.
	Typed func([]byte)
	// Links serve the recipe's links, by their place in it; a link with none reaches nothing. Each is given a stream of the
	// emulator's, which carries every connection of the firmware to the link's peer, and must read it to its end: the
	// emulator stops while nothing does. Its context ends with the run of the emulator, or a reset of the firmware.
	Links []func(context.Context, net.Conn)
	// Chipset is what the host's chipset answers over the recipe's eSPI bus, where it has one.
	Chipset Chipset
	seams
}

// Controller is an emulated controller.
type Controller struct {
	cfg   Config
	args  []string
	parts []Part
	chips *espi.Host // the chipset's end of the eSPI bus, nil for none
	rom   *os.File   // the chipset's flash, nil for none
	// reconfigured holds that a CPLD configured itself again, until the node looks.
	reconfigured chan struct{}
	lock         *dirlock.Held
	addr         *net.UnixAddr         // the socket the serving port's HTTPS service is forwarded from
	forwards     map[int]*net.UnixAddr // the sockets of Config.Forwards, by port
	repick       bool                  // the UDP forward's port was left to Open, which may choose another
	unlisted     bool
	http         *http.Client
	logMu        sync.Mutex // the writes to Config.Log

	uart     *uartText          // what waits for the firmware's host-console port
	turn     chan struct{}      // held by the request that is on the in-band interface
	ssif     *ssifLink          // the connection to the bus; the holder of turn's
	quitCtx  context.Context    // ends with Close
	quitStop context.CancelFunc //

	files sync.Mutex // the console's file
	links []net.Listener

	lm     sync.Mutex        // the inputs and the presses shown; apart from mu, so that setting them waits for nothing
	inputs map[string]bool   // for each line key, whether the machine asserts it
	shown  map[string]*press // the presses on the buttons' lines
	nudge  chan struct{}     // the lines have something to apply

	volts      map[string]float64 // what each signal on an analog input holds; lm's
	nudgeVolts chan struct{}      // they changed

	mu      sync.Mutex         // everything below
	macs    map[string][6]byte // what the start made last had, which nothing changes; before any, those at Open
	cur     *run               // the process that runs or is being launched
	last    *run               // the run launched last, which may have ended
	orders  []waits
	starts  uint64       // the starts ordered
	packets *net.UDPAddr // nil for no UDP forward
	words   []Word
	closed  bool
	gone    bool                       // the last run was lost or came to nothing, and no start or stop has been ordered since
	streams map[int]context.CancelFunc // of the links' streams, by link
	wake    chan struct{}              // an order is waiting
	tellers chan struct{}              // a word is waiting
	quit    chan struct{}              // closed by Close

	over       *run   // the run that is to be started over
	ends       *run   // the run that a Reset said it ends, though its address be given back by the time that is carried out
	overWiped  bool   // because its environment had lost the file's variables
	defaultsAt int64  // where the boot flash holds its boot loader's built-in variables, where the recipe names them
	sum        string // the image's hash at Open, which a reset to factory builds from only if it is still
	version    string // the emulator's, asked at Open

	read map[int][sha256.Size]byte // the digest of each held flash, by its place in the storage, as last read; ReadHeld's

	espiTold   [2]bool        // the log says so of espi.ErrFrame and of espi.ErrVersion; the runs' chipset's of them alone
	portless   bool           // the log says that the emulator has no port for POST codes; the runs' writer's of them alone
	renewed    bool           // the storage is still to be built for the controller that Renew put in; the loop's alone
	wg         sync.WaitGroup // every goroutine but the teller
	tellerDone chan struct{}
	once       sync.Once
}

// Open checks the settings, locks the directory, builds the storage the first time and proves the command line.
func Open(cfg Config) (*Controller, error) {
	if cfg.Recipe == nil || cfg.QEMU == "" || cfg.Directory == "" || cfg.Image == "" || cfg.Clock == nil ||
		len(cfg.Recipe.Storage) == 0 || cfg.Recipe.Storage[0].As != platform.StorageFlash ||
		slices.ContainsFunc(cfg.Recipe.Storage, func(s platform.RecipeStorage) bool { return s.Index == nil }) {
		return nil, ErrSettings
	}
	if err := Playable("", cfg.Recipe); err != nil {
		return nil, err
	}
	// The emulator runs in the directory, so that a name it is handed is the controller's file and none of ours.
	var err error
	if cfg.Directory, err = filepath.Abs(cfg.Directory); err != nil {
		return nil, ErrDirectory
	}
	if strings.Contains(cfg.QEMU, "/") {
		if cfg.QEMU, err = filepath.Abs(cfg.QEMU); err != nil {
			return nil, ErrNoQEMU
		}
	}
	if cfg.Log == nil {
		cfg.Log = io.Discard
	}
	if cfg.Tell == nil {
		cfg.Tell = func(Word) {}
	}
	if cfg.MACs == nil {
		return nil, ErrSettings
	}
	macs := cfg.MACs()
	if _, err := environment(cfg.Recipe, macs); err != nil {
		return nil, err
	}
	var c *Controller
	reconfigured := make(chan struct{}, 1)
	parts, err := newParts(cfg.Recipe, cfg.Clock, cfg.Time, cfg.TimeSet, slog.New(lineHandler(func(s string) { c.logLine(s) })),
		func() { signal(reconfigured) })
	if err != nil {
		return nil, err
	}
	addr := &net.UnixAddr{Name: filepath.Join(cfg.Directory, httpsSocket), Net: "unix"}
	forwards := map[int]*net.UnixAddr{}
	for _, port := range cfg.Forwards {
		forwards[port] = &net.UnixAddr{Name: forwardSocket(cfg.Directory, port), Net: "unix"}
	}
	if _, err := commandLine(cfg.Recipe, parts, cfg.Directory, macs, addr.Name, "127.0.0.1:1", !cfg.NoSandbox, cfg.Links,
		cfg.Forwards); err != nil {
		return nil, err
	}
	var packets *net.UDPAddr
	if cfg.PacketAddr != "" {
		if packets, err = resolve(cfg.PacketAddr); err != nil {
			return nil, err
		}
	}
	if _, err := exec.LookPath(cfg.QEMU); err != nil {
		return nil, ErrNoQEMU
	}
	if err := os.MkdirAll(cfg.Directory, 0o700); err != nil {
		return nil, ErrDirectory
	}
	lock, err := dirlock.Lock(cfg.Directory)
	switch {
	case errors.Is(err, dirlock.ErrHeld):
		return nil, ErrInUse
	case err != nil:
		return nil, ErrDirectory
	}
	_, port, _ := net.SplitHostPort(cfg.PacketAddr)
	c = &Controller{cfg: cfg, parts: parts, reconfigured: reconfigured, lock: lock, macs: macs,
		addr: addr, forwards: forwards, packets: packets, repick: port == "0",
		wake: make(chan struct{}, 1), inputs: map[string]bool{}, shown: map[string]*press{}, nudge: make(chan struct{}, 1),
		nudgeVolts: make(chan struct{}, 1),
		tellers:    make(chan struct{}, 1), quit: make(chan struct{}), tellerDone: make(chan struct{}),
		turn: make(chan struct{}, 1), uart: &uartText{wake: make(chan struct{}, 1)}, streams: map[int]context.CancelFunc{}}
	if cfg.Recipe.ESPI != nil {
		c.findESPI()
	}
	c.http = client(func(ctx context.Context) (net.Conn, error) { return c.Dial(ctx, 443) })
	c.quitCtx, c.quitStop = context.WithCancel(context.Background())
	if err := c.prepare(); err != nil {
		c.quitStop()
		c.closeLinks()
		c.wg.Wait()
		c.closeROM()
		c.removeSockets()
		lock.Close()
		return nil, err
	}
	c.wg.Add(1)
	go c.loop()
	go c.teller()
	return c, nil
}

func (c *Controller) prepare() error {
	if err := sweep(c.cfg.Directory); err != nil {
		return ErrDirectory
	}
	defaults, at, err := readDefaults(c.cfg.Image, c.cfg.Recipe)
	if err != nil {
		return err
	}
	c.defaultsAt = at
	if r := c.cfg.Recipe.Environment; r != nil {
		want, err := environment(c.cfg.Recipe, c.macs)
		if err != nil {
			return err
		}
		if _, err := ubootenv.Write(ubootenv.Merge(defaults, want), int(r.Size)); err != nil {
			return ErrSettings
		}
	}
	version := c.cfg.Version
	if version == nil {
		version = func(string, string) string { return "" }
	}
	if err := build(c.cfg.Directory, c.cfg.Image, c.cfg.Recipe, version); err != nil {
		return err
	}
	c.noteHeld()
	if err := c.joinESPI(); err != nil {
		return err
	}
	if c.sum, err = imageSum(c.cfg.Image); err != nil {
		return err
	}
	c.unlisted = len(c.cfg.Recipe.Images) > 0 &&
		!slices.ContainsFunc(c.cfg.Recipe.Images, func(i platform.RecipeImage) bool { return i.SHA256 == c.sum })
	if err = c.command(); err != nil {
		return err
	}
	if err := c.listenLinks(); err != nil {
		return err
	}
	return c.proof()
}

// imageSum hashes the image, streamed.
func imageSum(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", ErrImage
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", ErrImage
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// command makes the controller's command line, with the UDP forward it has now.
func (c *Controller) command() error {
	packets := ""
	if a := c.PacketAddr(); a != nil {
		packets = a.String()
	}
	args, err := commandLine(c.cfg.Recipe, c.parts, c.cfg.Directory, c.given(), c.addr.Name, packets, !c.cfg.NoSandbox,
		c.cfg.Links, c.cfg.Forwards)
	if err != nil {
		return err
	}
	if c.cfg.TraceI2C {
		// A name in the directory the emulator runs in, which needs no quoting as the directory's own would.
		args = append(args, "-trace", UnansweredEvent+",file="+TraceFile)
	}
	c.args = args
	return nil
}

// resolve is the UDP address addr, its port chosen, where it is 0, by binding it once.
func resolve(addr string) (*net.UDPAddr, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, ErrSettings
	}
	if host == "" {
		host = "127.0.0.1"
	}
	a, err := net.ResolveUDPAddr("udp", net.JoinHostPort(host, port))
	if err != nil || a.IP.To4() == nil {
		return nil, ErrSettings // the forward's syntax takes an IPv4 address alone
	}
	if a.Port != 0 {
		return a, nil
	}
	pc, err := net.ListenUDP("udp", a)
	if err != nil {
		return nil, ErrSettings
	}
	defer pc.Close()
	return pc.LocalAddr().(*net.UDPAddr), nil
}

// Start launches the emulator unless one runs. It returns at once, with the number of the run it launches, which that
// run's words carry: a word of a run before it is one that the run's end has made out of date. Where one runs when the
// order is carried out, no run bears the number, and the next start's is the one after it. A run whose process has died runs
// until its loss is taken: a Start before that launches nothing, and the word of the loss comes after it. One made once Lost
// is true, or the word was told, launches.
func (c *Controller) Start() uint64 { return c.order(start) }

// Seat is Start for a controller that comes into a machine whose computer may have run on without it: the level at which the
// firmware first has its power line orders nothing, as after a reset.
func (c *Controller) Seat() uint64 { return c.order(seat) }

// Stop kills the emulator, keeping the storage. It returns at once.
func (c *Controller) Stop() {
	c.interrupt()
	c.order(stop)
}

// Reset is the operator's reset of the running emulator, which ends it and starts it again on the same storage where a port has
// another address by now, which it says. It returns at once. Where a port comes to have one only after it, StartedOver tells.
func (c *Controller) Reset() (over bool) {
	over = len(c.Waiting()) > 0
	if over {
		c.mu.Lock()
		c.ends = c.cur
		c.mu.Unlock()
	}
	c.order(reset)
	return over
}

// given is the addresses that the start made last had.
func (c *Controller) given() map[string][6]byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.macs
}

// Waiting is the ports, in order, whose address is another than the start made last had: the next start gives it to the firmware.
func (c *Controller) Waiting() []string {
	now, had := c.cfg.MACs(), c.given()
	return slices.DeleteFunc(slices.Sorted(maps.Keys(now)), func(port string) bool { return now[port] == had[port] })
}

// Lost says whether the emulator was lost, or failed to start, and has not been started since: a Reset or a Factory would
// then start nothing.
func (c *Controller) Lost() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.gone
}

// Addr is where the firmware's HTTPS service is forwarded from: a socket that only the node's relay and the controller's
// own readiness poll reach, which no other program can take from under the emulator as it could a loopback port.
func (c *Controller) Addr() net.Addr { return c.addr }

// PacketAddr is the loopback address the firmware's UDP service is forwarded from now, nil where none is. A launch that
// finds its port taken moves it.
func (c *Controller) PacketAddr() net.Addr {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.packets == nil {
		return nil
	}
	return c.packets
}

// forwardOf is the socket the firmware's TCP service at port is forwarded from, nil where it is not.
func (c *Controller) forwardOf(port int) net.Addr {
	if port == 443 {
		return c.addr
	}
	if a, ok := c.forwards[port]; ok {
		return a
	}
	return nil
}

// errNoForward is a dial of a port of the firmware's that the emulator does not forward.
var errNoForward = errors.New("emulated: the emulator forwards no such port")

// Dial connects to the firmware's TCP service at port through its forward's socket, again while the socket's backlog is
// full. Every connection of the node's to a forward is made here.
func (c *Controller) Dial(ctx context.Context, port int) (net.Conn, error) {
	at, ok := c.forwardOf(port).(*net.UnixAddr)
	if !ok {
		return nil, errNoForward
	}
	return dialBacklog(ctx, c.cfg.Clock, at.Name)
}

// removeSockets takes away the sockets the emulator listened at, which a kill left in the directory. A link's is ours,
// and went with its listener.
func (c *Controller) removeSockets() {
	dir := c.cfg.Directory
	paths := append(c.USBSockets(), c.addr.Name, portPath(dir), filepath.Join(dir, espiSocket), filepath.Join(dir, uartSocket),
		filepath.Join(dir, ssifSocket))
	for _, a := range c.forwards {
		paths = append(paths, a.Name)
	}
	for i := range c.parts {
		paths = append(paths, socketPath(dir, i), controllerPath(dir, i))
	}
	for _, p := range paths {
		_ = os.Remove(p)
	}
}

// Unlisted says the image is none that the recipe lists.
func (c *Controller) Unlisted() bool { return c.unlisted }

// Image is the SHA-256 of the image that the controller was opened with, in hex.
func (c *Controller) Image() string { return c.sum }

// Version is the version of the emulator, with what its builder added to it.
func (c *Controller) Version() string { return c.version }

// Close ends the emulator and waits for the controller's goroutines, the teller's word under way included: no word is told
// once it has returned. It is safe to call twice.
func (c *Controller) Close() {
	c.mu.Lock()
	first := !c.closed
	c.closed = true
	c.mu.Unlock()
	if first {
		c.interrupt()
		close(c.quit)
		c.quitStop()
		c.closeLinks()
	}
	c.hookClosing()
	c.wg.Wait()
	c.hookAwaitTeller()
	<-c.tellerDone
	c.once.Do(func() {
		c.closeROM()
		c.removeSockets()
		c.lock.Close()
	})
}
