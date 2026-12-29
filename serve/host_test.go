// SPDX-License-Identifier: BSD-3-Clause

package serve

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/roost/program/exit"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/internal/cloudinit"
	"github.com/sineferro/tyto/internal/qemu/qemutest"
	"github.com/sineferro/tyto/machine/vm"
	"github.com/sineferro/tyto/node"
)

// vmFile writes text as a settings file in a directory of its own and gives its path.
func vmFile(t *testing.T, text string) string {
	t.Helper()
	dir := filepath.Join(testkit.SocketDir(t), "conf") // short, for it holds the names of sockets
	testkit.Must(t, os.Mkdir(dir, 0o700))
	path := filepath.Join(dir, "vm.yaml")
	testkit.Must(t, os.WriteFile(path, []byte(text), 0o600))
	return path
}

func TestHostSettings(t *testing.T) {
	t.Run("a file gives the program, firmware, sizes and directory; relative paths are the file's own", func(t *testing.T) {
		path := vmFile(t, "qemu: bin/qemu\ncode: fw/code.fd\nvars: fw/vars.fd\nmemory: 512\nprocessors: 3\ndisk: 64\n"+
			"directory: vms\n")
		dir := filepath.Dir(path)
		got, err := hostSettings(path)
		want := &node.HostVM{Settings: vm.Settings{QEMU: filepath.Join(dir, "bin/qemu"), Code: filepath.Join(dir, "fw/code.fd"),
			Vars: filepath.Join(dir, "fw/vars.fd"), Memory: 512, Processors: 3, Disk: 64}, Directory: filepath.Join(dir, "vms")}
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("settings %+v, %v; want %+v", got, err, want)
		}
	})
	t.Run("absolute paths stay, a bare program name is left to the path, and the rest default", func(t *testing.T) {
		got, err := hostSettings(vmFile(t, "qemu: qemu-system-x86_64\ndirectory: /var/lib/vms\n"))
		want := &node.HostVM{Settings: vm.Settings{QEMU: "qemu-system-x86_64"}, Directory: "/var/lib/vms"}
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("settings %+v, %v; want %+v", got, err, want)
		}
	})
	t.Run("a network is read, its directory relative to the file's own", func(t *testing.T) {
		path := vmFile(t, "qemu: q\ndirectory: d\nnetwork:\n  tftp: serve\n"+
			"  bootfile: boot.efi\n  http: http://192.0.2.1:8080/boot.efi\n")
		testkit.Must(t, os.Mkdir(filepath.Join(filepath.Dir(path), "serve"), 0o700))
		got, err := hostSettings(path)
		want := &vm.Network{TFTP: filepath.Join(filepath.Dir(path), "serve"), Bootfile: "boot.efi",
			HTTP: "http://192.0.2.1:8080/boot.efi"}
		if err != nil || !reflect.DeepEqual(got.Network, want) {
			t.Errorf("network %+v, %v; want %+v", got.Network, err, want)
		}
	})
	t.Run("an empty network is plain outside access, and none is none", func(t *testing.T) {
		got, err := hostSettings(vmFile(t, "qemu: q\ndirectory: d\nnetwork: {}\n"))
		if err != nil || !reflect.DeepEqual(got.Network, &vm.Network{}) {
			t.Errorf("network %+v, %v; want an empty one", got.Network, err)
		}
		if got, err = hostSettings(vmFile(t, "qemu: q\ndirectory: d\n")); err != nil || got.Network != nil {
			t.Errorf("network %+v, %v; want none", got.Network, err)
		}
	})
	t.Run("metadata", func(t *testing.T) {
		seeds := t.TempDir()
		for text, want := range map[string]vm.Network{
			"metadata: open":                  {Metadata: vm.MetadataOpen},
			"metadata: \"127.0.0.1:8080\"":    {Metadata: "127.0.0.1:8080"},
			"metadata: \"unix:/run/m%n\"":     {Metadata: "unix:/run/m%n"},
			"metadata: \"unix:run/m\"":        {Metadata: "unix:DIR/run/m"},
			"setup: " + seeds:                 {Setup: seeds},
			"setup: ., tftp: .":               {Setup: "DIR", TFTP: "DIR"},
			"tftp: ., metadata: \"[::1]:80\"": {TFTP: "DIR", Metadata: "[::1]:80"},
		} {
			for _, in := range []string{"network: {%s}\n", "cards: {a: {%s}}\n"} {
				path := vmFile(t, "qemu: q\ndirectory: d\n"+fmt.Sprintf(in, text))
				want := want
				for _, s := range []*string{&want.Metadata, &want.Setup, &want.TFTP} {
					*s = strings.ReplaceAll(*s, "DIR", filepath.Dir(path))
				}
				h, err := hostSettings(path)
				if err != nil {
					t.Errorf("%s: %v", text, err)
					continue
				}
				got := h.Cards["a"]
				if h.Network != nil {
					got = *h.Network
				}
				if got != want {
					t.Errorf("%s: %+v, want %+v", text, got, want)
				}
			}
		}
	})
	for text, want := range map[string]string{
		"network: {metadata: }":                      "metadata is open, or",
		"network: {metadata: \"\"}":                  "metadata is open, or",
		"network: {metadata: closed}":                "metadata is open, or",
		"network: {metadata: \"http://h:80\"}":       "metadata is open, or",
		"network: {setup: }":                         "metadata is open, or",
		"network: {setup: absent}":                   "setup is a directory, and it is there",
		"network: {setup: vm.yaml}":                  "setup is a directory, and it is there",
		"network: {setup: ., metadata: open}":        "two services for one address",
		"network: {setup: ., tap: tap0}":             "not for one on a tap or a cable",
		"network: {metadata: open, tap: tap0}":       "not for one on a tap or a cable",
		"cards: {a: {setup: ., socket: x, peer: y}}": "not for one on a tap or a cable",
		"cards: {a: {setup: absent}}":                "setup is a directory, and it is there",
		"cards: {a: {setup: .}, b: {setup: .}}":      "a guest is set up once",
		"network: {setup: ., bootfile: b}":           "a boot file needs a directory",
	} {
		t.Run("refused: "+text, func(t *testing.T) {
			if _, err := hostSettings(vmFile(t, "qemu: q\ndirectory: d\n"+text+"\n")); exit.Code(err) != 2 ||
				!strings.Contains(err.Error(), want) {
				t.Errorf("%v, want %q", err, want)
			}
		})
	}
	t.Run("T-HOST-085", func(t *testing.T) {
		path := vmFile(t, "qemu: q\ndirectory: d\ncards:\n"+
			"  \"1\": {socket: run/a%n, peer: /site/b, speed: 25000}\n"+
			"  eth.2: {outside: true}\n"+
			"  eth.3: {speed: 1000}\n"+
			"  eth.4: {}\n"+
			"  eth.6: {outside: true, model: e1000e}\n"+
			"  eth.7: {model: e1000e, speed: 1000}\n"+
			"  eth.5: {tftp: ., bootfile: boot.efi, http: \"http://192.0.2.1/x\", speed: 100}\n")
		dir := filepath.Dir(path)
		got, err := hostSettings(path)
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]vm.Network{"1": {Socket: filepath.Join(dir, "run/a%n"), Peer: "/site/b", Speed: 25000}, "eth.2": {},
			"eth.3": {Nowhere: true, Speed: 1000}, "eth.4": {Nowhere: true},
			"eth.6": {Model: vm.ModelE1000E}, "eth.7": {Nowhere: true, Model: vm.ModelE1000E, Speed: 1000},
			"eth.5": {TFTP: dir, Bootfile: "boot.efi", HTTP: "http://192.0.2.1/x", Speed: 100}}
		if !reflect.DeepEqual(got.Cards, want) || got.Network != nil {
			t.Errorf("cards %+v and network %+v, want %+v", got.Cards, got.Network, want)
		}
	})
	t.Run("the guest has the port of its machine's state only where the file gives it", func(t *testing.T) {
		for text, want := range map[string]bool{"": false, "state-port: false\n": false, "state-port: true\n": true} {
			if got, err := hostSettings(vmFile(t, "qemu: q\ndirectory: d\n"+text)); err != nil || got.StatePort != want {
				t.Errorf("%q: settings %+v, %v", text, got, err)
			}
		}
	})
	t.Run("the guest is shown the PCI layout only where the file says so", func(t *testing.T) {
		for text, want := range map[string]bool{"": false, "pci-layout: false\n": false, "pci-layout: true\n": true} {
			if got, err := hostSettings(vmFile(t, "qemu: q\ndirectory: d\n"+text)); err != nil || got.PCILayout != want {
				t.Errorf("%q: settings %+v, %v", text, got, err)
			}
		}
	})
	t.Run("the accelerator is the one that the file states, and none where it states none", func(t *testing.T) {
		for text, want := range map[string]string{"": "", "accelerator: kvm\n": "kvm", "accelerator: tcg\n": "tcg"} {
			if got, err := hostSettings(vmFile(t, "qemu: q\ndirectory: d\n"+text)); err != nil || got.Accelerator != want {
				t.Errorf("%q: settings %+v, %v", text, got, err)
			}
		}
	})
	t.Run("the architecture is the one that the file states, and none where it states none", func(t *testing.T) {
		for text, want := range map[string]string{"": "", "architecture: x86-64\n": "x86-64",
			"architecture: aarch64\n": "aarch64"} {
			if got, err := hostSettings(vmFile(t, "qemu: q\ndirectory: d\n"+text)); err != nil || got.Architecture != want {
				t.Errorf("%q: settings %+v, %v", text, got, err)
			}
		}
	})
	t.Run("T-HOST-096", func(t *testing.T) {
		if runtime.GOOS != "linux" {
			t.Skip("slots are for Linux")
		}
		path := vmFile(t, "qemu: q\ndirectory: d\nslots:\n  1: {vfio-user: run/card}\n  \"8\": {vfio-user: /site/card-%n}\n")
		got, err := hostSettings(path)
		want := vm.Slots{1: {Socket: filepath.Join(filepath.Dir(path), "run/card")}, 8: {Socket: "/site/card-%n"}}
		if err != nil || !reflect.DeepEqual(got.Slots, want) {
			t.Errorf("settings %+v, %v; want the slots %v", got, err, want)
		}
	})
	t.Run("T-HOST-105", func(t *testing.T) {
		if runtime.GOOS != "linux" {
			t.Skip("slots are for Linux")
		}
		path := vmFile(t, "qemu: q\ndirectory: d\nslots:\n"+
			"  1: {vfio-user: run/card, functions: {count: 16, vfio-user: run/card-%n.vf%f}}\n")
		got, err := hostSettings(path)
		dir := filepath.Dir(path)
		want := vm.Slots{1: {Socket: filepath.Join(dir, "run/card"),
			Functions: vm.Functions{Count: 16, Socket: filepath.Join(dir, "run/card-%n.vf%f")}}}
		if err != nil || !reflect.DeepEqual(got.Slots, want) {
			t.Errorf("settings %+v, %v; want the slots %v", got, err, want)
		}
	})
	t.Run("T-HOST-108", func(t *testing.T) {
		if runtime.GOOS != "linux" {
			t.Skip("slots are for Linux")
		}
		got, err := hostSettings(vmFile(t,
			"qemu: q\ndirectory: d\nslots: {1: {part: card1, vfio-user: /r/a}, 2: {vfio-user: /r/b}}\n"))
		if want := (vm.Slots{1: {Socket: "/r/a", Part: "card1"}, 2: {Socket: "/r/b"}}); err != nil ||
			!reflect.DeepEqual(got.Slots, want) {
			t.Errorf("settings %+v, %v; want the slots %v", got, err, want)
		}
		_, err = hostSettings(vmFile(t,
			"qemu: q\ndirectory: d\nslots: {1: {part: c, vfio-user: /r/a, control: /r/d}, 2: {part: c, vfio-user: /r/b}}\n"))
		if err != nil {
			t.Errorf("one part for two slots: %v", err)
		}
		_, err = hostSettings(vmFile(t, "qemu: q\ndirectory: d\nslots: {1: {part: c, vfio-user: /r/a, control: /r/d}, "+
			"2: {part: c, vfio-user: /r/b, control: /r/e}}\n"))
		if exit.Code(err) != 2 || !strings.Contains(err.Error(), `slots 1 and 2 both have control for "c"`) {
			t.Errorf("two control sockets of one part: %v", err)
		}
	})
	t.Run("a control socket", func(t *testing.T) {
		if runtime.GOOS != "linux" {
			t.Skip("slots are for Linux")
		}
		path := vmFile(t, "qemu: q\ndirectory: d\nslots: {1: {part: c, vfio-user: /r/a, control: run/%n.control}}\n")
		got, err := hostSettings(path)
		want := vm.Slots{1: {Socket: "/r/a", Part: "c", Control: filepath.Join(filepath.Dir(path), "run/%n.control")}}
		if err != nil || !reflect.DeepEqual(got.Slots, want) {
			t.Errorf("settings %+v, %v; want the slots %v", got, err, want)
		}
	})
	t.Run("cards that nothing stands for are read in their order", func(t *testing.T) {
		path := vmFile(t, "qemu: q\ndirectory: d\nunlisted-cards:\n"+
			"  - {mac: \"02:00:5E:00:10:01\", socket: run/%n, peer: /r/b}\n"+
			"  - {mac: \"02:00:5e:00:10:02\", socket: /r/c, peer: /r/d}\n")
		got, err := hostSettings(path)
		want := []vm.Card{{MAC: [6]byte{2, 0, 0x5e, 0, 0x10, 1},
			Network: &vm.Network{Socket: filepath.Join(filepath.Dir(path), "run/%n"), Peer: "/r/b"}},
			{MAC: [6]byte{2, 0, 0x5e, 0, 0x10, 2}, Network: &vm.Network{Socket: "/r/c", Peer: "/r/d"}}}
		if err != nil || !reflect.DeepEqual(got.Unlisted, want) {
			t.Errorf("settings %+v, %v; want the cards %+v", got, err, want)
		}
	})
	t.Run("a console more is at a path as a card's socket is", func(t *testing.T) {
		path := vmFile(t, "qemu: q\ndirectory: d\nvirtio-console: run/%n.console\norders: run/%n\n")
		got, err := hostSettings(path)
		if want := filepath.Join(filepath.Dir(path), "run/%n.console"); err != nil || got.Console != want ||
			got.Orders != filepath.Join(filepath.Dir(path), "run/%n") {
			t.Errorf("settings %+v, %v; want the console %s", got, err, want)
		}
	})
	t.Run("ports are read in their order, each at a path as a card's socket is", func(t *testing.T) {
		path := vmFile(t, "qemu: q\ndirectory: d\nvirtio-ports:\n"+
			"  - {name: org.b.0, socket: run/%n.b}\n  - {name: a, socket: /r/a}\n")
		got, err := hostSettings(path)
		want := []vm.Port{{Name: "org.b.0", Socket: filepath.Join(filepath.Dir(path), "run/%n.b")}, {Name: "a", Socket: "/r/a"}}
		if err != nil || !slices.Equal(got.Ports, want) {
			t.Errorf("settings %+v, %v; want the ports %+v", got, err, want)
		}
	})
	t.Run("a port of a name that it cannot have is refused, named", func(t *testing.T) {
		for _, name := range []string{"a b", "b", vm.StatePort} {
			_, err := hostSettings(vmFile(t, fmt.Sprintf("qemu: q\ndirectory: d\nvirtio-ports: "+
				"[{name: b, socket: /r/b}, {name: %q, socket: /r/a}]\n", name)))
			if exit.Code(err) != 2 || !strings.Contains(err.Error(), strconv.Quote(name)) {
				t.Errorf("%q: %v", name, err)
			}
		}
	})
	t.Run("a file has room for eight cards with all that one on sockets has, eight such slots and all ports", func(t *testing.T) {
		text := "qemu: q\ndirectory: d\ncode: c\nvars: v\nmemory: 512\nprocessors: 2\ndisk: 64\ncards:\n"
		for i := range vm.MaxCards {
			text += fmt.Sprintf("  \"%d\":\n    socket: /site/a%d\n    peer: /site/b%d\n    speed: 400000\n"+
				"    model: virtio\n", i, i, i)
		}
		slots := 0
		if runtime.GOOS == "linux" {
			slots = vm.MaxSlots
			text += "slots:\n"
		}
		for i := range slots {
			text += fmt.Sprintf("  %d:\n    part: card%d\n    control: /site/o%d\n    vfio-user: /site/c%d\n"+
				"    functions:\n      count: 15\n      vfio-user: /site/c%d.%%f\n",
				i+1, i, i, i, i)
		}
		text += "virtio-ports:\n"
		for i := range vm.MaxPorts {
			text += fmt.Sprintf("  - name: port%d\n    socket: /site/p%d\n", i, i)
		}
		if got, err := hostSettings(vmFile(t, text)); err != nil || len(got.Cards) != vm.MaxCards || len(got.Slots) != slots ||
			len(got.Ports) != vm.MaxPorts {
			t.Errorf("settings %+v, %v", got, err)
		}
	})
	t.Run("a path is the file's own directory's, whichever directory the command runs in", func(t *testing.T) {
		path := vmFile(t, "qemu: q/p\ndirectory: vms\n")
		t.Chdir(filepath.Dir(filepath.Dir(path)))
		got, err := hostSettings(filepath.Join("conf", "vm.yaml"))
		if err != nil || got.Directory != filepath.Join(filepath.Dir(path), "vms") {
			t.Errorf("settings %+v, %v", got, err)
		}
	})
	for name, text := range map[string]string{
		"an unknown key":              "qemu: q\ndirectory: d\nspeed: 3\n",
		"qemu missing":                "directory: d\n",
		"directory missing":           "qemu: q\n",
		"code without vars":           "qemu: q\ndirectory: d\ncode: c\n",
		"vars without code":           "qemu: q\ndirectory: d\nvars: v\n",
		"a negative memory":           "qemu: q\ndirectory: d\nmemory: -1\n",
		"a fractional memory":         "qemu: q\ndirectory: d\nmemory: 1.5\n",
		"memory written with a zero":  "qemu: q\ndirectory: d\nmemory: 010\n",
		"memory that is a word":       "qemu: q\ndirectory: d\nmemory: lots\n",
		"a negative disk":             "qemu: q\ndirectory: d\ndisk: -1\n",
		"a disk that is a word":       "qemu: q\ndirectory: d\ndisk: big\n",
		"processors out of range":     "qemu: q\ndirectory: d\nprocessors: 99999999999999999999\n",
		"a key twice":                 "qemu: q\nqemu: r\ndirectory: d\n",
		"a list in place of the file": "- qemu\n",
		"two documents":               "qemu: q\ndirectory: d\n---\nqemu: q\n",
		"an empty file":               "",
		"an anchor":                   "qemu: &a q\ndirectory: *a\n",
		"a network that is nothing":   "qemu: q\ndirectory: d\nnetwork:\n",
		"a network that is a word":    "qemu: q\ndirectory: d\nnetwork: outside\n",
		"a network that is a list":    "qemu: q\ndirectory: d\nnetwork: [tap0]\n",
		"a key a network lacks":       "qemu: q\ndirectory: d\nnetwork: {speed: 3}\n",
		"a tap twice":                 "qemu: q\ndirectory: d\nnetwork: {tap: a, tap: b}\n",
		"a tap that is a list":        "qemu: q\ndirectory: d\nnetwork: {tap: [a]}\n",
		"a boot file without tftp":    "qemu: q\ndirectory: d\nnetwork: {bootfile: boot.efi}\n",
		"a directory not there":       "qemu: q\ndirectory: d\nnetwork: {tftp: absent}\n",
		"a directory that is a file":  "qemu: q\ndirectory: d\nnetwork: {tftp: vm.yaml}\n",
		"a boot file of no name":      "qemu: q\ndirectory: d\nnetwork: {tftp: ., bootfile: \"a b\"}\n",
		"an http address of ftp":      "qemu: q\ndirectory: d\nnetwork: {http: \"ftp://192.0.2.1/x\"}\n",
		"an http address with login":  "qemu: q\ndirectory: d\nnetwork: {http: \"http://u:p@192.0.2.1/x\"}\n",
		"an http address of no host":  "qemu: q\ndirectory: d\nnetwork: {http: /x}\n",
		"a tap beside an address":     "qemu: q\ndirectory: d\nnetwork: {tap: tap0, http: \"http://192.0.2.1/x\"}\n",
		"a tap beside a directory":    "qemu: q\ndirectory: d\nnetwork: {tap: tap0, tftp: .}\n",
		"a state port that is a word": "qemu: q\ndirectory: d\nstate-port: here\n",
		"cards that are nothing":      "qemu: q\ndirectory: d\ncards:\n",
		"cards that are none":         "qemu: q\ndirectory: d\ncards: {}\n",
		"cards that are a list":       "qemu: q\ndirectory: d\ncards: [{speed: 3}]\n",
		"a card that is nothing":      "qemu: q\ndirectory: d\ncards: {a: }\n",
		"a key a card lacks":          "qemu: q\ndirectory: d\ncards: {a: {mac: 3}}\n",
		"cards beside a network":      "qemu: q\ndirectory: d\nnetwork: {}\ncards: {a: {}}\n",
		"a socket without a peer":     "qemu: q\ndirectory: d\ncards: {a: {socket: x}}\n",
		"a peer without a socket":     "qemu: q\ndirectory: d\ncards: {a: {peer: x}}\n",
		"a socket and the outside":    "qemu: q\ndirectory: d\ncards: {a: {socket: x, peer: y, outside: true}}\n",
		"a speed that is a word":      "qemu: q\ndirectory: d\ncards: {a: {speed: fast}}\n",
		"a network with a model":      "qemu: q\ndirectory: d\nnetwork: {model: virtio}\n",
		"a card of no name":           "qemu: q\ndirectory: d\ncards: {\"\": {}, a: {}}\n",
		"a key a slot lacks":          "qemu: q\ndirectory: d\nslots: {1: {vfio-user: x, socket: y}}\n",
		"a state port that is empty":  "qemu: q\ndirectory: d\nstate-port:\n",
		"a PCI layout that is a word": "qemu: q\ndirectory: d\npci-layout: here\n",
		"a PCI layout that is empty":  "qemu: q\ndirectory: d\npci-layout:\n",
		"a console that is empty":     "qemu: q\ndirectory: d\nvirtio-console:\n",
		"ports that are empty":        "qemu: q\ndirectory: d\nvirtio-ports:\n",
		"ports that are none":         "qemu: q\ndirectory: d\nvirtio-ports: []\n",
		"a port that is nothing":      "qemu: q\ndirectory: d\nvirtio-ports: [~]\n",
		"a port of no socket":         "qemu: q\ndirectory: d\nvirtio-ports: [{name: a}]\n",
		"a port of no name":           "qemu: q\ndirectory: d\nvirtio-ports: [{socket: /r/a}]\n",
		"a port past a path": "qemu: q\ndirectory: d\nvirtio-ports: [{name: a, socket: /" +
			strings.Repeat("a", 200) + "}]\n",
		"orders that are empty": "qemu: q\ndirectory: d\norders:\n",
		"orders past a path":    "qemu: q\ndirectory: d\norders: /" + strings.Repeat("a", 200) + "\n",
		"a console of no name":  "qemu: q\ndirectory: d\nvirtio-console: \"\"\n",
		"a console past a path": "qemu: q\ndirectory: d\nvirtio-console: /" + strings.Repeat("a", 200) + "\n",
	} {
		t.Run(name+" is refused", func(t *testing.T) {
			if got, err := hostSettings(vmFile(t, text)); err == nil {
				t.Errorf("settings %+v, want a usage error", got)
			}
		})
	}
	for name, cards := range map[string]string{"unlisted cards that are nothing": "", "unlisted cards that are none": "[]",
		"unlisted cards that are a mapping":   "{a: {mac: \"02:00:5e:00:10:01\", socket: /r/a, peer: /r/b}}",
		"an unlisted card that is nothing":    "[~]",
		"an unlisted card of no address":      "[{socket: /r/a, peer: /r/b}]",
		"an unlisted card at no card's":       "[{mac: \"03:00:5e:00:10:01\", socket: /r/a, peer: /r/b}]",
		"an unlisted card at a long address":  "[{mac: \"02:00:5e:00:10:01:02:03\", socket: /r/a, peer: /r/b}]",
		"an unlisted card without a peer":     "[{mac: \"02:00:5e:00:10:01\", socket: /r/a}]",
		"an unlisted card without a socket":   "[{mac: \"02:00:5e:00:10:01\", peer: /r/a}]",
		"an unlisted card that leads nowhere": "[{mac: \"02:00:5e:00:10:01\"}]",
		"an unlisted card with an Id":         "[{id: a, mac: \"02:00:5e:00:10:01\", socket: /r/a, peer: /r/b}]",
	} {
		t.Run(name+" is refused", func(t *testing.T) {
			if got, err := hostSettings(vmFile(t, "qemu: q\ndirectory: d\nunlisted-cards: "+cards+"\n")); err == nil {
				t.Errorf("settings %+v, want a usage error", got)
			}
		})
	}
	for name, slots := range map[string]string{"slots that are nothing": "", "slots that are none": "{}",
		"a slot that is nothing": "{1: }", "a slot with no socket": "{1: {}}", "a slot of no number": "{a: {vfio-user: /r/x}}",
		"a slot past the last":                     "{9: {vfio-user: /r/x}}",
		"a slot written with a zero":               "{1: {vfio-user: /r/x}, 01: {vfio-user: /r/y}}",
		"a part that is nothing":                   "{1: {vfio-user: /r/x, part: }}",
		"a part of no name":                        "{1: {vfio-user: /r/x, part: \"\"}}",
		"a part with no socket":                    "{1: {part: c}}",
		"a control socket that is nothing":         "{1: {vfio-user: /r/x, part: c, control: }}",
		"a control socket of no name":              "{1: {vfio-user: /r/x, part: c, control: \"\"}}",
		"a control socket of no part":              "{1: {vfio-user: /r/x, control: /r/y}}",
		"functions that are nothing":               "{1: {vfio-user: /r/x, functions: }}",
		"functions that are none":                  "{1: {vfio-user: /r/x, functions: {}}}",
		"functions of no count":                    "{1: {vfio-user: /r/x, functions: {count: 0, vfio-user: /r/x%f}}}",
		"functions past the most":                  "{1: {vfio-user: /r/x, functions: {count: 128, vfio-user: /r/x%f}}}",
		"functions at one socket":                  "{1: {vfio-user: /r/x, functions: {count: 2, vfio-user: /r/y}}}",
		"functions with no socket":                 "{1: {vfio-user: /r/x, functions: {count: 2}}}",
		"a function's number in the slot's socket": "{1: {vfio-user: /r/x%f}}",
		"a socket that is too long":                "{1: {vfio-user: " + strings.Repeat("x", 200) + "}}"} {
		t.Run(name+" is refused, with what a slot is", func(t *testing.T) {
			_, err := hostSettings(vmFile(t, "qemu: q\ndirectory: d\nslots: "+slots+"\n"))
			if exit.Code(err) != 2 || !strings.Contains(err.Error(), "slots gives slots of the guest by number, 1 to 8") {
				t.Errorf("the refusal is %v", err)
			}
		})
	}
	t.Run("a count that is not written in digits alone is refused by its name", func(t *testing.T) {
		for _, count := range []string{"1.5", "0x10"} {
			_, err := hostSettings(vmFile(t, "qemu: q\ndirectory: d\n"+
				"slots: {1: {vfio-user: x, functions: {count: "+count+", vfio-user: x%f}}}\n"))
			if err == nil || !strings.Contains(err.Error(), "the count of a slot's functions") {
				t.Errorf("%s: the refusal is %v", count, err)
			}
		}
	})
	for name, speed := range map[string]string{"a fractional speed": "2.5", "a speed with a separator": "25_000",
		"a negative speed": "-1"} {
		t.Run(name+" is refused by its name", func(t *testing.T) {
			_, err := hostSettings(vmFile(t, "qemu: q\ndirectory: d\ncards: {a: {speed: "+speed+"}}\n"))
			if err == nil || !strings.Contains(err.Error(), "a card's speed") {
				t.Errorf("the refusal is %v", err)
			}
		})
	}
	for name, card := range map[string]string{"a model of another name": "{model: igb}",
		"a model that is empty":                `{model: ""}`,
		"a speed that the model does not have": "{model: e1000e, speed: 25000}"} {
		t.Run(name+" is refused, with what the models are", func(t *testing.T) {
			_, err := hostSettings(vmFile(t, "qemu: q\ndirectory: d\ncards: {a: "+card+"}\n"))
			if exit.Code(err) != 2 || !strings.Contains(err.Error(), "a model is virtio or e1000e, whose speed is 1000") {
				t.Errorf("the refusal is %v", err)
			}
		})
	}
	for name, value := range map[string]string{"of another name": "arm64", "that is empty": `""`, "that is nothing": ""} {
		t.Run("an architecture "+name+" is refused, with what there is", func(t *testing.T) {
			_, err := hostSettings(vmFile(t, "qemu: q\ndirectory: d\narchitecture: "+value+"\n"))
			if exit.Code(err) != 2 || !strings.Contains(err.Error(), "architecture is x86-64, which is meant") {
				t.Errorf("the refusal is %v", err)
			}
		})
	}
	for name, value := range map[string]string{"of another name": "hvf", "that is a list to fall back in": "kvm:tcg",
		"that is empty": `""`, "that is nothing": ""} {
		t.Run("an accelerator "+name+" is refused, with what there is", func(t *testing.T) {
			_, err := hostSettings(vmFile(t, "qemu: q\ndirectory: d\naccelerator: "+value+"\n"))
			if exit.Code(err) != 2 || !strings.Contains(err.Error(), "accelerator is kvm or tcg") {
				t.Errorf("the refusal is %v", err)
			}
		})
	}
	t.Run("a file that is not there is refused", func(t *testing.T) {
		if _, err := hostSettings(filepath.Join(t.TempDir(), "absent.yaml")); err == nil {
			t.Error("a file that is not there was read")
		}
	})
	t.Run("a refusal names the file, the line and the key, never a value", func(t *testing.T) {
		path := vmFile(t, "qemu: q\ndirectory: d\nsecret-key: 4412\n")
		_, err := hostSettings(path)
		if msg := fmt.Sprint(err); !strings.HasPrefix(msg, "--vm "+path+": ") || !strings.Contains(msg, "line 3: /secret-key") ||
			strings.Contains(msg, "4412") {
			t.Errorf("the refusal is %v", err)
		}
	})
}

