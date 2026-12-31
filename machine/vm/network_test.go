// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"errors"
	"math"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/libhootl/net/unixsocket"
	"github.com/sineferro/tyto/internal/qemu/qemutest"
	"github.com/sineferro/tyto/machine/backend"
)

// cardMAC is the address of the card numbered n, the first being netMAC.
func cardMAC(n byte) [6]byte { return [6]byte{0x52, 0x54, 0, 0x12, 0x34, 0x56 + n} }

func cards(n int) []Card {
	var out []Card
	for i := range n {
		out = append(out, Card{ID: "nic" + string(rune('a'+i)), MAC: cardMAC(byte(i))}) //nolint:gosec // small
	}
	return out
}

func TestNetworkArguments(t *testing.T) {
	nowhere := func(i string) string { return "user,id=net" + i + ",ipv6=off,restrict=on" }
	t.Run("a card is a device and a network of its own that leads nowhere, at a function of the slot", func(t *testing.T) {
		want := []string{"-netdev", nowhere("0"), "-device",
			"virtio-net-pci,netdev=net0,id=nic0,mac=52:54:00:12:34:56,addr=0x10.0,multifunction=on",
			"-netdev", nowhere("1"), "-device",
			"virtio-net-pci,netdev=net1,id=nic1,mac=52:54:00:12:34:57,addr=0x10.1,multifunction=on"}
		if got := networkArgs(cards(2), nil, "", false); !slices.Equal(got, want) {
			t.Errorf("got  %q\nwant %q", got, want)
		}
	})
	t.Run("a guest without a card has no network", func(t *testing.T) {
		if got := networkArgs(nil, &Network{}, "", false); len(got) != 0 {
			t.Errorf("got %q", got)
		}
	})
	t.Run("the eight cards are the eight functions of one slot, each with names that are its own", func(t *testing.T) {
		var addrs, nets []string
		for _, a := range networkArgs(cards(MaxCards), nil, "", false) {
			if _, at, ok := strings.Cut(a, ",addr="); ok {
				addrs = append(addrs, strings.TrimSuffix(at, ",multifunction=on"))
			}
			if strings.HasPrefix(a, "user,id=") {
				nets = append(nets, a)
			}
		}
		if len(addrs) != 8 || addrs[0] != "0x10.0" || addrs[7] != "0x10.7" || len(slices.Compact(slices.Clone(nets))) != 8 {
			t.Errorf("addresses %q on networks %q", addrs, nets)
		}
	})
	t.Run("a tap is the first card's alone, which the program is told not to set up or take down", func(t *testing.T) {
		got := networkArgs(cards(2), &Network{Tap: "tap3"}, "", false)
		if got[1] != "tap,id=net0,ifname=tap3,script=no,downscript=no" || got[5] != nowhere("1") {
			t.Errorf("got %q", got)
		}
	})
	t.Run("the user network is unrestricted, and serves the directory and the boot file that it is given", func(t *testing.T) {
		for _, c := range []struct {
			n    Network
			want string
		}{
			{Network{}, "user,id=net0,ipv6=off"},
			{Network{TFTP: "/srv/tftp"}, "user,id=net0,ipv6=off,tftp=/srv/tftp"},
			{Network{TFTP: "/srv/tftp", Bootfile: "boot.efi"}, "user,id=net0,ipv6=off,tftp=/srv/tftp,bootfile=boot.efi"},
			{Network{HTTP: "http://192.0.2.1/boot.efi"}, "user,id=net0,ipv6=off"},
		} {
			got := networkArgs(cards(2), &c.n, "", false)
			if got[1] != c.want || got[5] != nowhere("1") {
				t.Errorf("%+v: got %q, want %q", c.n, got, c.want)
			}
		}
	})
	t.Run("a comma in a value is doubled, and adds no option", func(t *testing.T) {
		for _, c := range []struct {
			n    Network
			want string
		}{
			{Network{Tap: "a,b"}, "tap,id=net0,ifname=a,,b,script=no,downscript=no"},
			{Network{TFTP: "/a,b", Bootfile: "c,d"}, "user,id=net0,ipv6=off,tftp=/a,,b,bootfile=c,,d"},
		} {
			if got := networkArgs(cards(1), &c.n, "", false); len(got) != 4 || got[1] != c.want {
				t.Errorf("%+v: got %q, want %q", c.n, got, c.want)
			}
		}
	})
}

