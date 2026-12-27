// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/sineferro/tyto/internal/unixsocket"
)

// MetadataAddress is where a cloud gives a machine its data, its credentials among them. A guest on the program's own network
// would reach the one of the machine that runs the program.
const MetadataAddress = "169.254.169.254"

// MetadataOpen is the Metadata of a Network that lets the guest through to MetadataAddress as to any other.
const MetadataOpen = "open"

const unixPrefix = "unix:"

// metadataAt is the network and the address of the service that s, a Network's Metadata, names; none where it names none.
func metadataAt(s string) (network, addr string) {
	if path, ok := strings.CutPrefix(s, unixPrefix); ok {
		return "unix", path
	}
	if s == "" || s == MetadataOpen {
		return "", ""
	}
	return "tcp", s
}

// validMetadata says whether s can be a Network's Metadata: nothing, open, or a service that can be dialed.
func validMetadata(s string) bool {
	switch network, addr := metadataAt(s); network {
	case "unix":
		return socketPath(addr)
	case "tcp":
		host, port, err := net.SplitHostPort(addr)
		n, bad := strconv.ParseUint(port, 10, 16)
		return err == nil && bad == nil && n != 0 && host != ""
	}
	return true
}

// own says whether n is the program's own network, which reaches what the machine that runs the program reaches.
func (n *Network) own() bool { return n != nil && !n.Nowhere && n.Tap == "" && n.Socket == "" }

// metadataSocket is the socket at which the program finds the service that card i, on n, has at MetadataAddress: the user's own,
// or one of ours in the VM's directory dir. It is "" where the card has no service.
func (n *Network) metadataSocket(dir string, i int) (path string, ours bool) {
	network, addr := metadataAt(n.Metadata)
	switch {
	case !n.own() || n.Setup == "" && network == "":
		return "", false
	case network == "unix":
		return addr, false
	}
	return filepath.Join(dir, "metadata"+strconv.Itoa(i)+".sock"), true
}

// closes says whether the program has to keep the guest on n from the MetadataAddress of the machine that runs it.
func (n *Network) closes() bool { return n.own() && n.Metadata != MetadataOpen }

// guestForward is the rule of the program's own network that leaves the guest nothing at MetadataAddress but port, and has the
// program connect to the socket at path for each of the guest's connections to that.
func guestForward(port int, path string) string {
	return "tcp:" + MetadataAddress + ":" + strconv.Itoa(port) + "-connect:" + path
}

// unclosedWords are what Config.Warn is told of a program that cannot close the address.
const unclosedWords = "the QEMU of the host cannot close " + MetadataAddress + " to the guest: where this machine runs in a " +
	"cloud, the guest can get its credentials there"

// closed is the rule that leaves nothing there. No program can listen below a file, so a connection to its port ends at once.
var closed = guestForward(9, "/dev/null/closed")

// metadataRule is the option for the network n of card i of the VM in dir.
func (n *Network) metadataRule(dir string, i int) string {
	if !n.closes() {
		return ""
	}
	if path, _ := n.metadataSocket(dir, i); path != "" {
		return ",guestfwd=" + quote(guestForward(80, path))
	}
	return ",guestfwd=" + closed
}

// eachNetwork calls f with each card that leads somewhere, by its place, and where.
func (v *VM) eachNetwork(f func(i int, n *Network)) {
	for i, c := range v.cards {
		if n := networkOf(i, c, v.cfg.Network); n != nil {
			f(i, n)
		}
	}
}

// askMetadata asks the program that p runs whether it can close MetadataAddress, where a card needs it to, and is ErrNoMetadata
// where it cannot and a card has a service there.
func (v *VM) askMetadata(p *proc) error {
	closes, serves := false, false
	v.eachNetwork(func(i int, n *Network) {
		path, _ := n.metadataSocket(v.cfg.Directory, i)
		closes, serves = closes || n.closes(), serves || path != ""
	})
	if !closes {
		return nil
	}
	err := p.client.Run("netdev_add", map[string]any{"type": "user", "id": "closing",
		"guestfwd": []map[string]string{{"str": closed}}})
	switch {
	case err == nil:
		v.closing = true
	case p.client.Broken():
		return ErrStart
	case serves:
		return ErrNoMetadata
	}
	v.unclosed = err != nil
	return nil
}

// serveMetadata has the services that are not at a socket of their own answer at ours until the VM closes.
func (v *VM) serveMetadata() error {
	var err error
	v.eachNetwork(func(i int, n *Network) {
		path, ours := n.metadataSocket(v.cfg.Directory, i)
		if !ours || err != nil {
			return
		}
		_ = os.Remove(path) // that of a run which was killed: the directory is this VM's alone
		var l net.Listener
		if l, err = unixsocket.ListenOwned(path); err != nil {
			err = &SocketError{path}
			return
		}
		b := defaultGuestBounds
		l = guestListener{l, make(chan struct{}, b.conns), b.stall}
		if n.Setup != "" {
			v.goroutine(func() { answer(v.base, l, v.cfg.Setup, b) })
		} else {
			v.goroutine(func() { pass(v.base, l, n.Metadata, b) })
		}
	})
	return err
}
