// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"regexp"
	"strconv"
)

// The guest's network cards: one function each of the slot netSlot, from the first on.
const (
	netSlot = 0x10
	// MaxCards is the most network cards a VM holds, the eight functions of one slot.
	MaxCards = 8
)

// Card is a network card of the guest: the resource that the machine shows it as, and its MAC address.
type Card struct {
	ID  string
	MAC [6]byte
}

// ValidMAC says whether mac is an address that a card may have: a unicast one, and not all zeros.
func ValidMAC(mac [6]byte) bool { return mac[0]&1 == 0 && mac != [6]byte{} }

// Network is where the guest's first card leads. The other cards lead nowhere, whichever it is.
type Network struct {
	// Tap names a tap that the first card is on, which exists already, made for the user, and takes no script. "%n" in it is
	// the node's number once a node has it. It excludes the rest.
	Tap string
	// TFTP is a directory that the first card's network serves by TFTP, Bootfile the name in it that a PXE boot is told to
	// fetch.
	TFTP, Bootfile string
	// HTTP is the address of an HTTP boot, which the boot entry that the VM makes for it has.
	HTTP string
}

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

// Check says whether n can be used, with ErrSettings if not. A tap's name is checked as it will be with a node's number of up
// to two digits, which is as many as a deployment has.
func (n Network) Check() error {
	ok := true
	switch {
	case n.Tap != "":
		ok = hasTaps && n.TFTP == "" && n.Bootfile == "" && n.HTTP == "" && tapName.MatchString(n.For(64).Tap)
	case n.Bootfile != "":
		ok = n.TFTP != "" && fileName.MatchString(n.Bootfile)
	}
	if n.TFTP != "" {
		fi, err := os.Stat(n.TFTP)
		ok = ok && err == nil && fi.IsDir()
	}
	if n.HTTP != "" {
		ok = ok && validURL(n.HTTP)
	}
	if !ok {
		return ErrSettings
	}
	return nil
}

// For is n as the node numbered index has it: "%n" in the tap's name is the number.
func (n Network) For(index int) Network {
	name := make([]byte, 0, len(n.Tap))
	for i := 0; i < len(n.Tap); i++ {
		if n.Tap[i] == '%' && i+1 < len(n.Tap) && n.Tap[i+1] == 'n' {
			name, i = strconv.AppendInt(name, int64(index), 10), i+1
			continue
		}
		name = append(name, n.Tap[i])
	}
	n.Tap = string(name)
	return n
}

// validURL says whether s is an http or https address that names a host and holds no login, in printable ASCII.
func validURL(s string) bool {
	u, err := url.Parse(s)
	if err != nil || len(s) > maxURL || u.Host == "" || u.User != nil || u.Scheme != "http" && u.Scheme != "https" {
		return false
	}
	for i := range len(s) {
		if s[i] <= ' ' || s[i] > '~' {
			return false
		}
	}
	return true
}

// networkArgs are the guest's cards: each a device of its own on a network of its own, at its function of the slot, all
// leading nowhere but the first where n says it leads somewhere.
func networkArgs(cards []Card, n *Network) []string {
	var args []string
	for i, c := range cards {
		dev := "net" + strconv.Itoa(i)
		back := "user,id=" + dev + ",ipv6=off,restrict=on"
		if i == 0 && n != nil {
			back = n.first(dev)
		}
		args = append(args, "-netdev", back, "-device",
			fmt.Sprintf("virtio-net-pci,netdev=%s,id=nic%d,mac=%s,addr=0x%x.%d,multifunction=on",
				dev, i, net.HardwareAddr(c.MAC[:]), netSlot, i))
	}
	return args
}

// first is the network of the first card, with id.
func (n Network) first(id string) string {
	if n.Tap != "" {
		return "tap,id=" + id + ",ifname=" + quote(n.Tap) + ",script=no,downscript=no"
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