// Where each card leads is the card's own to say, and what one says is no other's.
func TestCardNetworks(t *testing.T) {
	t.Run("T-HOST-083", func(t *testing.T) {
		cs := cards(5)
		cs[0].Network = &Network{Socket: "/r/a,1", Peer: "/r/b", Model: ModelVirtio, Speed: 25000}
		cs[1].Network = &Network{Tap: "tap3"}
		cs[2].Network = &Network{Speed: 1000, Nowhere: true}
		cs[4].Network = &Network{TFTP: "/srv"}
		want := []string{
			"-netdev", "dgram,id=net0,local.type=unix,local.path=/r/a,,1,remote.type=unix,remote.path=/r/b", "-device",
			"virtio-net-pci,netdev=net0,id=nic0,mac=52:54:00:12:34:56,speed=25000,duplex=full,addr=0x10.0,multifunction=on",
			"-netdev", "tap,id=net1,ifname=tap3,script=no,downscript=no", "-device",
			"virtio-net-pci,netdev=net1,id=nic1,mac=52:54:00:12:34:57,addr=0x10.1,multifunction=on",
			"-netdev", "user,id=net2,ipv6=off,restrict=on", "-device",
			"virtio-net-pci,netdev=net2,id=nic2,mac=52:54:00:12:34:58,speed=1000,duplex=full,addr=0x10.2,multifunction=on",
			"-netdev", "user,id=net3,ipv6=off,restrict=on", "-device",
			"virtio-net-pci,netdev=net3,id=nic3,mac=52:54:00:12:34:59,addr=0x10.3,multifunction=on",
			"-netdev", "user,id=net4,ipv6=off,tftp=/srv", "-device",
			"virtio-net-pci,netdev=net4,id=nic4,mac=52:54:00:12:34:5a,addr=0x10.4,multifunction=on"}
		if got := networkArgs(cs, nil, "", false); !slices.Equal(got, want) {
			t.Errorf("got  %q\nwant %q", got, want)
		}
	})
	t.Run("a card of the model e1000e differs from a virtio one in its device alone, wherever it leads", func(t *testing.T) {
		networks := []Network{{Socket: "/r/a", Peer: "/r/b"}, {Tap: "tap3"}, {Nowhere: true}, {TFTP: "/srv"}}
		virtio, e1000e := cards(len(networks)), cards(len(networks))
		for i, n := range networks {
			other := n
			n.Model, other.Model, other.Speed = ModelVirtio, ModelE1000E, 1000*(i%2)
			virtio[i].Network, e1000e[i].Network = &n, &other
		}
		want := networkArgs(virtio, nil, "", false)
		for i, a := range want {
			want[i] = strings.Replace(a, "virtio-net-pci,", "e1000e,", 1)
		}
		if got := networkArgs(e1000e, nil, "", false); !slices.Equal(got, want) {
			t.Errorf("got  %q\nwant %q", got, want)
		}
	})
	opened := func(t *testing.T, cs ...Card) error {
		t.Helper()
		r := newRig(t)
		c := r.config()
		c.Cards = cs
		v, err := Open(r.settings(), c)
		if err == nil {
			v.Close()
		}
		return err
	}
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	must(t, os.WriteFile(file, []byte("kept"), 0o600))
	on := func(i byte, socket string) Card {
		return Card{MAC: cardMAC(i), Network: &Network{Socket: socket, Peer: filepath.Join(dir, "far")}}
	}
	t.Run("two cards do not have one socket", func(t *testing.T) {
		a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
		if err := opened(t, on(0, a), on(1, b)); err != nil {
			t.Errorf("a socket each: %v", err)
		}
		for _, again := range []string{a, dir + "/../" + filepath.Base(dir) + "/a"} {
			if err := opened(t, on(0, a), on(1, again)); !errors.Is(err, ErrShared) {
				t.Errorf("%s and %s for two: %v", a, again, err)
			}
		}
	})
	t.Run("a socket that cannot be made is refused and named, and a file in its place is left", func(t *testing.T) {
		for _, path := range []string{file, filepath.Join(dir, "absent", "a"), filepath.Join(file, "a")} {
			err := opened(t, on(0, path))
			if bad, ok := errors.AsType[*SocketError](err); !ok || bad.Path != path {
				t.Errorf("%s: %v", path, err)
			}
		}
		if b, err := os.ReadFile(file); err != nil || string(b) != "kept" {
			t.Errorf("the file is %q, %v", b, err)
		}
	})
	t.Run("a socket that a program that was killed has left is no hindrance", func(t *testing.T) {
		path := filepath.Join(newRig(t).root, "left")
		l, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: path, Net: "unixgram"})
		must(t, err)
		must(t, l.Close()) // which leaves the file
		if err := opened(t, on(0, path)); err != nil {
			t.Error(err)
		}
	})
	t.Run("a socket that a program has open is refused and named, and its owner is not disturbed", func(t *testing.T) {
		root := newRig(t).root
		at := func(name string) *net.UnixAddr {
			return &net.UnixAddr{Name: filepath.Join(root, name), Net: "unixgram"}
		}
		far, err := net.ListenUnixgram("unixgram", at("far"))
		must(t, err)
		defer far.Close()
		near, err := net.DialUnix("unixgram", at("near"), at("far")) // takes frames of its one peer alone
		must(t, err)
		defer near.Close()
		stream, err := net.Listen("unix", at("stream").Name)
		must(t, err)
		defer stream.Close()
		for _, name := range []string{"far", "near", "stream"} {
			path := at(name).Name
			if bad, ok := errors.AsType[*SocketError](opened(t, on(0, path))); !ok || bad.Path != path {
				t.Errorf("%s was not refused", name)
			}
		}
		_, err = near.Write([]byte("frame"))
		must(t, err)
		got := make([]byte, 8)
		if n, err := far.Read(got); err != nil || string(got[:n]) != "frame" {
			t.Errorf("the owner reads %q first, %v", got[:n], err)
		}
	})
	t.Run("a card that cannot be used refuses the settings, whichever it is", func(t *testing.T) {
		bad := Card{MAC: cardMAC(1), Network: &Network{Bootfile: "b"}}
		if err := opened(t, on(0, filepath.Join(dir, "a")), bad); !errors.Is(err, ErrSettings) {
			t.Errorf("Open = %v", err)
		}
	})
}

