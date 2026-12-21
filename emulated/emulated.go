// SPDX-License-Identifier: BSD-3-Clause

// Package emulated runs a controller's own firmware image in an emulator: its storage built from the image, its boot
// environment kept, its process, its console, its readiness, its reset and its loss. It tells the controller's words one
// at a time. None of the firmware's text is in an error, a word or the log: the console's last text is kept in the file
// console.log of the controller's directory, which the log names.
package emulated

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/emulated/i2c"
	"github.com/sineferro/tyto/internal/atrest"
	"github.com/sineferro/tyto/platform"
)

// The failures of Open, each a fixed word.
var (
	ErrNoQEMU    = errors.New("emulated: the emulator cannot be run")
	ErrStart     = errors.New("emulated: the emulator did not start")
	ErrDirectory = errors.New("emulated: the directory cannot be used")
	ErrInUse     = errors.New("emulated: the directory is in use")
	ErrImage     = errors.New("emulated: the image cannot be read")
	ErrImageSize = errors.New("emulated: the image does not fit the storage")
	ErrSettings  = errors.New("emulated: the settings are unusable")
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
	ResetOut                     // it asserted its reset line
	NMIOut                       // it asserted its NMI line
)

// Word is what a controller tells: its kind, the run it is of, by the number Start gave, and the restarts the firmware made
// of the start for NotReady.
type Word struct {
	Kind     Kind
	Run      uint64
	Restarts int
}

// Config is what a controller is opened with.
type Config struct {
	QEMU       string             // the emulator program
	NoSandbox  bool               // runs it outside its seccomp sandbox, which only Linux's program has
	Directory  string             // the controller's own, made if missing and locked from Open to Close
	Image      string             // the firmware image
	Recipe     *platform.Recipe   // how it is run
	MACs       map[string][6]byte // by port of the recipe's network
	Addr       string             // host:port the serving port's service (443) is forwarded from; port 0 picks one at Open
	PacketAddr string             // the same for the UDP service (623); empty for none
	Clock      clock.Clock
	Log        io.Writer // the emulator's own messages and the controller's lines; never an error
	// Tell is given the controller's words, one at a time, from a goroutine of the controller's own that Close waits for:
	// it must not wait on whoever calls Close.
	Tell func(Word)
	seams
}

// Controller is an emulated controller.
type Controller struct {
	cfg      Config
	args     []string
	parts    []i2c.Device
	lock     *os.File
	addr     net.Addr
	packets  net.Addr // nil for no UDP forward
	unlisted bool
	http     *http.Client
	logMu    sync.Mutex // the writes to Config.Log

	files sync.Mutex // the console's file

	lm     sync.Mutex        // the inputs and the presses shown; apart from mu, so that setting them waits for nothing
	inputs map[string]bool   // for each line key, whether the machine asserts it
	shown  map[string]*press // the presses on the buttons' lines
	nudge  chan struct{}     // the lines have something to apply

	mu      sync.Mutex // everything below
	cur     *run       // the process that runs or is being launched
	last    *run       // the run launched last, which may have ended
	orders  []order
	starts  uint64 // the starts ordered
	words   []Word
	closed  bool
	wake    chan struct{} // an order is waiting
	tellers chan struct{} // a word is waiting
	quit    chan struct{} // closed by Close

	launched   uint64         // the starts the loop has taken, which number the runs; the loop's alone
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
	if _, err := environment(cfg.Recipe, cfg.MACs); err != nil {
		return nil, err
	}
	parts, err := newParts(cfg.Recipe)
	if err != nil {
		return nil, err
	}
	if _, err := commandLine(cfg.Recipe, cfg.Directory, cfg.MACs, "127.0.0.1:1", "127.0.0.1:1", !cfg.NoSandbox); err != nil {
		return nil, err
	}
	addr, err := resolve("tcp", cfg.Addr)
	if err != nil {
		return nil, err
	}
	var packets net.Addr
	if cfg.PacketAddr != "" {
		if packets, err = resolve("udp", cfg.PacketAddr); err != nil {
			return nil, err
		}
	}
	if _, err := exec.LookPath(cfg.QEMU); err != nil {
		return nil, ErrNoQEMU
	}
	if err := os.MkdirAll(cfg.Directory, 0o700); err != nil {
		return nil, ErrDirectory
	}
	lock, err := atrest.Lock(cfg.Clock, cfg.Directory, true)
	switch {
	case errors.Is(err, syscall.EWOULDBLOCK):
		return nil, ErrInUse
	case err != nil:
		return nil, ErrDirectory
	}
	c := &Controller{cfg: cfg, parts: parts, lock: lock, addr: addr, packets: packets, wake: make(chan struct{}, 1),
		inputs: map[string]bool{}, shown: map[string]*press{}, nudge: make(chan struct{}, 1),
		tellers: make(chan struct{}, 1), quit: make(chan struct{}), tellerDone: make(chan struct{}), http: client()}
	if err := c.prepare(); err != nil {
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
	if err := build(c.cfg.Directory, c.cfg.Image, c.cfg.Recipe); err != nil {
		return err
	}
	var err error
	if c.unlisted, err = unlisted(c.cfg.Image, c.cfg.Recipe.Images); err != nil {
		return err
	}
	c.args, err = commandLine(c.cfg.Recipe, c.cfg.Directory, c.cfg.MACs, c.addr.String(), c.packetsText(), !c.cfg.NoSandbox)
	if err != nil {
		return err
	}
	return c.proof()
}

// unlisted hashes the image, streamed, and says whether images lists none like it.
func unlisted(path string, images []platform.RecipeImage) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return false, ErrImage
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return false, ErrImage
	}
	sum := hex.EncodeToString(h.Sum(nil))
	return len(images) > 0 && !slices.ContainsFunc(images, func(i platform.RecipeImage) bool { return i.SHA256 == sum }), nil
}

