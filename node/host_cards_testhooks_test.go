// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"encoding/json"
	"errors"
	"net"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/testing/admitted"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/machine/vm"
)

// nic is an interface of the levels machine's system: the members of its body, and where it is under the collection.
type nic struct{ id, body string }

const nicsAt = admitted.LevelsSystem + "/EthernetInterfaces"

// cardedRig is the levels machine, its system listing these interfaces in that order, and a host in a virtual machine.
func cardedRig(t *testing.T, nics ...nic) rig { return paddedRig(t, 0, nics...) }

// paddedRig is cardedRig with pad links before the interfaces to resources that the tree lacks.
func paddedRig(t *testing.T, pad int, nics ...nic) rig {
	t.Helper()
	cfg := identified(t, machines.CraftedNamed(t, "levels", listing(pad, nics...)...))
	cfg.Host = &HostVM{Settings: vm.Settings{QEMU: "program", Memory: 512}, Directory: t.TempDir()}
	return cfg
}

// listing has the levels machine's system list pad links to resources that the tree lacks, and then these interfaces.
func listing(pad int, nics ...nic) []machines.Change {
	var links []string
	for i := range pad {
		links = append(links, nicsAt+"/gone"+strconv.Itoa(i))
	}
	var bodies strings.Builder
	for _, n := range nics {
		links = append(links, nicsAt+"/"+n.id)
		bodies.WriteString("  - path: " + nicsAt + "/" + n.id + "\n    style: bmc\n    allow: GET\n" +
			"    build: EthernetInterface\n    version: v1_12_4\n    body: {Name: Interface, Id: " + n.id + n.body + "}\n")
	}
	return []machines.Change{
		machines.Replace(levelsFile, "      Model: LEVELS-SYSTEM\n", "      Model: LEVELS-SYSTEM\n"+
			"      EthernetInterfaces: {\"@odata.id\": "+nicsAt+"}\n"),
		machines.Replace(levelsFile, "  - path: /redfish/v1/UpdateService\n",
			"  - path: "+nicsAt+"\n    style: bmc\n    allow: GET\n"+
				"    collection: {type: EthernetInterfaceCollection, name: Interfaces, members: ["+
				strings.Join(links, ", ")+"]}\n"+
				bodies.String()+"  - path: /redfish/v1/UpdateService\n")}
}

func mac(last byte) [6]byte { return [6]byte{0x02, 0x00, 0x5e, 0x00, 0x10, last} }