func TestNetworkCheck(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	must(t, os.WriteFile(file, nil, 0o600))
	longest := "/" + strings.Repeat("a", unixsocket.MaxPath-1)
	for _, c := range []struct {
		name string
		n    Network
		ok   bool
	}{
		{"none", Network{}, true},
		{"a directory with a boot file", Network{TFTP: dir, Bootfile: "boot/x.efi"}, true},
		{"a directory alone", Network{TFTP: dir}, true},
		{"a file for a directory", Network{TFTP: file}, false},
		{"a directory that is not there", Network{TFTP: filepath.Join(dir, "absent")}, false},
		{"a boot file with no directory", Network{Bootfile: "boot.efi"}, false},
		{"a boot file with a space", Network{TFTP: dir, Bootfile: "a b"}, false},
		{"a boot file with a comma", Network{TFTP: dir, Bootfile: "a,b"}, false},
		{"an http address", Network{HTTP: "http://192.0.2.1:8080/boot.efi"}, true},
		{"an https address", Network{HTTP: "https://host.example/boot.efi"}, true},
		{"an address of another scheme", Network{HTTP: "ftp://192.0.2.1/boot.efi"}, false},
		{"an address with a login", Network{HTTP: "http://user:pw@192.0.2.1/boot.efi"}, false},
		{"an address with no host", Network{HTTP: "http:///boot.efi"}, false},
		{"an address with a port and no host", Network{HTTP: "http://:8080/boot.efi"}, false},
		{"an address with a space", Network{HTTP: "http://192.0.2.1/a b"}, false},
		{"an address of no ASCII", Network{HTTP: "http://192.0.2.1/caf\u00e9"}, false},
		{"an address past the bound", Network{HTTP: "http://192.0.2.1/" + strings.Repeat("a", maxURL)}, false},
		{"a tap with a node's number", Network{Tap: "tyto%n"}, hasTaps},
		{"a tap", Network{Tap: "tap0"}, hasTaps},
		{"a tap that the number would make too long", Network{Tap: strings.Repeat("a", maxTapID-1) + "%n"}, false},
		{"a tap of as many characters as there may be", Network{Tap: strings.Repeat("a", maxTapID)}, hasTaps},
		{"a tap with a slash", Network{Tap: "a/b"}, false},
		{"a tap with a comma", Network{Tap: "a,b"}, false},
		{"a tap with another percent", Network{Tap: "a%d"}, false},
		{"a tap beside a directory", Network{Tap: "tap0", TFTP: dir}, false},
		{"a tap beside a boot file", Network{Tap: "tap0", Bootfile: "x"}, false},
		{"a tap beside an address", Network{Tap: "tap0", HTTP: "http://192.0.2.1/x"}, false},
		{"a pair of sockets", Network{Socket: "/r/a", Peer: "/r/b"}, true},
		{"a socket without its peer", Network{Socket: "/r/a"}, false},
		{"a peer without a socket", Network{Peer: "/r/b"}, false},
		{"a socket that is its own peer", Network{Socket: "/r/a", Peer: "/r/a"}, false},
		{"a socket that is its own peer, written otherwise", Network{Socket: "/r/../r/a", Peer: "/r/a"}, false},
		{"a socket by no whole path", Network{Socket: "a", Peer: "/r/b"}, false},
		{"a socket's path of as many characters as there may be", Network{Socket: longest, Peer: "/r/b"}, true},
		{"a socket's path that is too long", Network{Socket: longest + "a", Peer: "/r/b"}, false},
		{"a socket's path that the number makes too long", Network{Socket: longest[1:] + "%n", Peer: "/r/b"}, false},
		{"a peer's path that is too long", Network{Socket: "/r/a", Peer: longest + "a"}, false},
		{"sockets beside a tap", Network{Socket: "/r/a", Peer: "/r/b", Tap: "tap0"}, false},
		{"sockets beside a directory", Network{Socket: "/r/a", Peer: "/r/b", TFTP: dir}, false},
		{"sockets of a card that leads nowhere", Network{Socket: "/r/a", Peer: "/r/b", Nowhere: true}, false},
		{"a speed", Network{Speed: math.MaxInt32}, true},
		{"a speed past what the program takes", Network{Speed: math.MaxInt32 + 1}, false},
		{"a negative speed", Network{Speed: -1}, false},
		{"the model virtio with a speed", Network{Model: ModelVirtio, Speed: 25000}, true},
		{"the model e1000e", Network{Model: ModelE1000E}, true},
		{"the model e1000e with its own speed", Network{Model: ModelE1000E, Speed: 1000}, true},
		{"the model e1000e with a lower speed", Network{Model: ModelE1000E, Speed: 100}, false},
		{"the model e1000e with a higher speed", Network{Model: ModelE1000E, Speed: 25000}, false},
		{"the model e1000e with a socket without its peer", Network{Model: ModelE1000E, Socket: "/r/a"}, false},
		{"a model that is none", Network{Model: "e1000"}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			if err := c.n.Check(); (err == nil) != c.ok || err != nil && !errors.Is(err, ErrSettings) {
				t.Errorf("%+v: %v, want ok = %v", c.n, err, c.ok)
			}
		})
	}
}

