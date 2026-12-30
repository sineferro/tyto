// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/emulated"
	"github.com/sineferro/tyto/internal/qemu/qemutest"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/operator"
	surf "github.com/sineferro/tyto/view/life"
)

const (
	emuNIC  = emuNICs + "/eth0"
	firstAt = "02:00:5E:00:20:01"
	nextAt  = "02:00:5E:00:40:01"
	relNIC  = "/redfish/v1/Managers/Board_0/EthernetInterfaces/eth0"
)

// cardsOf are the addresses of the network cards that the emulator f was started with.
func cardsOf(f *qemutest.Proc) (out []string) {
	for _, a := range f.Args {
		if _, hw, is := strings.Cut(a, "macaddr="); is {
			out = append(out, strings.ToUpper(hw))
		}
	}
	return out
}

func toldNumbers(t *testing.T, n *Node) operator.Numbers {
	t.Helper()
	return adminRead[operator.Numbers](t, n, "machine/identity")
}

// waitsFor is the numbers' member of an address of controller id that waits.
func waitsFor(id, path string) map[string]map[string][]string {
	return map[string]map[string][]string{id: {path: {"mac"}}}
}

// boardNIC gives the relay machine's HMC a network interface named eth0.
func boardNIC() []machines.Change {
	const file, dir = "machines/relay.yaml", "/redfish/v1/Managers/Board_0/EthernetInterfaces"
	const entry = "  - when: [\"!early\"]\n    path: "
	return []machines.Change{machines.Replace(file, "body: {Name: Board_0, ManagerType: BMC, FirmwareVersion: SAT-L1}\n",
		"body: {Name: Board_0, ManagerType: BMC, FirmwareVersion: SAT-L1, EthernetInterfaces: {\"@odata.id\": "+dir+"}}\n"+
			entry+dir+"\n    style: relay\n    allow: GET\n"+
			"    collection: {type: EthernetInterfaceCollection, name: Interfaces, members: ["+dir+"/eth0]}\n"+
			entry+dir+"/eth0\n    style: relay\n    allow: GET\n    build: EthernetInterface\n    version: v1_12_4\n"+
			"    body: {Name: Interface, Id: eth0, MACAddress: \""+firstAt+"\"}\n")}
}

// The address of a port of the board is the machine's at once and the firmware's from the controller's next start, whoever
// makes it start, and what waits is told until then.
func TestEmulatedAddressGiven(t *testing.T) {
	t.Parallel()
	for name, starts := range map[string]func(*testing.T, *emuNode, *qemutest.Proc){
		"the operator's reset": func(t *testing.T, e *emuNode, _ *qemutest.Proc) {
			adminWant(t, e.n, 204, "POST", "/admin/v1/controller/reset", bmcBody)
		},
		"the operator's reset to factory": func(t *testing.T, e *emuNode, _ *qemutest.Proc) {
			adminWant(t, e.n, 204, "POST", "/admin/v1/controller/factory-default", bmcBody)
		},
		"a cycle of the AC": func(t *testing.T, e *emuNode, _ *qemutest.Proc) { operated(t, e.n, "ac-cycle", hostBody) },
		"the firmware's own reset": func(_ *testing.T, _ *emuNode, f *qemutest.Proc) {
			f.FirmwareReset()
		},
	} {
		t.Run(name, func(t *testing.T) {
			cfg, p := emuRig(t, true, emuManager()...)
			e, f := emuUp(t, cfg, p)
			if got := toldNumbers(t, e.n); got.Resources[emuNIC]["mac"] != firstAt || got.Waiting != nil {
				t.Fatalf("the numbers of the start are %+v", got)
			}
			code, body := adminSend(t, e.n, "PATCH", identityAt, ofResource(emuNIC, "mac", nextAt))
			want := `{"resources":{"` + emuNIC + `":{"mac":"` + nextAt + `"}},` +
				`"waiting":{"bmc":{"` + emuNIC + `":["mac"]}}}` + "\n"
			if code != 200 || body != want {
				t.Fatalf("PATCH = %d %s, want %s", code, body, want)
			}
			if v, _ := e.n.Machine().View().Value(statekey.Quantity(emuNIC + "#/MACAddress")); v.Text != nextAt {
				t.Errorf("the machine holds %q", v.Text)
			}
			told := toldNumbers(t, e.n)
			if told.Resources[emuNIC]["mac"] != nextAt || !reflect.DeepEqual(told.Waiting, waitsFor("bmc", emuNIC)) {
				t.Errorf("the numbers told are %+v", told)
			}
			f.Sync()
			if !f.Alive() || len(p.Procs) > 0 {
				t.Fatal("the change alone ended the firmware or started it")
			}
			starts(t, e, f)
			again := e.run(t)
			if got := cardsOf(again); len(got) != 2 || got[0] != nextAt {
				t.Errorf("the firmware's network cards have %q", got)
			}
			if env := envOf(t, emuDir(cfg, 1)); env["ethaddr"] != strings.ToLower(nextAt) {
				t.Errorf("the boot environment has %q", env["ethaddr"])
			}
			if got := toldNumbers(t, e.n); got.Resources[emuNIC]["mac"] != nextAt || got.Waiting != nil {
				t.Errorf("after the start the numbers are %+v", got)
			}
		})
	}
	t.Run("an address given back does not wait, and a reset is the process's own", func(t *testing.T) {
		cfg, p := emuRig(t, true, emuManager()...)
		e, f := emuUp(t, cfg, p)
		for _, hw := range []string{nextAt, firstAt} {
			adminWant(t, e.n, 200, "PATCH", identityAt, ofResource(emuNIC, "mac", hw))
		}
		if got := toldNumbers(t, e.n).Waiting; got != nil {
			t.Errorf("%v wait", got)
		}
		adminWant(t, e.n, 204, "POST", "/admin/v1/controller/reset", bmcBody)
		f.Await("system_reset")
	})
	t.Run("what GET tells may be sent back", func(t *testing.T) {
		cfg, p := emuRig(t, true, emuManager()...)
		e, _ := emuUp(t, cfg, p)
		adminWant(t, e.n, 200, "PATCH", identityAt, ofResource(emuNIC, "mac", nextAt))
		all := adminOf(t, e.n, "GET", identityAt)
		if code, got := adminSend(t, e.n, "PATCH", identityAt, all); code != 200 || !strings.Contains(got, `"waiting":{"bmc":`) {
			t.Errorf("PATCH %s = %d %s", all, code, got)
		}
	})
}