func TestHostCards(t *testing.T) {
	t.Run("T-HOST-050", func(t *testing.T) {
		t.Run("a card for each interface the system lists, in the collection order, with its Id and address", func(t *testing.T) {
			got := openedWith(t, cardedRig(t, nic{"b", `, MACAddress: "02:00:5E:00:10:02"`},
				nic{"a", `, MACAddress: "02:00:5e:00:10:01"`})).Cards
			want := []vm.Card{{ID: "b", MAC: mac(2)}, {ID: "a", MAC: mac(1)}}
			if !slices.Equal(got, want) {
				t.Errorf("cards %+v, want %+v", got, want)
			}
		})
		t.Run("the permanent address is the card's where the interface shows no other, or no valid one", func(t *testing.T) {
			got := openedWith(t, cardedRig(t,
				nic{"p", `, PermanentMACAddress: "02:00:5E:00:10:03"`},
				nic{"q", `, MACAddress: "02:00:5E:00:10:04", PermanentMACAddress: "02:00:5E:00:10:05"`},
				nic{"r", `, MACAddress: "not an address", PermanentMACAddress: "02:00:5E:00:10:06"`})).Cards
			want := []vm.Card{{ID: "p", MAC: mac(3)}, {ID: "q", MAC: mac(4)}, {ID: "r", MAC: mac(6)}}
			if !slices.Equal(got, want) {
				t.Errorf("cards %+v, want %+v", got, want)
			}
		})
		t.Run("an interface that is absent, or has no valid unicast address, or repeats one, is left out", func(t *testing.T) {
			got := openedWith(t, cardedRig(t,
				nic{"first", `, MACAddress: "02:00:5E:00:10:01"`},
				nic{"absent", `, MACAddress: "02:00:5E:00:10:02", Status: {State: Absent}`},
				nic{"none", ""},
				nic{"multicast", `, MACAddress: "03:00:5E:00:10:03"`},
				nic{"zero", `, MACAddress: "00:00:00:00:00:00"`},
				nic{"short", `, MACAddress: "02:00:5E:00:10"`},
				nic{"long", `, MACAddress: "02:00:5E:00:10:01:02:03"`},
				nic{"repeat", `, MACAddress: "02:00:5e:00:10:01", PermanentMACAddress: "02:00:5E:00:10:09"`},
				nic{"last", `, MACAddress: "02:00:5E:00:10:07"`})).Cards
			want := []vm.Card{{ID: "first", MAC: mac(1)}, {ID: "last", MAC: mac(7)}}
			if !slices.Equal(got, want) {
				t.Errorf("cards %+v, want %+v", got, want)
			}
		})
		t.Run("as many links as are followed are read, and no more", func(t *testing.T) {
			for pad, want := range map[int]int{maxLinks - 1: 1, maxLinks: 0} {
				got := openedWith(t, paddedRig(t, pad, nic{"x", `, MACAddress: "02:00:5E:00:10:01"`})).Cards
				if real := slices.ContainsFunc(got, func(c vm.Card) bool { return c.ID == "x" }); real != (want == 1) {
					t.Errorf("after %d links the interface is a card = %v, want %v", pad, real, want == 1)
				}
			}
		})
		t.Run("a system that shows none has one card, its address the default's plus the node's number", func(t *testing.T) {
			fs := hostsFaked(t)
			replicasOf(t, hostCfg(t), "lab")
			got := fs.opened()
			if len(got) != 2 {
				t.Fatalf("opened %d hosts", len(got))
			}
			for i, f := range got {
				want := []vm.Card{{MAC: [6]byte{0x52, 0x54, 0, 0x12, 0x34, byte(0x55 + i + 1)}}}
				if !slices.Equal(f.cfg.Cards, want) {
					t.Errorf("node %d: cards %+v, want %+v", i+1, f.cfg.Cards, want)
				}
			}
		})
		t.Run("a system whose interfaces all fail has the default card too", func(t *testing.T) {
			got := openedWith(t, cardedRig(t, nic{"none", ""}, nic{"zero", `, MACAddress: "00:00:00:00:00:00"`})).Cards
			if want := []vm.Card{{MAC: [6]byte{0x52, 0x54, 0, 0x12, 0x34, 0x56}}}; !slices.Equal(got, want) {
				t.Errorf("cards %+v, want %+v", got, want)
			}
		})
		t.Run("each replica has the addresses its own tree serves", func(t *testing.T) {
			fs := hostsFaked(t)
			nodes := replicasOf(t, cardedRig(t, nic{"1", `, MACAddress: "02:00:5E:00:10:01"`},
				nic{"2", `, MACAddress: "02:00:5E:00:10:02"`}), "lab")
			got := fs.opened()
			if len(got) != 2 {
				t.Fatalf("opened %d hosts", len(got))
			}
			for i, r := range nodes {
				var served []vm.Card
				for _, id := range []string{"1", "2"} {
					var body struct{ MACAddress string }
					testkit.Must(t, json.Unmarshal(r.Fetch(t, "GET", nicsAt+"/"+id).Body, &body))
					hw, err := net.ParseMAC(body.MACAddress)
					testkit.Must(t, err)
					served = append(served, vm.Card{ID: id, MAC: [6]byte(hw)})
				}
				if !slices.Equal(got[i].cfg.Cards, served) {
					t.Errorf("replica %d serves %+v and its VM was given %+v", i+1, served, got[i].cfg.Cards)
				}
			}
			for _, c := range got[0].cfg.Cards {
				if slices.ContainsFunc(got[1].cfg.Cards, func(o vm.Card) bool { return o.MAC == c.MAC }) {
					t.Errorf("the replicas share the address %x", c.MAC)
				}
			}
		})
	})
}

func TestHostNetwork(t *testing.T) {
	t.Run("a node given no network gives its VM none", func(t *testing.T) {
		if got := openedWith(t, hostCfg(t)).Network; got != nil {
			t.Errorf("network %+v", got)
		}
	})
	t.Run("each node's VM has the network with its own number in the tap's name, the settings left alone", func(t *testing.T) {
		cfg := hostCfg(t)
		cfg.Host.Network = &vm.Network{Tap: "tap%n", HTTP: ""}
		fs := hostsFaked(t)
		replicasOf(t, cfg, "lab")
		got := fs.opened()
		if len(got) != 2 || got[0].cfg.Network == nil || got[1].cfg.Network == nil {
			t.Fatalf("opened %+v", got)
		}
		if a, b := got[0].cfg.Network.Tap, got[1].cfg.Network.Tap; a != "tap1" || b != "tap2" {
			t.Errorf("the taps are %q and %q", a, b)
		}
		if cfg.Host.Network.Tap != "tap%n" {
			t.Errorf("the settings now name the tap %q", cfg.Host.Network.Tap)
		}
	})
	t.Run("the rest of the network goes to the VM as it is", func(t *testing.T) {
		cfg := hostCfg(t)
		cfg.Host.Network = &vm.Network{TFTP: "/srv", Bootfile: "b.efi", HTTP: "http://192.0.2.1/b"}
		if got := openedWith(t, cfg).Network; got == nil || *got != *cfg.Host.Network {
			t.Errorf("network %+v, want %+v", got, cfg.Host.Network)
		}
	})
}