func TestNetworkFor(t *testing.T) {
	for in, want := range map[string]string{"tap%n": "tap7", "%n%n": "77", "a%": "a%", "%x": "%x", "plain": "plain"} {
		if got := (Network{Tap: in, HTTP: "h"}).For(7); got != (Network{Tap: want, HTTP: "h"}) {
			t.Errorf("%q is %+v for node 7, want the tap %q and the rest as it was", in, got, want)
		}
	}
}

func TestCards(t *testing.T) {
	t.Run("a card whose address is no unicast address, or a repeat, refuses the settings", func(t *testing.T) {
		for name, cs := range map[string][]Card{
			"a multicast address": {{MAC: [6]byte{0x53, 0x54, 0, 0, 0, 1}}},
			"a zero address":      {{MAC: cardMAC(0)}, {}},
			"a repeat":            {{ID: "a", MAC: cardMAC(0)}, {ID: "b", MAC: cardMAC(1)}, {ID: "c", MAC: cardMAC(0)}},
		} {
			r := newRig(t)
			c := r.config()
			c.Cards = cs
			if v, err := Open(r.settings(), c); !errors.Is(err, ErrSettings) {
				v.Close()
				t.Errorf("%s: Open = %v", name, err)
			}
		}
	})
	t.Run("a network that cannot be used refuses the settings", func(t *testing.T) {
		r := newRig(t)
		c := r.config()
		c.Network = &Network{Bootfile: "boot.efi"}
		if v, err := Open(r.settings(), c); !errors.Is(err, ErrSettings) {
			v.Close()
			t.Errorf("Open = %v", err)
		}
	})
	t.Run("the cards are the process's, each with its address, and the first is where the network says", func(t *testing.T) {
		r := newRig(t)
		dir := t.TempDir()
		c := r.config()
		c.Cards, c.Network = cards(3), &Network{TFTP: dir, Bootfile: "boot.efi"}
		v := r.openWith(c)
		f := r.start(v, 1)
		for i, want := range []string{"user,id=net0,ipv6=off,tftp=" + quote(dir) + ",bootfile=boot.efi" + closedRule,
			"user,id=net1,ipv6=off,restrict=on", "user,id=net2,ipv6=off,restrict=on"} {
			if !slices.Contains(f.Args, want) {
				t.Errorf("card %d: no %q in %q", i, want, f.Args)
			}
		}
		for _, mac := range []string{"52:54:00:12:34:56", "52:54:00:12:34:57", "52:54:00:12:34:58"} {
			if !slices.ContainsFunc(f.Args, func(a string) bool { return strings.Contains(a, "mac="+mac+",") }) {
				t.Errorf("no card has %s: %q", mac, f.Args)
			}
		}
		if got := v.Unmet(); len(got) != 0 {
			t.Errorf("unmet: %q", got)
		}
	})
	t.Run("a guest has the first cards of as many as the VM holds, and the rest are said not to be", func(t *testing.T) {
		for _, c := range []struct {
			n    int
			want []string
		}{{MaxCards, nil}, {MaxCards + 1, []string{NoRoom}}, {MaxCards + 5, []string{NoRoom}}} {
			r := newRig(t)
			conf := r.config()
			conf.Cards = cards(c.n)
			v := r.openWith(conf)
			if got := v.Unmet(); !slices.Equal(got, c.want) {
				t.Errorf("%d cards: unmet %q, want %q", c.n, got, c.want)
			}
			f := r.start(v, 1)
			if got := countOf(f.Args, "-device", "virtio-net-pci"); got != MaxCards {
				t.Errorf("%d cards: the process has %d", c.n, got)
			}
			if got := v.Unmet(); !slices.Equal(got, c.want) {
				t.Errorf("%d cards, after a start: unmet %q, want %q", c.n, got, c.want)
			}
			v.Do(order(backend.Kill, 1))
			if got := v.Unmet(); !slices.Equal(got, c.want) {
				t.Errorf("%d cards, after a kill: unmet %q, want %q", c.n, got, c.want)
			}
		}
	})
	t.Run("the word comes after those of a boot that was not given what it was asked", func(t *testing.T) {
		r := newRig(t)
		c := r.bootConfig()
		c.Cards = cards(MaxCards + 1)
		b := &bootRig{r, r.openWith(c)}
		b.begin(1, backend.Boot{Target: "Cd"})
		if got := b.v.Unmet(); !slices.Equal(got, []string{NoTarget, NoRoom}) {
			t.Errorf("unmet %q", got)
		}
	})
}

