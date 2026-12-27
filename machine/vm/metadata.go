// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"context"
	"net"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/sineferro/tyto/internal/httpstream"
	"github.com/sineferro/tyto/internal/qemu"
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

// serves says whether a service is at MetadataAddress for the guest on n.
func (n *Network) serves() bool {
	network, _ := metadataAt(n.Metadata)
	return n.own() && (n.Setup != "" || network != "")
}

// closes says whether the program has to keep the guest on n from the MetadataAddress of the machine that runs it.
func (n *Network) closes() bool { return n.own() && n.Metadata != MetadataOpen }

// metadataSocket is the socket in the VM's directory at which the program takes the answers to card i from us.
func metadataSocket(i int) string { return "metadata" + strconv.Itoa(i) + ".sock" }

func metadataID(i int) string { return "metadata" + strconv.Itoa(i) }

// guestForward is the rule of the program's own network that leaves the guest nothing at MetadataAddress but what is at to. A
// port that nobody uses closes the address, as a rule for one port takes all others with it.
func guestForward(port int, to string) string {
	return "tcp:" + MetadataAddress + ":" + strconv.Itoa(port) + "-" + to
}

// unclosedWords are what Config.Warn is told of a program that cannot close the address.
const unclosedWords = "the QEMU of the host cannot close " + MetadataAddress + " to the guest: where this machine runs in a " +
	"cloud, the guest can get its credentials there"

// closed is the rule that leaves nothing there: a connection to its port is closed at once. The sandbox lets no command run, so
// that closes it too.
var closed = guestForward(9, "cmd:false")

// metadataRule is the option for the network n of card i.
func (n *Network) metadataRule(i int) string {
	switch {
	case !n.closes():
		return ""
	case n.serves():
		return ",guestfwd=" + guestForward(80, "chardev:"+metadataID(i))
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

// metadataArgs are the streams of the cards that have a service at MetadataAddress. The program has one for all connections of a
// guest, as its sandbox starts no command for each.
func (v *VM) metadataArgs() []string {
	var args []string
	v.eachNetwork(func(i int, n *Network) {
		if n.serves() {
			args = append(args, "-chardev", "socket,id="+metadataID(i)+",path="+
				qemu.Quote(filepath.Join(v.cfg.Directory, metadataSocket(i)))+",server=on,wait=off")
		}
	})
	return args
}

// askMetadata asks the program that p runs whether it can close MetadataAddress, where a card needs it to, and is ErrNoMetadata
// where it cannot and a card has a service there.
func (v *VM) askMetadata(p *proc) error {
	closes, serves := false, false
	v.eachNetwork(func(_ int, n *Network) { closes, serves = closes || n.closes(), serves || n.serves() })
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

// serveMetadata answers what the guest asks at MetadataAddress until the process ends.
func (v *VM) serveMetadata(p *proc) {
	ctx, cancel := context.WithCancel(context.Background())
	v.goroutine(func() { <-p.client.Done(); cancel() })
	v.eachNetwork(func(i int, n *Network) {
		if !n.serves() {
			return
		}
		h := v.cfg.Setup
		if n.Setup == "" {
			h = httpstream.Forward(metadataAt(n.Metadata))
		}
		v.goroutine(func() { v.answerMetadata(ctx, filepath.Join(v.cfg.Directory, metadataSocket(i)), h) })
	})
}

// answerMetadata has h answer on the program's socket at path, on a new stream after each that is of no more use.
func (v *VM) answerMetadata(ctx context.Context, path string, h http.Handler) {
	for ctx.Err() == nil {
		conn, err := new(net.Dialer).DialContext(ctx, "unix", path)
		if err != nil {
			return
		}
		httpstream.Serve(ctx, conn, h)
	}
}