// The node reaches a firmware that was started again with another address, and answers for none of the one before it until then.
func TestEmulatedReachedAfterNewAddress(t *testing.T) {
	t.Parallel()
	cfg, p := emuRig(t, true, emuManager()...)
	e, _ := emuUp(t, cfg, p)
	b := e.n.bmc.(*emulatedBMC)
	serve := func(says string) *httptest.Server {
		ln, err := net.Listen("unix", b.Emulator().Addr().String())
		testkit.Must(t, err)
		s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, says)
		}))
		s.Listener = ln
		s.StartTLS()
		return s
	}
	ready := func() {
		e.n.opmu.Lock()
		run := b.Run()
		e.n.opmu.Unlock()
		b.Word(emulated.Word{Kind: emulated.Ready, Run: run})
	}
	r := &replay{Replay: nodetest.ReplayAt(t, e.n.RedfishAddr().String()), n: e.n}
	first := serve("first")
	ready()
	if got := r.Fetch(t, "GET", "/redfish/v1/"); string(got.Body) != "first" {
		t.Fatalf("the firmware answered %d %s", got.Status, got.Body)
	}
	adminWant(t, e.n, 200, "PATCH", identityAt, ofResource(emuNIC, "mac", nextAt))
	first.Close()
	adminWant(t, e.n, 204, "POST", "/admin/v1/controller/reset", bmcBody)
	if got := b.Surface().Status().State; got == surf.Up {
		t.Error("the service is up while the firmware starts again")
	}
	e.run(t)
	second := serve("second")
	defer second.Close()
	ready()
	if got := r.Fetch(t, "GET", "/redfish/v1/"); string(got.Body) != "second" {
		t.Errorf("after the start the firmware answered %d %s", got.Status, got.Body)
	}
}