// hosted is the settings file of a VM run by the fake program, which the file names relative to itself.
func hosted(t *testing.T, p *qemutest.Program) string {
	t.Helper()
	return vmFile(t, "qemu: "+p.Path+"\ncode: "+p.Code+"\nvars: "+p.Vars+"\ndirectory: "+filepath.Join(p.Root, "vms")+"\n")
}

// vmLine is --vm with the settings file of a VM run by the fake program, the sandbox off where the system has none, and
// extra after it.
func vmLine(t *testing.T, p *qemutest.Program, extra ...string) []string {
	t.Helper()
	line := []string{"--vm", hosted(t, p)}
	if qemutest.NoSandbox {
		line = append(line, "--no-sandbox")
	}
	return append(line, extra...)
}

// levels is the command line of the levels machine, which has a host, with settings in extra.
func levels(t *testing.T, extra ...string) []string {
	t.Helper()
	t.Setenv("TYTO_TEST_FAMILY", "")
	t.Setenv("TYTO_ADMIN_TOKEN", adminSecret)
	return modelledFrom(t, machines.Named(t, "levels")).alone(append([]string{"--bundle", "b1"}, extra...)...)
}

// gone fails the test, once the run has ended, for any process of the program that is still alive.
func gone(t *testing.T, p *qemutest.Program) {
	t.Helper()
	t.Cleanup(func() {
		for len(p.Procs) > 0 {
			if proc := <-p.Procs; proc.Alive() {
				t.Errorf("process %d is still alive", proc.PID)
			}
		}
	})
}

