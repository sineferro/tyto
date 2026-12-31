// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"fmt"
	"math"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/sineferro/libhootl/net/unixsocket"
)

// Card is a network card of the guest: the resource that the machine shows it as, and its MAC address.
type Card struct {
	ID  string
	MAC [6]byte
	// Network is where the card leads; nil leaves that to Config.Network.
	Network *Network
}

// ValidMAC says whether mac is an address that a card may have: a unicast one, and not all zeros.
func ValidMAC(mac [6]byte) bool { return mac[0]&1 == 0 && mac != [6]byte{} }

// Network is where a card of the guest leads: with none of the fields but Model and Speed, the program's own network,
// which reaches what the machine that runs it reaches.
type Network struct {
	// Tap names a tap that the card is on, which exists already, made for the user, and takes no script. "%n" in it is the
	// node's number once a node has it. It excludes the rest.
	Tap string
	// TFTP is a directory that the card's network serves by TFTP, Bootfile the name in it that a PXE boot is told to fetch.
	TFTP, Bootfile string
	// HTTP is the address of an HTTP boot, which the boot entry that the VM makes for it has.
	HTTP string
	// Socket and Peer are the two ends of a cable, unix datagram sockets that carry a frame each time: the program makes Socket
	// and takes there what the card gets, and what the card sends goes to Peer, which the other end makes and which need not be
	// there. "%n" in them is as in Tap. They exclude the rest.
	Socket, Peer string
	// Metadata is what the guest finds at MetadataAddress, on the program's own network alone: nothing where it is empty, what
	// the machine that runs the program finds there where it is MetadataOpen, and else the service at the unix socket
	// ("unix:" and its path, "%n" in it as in Tap) or the host and port that it names, which gets a connection for each of the
	// guest's to port 80 there.
	Metadata string
	// Setup is a directory with the seed of the guest's setup, which Config.Setup serves at MetadataAddress, on the program's own
	// network alone. It excludes Metadata.
	Setup string
	// Nowhere leaves the card on a network that leads nowhere. It excludes the rest.
	Nowhere bool
	// Model is what the card is, ModelVirtio where it is empty.
	Model string
	// Speed is the speed that the guest reads of the card, in Mb/s, and slows nothing; 0 has it read none.
	// ModelE1000E has the one speed, 1000, whether or not it is given.
	Speed int
}

// The models of a card.
const (
	ModelVirtio = "virtio" // its interface is below a virtio device, itself below the PCI one
	ModelE1000E = "e1000e" // an Intel 82574L, whose interface is on the PCI device itself
)

const speedE1000E = 1000

const (
	maxURL   = 1024
	maxBoot  = 255
	maxTapID = 15 // the length of a name that the system gives an interface
)