// A number that a FRU inventory device in an EEPROM of the board has is taken, the EEPROM has it at once, and it waits for
// nothing.
func TestEmulatedNumberInEEPROM(t *testing.T) {
	t.Parallel()
	const partNumber = "SYN-PRT-0077"
	e, c := partsRig(t, "4KiB")
	eeprom := c.Parts()[1].Device
	if told := toldNumbers(t, e.n).Resources; told[countedBox]["part-number"] == "" {
		t.Errorf("the numbers told are %v", told)
	}
	code, got := adminSend(t, e.n, "PATCH", identityAt, ofResource(countedBox, "part-number", partNumber))
	if code != 200 || strings.Contains(got, "waiting") {
		t.Fatalf("PATCH = %d %s", code, got)
	}
	partsSettle(t, "the EEPROM with the number", func() bool {
		return strings.Contains(string(readOf(eeprom, []byte{0, 0}, 512)), partNumber)
	})
	adminWant(t, e.n, 200, "PATCH", identityAt, ofResource(countedBox, "serial", "SYN-CHS-0077"))
	partsSettle(t, "the EEPROM with a part's number", func() bool {
		return strings.Contains(string(readOf(eeprom, []byte{0, 0}, 512)), "SYN-CHS-0077")
	})
	adminWant(t, e.n, 204, "POST", replaceAt, `{"component":"chassis","serial":"SYN-CHS-0078"}`)
	partsSettle(t, "the EEPROM with the number of the part that took its place", func() bool {
		return strings.Contains(string(readOf(eeprom, []byte{0, 0}, 512)), "SYN-CHS-0078")
	})
}

// What is on the mainboard or a part of the machine is its own whoever tells it: it is taken, told, and the computer's at its
// next start. A number that the controller brings with it, and that no place of its board gives, is the firmware's.
func TestEmulatedNumbersOfTheMachine(t *testing.T) {
	const uuid, port = "5e0c7a51-6d3e-4f82-9a17-c45e08d1f36b", boardNICs + "/1"
	stated := map[string]map[string]string{countedOne: {"serial": "SYN-SYS-0077", "uuid": uuid},
		countedBox: {"serial": "SYN-CHS-0077"}, port: {"mac": nextAt},
		cardAt: {"serial": "SYN-CRD-0077", "part-number": "CRD-77"}}
	is := func(t *testing.T, n *Node) {
		t.Helper()
		got := toldNumbers(t, n)
		for _, at := range []string{countedOne, port} {
			if !maps.Equal(got.Resources[at], stated[at]) {
				t.Errorf("%s has %v, want %v", at, got.Resources[at], stated[at])
			}
		}
		if got.Parts["card1"]["serial"] != "SYN-CRD-0077" || got.Parts["chassis"]["serial"] != "SYN-CHS-0077" ||
			got.Resources[cardAt]["part-number"] != "CRD-77" || got.Waiting != nil {
			t.Errorf("the numbers told are %+v", got)
		}
		if _, told := got.Resources[bmcNIC]; told {
			t.Error("an address that the firmware has of its own is told")
		}
		asIdentity(t, "beside the firmware", n)
		if id := n.hostIdentity(); id.Serial != "SYN-SYS-0077" || id.UUID != uuid {
			t.Errorf("the computer is %+v", id)
		}
		if got, ok := n.cardAddress("1"); !ok || got != [6]byte{0x02, 0, 0x5e, 0, 0x40, 0x01} {
			t.Errorf("its network card has %x, %t", got, ok)
		}
	}
	t.Run("given", func(t *testing.T) {
		e, _ := partsRig(t, "4KiB", boarded()...)
		body, err := json.Marshal(operator.Numbers{Resources: stated})
		testkit.Must(t, err)
		adminWant(t, e.n, 200, "PATCH", identityAt, string(body))
		is(t, e.n)
		for name, c := range map[string]struct {
			body string
			code int
			want string
		}{
			"the BMC's own": {ofResource(bmcNIC, "mac", nextAt), 409,
				`{"reason":"emulated-own-number","resource":"` + bmcNIC + `","name":"mac"}` + "\n"},
			"one that is none": {ofResource(bmcNIC, "uuid", uuid), 400,
				`{"reason":"invalid","resource":"` + bmcNIC + `","name":"uuid"}` + "\n"},
		} {
			if code, got := adminSend(t, e.n, "PATCH", identityAt, c.body); code != c.code || got != c.want {
				t.Errorf("%s: PATCH = %d %s, want %d %s", name, code, got, c.code, c.want)
			}
		}
	})
	t.Run("stated for the start", func(t *testing.T) {
		cfg, _ := partsConfig(t, "4KiB", boarded()...)
		nodes, err := cfg.Bind(t, Replicas{Count: 1, Stated: given{1: stated}}, clock.NewDriven(epoch))
		testkit.Must(t, err)
		nodetest.Serving(t, nodes[0])
		is(t, nodes[0])
		nodes, err = cfg.Bind(t, Replicas{Count: 1, Stated: given{1: {bmcNIC: {"mac": nextAt}}}}, clock.NewDriven(epoch))
		closeAll(nodes)
		if !errors.Is(err, ErrOwn) {
			t.Errorf("an address of the BMC's own = %v", err)
		}
	})
}

