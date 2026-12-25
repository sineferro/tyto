// SPDX-License-Identifier: BSD-3-Clause

package emulated

import (
	"context"
	"errors"
	"net"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/roost/platform"
)

// board is a recipe with every kind of thing the command line gives, as loaded.
func board() *platform.Recipe {
	return &platform.Recipe{
		Machine: platform.RecipeMachine{Type: "ast2600-evb", Options: map[string]platform.Value{"fmc-model": "mx66l51235f"},
			Memory: 512 << 20},
		Globals: map[string]platform.Value{"some-device.some-property": "on"},
		Devices: []platform.RecipeDevice{{Driver: "tmp105", Bus: "aspeed.i2c.bus.3", Address: 0x4c}},
		Storage: []platform.RecipeStorage{
			{As: "flash", Index: indexed(0), Size: 64 << 20}, {As: "flash", Index: indexed(2), Size: 1 << 20},
			{As: "emmc", Index: indexed(2), Size: 16 << 20}},
		Network: []platform.RecipePort{{Port: "eth0", Serves: true}, {Port: "eth1"}},
		Links: []platform.RecipeLink{{To: "hmc", As: "usb-net", Bus: "usb-bus.0",
			Options: map[string]platform.Value{"usb_version": "2"}, Net: "172.31.13.0/24", Peer: "172.31.13.251"}},
	}
}

var macs = map[string][6]byte{"eth0": {2, 0, 0, 0xaa, 0xbb, 0xcc}, "eth1": {2, 0, 0, 0xaa, 0xbb, 0xdd}}

// pair says that flag is given, once, with value.
func pair(t *testing.T, args []string, flag, value string) {
	t.Helper()
	n := 0
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag && args[i+1] == value {
			n++
		}
	}
	if n != 1 {
		t.Errorf("%s %s is given %d times in %q", flag, value, n, args)
	}
}