var (
	tapName  = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,` + strconv.Itoa(maxTapID) + `}$`)
	fileName = regexp.MustCompile(`^[A-Za-z0-9_./-]{1,` + strconv.Itoa(maxBoot) + `}$`)
)

// TapError is a tap that cannot be opened: one that is not there, or that the user may not open, or that another has open.
// The name is the user's own setting.
type TapError struct{ Name string }

func (e *TapError) Error() string { return "vm: tap " + strconv.Quote(e.Name) + " cannot be opened" }

// SocketError is a socket that cannot be made, a card's, one of a service at MetadataAddress, or the one that a program is tried
// with: its directory is not there, or what is in its place is no socket, or one that another has open, which the program would
// take away. The path is the user's own setting, or in the directory that is.
type SocketError struct{ Path string }

func (e *SocketError) Error() string {
	return "vm: socket " + strconv.Quote(e.Path) + " cannot be made"
}

// Check says whether n can be used, with ErrSettings if not. A tap's name and a socket's path are checked as they will be with
// a node's number of up to two digits, which is as many as a deployment has.
func (n Network) Check() error {
	const numbered = 64
	last := n.For(numbered)
	kinds := 0
	for _, is := range []bool{n.Tap != "", n.Socket != "" || n.Peer != "", n.Nowhere,
		n.TFTP != "" || n.Bootfile != "" || n.HTTP != "" || n.Metadata != "" || n.Setup != ""} {
		if is {
			kinds++
		}
	}
	ok := kinds <= 1 && n.Speed >= 0 && n.Speed <= math.MaxInt32 && validMetadata(last.Metadata) &&
		(n.Setup == "" || n.Metadata == "" && isDirectory(n.Setup))
	switch {
	case n.Tap != "":
		ok = ok && hasTaps && tapName.MatchString(last.Tap)
	case n.Socket != "" || n.Peer != "":
		ok = ok && socketPath(last.Socket) && socketPath(last.Peer) && filepath.Clean(last.Socket) != filepath.Clean(last.Peer)
	case n.Bootfile != "":
		ok = ok && n.TFTP != "" && fileName.MatchString(n.Bootfile)
	}
	switch n.Model {
	case "", ModelVirtio:
	case ModelE1000E:
		ok = ok && (n.Speed == 0 || n.Speed == speedE1000E)
	default:
		ok = false
	}
	if n.TFTP != "" {
		ok = ok && isDirectory(n.TFTP)
	}
	if n.HTTP != "" {
		ok = ok && validURL(n.HTTP)
	}
	if !ok {
		return ErrSettings
	}
	return nil
}

func isDirectory(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.IsDir()
}

func socketPath(s string) bool { return filepath.IsAbs(s) && len(s) <= unixsocket.MaxPath }

// open says whether what n names outside can be had: its tap opens, or its socket can be made.
func (n Network) open() error {
	switch {
	case n.Tap != "":
		return openTap(n.Tap)
	case n.Socket != "":
		dir, err := os.Stat(filepath.Dir(n.Socket))
		if err != nil || !dir.IsDir() || !unixsocket.Free(n.Socket) {
			return &SocketError{n.Socket}
		}
	}
	return nil
}

// For is n as the node numbered index has it: "%n" in the tap's name and the sockets' paths is the number, that of a service at
// MetadataAddress included.
func (n Network) For(index int) Network {
	n.Tap, n.Socket, n.Peer = WithNumber(n.Tap, index), WithNumber(n.Socket, index), WithNumber(n.Peer, index)
	if strings.HasPrefix(n.Metadata, unixPrefix) {
		n.Metadata = WithNumber(n.Metadata, index)
	}
	return n
}

// NodeNumber stands for the node's number in the name of a tap or a socket.
const NodeNumber = "%n"

// WithNumber is the name s as the node numbered index has it.
func WithNumber(s string, index int) string {
	return strings.ReplaceAll(s, NodeNumber, strconv.Itoa(index))
}

// validURL says whether s is an http or https address that names a host and holds no login, in printable ASCII.
func validURL(s string) bool {
	u, err := url.Parse(s)
	if err != nil || len(s) > maxURL || u.Hostname() == "" || u.User != nil || u.Scheme != "http" && u.Scheme != "https" {
		return false
	}
	for i := range len(s) {
		if s[i] <= ' ' || s[i] > '~' {
			return false
		}
	}
	return true
}

// networkOf is where the card c, the guest's i-th, leads, and nil where it leads nowhere: what the card says, or for the first
// card that says nothing, first.
func networkOf(i int, c Card, first *Network) *Network {
	if c.Network == nil && i == 0 {
		return first
	}
	return c.Network
}

// noBootWords are what Config.Warn is told of a network boot that is set up on a card that the firmware has no driver for.
const noBootWords = "the guest cannot boot from its cards of model e1000e: the firmware of an Arm computer has no " +
	"driver for them, so tftp, bootfile and http need model virtio there"

// bootsE1000E says whether a card of the model e1000e is given what a guest boots from.
func (c Config) bootsE1000E() bool {
	for i, card := range c.Cards[:min(len(c.Cards), MaxCards)] {
		if n := networkOf(i, card, c.Network); n != nil && n.Model == ModelE1000E && n.TFTP+n.Bootfile+n.HTTP != "" {
			return true
		}
	}
	return false
}

// networkArgs are the cards of the guest of the VM in dir: each a device of its own on a network of its own. closing says whether
// the program can keep a guest from MetadataAddress.
func networkArgs(cards []Card, first *Network, dir string, closing bool) []string {
	var args []string
	for i, c := range cards {
		dev := "net" + strconv.Itoa(i)
		back, driver, speed := "user,id="+dev+",ipv6=off,restrict=on", "virtio-net-pci", ""
		if n := networkOf(i, c, first); n != nil {
			if !n.Nowhere {
				back = n.backend(dev)
			}
			if closing {
				back += n.metadataRule(dir, i)
			}
			if n.Model == ModelE1000E {
				driver = "e1000e"
			} else if n.Speed != 0 {
				speed = ",speed=" + strconv.Itoa(n.Speed) + ",duplex=full"
			}
		}
		args = append(args, "-netdev", back, "-device",
			fmt.Sprintf("%s,netdev=%s,id=nic%d,mac=%s", driver, dev, i, net.HardwareAddr(c.MAC[:]))+speed+
				guestPCI.option(netCard, i))
	}
	return args
}

// backend is the program's network with id for a card that n leads somewhere.
func (n Network) backend(id string) string {
	switch {
	case n.Tap != "":
		return "tap,id=" + id + ",ifname=" + quote(n.Tap) + ",script=no,downscript=no"
	case n.Socket != "":
		return "dgram,id=" + id + ",local.type=unix,local.path=" + quote(n.Socket) +
			",remote.type=unix,remote.path=" + quote(n.Peer)
	}
	user := "user,id=" + id + ",ipv6=off"
	if n.TFTP != "" {
		user += ",tftp=" + quote(n.TFTP)
	}
	if n.Bootfile != "" {
		user += ",bootfile=" + quote(n.Bootfile)
	}
	return user
}

// checkNetwork refuses cards whose addresses cannot be, or that repeat one, and a network that cannot be used, whose tap cannot
// be opened or whose socket cannot be made, or that has the tap or the socket of another card. It refuses slots that cannot be
// used, or that have the socket of another slot or of a card, and a console, ports or orders that have.
func checkNetwork(c Config) error {
	seen := map[[6]byte]bool{}
	for _, card := range c.Cards {
		if !ValidMAC(card.MAC) || seen[card.MAC] {
			return ErrSettings
		}
		seen[card.MAC] = true
	}
	given := c.Cards[:min(len(c.Cards), MaxCards)]
	if len(c.Unlisted) != 0 && len(given)+len(c.Unlisted) > MaxCards {
		return ErrCards
	}
	for _, card := range c.Unlisted {
		if card.Network == nil || card.Network.Socket == "" {
			return ErrSettings
		}
		if !ValidMAC(card.MAC) || seen[card.MAC] {
			return ErrAddress
		}
		seen[card.MAC] = true
	}
	if c.Network != nil {
		if err := c.Network.Check(); err != nil {
			return err
		}
	}
	setups := 0
	held := map[string]bool{}
	for i, card := range slices.Concat(given, c.Unlisted) {
		n := networkOf(i, card, c.Network)
		if n == nil {
			continue
		}
		if err := n.Check(); err != nil {
			return err
		}
		if n.Setup != "" {
			setups++
		}
		if path, ours := n.metadataSocket(c.Directory, i); ours && len(path) > maxSocket {
			return ErrLongDirectory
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
	if setups > 1 || setups != 0 && c.Setup == nil {
		return ErrSettings
	}
	if err := c.Slots.Check(); err != nil {
		return err
	}
	paths := append(c.Slots.Sockets(), c.Slots.Controls()...)
	if err := CheckPorts(c.Ports); err != nil {
		return err
	}
	more := []string{}
	for _, path := range []string{c.Console, c.Orders} {
		if path != "" {
			more = append(more, path)
		}
	}
	for _, p := range c.Ports {
		more = append(more, p.Socket)
	}
	for _, path := range more {
		if !socketPath(path) || !utf8.ValidString(path) {
			return ErrSettings
		}
		paths = append(paths, filepath.Clean(path))
	}
	for _, path := range paths {
		if held[path] {
			return ErrShared
		}
		held[path] = true
	}
	return nil
}

func httpOf(n *Network) string {
	if n == nil {
		return ""
	}
	return n.HTTP
}