// An HMC that is emulated has the address of its interface, in the same way.
func TestEmulatedAddressOfHMC(t *testing.T) {
	t.Parallel()
	cfg, p := hmcRig(t, true, boardNIC()...)
	e, procs := hmcUp(t, cfg, p, 2)
	if got := cardsOf(procs["hmc"]); got[0] != firstAt {
		t.Errorf("the HMC's network cards have %q", got)
	}
	adminWant(t, e.n, 200, "PATCH", identityAt, ofResource(relNIC, "mac", nextAt))
	if got := toldNumbers(t, e.n).Waiting; !reflect.DeepEqual(got, waitsFor("hmc", relNIC)) {
		t.Errorf("%v wait", got)
	}
	adminWant(t, e.n, 204, "POST", "/admin/v1/controller/reset", bmcBody)
	procs["bmc"].Await("system_reset")
	adminWant(t, e.n, 204, "POST", "/admin/v1/controller/reset", hmcBody)
	again := e.run(t)
	if got := cardsOf(again); filepath.Base(again.Dir) != "hmc" || got[0] != nextAt || toldNumbers(t, e.n).Waiting != nil {
		t.Errorf("%s started again with %q", again.Dir, got)
	}
}

// An address stated for the start is that of the firmware's first start, and one that its board has no place for stops the start.
func TestEmulatedStated(t *testing.T) {
	bound := func(t *testing.T, resources map[string]map[string]string, more ...machines.Change) (rig, *qemutest.Program, []*Node,
		error) {
		t.Helper()
		cfg, p := emuRig(t, true, append(emuManager(), more...)...)
		nodes, err := cfg.Bind(t, Replicas{Count: 1, Stated: given{1: resources}}, clock.NewDriven(epoch))
		return cfg, p, nodes, err
	}
	t.Run("an address", func(t *testing.T) {
		cfg, p, nodes, err := bound(t, map[string]map[string]string{emuNIC: {"mac": nextAt}})
		testkit.Must(t, err)
		p.Next() // the proof
		nodetest.Serving(t, nodes[0])
		f := p.Next()
		f.Await("cont")
		if got := cardsOf(f); got[0] != nextAt || envOf(t, emuDir(cfg, 1))["ethaddr"] != strings.ToLower(nextAt) {
			t.Errorf("the firmware starts with %q", got)
		}
		if got := toldNumbers(t, nodes[0]); got.Resources[emuNIC]["mac"] != nextAt || got.Waiting != nil {
			t.Errorf("the numbers are %+v", got)
		}
	})
	t.Run("a number of the firmware's own", func(t *testing.T) {
		const at = "/redfish/v1/Managers/BMC"
		_, p, nodes, err := bound(t, map[string]map[string]string{at: {"uuid": "5e0c7a51-6d3e-4f82-9a17-c45e08d1f36b"}},
			machines.Replace(levelsFile, "Id: BMC, ManagerType: BMC,", "Id: BMC, ManagerType: BMC, UUID: "+unitUUID+","))
		closeAll(nodes)
		stated, ok := errors.AsType[*StatedError](err)
		if !ok || !errors.Is(err, ErrOwn) || !strings.HasPrefix(stated.Error(), `node 1, "`+at+`", "uuid": `) ||
			strings.Contains(err.Error(), "5e0c") {
			t.Errorf("the start = %v", err)
		}
		if len(p.Procs) != 0 {
			t.Error("an emulator ran")
		}
	})
}

// A port whose address was a placeholder, and was then given one, has another with another controller.
func TestEmulatedPlaceholderReplaced(t *testing.T) {
	t.Parallel()
	for name, given := range map[string]bool{"given an address": true, "given none": false} {
		t.Run(name, func(t *testing.T) {
			cfg, p := emuRig(t, true, append(emuManager(), machines.Replace(levelsFile, firstAt, noMAC))...)
			e, f := emuUp(t, cfg, p)
			was := cardsOf(f)[0]
			if given {
				adminWant(t, e.n, 200, "PATCH", identityAt, ofResource(emuNIC, "mac", nextAt))
				was = nextAt
			}
			adminWant(t, e.n, 204, "POST", replaceAt, theBMC)
			card, shown := cardsOf(e.run(t))[0], toldNumbers(t, e.n).Resources[emuNIC]["mac"]
			if card == was || card == noMAC {
				t.Errorf("the new one's card has %s, after %s", card, was)
			}
			if given && (shown != card || !strings.HasPrefix(card, drawnMAC)) || !given && shown != noMAC {
				t.Errorf("the machine shows %s, and the card has %s", shown, card)
			}
		})
	}
}