// The settings say where a card leads by the Id of the interface that it stands for, whatever its place among the cards.
func TestHostCardNetworks(t *testing.T) {
	two := func(t *testing.T) rig {
		return cardedRig(t, nic{"b", `, MACAddress: "02:00:5E:00:10:02"`}, nic{"a", `, MACAddress: "02:00:5E:00:10:01"`})
	}
	t.Run("T-HOST-084", func(t *testing.T) {
		cfg := two(t)
		cfg.Host.Cards = map[string]vm.Network{"a": {Socket: "/r/n%n-a", Peer: "/r/sw-%n", Speed: 25000}}
		cfg.Host.Slots = vm.Slots{3: {Socket: "/r/n%n-slot"}}
		fs := hostsFaked(t)
		replicasOf(t, cfg, "lab")
		got := fs.opened()
		if len(got) != 2 {
			t.Fatalf("opened %d hosts", len(got))
		}
		for i, f := range got {
			n := strconv.Itoa(i + 1)
			cards := f.cfg.Cards
			if len(cards) != 2 || cards[0].ID != "b" || cards[0].Network != nil || cards[1].Network == nil ||
				*cards[1].Network != (vm.Network{Socket: "/r/n" + n + "-a", Peer: "/r/sw-" + n, Speed: 25000}) {
				t.Errorf("node %s: cards %+v", n, cards)
			}
			if got := f.cfg.Slots; len(got) != 1 || got[3].Socket != "/r/n"+n+"-slot" {
				t.Errorf("node %s: slots %v", n, got)
			}
		}
	})
	t.Run("a card that the computer does not have refuses the start, named", func(t *testing.T) {
		cfg := two(t)
		cfg.Host.Cards = map[string]vm.Network{"a": {}, "c": {}}
		hostsFaked(t)
		_, err := cfg.New(t, clock.NewDriven(epoch))
		if bad, ok := errors.AsType[*CardError](err); !ok || bad.Port != "c" || !errors.Is(err, ErrHost) {
			t.Errorf("the start: %v", err)
		}
	})
}

// A slot names a part of the machine, which the node looks for before it opens the host.
func TestHostSlotParts(t *testing.T) {
	cfg := levelRig(t, "counted")
	cfg.Host = hostCfg(t).Host
	for part, known := range map[string]bool{"card1": true, "card9": false, "host": false} {
		cfg.Host.Slots = vm.Slots{1: {Socket: "/r/a"}, 2: {Socket: "/r/b", Part: part}}
		fs := hostsFaked(t)
		_, err := cfg.New(t, clock.NewDriven(epoch))
		bad, refused := errors.AsType[*PartError](err)
		if known != (err == nil) || refused == known || refused && (*bad != PartError{Slot: 2, Part: part} ||
			!errors.Is(err, ErrHost)) {
			t.Errorf("%s: the start: %v", part, err)
		}
		if got := len(fs.opened()); got != 0 != known {
			t.Errorf("%s: %d hosts were opened", part, got)
		}
	}
}

// What another program has of the guest goes to the VM with the node's number in its paths.
func TestHostOfAnotherProgram(t *testing.T) {
	cfg := cardedRig(t, nic{"a", `, MACAddress: "02:00:5e:00:10:01"`})
	cfg.Host.Console, cfg.Host.Orders = "/r/%n.console", "/r/%n.orders"
	cfg.Host.Unlisted = []vm.Card{{MAC: mac(9), Network: &vm.Network{Socket: "/r/%n.net", Peer: "/r/%n.far"}}}
	cfg.Host.Ports = []vm.Port{{Name: "a", Socket: "/r/%n.a"}}
	got := openedWith(t, cfg)
	if got.Console != "/r/1.console" || got.Orders != "/r/1.orders" {
		t.Errorf("the console is at %q and the orders at %q", got.Console, got.Orders)
	}
	if len(got.Ports) != 1 || got.Ports[0] != (vm.Port{Name: "a", Socket: "/r/1.a"}) {
		t.Errorf("the ports are %+v", got.Ports)
	}
	if len(got.Cards) != 1 || len(got.Unlisted) != 1 || got.Unlisted[0].MAC != mac(9) ||
		*got.Unlisted[0].Network != (vm.Network{Socket: "/r/1.net", Peer: "/r/1.far"}) {
		t.Errorf("the cards are %+v, and the unlisted ones %+v", got.Cards, got.Unlisted)
	}
}