func TestCommandLine(t *testing.T) {
	const dir = "/run/node/bmc"
	args, err := commandLine(board(), nil, dir, macs, dir+"/https.sock", "", true, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("the emulator is sandboxed and given no defaults it needs not", func(t *testing.T) {
		pair(t, args, "-sandbox", "on,obsolete=deny,elevateprivileges=deny,spawn=deny,resourcecontrol=deny")
		pair(t, args, "-display", "none")
		bare, err := commandLine(board(), nil, dir, macs, dir+"/https.sock", "", false, nil, nil)
		if err != nil || slices.Contains(bare, "-sandbox") || len(bare) != len(args)-2 {
			t.Errorf("unsandboxed: %q, %v", bare, err)
		}
		pair(t, args, "-audio", "none")
		for _, flag := range []string{"-no-user-config", "-S"} {
			if !slices.Contains(args, flag) {
				t.Errorf("%s is not given", flag)
			}
		}
		if slices.Contains(args, "-nodefaults") {
			t.Error("-nodefaults is given, which the board refuses its drives with")
		}
	})
	t.Run("the machine, its memory, its globals and its devices", func(t *testing.T) {
		pair(t, args, "-machine", "ast2600-evb,fmc-model=mx66l51235f")
		pair(t, args, "-m", "512")
		pair(t, args, "-global", "some-device.some-property=on")
		pair(t, args, "-device", "tmp105,bus=aspeed.i2c.bus.3,address=0x4c")
		bare := board()
		bare.Machine = platform.RecipeMachine{Type: "ast2600-evb"}
		bare.Globals, bare.Devices = nil, nil
		got, err := commandLine(bare, nil, dir, macs, dir+"/https.sock", "", true, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		pair(t, got, "-machine", "ast2600-evb")
		for _, flag := range []string{"-m", "-global"} {
			if slices.Contains(got, flag) {
				t.Errorf("%s is given for a recipe that has none", flag)
			}
		}
	})
	t.Run("each storage is a drive on its interface with its index", func(t *testing.T) {
		pair(t, args, "-drive", "file="+dir+"/flash0.img,if=mtd,format=raw,index=0")
		pair(t, args, "-drive", "file="+dir+"/flash1.img,if=mtd,format=raw,index=2")
		pair(t, args, "-drive", "file="+dir+"/emmc0.img,if=sd,format=raw,index=2")
	})
	t.Run("T-EMUC-014", func(t *testing.T) {
		both, err := commandLine(board(), nil, dir, macs, dir+"/https.sock", "127.0.0.1:8623", true, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Run("the forwards are on the serving port only, from the loopback, and no guest forward is given", func(t *testing.T) {
			pair(t, args, "-netdev", "user,id=n0,restrict=on,hostfwd=unix:/run/node/bmc/https.sock-:443")
			pair(t, both, "-netdev",
				"user,id=n0,restrict=on,hostfwd=unix:/run/node/bmc/https.sock-:443,hostfwd=udp:127.0.0.1:8623-:623")
			pair(t, args, "-netdev", "user,id=n1,restrict=on")
			more, err := commandLine(board(), nil, dir, macs, dir+"/https.sock", "", true, nil, []int{8080, 80})
			if err != nil {
				t.Fatal(err)
			}
			pair(t, more, "-netdev", "user,id=n0,restrict=on,hostfwd=unix:/run/node/bmc/https.sock-:443,"+
				"hostfwd=unix:/run/node/bmc/80.sock-:80,hostfwd=unix:/run/node/bmc/8080.sock-:8080")
			pair(t, more, "-netdev", "user,id=n1,restrict=on")
			pair(t, args, "-net", "nic,netdev=n0,macaddr=02:00:00:aa:bb:cc")
			pair(t, args, "-net", "nic,netdev=n1,macaddr=02:00:00:aa:bb:dd")
			pair(t, args, "-netdev", "user,id=l0,restrict=on,net=172.31.13.0/24,host=172.31.13.251")
			pair(t, args, "-device", "usb-net,netdev=l0,bus=usb-bus.0,usb_version=2")
		})
		t.Run("every network is restricted, whatever is forwarded", func(t *testing.T) {
			for _, line := range [][]string{args, both} {
				networks := 0
				for i, a := range line {
					if i > 0 && line[i-1] == "-netdev" {
						networks++
						if !strings.Contains(a, ",restrict=on") || strings.Contains(a, "guestfwd") {
							t.Errorf("a network leads out or is forwarded into the guest: %q", a)
						}
						if strings.Contains(a, "hostfwd=tcp") || strings.Contains(a, "hostfwd=udp") &&
							!strings.Contains(a, "hostfwd=udp:127.0.0.1:") {
							t.Errorf("a forward is from a port that another program could take, or not from the loopback: %q", a)
						}
					}
				}
				if networks != 3 {
					t.Errorf("%d networks are given", networks)
				}
			}
		})
	})
	t.Run("the cards are in the order of the ports", func(t *testing.T) {
		if i, j := slices.Index(args, "-net"), slices.Index(args, "nic,netdev=n1,macaddr=02:00:00:aa:bb:dd"); i < 0 || j < i {
			t.Error("the cards are not in the order of the ports")
		}
	})
	t.Run("the monitor and the console are on the descriptors given", func(t *testing.T) {
		pair(t, args, "-chardev", "socket,id=qmp,fd=3")
		pair(t, args, "-object", "monitor-qmp,id=mon0,chardev=qmp")
		pair(t, args, "-chardev", "socket,id=con,fd=4")
		pair(t, args, "-serial", "chardev:con")
	})
	t.Run("the host's interface to the firmware and its console port are sockets the emulator listens at", func(t *testing.T) {
		r := board()
		r.SSIF = &platform.RecipeSSIF{Bus: "aspeed.i2c.bus.11", Address: 0x10}
		r.Console = "ttyS2" // the board's own console is UART5, so that UART3 is the one before it
		got, err := commandLine(r, nil, dir, macs, dir+"/https.sock", "", true, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		pair(t, got, "-chardev", "socket,id=ssif,path="+dir+"/ssif.sock,server=on,wait=off")
		pair(t, got, "-device", "i2c-extern-controller,chardev=ssif,bus=aspeed.i2c.bus.11")
		pair(t, got, "-chardev", "socket,id=host,path="+dir+"/console.sock,server=on,wait=off")
		// The first serial option is the board's own console; UART1 and UART2 come next, then UART3, which ttyS2 is.
		want := []string{"chardev:con", "-serial", "none", "-serial", "none", "-chardev"}
		if tail := got[len(got)-9:]; !slices.Equal(tail[:6], want) ||
			tail[7] != "-serial" || tail[8] != "chardev:host" {
			t.Errorf("the console port is not the fourth serial option: %q", tail)
		}
		if slices.Contains(args, "i2c-extern-controller") || slices.Contains(args, "chardev:host") {
			t.Error("a board with neither is given them")
		}
	})
	t.Run("the console port is counted past the board's own console", func(t *testing.T) {
		for console, want := range map[string]int{"ttyS0": 1, "ttyS3": 4, "ttyS4": 4, "ttyS5": 5, "ttyS12": 12} {
			r := board()
			r.Console = console
			got, err := commandLine(r, nil, dir, macs, dir+"/https.sock", "", true, nil, nil)
			if console == "ttyS4" {
				if !errors.Is(err, ErrSettings) { // UART5, the board's own console
					t.Errorf("%s is the board's console and is given: %v", console, err)
				}
				continue
			}
			if err != nil {
				t.Fatal(err)
			}
			at := slices.Index(got, "chardev:host")
			if n := strings.Count(strings.Join(got[:at-1], " "), "-serial"); n != want {
				t.Errorf("%s is serial option %d, not %d", console, n, want)
			}
		}
		r := board()
		r.Console = "ttyS13"
		if _, err := commandLine(r, nil, dir, macs, dir+"/https.sock", "", true, nil, nil); !errors.Is(err, ErrSettings) {
			t.Errorf("a port the SoC has not: %v", err)
		}
		r.Console = "ttyS3"
		long := "/" + strings.Repeat("d", maxSocket-len("//console.sock"))
		if _, err := commandLine(r, nil, long, macs, dir+"/https.sock", "", true, nil, nil); err != nil {
			t.Errorf("a console port's socket that fits: %v", err)
		}
		if _, err := commandLine(r, nil, long+"d", macs, dir+"/https.sock", "", true, nil, nil); !errors.Is(err, ErrSocketPath) {
			t.Errorf("a console port's socket past what a socket takes: %v", err)
		}
	})
	t.Run("a recipe with a clock has a debug port in the directory, and no other has one", func(t *testing.T) {
		if slices.Contains(args, "-gdb") {
			t.Errorf("a debug port is given for a recipe without a clock: %q", args)
		}
		r := board()
		r.Clock = &platform.RecipeClock{RTC: "two-counter", At: 0x1e781000}
		got, err := commandLine(r, nil, "/run/no,de/bmc", macs, "/run/https.sock", "", true, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		pair(t, got, "-gdb", "unix:/run/no,,de/bmc/gdb.sock,server=on,wait=off")
		fits := "/" + strings.Repeat("d", maxSocket-len("/")-len("/gdb.sock"))
		if _, err := commandLine(r, nil, fits, macs, "/run/https.sock", "", true, nil, nil); err != nil {
			t.Errorf("a socket's name as long as a socket has: %v", err)
		}
		long := "/" + strings.Repeat("d", 100)
		if _, err := commandLine(r, nil, long, macs, "/run/https.sock", "", true, nil, nil); !errors.Is(err, ErrSocketPath) {
			t.Errorf("a socket's name longer than a socket has: %v", err)
		}
	})
	t.Run("no path of the host is given but the storage files and the forward's socket", func(t *testing.T) {
		files := regexp.MustCompile(regexp.QuoteMeta(dir) + `/((flash|emmc)[0-9]\.img|https\.sock)`)
		cidr := regexp.MustCompile(`net=[0-9.]+/[0-9]+`)
		for _, a := range args {
			rest := cidr.ReplaceAllString(files.ReplaceAllString(a, ""), "")
			if strings.Contains(rest, "/") {
				t.Errorf("an argument holds a path: %q", a)
			}
		}
	})
	t.Run("options and globals are given in the order of their names, whatever the map's", func(t *testing.T) {
		r := board()
		r.Machine.Options = map[string]platform.Value{"c": "3", "a": "1", "d": "4", "b": "2"}
		r.Globals = map[string]platform.Value{"z.p": "1", "m.p": "2", "a.p": "3"}
		r.Devices = []platform.RecipeDevice{{Driver: "tmp105", Bus: "bus.0",
			Options: map[string]platform.Value{"y": "2", "x": "1"}}}
		for range 32 {
			got, err := commandLine(r, nil, dir, macs, dir+"/https.sock", "", true, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			pair(t, got, "-machine", "ast2600-evb,a=1,b=2,c=3,d=4")
			pair(t, got, "-device", "tmp105,bus=bus.0,x=1,y=2")
			var globals []string
			for i, a := range got {
				if a == "-global" {
					globals = append(globals, got[i+1])
				}
			}
			if want := []string{"a.p=3", "m.p=2", "z.p=1"}; !slices.Equal(globals, want) {
				t.Fatalf("globals = %q, want %q", globals, want)
			}
		}
	})
	t.Run("the files are numbered by kind, each drive has its index, and each link has an id of its own", func(t *testing.T) {
		r := board()
		r.Storage = nil
		for i, s := range []struct {
			as    string
			index int
		}{{"flash", 0}, {"flash", 1}, {"flash", 5}, {"flash", 6}, {"emmc", 2}, {"emmc", 3}} {
			r.Storage = append(r.Storage, platform.RecipeStorage{As: s.as, Index: indexed(s.index), Size: 1 << (10 + i)})
		}
		r.Devices = []platform.RecipeDevice{{Driver: "tmp105", Bus: "bus.0"}}
		second := r.Links[0]
		second.Net, second.Peer, second.Options = "172.31.14.0/24", "172.31.14.251", nil
		r.Links = append(r.Links, second)
		got, err := commandLine(r, nil, dir, macs, dir+"/https.sock", "", true, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		indexes := map[string]string{"flash0": "0", "flash1": "1", "flash2": "5", "flash3": "6", "emmc0": "2", "emmc1": "3"}
		for file, index := range indexes {
			pair(t, got, "-drive", "file="+dir+"/"+file+".img,if="+map[bool]string{true: "sd", false: "mtd"}[file[0] == 'e']+
				",format=raw,index="+index)
		}
		pair(t, got, "-device", "tmp105,bus=bus.0")
		pair(t, got, "-netdev", "user,id=l1,restrict=on,net=172.31.14.0/24,host=172.31.14.251")
		pair(t, got, "-device", "usb-net,netdev=l1,bus=usb-bus.0")
	})
	t.Run("a comma in the directory is doubled, as the drive's and the forward's syntax take one", func(t *testing.T) {
		got, err := commandLine(board(), nil, "/run/no,de/bmc", macs, "/run/no,de/bmc/https.sock", "", true, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		pair(t, got, "-drive", "file=/run/no,,de/bmc/flash0.img,if=mtd,format=raw,index=0")
		pair(t, got, "-netdev", "user,id=n0,restrict=on,hostfwd=unix:/run/no,,de/bmc/https.sock-:443")
	})
	t.Run("a forward's socket too long for a socket's address is refused, and one that just fits is given", func(t *testing.T) {
		fits := "/" + strings.Repeat("s", maxSocket-1)
		if _, err := commandLine(board(), nil, dir, macs, fits, "", true, nil, nil); err != nil {
			t.Errorf("a socket of %d bytes: %v", len(fits), err)
		}
		if _, err := commandLine(board(), nil, dir, macs, fits+"s", "", true, nil, nil); !errors.Is(err, ErrSocketPath) {
			t.Errorf("a socket of %d bytes: %v", len(fits)+1, err)
		}
		long := "/" + strings.Repeat("s", maxSocket-len("/")-len("/10080.sock"))
		if _, err := commandLine(board(), nil, long, macs, dir+"/https.sock", "", true, nil, []int{10080}); err != nil {
			t.Errorf("a further forward's socket of %d bytes: %v", maxSocket, err)
		}
		_, err := commandLine(board(), nil, long+"s", macs, dir+"/https.sock", "", true, nil, []int{10080})
		if !errors.Is(err, ErrSocketPath) {
			t.Errorf("a further forward's socket of %d bytes: %v", maxSocket+1, err)
		}
		link := "/" + strings.Repeat("l", maxSocket-len("//link0.sock"))
		serve := []func(context.Context, net.Conn){func(context.Context, net.Conn) {}}
		if _, err := commandLine(board(), nil, link, macs, dir+"/https.sock", "", true, serve, nil); err != nil {
			t.Errorf("a link's socket of %d bytes: %v", maxSocket, err)
		}
		_, err = commandLine(board(), nil, link+"l", macs, dir+"/https.sock", "", true, serve, nil)
		if !errors.Is(err, ErrSocketPath) {
			t.Errorf("a link's socket of %d bytes: %v", maxSocket+1, err)
		}
	})
	t.Run("settings that cannot make a command line are refused", func(t *testing.T) {
		for name, call := range map[string]func() error{
			"a port without an address": func() error {
				one := map[string][6]byte{"eth0": macs["eth0"]}
				_, err := commandLine(board(), nil, dir, one, dir+"/https.sock", "", true, nil, nil)
				return err
			},
			"no recipe": func() error {
				_, err := commandLine(nil, nil, dir, macs, dir+"/https.sock", "", true, nil, nil)
				return err
			},
			"a UDP forward with no port": func() error {
				_, err := commandLine(board(), nil, dir, macs, dir+"/https.sock", "127.0.0.1", true, nil, nil)
				return err
			},
			"a further forward of 443": func() error {
				_, err := commandLine(board(), nil, dir, macs, dir+"/https.sock", "", true, nil, []int{443})
				return err
			},
			"a further forward of no port": func() error {
				_, err := commandLine(board(), nil, dir, macs, dir+"/https.sock", "", true, nil, []int{0})
				return err
			},
			"a further forward past the last port": func() error {
				_, err := commandLine(board(), nil, dir, macs, dir+"/https.sock", "", true, nil, []int{65536})
				return err
			},
			"a further forward given twice": func() error {
				_, err := commandLine(board(), nil, dir, macs, dir+"/https.sock", "", true, nil, []int{80, 8080, 80})
				return err
			},
		} {
			if err := call(); !errors.Is(err, ErrSettings) {
				t.Errorf("%s: err = %v", name, err)
			}
		}
	})
}