// countOf is how many arguments that start with prefix follow flag.
func countOf(args []string, flag, prefix string) int {
	n := 0
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag && strings.HasPrefix(args[i+1], prefix) {
			n++
		}
	}
	return n
}

// A card that the machine shows nothing of is after its cards, which stay where they are, and stands for no boot option.
func TestUnlistedCards(t *testing.T) {
	r := newRig(t)
	own := func(i byte, socket string) Card {
		return Card{MAC: cardMAC(i), Network: &Network{Socket: filepath.Join(r.root, socket), Peer: "/r/far-" + socket}}
	}
	c := r.config()
	c.Cards, c.Unlisted = cards(2), []Card{own(8, "x"), own(9, "y")}
	c.Options = []BootOption{{netOption, DeviceNetwork}, {diskOption, DeviceNetwork}, {secondOption, DeviceNetwork}}
	v := r.openWith(c)
	v.Do(backend.Order{Op: backend.Start, Start: 1, Boot: backend.Boot{Target: "UefiBootNext", Next: secondOption}})
	f := r.next()
	want := networkArgs(c.Cards, nil, "", true)
	for i, socket := range []string{"x", "y"} {
		n := string(rune('2' + i))
		want = append(want, "-netdev", "dgram,id=net"+n+",local.type=unix,local.path="+r.root+"/"+socket+
			",remote.type=unix,remote.path=/r/far-"+socket, "-device", "virtio-net-pci,netdev=net"+n+",id=nic"+n+
			",mac="+net.HardwareAddr(c.Unlisted[i].MAC[:]).String()+",addr=0x10."+n+",multifunction=on")
	}
	at := slices.Index(f.Args, "-netdev")
	if got := f.Args[at:][:len(want)]; !slices.Equal(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
	if got := v.Unmet(); !slices.Equal(got, []string{NoTarget}) {
		t.Errorf("the third network option stands for a card that is not shown: %q", got)
	}
	v.Close()

	for name, bad := range map[string]struct {
		cards    int
		unlisted []Card
		want     error
	}{
		"at the address of a card":           {2, []Card{own(1, "x")}, ErrAddress},
		"at the address of an unlisted card": {1, []Card{own(5, "x"), own(5, "y")}, ErrAddress},
		"at no address":                      {1, []Card{{Network: own(1, "x").Network}}, ErrAddress},
		"at one socket":                      {1, []Card{own(5, "x"), own(6, "x")}, ErrShared},
		"that lead nowhere":                  {1, []Card{{MAC: cardMAC(5)}}, ErrSettings},
		"that lead outside":                  {1, []Card{{MAC: cardMAC(5), Network: &Network{}}}, ErrSettings},
		"with no room":                       {MaxCards, []Card{own(8, "x")}, ErrCards},
		"with room for one":                  {MaxCards - 1, []Card{own(8, "x")}, nil},
	} {
		c := r.config()
		c.Cards, c.Unlisted = cards(bad.cards), bad.unlisted
		v, err := Open(r.settings(), c)
		if !errors.Is(err, bad.want) {
			t.Errorf("cards %s: %v, want %v", name, err, bad.want)
		}
		if err == nil {
			v.Close()
		}
	}
}

// a card's entries: the k-th network option and the k-th HTTP option stand for the k-th card.
func TestCardBoot(t *testing.T) {
	const netB, httpA, httpB, lone = "Boot0020", "Boot0021", "Boot0022", "Boot0023"
	rigOf := func(t *testing.T, img []byte, n *Network) *bootRig {
		t.Helper()
		r := newRig(t)
		if img != nil {
			must(t, os.MkdirAll(r.dir, 0o700))
			must(t, os.WriteFile(filepath.Join(r.dir, varsFile), img, 0o600))
		}
		c := r.bootConfig()
		c.Cards, c.Network = cards(2), n
		c.Options = append(c.Options, BootOption{netB, DeviceNetwork}, BootOption{httpA, DeviceHTTP},
			BootOption{httpB, DeviceHTTP}, BootOption{lone, DeviceNetwork})
		return &bootRig{r, r.openWith(c)}
	}
	t.Run("a boot asked for by an option is of the card that the option's place among its kind says", func(t *testing.T) {
		for _, c := range []struct {
			next     string
			function byte
			path     func(byte, [6]byte) []byte
		}{
			{netOption, 0, func(f byte, m [6]byte) []byte { return qemutest.PXEPathAt(0x10, f, m) }},
			{netB, 1, func(f byte, m [6]byte) []byte { return qemutest.PXEPathAt(0x10, f, m) }},
			{httpA, 0, func(f byte, m [6]byte) []byte { return qemutest.HTTPPathTo(0x10, f, m, "") }},
			{httpB, 1, func(f byte, m [6]byte) []byte { return qemutest.HTTPPathTo(0x10, f, m, "") }},
		} {
			r := rigOf(t, nil, nil)
			r.begin(1, backend.Boot{Target: "UefiBootNext", Next: c.next})
			r.wantMade(c.next, 0, c.path(c.function, cardMAC(c.function)))
			if got := r.v.Unmet(); len(got) != 0 {
				t.Errorf("%s: unmet %q", c.next, got)
			}
		}
	})
	t.Run("an option past the cards has none", func(t *testing.T) {
		r := rigOf(t, nil, nil)
		r.begin(1, backend.Boot{Target: "UefiBootNext", Next: lone})
		if got := r.v.Unmet(); !slices.Equal(got, []string{NoTarget}) {
			t.Errorf("unmet %q", got)
		}
	})
	t.Run("a request for the network or an HTTP boot is of the first card", func(t *testing.T) {
		for target, path := range map[string][]byte{"Pxe": qemutest.PXEPathAt(0x10, 0, cardMAC(0)),
			"UefiHttp": qemutest.HTTPPathTo(0x10, 0, cardMAC(0), "")} {
			r := rigOf(t, nil, nil)
			r.begin(1, backend.Boot{Target: target})
			r.wantMade(target, 0, path)
		}
	})
	t.Run("a guest with no card has no network to boot", func(t *testing.T) {
		for _, target := range []string{"Pxe", "UefiHttp"} {
			r := newRig(t)
			c := r.bootConfig()
			c.Cards = nil
			b := &bootRig{r, r.openWith(c)}
			b.begin(1, backend.Boot{Target: target})
			if got := b.v.Unmet(); !slices.Equal(got, []string{NoTarget}) {
				t.Errorf("%s: unmet %q", target, got)
			}
		}
	})
	t.Run("every card's entries are recognised, not those of another address or of a function none has", func(t *testing.T) {
		img := qemutest.NVRAM(
			qemutest.Global("Boot0001", qemutest.LoadOption("first", qemutest.PXEPathAt(0x10, 0, cardMAC(0)), 'a')),
			qemutest.Global("Boot0002", qemutest.LoadOption("second", qemutest.PXEPathAt(0x10, 1, cardMAC(1)), 'a')),
			qemutest.Global("Boot0003", qemutest.LoadOption("crossed", qemutest.PXEPathAt(0x10, 1, cardMAC(0)), 'a')),
			qemutest.Global("Boot0004", qemutest.LoadOption("past", qemutest.PXEPathAt(0x10, 2, cardMAC(2)), 'a')),
			qemutest.Global("Boot0005", qemutest.LoadOption("second's HTTP", qemutest.HTTPPathTo(0x10, 1, cardMAC(1), ""), 'a')),
			qemutest.Global("BootOrder", qemutest.NVOrder(4, 3, 2, 1, 5)))
		for _, c := range []struct {
			boot backend.Boot
			want uint16
		}{
			{backend.Boot{Target: "Pxe"}, 1}, {backend.Boot{Target: "UefiBootNext", Next: netB}, 2},
			{backend.Boot{Target: "UefiBootNext", Next: httpB}, 5},
		} {
			r := rigOf(t, img, nil)
			r.begin(1, c.boot)
			if got := qemutest.Numbers(r.standing("BootNext")); !slices.Equal(got, []uint16{c.want}) {
				t.Errorf("%+v: BootNext is %04x, want %04x", c.boot, got, c.want)
			}
		}
	})
	t.Run("an HTTP boot is told where to go, by the entry that is made for it", func(t *testing.T) {
		const uri = "http://192.0.2.1:8080/boot.efi"
		for _, c := range []struct {
			next     string
			function byte
		}{{netOption, 0}, {httpA, 0}, {httpB, 1}} {
			r := rigOf(t, nil, &Network{HTTP: uri})
			r.begin(1, backend.Boot{Target: "UefiBootNext", Next: c.next})
			want := qemutest.PXEPathAt(0x10, c.function, cardMAC(c.function))
			if c.next != netOption {
				want = qemutest.HTTPPathTo(0x10, c.function, cardMAC(c.function), uri)
			}
			r.wantMade(c.next, 0, want)
		}
	})
	t.Run("an HTTP boot goes to the address of its own card, and the card's alone", func(t *testing.T) {
		const uri = "http://192.0.2.1:8080/second.efi"
		for next, want := range map[string][]byte{httpA: qemutest.HTTPPathTo(0x10, 0, cardMAC(0), ""),
			httpB: qemutest.HTTPPathTo(0x10, 1, cardMAC(1), uri)} {
			r := newRig(t)
			c := r.bootConfig()
			c.Cards = cards(2)
			c.Cards[1].Network = &Network{HTTP: uri}
			c.Options = append(c.Options, BootOption{httpA, DeviceHTTP}, BootOption{httpB, DeviceHTTP})
			b := &bootRig{r, r.openWith(c)}
			b.begin(1, backend.Boot{Target: "UefiBootNext", Next: next})
			b.wantMade(next, 0, want)
		}
	})
	t.Run("an HTTP boot takes only an entry with the address the network gives, or with none where it gives none",
		func(t *testing.T) {
			const uri = "http://192.0.2.1/boot.efi"
			img := qemutest.NVRAM(
				qemutest.Global("Boot0001", qemutest.LoadOption("bare", qemutest.HTTPPathTo(0x10, 0, cardMAC(0), ""), 'a')),
				qemutest.Global("Boot0002", qemutest.LoadOption("other",
					qemutest.HTTPPathTo(0x10, 0, cardMAC(0), "http://198.51.100.1"), 'a')),
				qemutest.Global("Boot0003", qemutest.LoadOption("ours", qemutest.HTTPPathTo(0x10, 0, cardMAC(0), uri), 'a')),
				qemutest.Global("BootOrder", qemutest.NVOrder(2, 1, 3)))
			r := rigOf(t, img, &Network{HTTP: uri})
			r.begin(1, backend.Boot{Target: "UefiHttp"})
			if got := qemutest.Numbers(r.standing("BootNext")); !slices.Equal(got, []uint16{3}) {
				t.Errorf("BootNext is %04x, want the entry that has the address", got)
			}
			r = rigOf(t, img, nil)
			r.begin(1, backend.Boot{Target: "UefiHttp"})
			if got := qemutest.Numbers(r.standing("BootNext")); !slices.Equal(got, []uint16{1}) {
				t.Errorf("without an address BootNext is %04x, want the entry that has none", got)
			}
		})
}