// bound is the address that binding addr once gives, which a port 0 leaves to the kernel.
func bound(network, addr string) (string, error) {
	if network == "udp" {
		pc, err := net.ListenPacket(network, addr)
		if err != nil {
			return "", err
		}
		defer pc.Close()
		return pc.LocalAddr().String(), nil
	}
	l, err := net.Listen(network, addr)
	if err != nil {
		return "", err
	}
	defer l.Close()
	return l.Addr().String(), nil
}

// packetsText is the UDP forward as the command line takes it, empty for none.
func (c *Controller) packetsText() string {
	if c.packets == nil {
		return ""
	}
	return c.packets.String()
}

// resolve is addr with its port chosen, where it is 0, by binding it once: the port then holds for every start.
func resolve(network, addr string) (net.Addr, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, ErrSettings
	}
	if host == "" {
		host = "127.0.0.1"
	}
	if port == "0" {
		if addr, err = bound(network, net.JoinHostPort(host, port)); err != nil {
			return nil, ErrSettings
		}
	} else {
		addr = net.JoinHostPort(host, port)
	}
	if a, err := net.ResolveTCPAddr("tcp", addr); err != nil || a.IP.To4() == nil {
		return nil, ErrSettings // the forward's syntax takes an IPv4 address alone
	}
	if network == "udp" {
		return net.ResolveUDPAddr("udp", addr)
	}
	return net.ResolveTCPAddr("tcp", addr)
}

// Start launches the emulator unless one runs. It returns at once, with the number of the run it launches, which that
// run's words carry: a word of a run before it is one that the run's end has made out of date.
func (c *Controller) Start() uint64 { return c.order(start) }

// Stop kills the emulator, keeping the storage. It returns at once.
func (c *Controller) Stop() {
	c.interrupt()
	c.order(stop)
}

// Reset is the operator's reset of the running emulator. It returns at once.
func (c *Controller) Reset() { c.order(reset) }

// Addr is where the firmware's HTTPS service is forwarded from: a loopback address that only the node's relay and the
// controller's own readiness poll reach.
func (c *Controller) Addr() net.Addr { return c.addr }

// PacketAddr is the same for the firmware's UDP service, nil where none is forwarded.
func (c *Controller) PacketAddr() net.Addr { return c.packets }

// Unlisted says the image is none that the recipe lists.
func (c *Controller) Unlisted() bool { return c.unlisted }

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
	}
	c.hookClosing()
	c.wg.Wait()
	c.hookAwaitTeller()
	<-c.tellerDone
	c.once.Do(func() { c.lock.Close() })
}