func TestServeHost(t *testing.T) {
	t.Run("a node run with --vm runs its host in the program, and ends it with the node", func(t *testing.T) {
		p := qemutest.NewProgram(t)
		gone(t, p)
		launched(t, "", levels(t, vmLine(t, p)...)...)
		if proof := p.Next(); proof.Alive() {
			t.Error("the proof of the settings left its process")
		}
		if host := p.Next(); !host.Alive() || slices.Contains(host.Args, "-sandbox") == qemutest.NoSandbox {
			t.Errorf("the host does not run, sandboxed: alive %v, args %q", host.Alive(), host.Args)
		}
	})
	t.Run("with --no-sandbox the host runs outside the sandbox", func(t *testing.T) {
		p := qemutest.NewProgram(t)
		gone(t, p)
		launched(t, "", levels(t, "--vm", hosted(t, p), "--no-sandbox")...)
		for _, what := range []string{"the proof of the settings", "the host"} {
			if f := p.Next(); slices.Contains(f.Args, "-sandbox") {
				t.Errorf("%s runs sandboxed: %q", what, f.Args)
			}
		}
	})
	t.Run("every node of a count has a directory of its own", func(t *testing.T) {
		p := qemutest.NewProgram(t)
		gone(t, p)
		launchedNodes(t, "", 2, levels(t, vmLine(t, p, "--count", "2")...)...)
		for _, d := range []string{"node-1", "node-2"} {
			if fi, err := os.Stat(filepath.Join(p.Root, "vms", d)); err != nil || !fi.IsDir() {
				t.Errorf("%s: %v", d, err)
			}
		}
	})
	t.Run("a signal that comes as the settings are proved ends the node, and the host with it", func(t *testing.T) {
		p := qemutest.NewProgram(t)
		gone(t, p)
		script := filepath.Join(p.Root, "signals")
		line := "#!/bin/sh\nkill -TERM " + strconv.Itoa(os.Getpid()) + "\nexec " + p.Path + " \"$@\"\n"
		testkit.Must(t, os.WriteFile(script, []byte(line), 0o700))
		p.Path = script
		code, stdout, stderr := ranServe(t, "", levels(t, vmLine(t, p)...)...)
		if code != 0 || !strings.HasPrefix(stdout, "redfish ") {
			t.Errorf("exit %d, stdout %q, stderr %.300q; want 0 and the addresses", code, stdout, stderr)
		}
		if proof := p.Next(); proof.Alive() {
			t.Error("the proof of the settings left its process")
		}
	})
	t.Run("a start the node refuses after its host runs ends the host", func(t *testing.T) {
		p := qemutest.NewProgram(t)
		gone(t, p)
		dir := machines.Crafted(t, machines.Write("scenarios/far.yaml", scheduled("{after: 721h, act: clock-scale, "+
			"body: {scale: 2}}")))
		t.Setenv("TYTO_TEST_FAMILY", "")
		t.Setenv("TYTO_ADMIN_TOKEN", adminSecret)
		code, stdout, stderr := ranServe(t, "", scenarioLine(dir, "far", vmLine(t, p, "--machine", "levels")...)...)
		if code != 4 || stdout != "" {
			t.Errorf("exit %d, stdout %q, stderr %.300q; want 4 and nothing printed", code, stdout, stderr)
		}
	})
	t.Run("without --vm nothing of a VM is made", func(t *testing.T) {
		p := qemutest.NewProgram(t)
		launched(t, "", levels(t)...)
		if len(p.Procs) != 0 {
			t.Error("a process ran")
		}
	})
	for name, c := range map[string]struct {
		line func(t *testing.T, p *qemutest.Program) []string
		want string
	}{
		"a capture that is replayed, not modelled": {func(t *testing.T, p *qemutest.Program) []string {
			return append(modelledFrom(t, machines.Named(t, "levels")).line(), vmLine(t, p)...)
		}, "--vm runs the host of a modelled node"},
		"a program that is not there": {func(t *testing.T, p *qemutest.Program) []string {
			return levels(t, "--vm", vmFile(t, "qemu: /absent/qemu\ncode: "+p.Code+"\nvars: "+p.Vars+"\ndirectory: "+
				filepath.Join(p.Root, "vms")+"\n"))
		}, "the program in qemu is not found"},
		"firmware that is not there": {func(t *testing.T, p *qemutest.Program) []string {
			return levels(t, "--vm", vmFile(t, "qemu: "+p.Path+"\ncode: /absent/c\nvars: /absent/v\ndirectory: "+
				filepath.Join(p.Root, "vms")+"\n"))
		}, "the firmware files"},
		"a directory the program cannot use": {func(t *testing.T, p *qemutest.Program) []string {
			line := []string{"--vm", vmFile(t, "qemu: "+p.Path+"\ncode: "+p.Code+"\nvars: "+p.Vars+"\ndirectory: "+
				filepath.Join(p.Code, "inside")+"\n")}
			if qemutest.NoSandbox {
				line = append(line, "--no-sandbox")
			}
			return levels(t, line...)
		}, "the directory cannot be made"},
		"a file that does not read": {func(t *testing.T, p *qemutest.Program) []string {
			return levels(t, "--vm", vmFile(t, "speed: 3\n"))
		}, "has an unknown field"},
	} {
		t.Run(name+" refuses the start, naming it", func(t *testing.T) {
			p := qemutest.NewProgram(t)
			gone(t, p)
			t.Setenv("TYTO_ADMIN_TOKEN", adminSecret)
			code, stdout, stderr := ranServe(t, "", c.line(t, p)...)
			if code != 2 || stdout != "" || !strings.Contains(stderr, c.want) {
				t.Errorf("exit %d, stdout %q, stderr %.300q; want 2 and %q", code, stdout, stderr, c.want)
			}
		})
	}
	t.Run("a node whose BMC powers no computer that has a host refuses the start", func(t *testing.T) {
		p := qemutest.NewProgram(t)
		gone(t, p)
		dir := machines.Crafted(t, machines.Replace("platforms/levels/hardware.yaml", "regions: [power, boot-progress]",
			"regions: [power]"))
		t.Setenv("TYTO_TEST_FAMILY", "")
		t.Setenv("TYTO_ADMIN_TOKEN", adminSecret)
		line := []string{"--roost", dir, "--platform", "levels", "--bundle", "b1", "--addr", testkit.Loopback(),
			"--admin-addr", testkit.Loopback()}
		line = append(line, vmLine(t, p)...)
		code, stdout, stderr := ranServe(t, "", line...)
		if code != 2 || stdout != "" || !strings.Contains(stderr, "--vm runs a host") {
			t.Errorf("exit %d, stdout %q, stderr %.300q; want 2 and the words", code, stdout, stderr)
		}
	})
}

func TestHostRefused(t *testing.T) {
	t.Run("a tap that cannot be opened is named", func(t *testing.T) {
		err := hostRefused(errors.Join(node.ErrHost, &vm.TapError{Name: "tytotap9"}), true)
		if err == nil || !strings.Contains(err.Error(), `"tytotap9"`) {
			t.Errorf("the refusal is %v", err)
		}
	})
	t.Run("a directory that is too long for a socket is told of as that", func(t *testing.T) {
		if err := hostRefused(errors.Join(node.ErrHost, vm.ErrLongDirectory), true); !strings.Contains(err.Error(), "too long") {
			t.Errorf("the refusal is %v", err)
		}
	})
	t.Run("a socket and a card that cannot be had are named, and two cards on one are told", func(t *testing.T) {
		for want, err := range map[string]error{`"/site/a"`: &vm.SocketError{Path: "/site/a"},
			`"eth.9"`:              &node.CardError{Port: "eth.9"},
			`slot 2 names "card9"`: &node.PartError{Slot: 2, Part: "card9"}, "two cards": vm.ErrShared,
			"no room for those in unlisted-cards": vm.ErrCards, "the mac of another card": vm.ErrAddress} {
			got := hostRefused(errors.Join(node.ErrHost, err), true)
			if exit.Code(got) != 2 || !strings.Contains(got.Error(), want) {
				t.Errorf("the refusal is %v, want %s in it", got, want)
			}
		}
	})
	t.Run("a seed that cannot be served is named, and a program that cannot lead a guest to it is told of as that",
		func(t *testing.T) {
			for want, err := range map[string]error{"setup: the seed of node-3: user_data: ": &cloudinit.SeedError{
				Machine: "node-3", File: "user_data", Err: errors.New("why")},
				"cannot lead a guest to a service": vm.ErrNoMetadata} {
				got := hostRefused(errors.Join(node.ErrHost, err), true)
				if exit.Code(got) != 2 || !strings.Contains(got.Error(), want) {
					t.Errorf("the refusal is %v, want %s in it", got, want)
				}
			}
		})
	t.Run("a program without the device of a slot is told of as that", func(t *testing.T) {
		if err := hostRefused(errors.Join(node.ErrHost, vm.ErrNoSlots), true); !strings.Contains(err.Error(), "vfio-user-pci") {
			t.Errorf("the refusal is %v", err)
		}
	})
	t.Run("a program whose device cannot be a virtual function is told of as that", func(t *testing.T) {
		if err := hostRefused(errors.Join(node.ErrHost, vm.ErrNoFunctions), true); !strings.Contains(err.Error(), "sriov-pf") {
			t.Errorf("the refusal is %v", err)
		}
	})
	t.Run("a virtual function's socket whose name lacks the node's number is shared", func(t *testing.T) {
		for socket, want := range map[string]bool{"/r/f%f": true, "/r/%n%f": false} {
			h := &node.HostVM{Slots: vm.Slots{1: {Socket: "/r/a%n", Functions: vm.Functions{Count: 11, Socket: socket}}}}
			if got := shares(h); got != want {
				t.Errorf("%s is shared = %v, want %v", socket, got, want)
			}
		}
	})
	t.Run("names that come to one socket are found among the numbers of the run's nodes alone", func(t *testing.T) {
		card := map[string]vm.Network{"a": {Socket: "/r/%n", Peer: "/r/p%n"}}
		for _, c := range []struct {
			socket       string
			functions    int
			cards        map[string]vm.Network
			first, count int
			want         bool
		}{
			{"/r/%n%f", 11, nil, 1, 11, true}, // function 11 of node 1 and function 1 of node 11
			{"/r/%n%f", 11, nil, 1, 10, false},
			{"/r/%n%f", 11, nil, 11, 11, false},
			{"/r/%n%f", 11, nil, 2, 20, true},
			{"/r/%n.%f", 11, card, 1, 64, false},
			{"/r/%n%f", 1, card, 1, 11, true}, // the card of node 11
			{"/r/%n%f", 1, card, 2, 10, false},
			{"/r/%n%f", 1, map[string]vm.Network{"a": {Socket: "/r//%n", Peer: "/r/p%n"}}, 1, 11, true},
			{"/r/%n%f", 1, map[string]vm.Network{"a": {Nowhere: true}}, 1, 2, false},
			{"/r/%n%f", 1, map[string]vm.Network{"a": {Socket: "/r/%n1", Peer: "/r/p%n"}}, 1, 2, false}, // of one node alone
		} {
			h := &node.HostVM{Cards: c.cards, Slots: vm.Slots{1: {Socket: "/r/a%n",
				Functions: vm.Functions{Count: c.functions, Socket: c.socket}}}}
			if got := meets(h, c.first, c.count); got != c.want {
				t.Errorf("%s of nodes %d to %d, cards %v: meets = %v, want %v", c.socket, c.first, c.first+c.count-1, c.cards,
					got, c.want)
			}
		}
	})
	t.Run("the slots of one part have a socket each, for each node", func(t *testing.T) {
		for path, want := range map[string]bool{"/r/%n.b": false, "/r/%n": true} { // the second slot's of node 11
			h := &node.HostVM{Slots: vm.Slots{1: {Socket: "/r/%n1", Part: "c", Control: "/r/%n.c"}, 2: {Socket: path, Part: "c"}}}
			if meets(h, 1, 10) || meets(h, 1, 11) != want {
				t.Errorf("%s: meets = %v for 10 nodes, and %v for 11", path, meets(h, 1, 10), meets(h, 1, 11))
			}
		}
	})
	t.Run("a console's socket is found among those that come to one name", func(t *testing.T) {
		h := &node.HostVM{Console: "/r/%n1", Cards: map[string]vm.Network{"a": {Socket: "/r/%n", Peer: "/r/p"}}}
		if meets(h, 1, 10) || !meets(h, 1, 11) {
			t.Errorf("meets = %v for 10 nodes, and %v for 11", meets(h, 1, 10), meets(h, 1, 11))
		}
	})
	t.Run("an unlisted card's socket is found among them too", func(t *testing.T) {
		h := &node.HostVM{Console: "/r/%n1", Unlisted: []vm.Card{{Network: &vm.Network{Socket: "/r/%n", Peer: "/r/p"}}}}
		if meets(h, 1, 10) || !meets(h, 1, 11) {
			t.Errorf("meets = %v for 10 nodes, and %v for 11", meets(h, 1, 10), meets(h, 1, 11))
		}
	})
	t.Run("the socket of the orders is found among them too", func(t *testing.T) {
		h := &node.HostVM{Console: "/r/%n1", Orders: "/r/%n"}
		if meets(h, 1, 10) || !meets(h, 1, 11) {
			t.Errorf("meets = %v for 10 nodes, and %v for 11", meets(h, 1, 10), meets(h, 1, 11))
		}
	})
	t.Run("a port's socket is found among them too", func(t *testing.T) {
		h := &node.HostVM{Console: "/r/%n1", Ports: []vm.Port{{Name: "a", Socket: "/r/%n"}}}
		if meets(h, 1, 10) || !meets(h, 1, 11) {
			t.Errorf("meets = %v for 10 nodes, and %v for 11", meets(h, 1, 10), meets(h, 1, 11))
		}
	})
	t.Run("a control socket is found among those that come to one name, and is no function", func(t *testing.T) {
		h := &node.HostVM{Slots: vm.Slots{1: {Socket: "/r/%n1", Part: "c", Control: "/r/%n"}}}
		if meets(h, 1, 10) || !meets(h, 1, 11) { // the control socket of node 11
			t.Errorf("meets = %v for 10 nodes, and %v for 11", meets(h, 1, 10), meets(h, 1, 11))
		}
		var log strings.Builder
		if err := crowded(Env{Stderr: &log}, h.Slots, vm.MaxFunctions); err != nil || log.Len() != 0 {
			t.Errorf("as many plain slots as there may be: %v, %q", err, log.String())
		}
	})
	t.Run("the functions of all nodes are counted together, the plain slots' too", func(t *testing.T) {
		for _, c := range []struct {
			slots, virtual, nodes int
			refused, warned       bool
		}{
			{8, 0, 16, false, false}, {8, 0, 17, false, true}, {1, 63, 2, false, false}, {1, 63, 3, true, false},
			{8, 1, 14, false, false}, {8, 1, 15, true, false},
		} {
			slots := vm.Slots{}
			for i := range c.slots {
				slots[i+1] = vm.Slot{Socket: "/r/%n." + strconv.Itoa(i)}
			}
			slots[1] = vm.Slot{Socket: "/r/%n", Functions: vm.Functions{Count: c.virtual, Socket: "/r/%n.vf%f"}}
			var log strings.Builder
			err := crowded(Env{Stderr: &log}, slots, c.nodes)
			if refused := err != nil && strings.Contains(err.Error(), "at most 128 functions together"); refused != c.refused {
				t.Errorf("%+v: refused with %v", c, err)
			}
			warned := strings.Contains(log.String(), "17 nodes") && strings.Contains(log.String(), "136 functions") &&
				strings.Contains(log.String(), "1024")
			if warned != c.warned || !c.warned && log.Len() != 0 {
				t.Errorf("%+v: the log says %q", c, log.String())
			}
		}
	})
	t.Run("each reason for no PCI layout is told apart", func(t *testing.T) {
		for want, err := range map[string]error{"no PCI layout for the computer": node.ErrNoPCILayout,
			"nothing of the computer's PCI layout": vm.ErrNoLayout, "pcie-placeholder": vm.ErrNoPCI} {
			got := hostRefused(errors.Join(node.ErrHost, err), true)
			if exit.Code(got) != 2 || !strings.Contains(got.Error(), want) {
				t.Errorf("the refusal is %v, want %s in it", got, want)
			}
		}
	})
	t.Run("several nodes do not share a socket", func(t *testing.T) {
		for socket, want := range map[string]bool{"/r/a": true, "/r/a%n": false, "/r/%n/../a": true} {
			for _, h := range []*node.HostVM{{Cards: map[string]vm.Network{"a": {Socket: socket, Peer: "/r/b"}}},
				{Slots: vm.Slots{1: {Socket: socket}}}, {Slots: vm.Slots{1: {Socket: "/r/%n", Part: "c", Control: socket}}},
				{Console: socket}, {Orders: socket}, {Ports: []vm.Port{{Name: "a", Socket: socket}}},
				{Unlisted: []vm.Card{{Network: &vm.Network{Socket: socket, Peer: "/r/b"}}}}} {
				if got := shares(h); got != want {
					t.Errorf("%s of %+v is shared = %v, want %v", socket, h, got, want)
				}
			}
		}
	})
	t.Run("a sandbox the system's program does not have is refused, naming the flag that turns it off", func(t *testing.T) {
		err := hostRefused(errors.Join(node.ErrHost, vm.ErrSandbox), true)
		if code := exit.Code(err); code != 2 || !strings.Contains(err.Error(), "--no-sandbox") {
			t.Errorf("the refusal is %v, exit %d", err, code)
		}
	})
	t.Run("kvm that cannot be used is refused, naming its device and the key", func(t *testing.T) {
		err := hostRefused(errors.Join(node.ErrHost, vm.ErrNoKVM), true)
		if exit.Code(err) != 2 || !strings.Contains(err.Error(), "/dev/kvm") || !strings.Contains(err.Error(), "accelerator") {
			t.Errorf("the refusal is %v", err)
		}
	})
	t.Run("a mix-up of architectures is named", func(t *testing.T) {
		for why, want := range map[error]string{vm.ErrForeignKVM: "own architecture", vm.ErrStart: "vars.fd"} {
			if err := hostRefused(errors.Join(node.ErrHost, why), true); !strings.Contains(err.Error(), want) ||
				strings.Contains(err.Error(), "/dev/kvm") {
				t.Errorf("the refusal is %v", err)
			}
		}
	})
	t.Run("a variable store that cannot be read is refused as that", func(t *testing.T) {
		err := hostRefused(errors.Join(node.ErrHost, vm.ErrVariables), true)
		if err == nil || !strings.Contains(err.Error(), "cannot be read as a variable store") {
			t.Errorf("the refusal is %v", err)
		}
	})
	t.Run("a computer whose disks cannot be had is refused", func(t *testing.T) {
		for want, why := range map[string]error{"more disks than the virtual machine holds": vm.ErrDisks,
			"storage lists more": node.ErrStorage} {
			t.Run("a computer whose "+want+" is refused as that", func(t *testing.T) {
				err := hostRefused(errors.Join(node.ErrHost, why), true)
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("the refusal is %v", err)
				}
			})
		}
	})
}

func TestServeNoSandbox(t *testing.T) {
	t.Setenv("TYTO_TEST_FAMILY", "")
	t.Setenv("TYTO_ADMIN_TOKEN", adminSecret)
	env := Env{Getenv: func(k string) (string, bool) {
		return map[string]string{"TYTO_ADMIN_TOKEN": adminSecret}[k], k == "TYTO_ADMIN_TOKEN"
	}}
	m := machines.Named(t, "levels")
	modelled := func(set map[string]string) map[string]string {
		set["roost"], set["platform"] = m.Roost, m.Machine.Platform
		return set
	}
	t.Run("a settings file turns the sandbox off as the flag does", func(t *testing.T) {
		conf := filepath.Join(t.TempDir(), "serve.yaml")
		testkit.Must(t, os.WriteFile(conf, []byte("no-sandbox: true\n"), 0o600))
		set := modelled(map[string]string{"config": conf, "vm": vmFile(t, "qemu: q\ndirectory: d\n")})
		cfg, _, _, _, err := settings(env, set)
		if err != nil || cfg.Host == nil || !cfg.Host.NoSandbox {
			t.Errorf("host %+v, %v; want the sandbox off", cfg.Host, err)
		}
	})
	t.Run("on without --vm, or neither true nor false, it is a usage error naming it", func(t *testing.T) {
		for name, set := range map[string]map[string]string{
			"without --vm": modelled(map[string]string{"no-sandbox": "true"}),
			"not a bool":   modelled(map[string]string{"no-sandbox": "maybe", "vm": vmFile(t, "qemu: q\ndirectory: d\n")}),
		} {
			_, _, _, _, err := settings(env, set)
			if exit.Code(err) != 2 || !strings.Contains(fmt.Sprint(err), "--no-sandbox") {
				t.Errorf("%s: %v", name, err)
			}
		}
	})
	t.Run("a host that does not start is told of the flag where it ran in the sandbox, and only then", func(t *testing.T) {
		p := qemutest.NewProgram(t)
		bad := filepath.Join(p.Root, "exits")
		testkit.Must(t, os.WriteFile(bad, []byte("#!/bin/sh\nexit 1\n"), 0o700))
		file := vmFile(t, "qemu: "+bad+"\ncode: "+p.Code+"\nvars: "+p.Vars+"\ndirectory: "+filepath.Join(p.Root, "vms")+"\n")
		for _, off := range []bool{false, true} {
			if qemutest.NoSandbox && !off {
				continue // the sandbox is refused here before anything starts
			}
			line := levels(t, "--vm", file)
			if off {
				line = append(line, "--no-sandbox")
			}
			code, _, stderr := ranServe(t, "", line...)
			if code != 2 || !strings.Contains(stderr, "did not start") || strings.Contains(stderr, "--no-sandbox") == off {
				t.Errorf("--no-sandbox %v: exit %d, stderr %.300q", off, code, stderr)
			}
		}
	})
	t.Run("with --emulate it turns off the sandbox of the emulator and the host, and needs --vm", func(t *testing.T) {
		emulate := func(vm bool) map[string]string {
			set := modelled(map[string]string{"emulate": "bmc", "image": "bmc=image", "no-sandbox": "true"})
			if vm {
				set["vm"] = vmFile(t, "emulator: e\nqemu: q\ndirectory: d\n")
			}
			return set
		}
		cfg, _, _, _, err := settings(env, emulate(true))
		if err != nil || cfg.Host == nil || !cfg.Host.NoSandbox || cfg.Emulate == nil || !cfg.Emulate.NoSandbox {
			t.Errorf("host %+v, emulator %+v, %v; want the sandbox off for both", cfg.Host, cfg.Emulate, err)
		}
		if _, _, _, _, err := settings(env, emulate(false)); exit.Code(err) != 2 ||
			!strings.Contains(fmt.Sprint(err), "--emulate needs --vm") {
			t.Errorf("without --vm: %v", err)
		}
	})
	t.Run("off without --vm says nothing of a VM", func(t *testing.T) {
		if cfg, _, _, _, err := settings(env, modelled(map[string]string{"no-sandbox": "false"})); err != nil || cfg.Host != nil {
			t.Errorf("host %+v, %v", cfg.Host, err)
		}
	})
}
