// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/libhootl/qemu/devices/pldm"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/emulated"
	"github.com/sineferro/tyto/internal/qemu/qemutest"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/nodeapi"
	"github.com/sineferro/tyto/nodeapi/bodies"
	surf "github.com/sineferro/tyto/view/life"
)

const (
	resetAt   = "/admin/v1/controller/reset"
	factoryAt = "/admin/v1/controller/factory-default"
	drawnMAC  = "02:5A:5A:"
)

func bootFlash(cfg rig, node int) string { return filepath.Join(emuDir(cfg, node), "flash0.img") }

// marks has the firmware of a controller write to its own boot flash, and marked says whether it holds that.
func marks(t *testing.T, flash string) {
	t.Helper()
	b, err := os.ReadFile(flash)
	testkit.Must(t, err)
	b[markedAt] = markedWas
	testkit.Must(t, os.WriteFile(flash, b, 0o600))
}

func marked(t *testing.T, flash string) bool {
	t.Helper()
	b, err := os.ReadFile(flash)
	testkit.Must(t, err)
	return b[markedAt] == markedWas
}

// computerRuns fails the test unless the computer is on and was neither reset nor turned off since the start.
func computerRuns(t *testing.T, what string, n *Node, was map[string]string) {
	t.Helper()
	_, now := machineHolds(t, n)
	resets := statekey.Region("host", statekey.Resets).String()
	if now["host.power"] != statekey.PowerOn || now[resets] != was[resets] {
		t.Errorf("%s: the computer is %s after %s resets, want it on after %s", what, now["host.power"], now[resets], was[resets])
	}
}

// nothingRuns fails the test if the emulator of n's BMC runs or was started. The controller takes its orders in the order they
// came: once it has closed, what was asked of it before is done.
func nothingRuns(t *testing.T, e *emuNode) {
	t.Helper()
	b := e.n.bmc.(*emulatedBMC)
	if b.Surface().Status().State == surf.Up {
		t.Error("a controller that is out answers")
	}
	e.stop()
	if len(e.p.Procs) > 0 {
		t.Error("the emulator was started while the controller is out")
	}
}

// Out of the machine the controller runs nothing, whatever else is done, and the computer runs on.
func TestEmulatedOutStaysOut(t *testing.T) {
	t.Parallel()
	dark := func(t *testing.T, n *Node) {
		t.Helper()
		for _, at := range []string{resetAt, factoryAt} {
			adminWant(t, n, 409, "POST", at, bmcBody, "absent")
		}
	}
	for name, act := range map[string]func(*testing.T, *emuNode){
		"nothing else": func(*testing.T, *emuNode) {},
		"a reset":      func(t *testing.T, e *emuNode) { dark(t, e.n) },
		"a scheduled reset": func(t *testing.T, e *emuNode) {
			adminWant(t, e.n, 200, "POST", "/admin/v1/schedule/add", `{"after":"0s","act":"controller-reset","body":`+bmcBody+`}`)
			rows := e.n.sched.List().Entries
			if last := rows[len(rows)-1]; last.State != nodeapi.Failed || last.Reason != "absent" {
				t.Errorf("the scheduled reset is %s for %q", last.State, last.Reason)
			}
		},
		"an AC cycle": func(t *testing.T, e *emuNode) { operated(t, e.n, "ac-cycle", hostBody) },
		"a loss of AC and its return": func(t *testing.T, e *emuNode) {
			operated(t, e.n, "ac-loss", feedA)
			dark(t, e.n)
			operated(t, e.n, "ac-restore", feedA)
		},
		"a word of the run that was stopped": func(_ *testing.T, e *emuNode) {
			e.n.bmc.(*emulatedBMC).Word(emulated.Word{Kind: emulated.Ready, Run: 1})
		},
	} {
		t.Run(name, func(t *testing.T) {
			cfg, p := emuRig(t, true)
			e, f := emuUp(t, cfg, p)
			_, was := machineHolds(t, e.n)
			marks(t, bootFlash(cfg, 1))
			b := e.n.bmc.(*emulatedBMC)
			b.Word(emulated.Word{Kind: emulated.Ready, Run: e.startedRun()})
			if got := b.Surface().Status().State; got != surf.Up {
				t.Fatalf("the service is %s", got)
			}
			adminWant(t, e.n, 204, "POST", removeAt, theBMC)
			processGone(t, f)
			computerRuns(t, "taken out", e.n, was)
			act(t, e)
			nothingRuns(t, e)
			if !marked(t, bootFlash(cfg, 1)) {
				t.Error("the boot flash of the one taken out changed")
			}
		})
	}
	t.Run("a move to another level and a restart of the node's controllers after a panic", func(t *testing.T) {
		e, f, _ := heldRig(t, nil)
		adminWant(t, e.n, 204, "POST", removeAt, theBMC)
		processGone(t, f)
		adminWant(t, e.n, 409, "POST", "/admin/v1/level", `{"bundle":"b2"}`, "bmc-emulated-simulated")
		testkit.Must(t, e.n.level("b2"))
		if !e.n.model.m.Out("bmc") {
			t.Error("the move put it back in")
		}
		number := e.n.lifeNow().number
		e.n.crashNow("test")
		for deadline := time.Now().Add(failsafe); e.n.lifeNow().number == number; runtime.Gosched() {
			if time.Now().After(deadline) {
				t.Fatal("the node did not start again")
			}
		}
		nothingRuns(t, e)
	})
	t.Run("a node that starts again has it in, with its flash as it left it", func(t *testing.T) {
		cfg, p := emuRig(t, true)
		e, f := emuUp(t, cfg, p)
		marks(t, bootFlash(cfg, 1))
		adminWant(t, e.n, 204, "POST", removeAt, theBMC)
		processGone(t, f)
		e.stop()
		emuUp(t, cfg, p)
		if !marked(t, bootFlash(cfg, 1)) {
			t.Error("the boot flash changed")
		}
	})
}

// What the controller was writing into a part is cut as it goes out, and what the part holds already stays.
func TestEmulatedOutCutsUpdate(t *testing.T) {
	t.Parallel()
	for _, at := range []string{removeAt, reseatAt, replaceAt} {
		for rule, want := range map[string]pldm.State{
			"{realisedBy: host-reset, applyFor: 30s}": {Active: "3.0", FellBack: true, Methods: 1 << 3},
			"{realisedBy: host-reset}":                {Active: "3.0", Pending: "3.1", Methods: 1 << 3},
		} {
			t.Run(at+" "+rule, func(t *testing.T) {
				e, _, d := partFlashed(t, rule)
				adminWant(t, e.n, 204, "POST", at, theBMC)
				if got := d.State(); got != want {
					t.Errorf("the part holds %+v, want %+v", got, want)
				}
			})
		}
	}
}

// The same controller put back has its flash and its address, and the computer ran on.
func TestEmulatedBackIn(t *testing.T) {
	t.Parallel()
	for name, acts := range map[string][]string{"taken out and put back": {removeAt, reseatAt}, "reseated in one": {reseatAt}} {
		t.Run(name, func(t *testing.T) {
			cfg, p := emuRig(t, true, emuManager()...)
			e, f := emuUp(t, cfg, p)
			_, was := machineHolds(t, e.n)
			marks(t, bootFlash(cfg, 1))
			for _, at := range acts {
				adminWant(t, e.n, 204, "POST", at, theBMC)
			}
			processGone(t, f)
			again := e.run(t)
			if !marked(t, bootFlash(cfg, 1)) || cardsOf(again)[0] != firstAt {
				t.Errorf("it is back with the card %q, its flash as it was: %t", cardsOf(again), marked(t, bootFlash(cfg, 1)))
			}
			computerRuns(t, name, e.n, was)
			adminWant(t, e.n, 204, "POST", resetAt, bmcBody)
			again.Await("system_reset")
		})
	}
}

// Another controller starts from the image with numbers of its own, whatever the one before had been given.
func TestEmulatedReplaced(t *testing.T) {
	t.Parallel()
	shown := func(n *Node) string { return toldNumbers(t, n).Resources[emuNIC]["mac"] }
	fresh := func(t *testing.T, cfg rig, f *qemutest.Proc, mac string) {
		t.Helper()
		if got := cardsOf(f)[0]; got != mac {
			t.Errorf("its card has %s, and the machine shows %s", got, mac)
		}
		if got := envOf(t, emuDir(cfg, 1))["ethaddr"]; got != strings.ToLower(mac) {
			t.Errorf("its boot environment has %s, want %s", got, mac)
		}
		if marked(t, bootFlash(cfg, 1)) {
			t.Error("its boot flash holds what the one before wrote")
		}
	}
	for name, before := range map[string]func(*testing.T, *emuNode, *qemutest.Proc){
		"while it runs": func(*testing.T, *emuNode, *qemutest.Proc) {},
		"once it is out": func(t *testing.T, e *emuNode, f *qemutest.Proc) {
			adminWant(t, e.n, 204, "POST", removeAt, theBMC)
			processGone(t, f)
		},
		"once its address was changed": func(t *testing.T, e *emuNode, _ *qemutest.Proc) {
			adminWant(t, e.n, 200, "PATCH", identityAt, ofResource(emuNIC, "mac", nextAt))
		},
		"once it was lost": func(t *testing.T, e *emuNode, f *qemutest.Proc) {
			f.Die()
			awaitFailures(t, e.n, 1)
		},
	} {
		t.Run(name, func(t *testing.T) {
			cfg, p := emuRig(t, true, emuManager()...)
			e, f := emuUp(t, cfg, p)
			_, was := machineHolds(t, e.n)
			marks(t, bootFlash(cfg, 1))
			before(t, e, f)
			seq := adminRead[bodies.MachineState](t, e.n, "machine").Seq
			adminWant(t, e.n, 204, "POST", replaceAt, theBMC)
			processGone(t, f)
			again := e.run(t)
			mac := shown(e.n)
			if !strings.HasPrefix(mac, drawnMAC) {
				t.Errorf("the new one has the address %s", mac)
			}
			fresh(t, cfg, again, mac)
			computerRuns(t, name, e.n, was)
			if got := toldNumbers(t, e.n).Waiting; got != nil {
				t.Errorf("%v wait", got)
			}
			told := map[string]string{}
			for _, c := range adminRead[bodies.MachineChanges](t, e.n, fmt.Sprintf("machine/changes?after=%d", seq)).Changes {
				if c.Value != nil {
					told[c.Key] = *c.Value
				}
			}
			if told["q:"+emuNIC+"#/MACAddress"] != mac || told[statekey.Serial("bmc").String()] == "" {
				t.Errorf("the changes tell %v", told)
			}
		})
	}
	t.Run("with AC off it starts with AC, and its address waits until then", func(t *testing.T) {
		cfg, p := emuRig(t, true, emuManager()...)
		e, f := emuUp(t, cfg, p)
		marks(t, bootFlash(cfg, 1))
		operated(t, e.n, "ac-loss", feedA)
		processGone(t, f)
		adminWant(t, e.n, 204, "POST", replaceAt, theBMC)
		if got := toldNumbers(t, e.n).Waiting; !reflect.DeepEqual(got, waitsFor("bmc", emuNIC)) {
			t.Errorf("%v wait", got)
		}
		operated(t, e.n, "ac-restore", feedA)
		fresh(t, cfg, e.run(t), shown(e.n))
	})
	t.Run("the numbers stated are its own, and the first one's serial number brings the first's back and not its content",
		func(t *testing.T) {
			const manager = "/redfish/v1/Managers/BMC"
			cfg, p := emuRig(t, true, append(emuManager(), machines.Replace(levelsFile, "Id: BMC, ManagerType: BMC,",
				"Id: BMC, ManagerType: BMC, SerialNumber: SYN-BMC-0001,"))...)
			e, f := emuUp(t, cfg, p)
			madeUp := cardsOf(f)[1]
			marks(t, bootFlash(cfg, 1))
			code, body := adminSend(t, e.n, "POST", replaceAt, `{"component":"bmc","resources":{"`+manager+`":{"serial":"B-9"}}}`)
			want := `{"reason":"emulated-own-number","resource":"` + manager + `","name":"serial"}` + "\n"
			if code != 409 || body != want {
				t.Errorf("a number of the firmware's own = %d %s, want 409 %s", code, body, want)
			}
			adminWant(t, e.n, 204, "POST", replaceAt,
				`{"component":"bmc","serial":"B-2","resources":{"`+emuNIC+`":{"mac":"`+nextAt+`"}}}`)
			second := e.run(t)
			fresh(t, cfg, second, nextAt)
			if got := cardsOf(second)[1]; got == madeUp {
				t.Errorf("the port that the capture lacks still has %s", got)
			}
			if _, now := machineHolds(t, e.n); now[statekey.Serial("bmc").String()] != "B-2" {
				t.Errorf("the machine has the serial number %q", now[statekey.Serial("bmc").String()])
			}
			marks(t, bootFlash(cfg, 1))
			adminWant(t, e.n, 204, "POST", replaceAt, `{"component":"bmc","serial":"SYN-BMC-0001"}`)
			back := e.run(t)
			fresh(t, cfg, back, firstAt)
			if got := cardsOf(back)[1]; got != madeUp {
				t.Errorf("the port that the capture lacks has %s, want the first one's %s", got, madeUp)
			}
			adminWant(t, e.n, 204, "POST", replaceAt, `{"component":"bmc","serial":"B-2"}`)
			its := cardsOf(e.run(t))[1]
			adminWant(t, e.n, 204, "POST", baselineAt, `{"again":true}`)
			adminWant(t, e.n, 204, "POST", replaceAt, `{"component":"bmc","serial":"B-3"}`)
			e.run(t)
			adminWant(t, e.n, 204, "POST", replaceAt, `{"component":"bmc","serial":"B-2"}`)
			if got := cardsOf(e.run(t))[1]; got != its || got == madeUp {
				t.Errorf("one that was taken as the baseline's comes back with %s, want its own %s", got, its)
			}
		})
	t.Run("a port that the capture lacks has another address made up for each", func(t *testing.T) {
		cfg, p := emuRig(t, true)
		e, f := emuUp(t, cfg, p)
		first := cardsOf(f)
		adminWant(t, e.n, 204, "POST", replaceAt, `{"component":"bmc","serial":"B-2"}`)
		second := cardsOf(e.run(t))
		adminWant(t, e.n, 204, "POST", replaceAt, `{"component":"bmc","serial":"B-3"}`)
		third := cardsOf(e.run(t))
		if first[0] == second[0] || second[0] == third[0] || first[0] == third[0] || second[0] == second[1] {
			t.Errorf("the cards were %q, %q and %q", first, second, third)
		}
		if got := toldNumbers(t, e.n).Waiting; got != nil {
			t.Errorf("%v wait", got)
		}
	})
	t.Run("without the image nothing starts, which is told, until AC comes back with it there", func(t *testing.T) {
		cfg, p := emuRig(t, true)
		e, f := emuUp(t, cfg, p)
		marks(t, bootFlash(cfg, 1))
		img, err := os.ReadFile(cfg.Emulate.Image)
		testkit.Must(t, err)
		testkit.Must(t, os.Remove(cfg.Emulate.Image))
		adminWant(t, e.n, 204, "POST", replaceAt, theBMC)
		processGone(t, f)
		awaitFailures(t, e.n, 1)
		awaitLog(t, cfg.Log, "could not be built again")
		adminWant(t, e.n, 409, "POST", resetAt, bmcBody, "controller-lost")
		testkit.Must(t, os.WriteFile(cfg.Emulate.Image, img, 0o600))
		operated(t, e.n, "ac-cycle", hostBody)
		e.run(t)
		if marked(t, bootFlash(cfg, 1)) {
			t.Error("the new one runs on the flash of the one before")
		}
	})
}

// Of several nodes only the one it is asked of has another controller, with an address that no other has.
func TestEmulatedReplacedOnOneNode(t *testing.T) {
	t.Parallel()
	cfg, p := emuRig(t, true, emuManager()...)
	nodes := emuReplicas(t, cfg, p)
	marks(t, bootFlash(cfg, 1))
	marks(t, bootFlash(cfg, 2))
	other := toldNumbers(t, nodes[1]).Resources[emuNIC]["mac"]
	seen := map[string]bool{other: true, toldNumbers(t, nodes[0]).Resources[emuNIC]["mac"]: true}
	adminWant(t, nodes[0], 204, "POST", replaceAt, theBMC)
	p.Next().Await("cont")
	if marked(t, bootFlash(cfg, 1)) || !marked(t, bootFlash(cfg, 2)) {
		t.Error("the wrong node has a fresh flash")
	}
	if got := toldNumbers(t, nodes[1]).Resources[emuNIC]["mac"]; got != other {
		t.Errorf("the second node has %s, want %s", got, other)
	}
	adminWant(t, nodes[1], 204, "POST", replaceAt, theBMC)
	p.Next().Await("cont")
	for i, n := range nodes {
		mac := toldNumbers(t, n).Resources[emuNIC]["mac"]
		if seen[mac] {
			t.Errorf("node %d has %s, which was had before", i+1, mac)
		}
		seen[mac] = true
	}
}

// An act that panics once the machine has taken it leaves no emulator of a controller that is out, or of the one before.
func TestEmulatedSwapPanics(t *testing.T) {
	for _, at := range []string{removeAt, replaceAt} {
		t.Run(at, func(t *testing.T) {
			cfg, p := emuRig(t, true)
			e, f := emuUp(t, cfg, p)
			marks(t, bootFlash(cfg, 1))
			onCrashPoint(func(_ int, unit string) {
				if unit == "act" {
					panic("a test's")
				}
			})
			t.Cleanup(func() { onCrashPoint(nil) })
			if code, _, err := nodetest.AdminSent(e.n, "POST", at, theBMC); err == nil && code < 500 {
				t.Fatalf("the act = %d", code)
			}
			processGone(t, f)
			if at == removeAt {
				nothingRuns(t, e)
				return
			}
			e.run(t)
			if marked(t, bootFlash(cfg, 1)) {
				t.Error("the new one runs on the flash of the one before")
			}
		})
	}
}

// A snapshot stays refused, with the controller out and with another in its place.
func TestEmulatedSwapGivesNoSnapshot(t *testing.T) {
	t.Parallel()
	cfg, p := emuRig(t, true)
	e, _ := emuUp(t, cfg, p)
	for _, at := range []string{removeAt, replaceAt} {
		adminWant(t, e.n, 204, "POST", at, theBMC)
		adminWant(t, e.n, 409, "GET", "/admin/v1/snapshot", "", "bmc-emulated-simulated")
	}
}

// An HMC goes out with the board that carries it and comes back on another board as it was, and only another HMC is new. The BMC
// runs on.
func TestEmulatedHMCSwapped(t *testing.T) {
	t.Parallel()
	part := func(name string) string { return `{"component":"` + name + `"}` }
	numbered := []machines.Change{
		machines.Replace("machines/relay.yaml", "      Name: Chassis\n",
			"      Name: Chassis\n      SerialNumber: SYN-BRD-0001\n"),
		machines.Replace("platforms/relay/controllers/bmc/L1.yaml", "stated:\n",
			"stated:\n  - {at: \"/redfish/v1/Chassis/1#/SerialNumber\", source: \"q:board.serial\"}\n")}
	for name, bmc := range map[string]bool{"beside an emulated BMC": true, "beside a simulated BMC": false} {
		t.Run(name, func(t *testing.T) {
			count := 1
			if bmc {
				count = 2
			}
			cfg, p := hmcRig(t, bmc, append(numbered, boardNIC()...)...)
			e, procs := hmcUp(t, cfg, p, count)
			_, was := machineHolds(t, e.n)
			flash := filepath.Join(procs["hmc"].Dir, "flash0.img")
			marks(t, flash)
			now := procs["hmc"]
			again := func(mac func(string) bool, kept bool) {
				t.Helper()
				processGone(t, now)
				if now = e.run(t); filepath.Base(now.Dir) != "hmc" {
					t.Fatalf("%s was started", now.Dir)
				}
				if got := cardsOf(now)[0]; !mac(got) || got != toldNumbers(t, e.n).Resources[relNIC]["mac"] {
					t.Errorf("the HMC has the address %s", got)
				}
				if marked(t, flash) != kept {
					t.Errorf("the HMC's flash is as it left it: %t, want %t", !kept, kept)
				}
			}
			first := func(mac string) bool { return mac == firstAt }
			adminWant(t, e.n, 204, "POST", removeAt, part("board"))
			adminWant(t, e.n, 409, "POST", resetAt, hmcBody, "absent")
			clocks := func() (reason string, listed bool) {
				t.Helper()
				for _, c := range adminRead[[]nodeapi.ControllerClock](t, e.n, "controller/clocks") {
					if c.Controller == "hmc" {
						reason, listed = c.Reason, true
					}
				}
				return reason, listed
			}
			if reason, _ := clocks(); reason != "absent" {
				t.Errorf("the clock of an HMC that is out says %q", reason)
			}
			adminWant(t, e.n, 204, "POST", reseatAt, part("board"))
			if reason, listed := clocks(); listed {
				t.Errorf("the clock of an HMC that is in, which is its firmware's, is listed, for %q", reason)
			}
			again(first, true)
			adminWant(t, e.n, 204, "POST", replaceAt, `{"component":"board","serial":"SN-0002"}`)
			again(first, true)
			adminWant(t, e.n, 204, "POST", replaceAt, part("relayctl"))
			again(func(mac string) bool { return strings.HasPrefix(mac, drawnMAC) }, false)
			computerRuns(t, name, e.n, was)
			if f := procs["bmc"]; f != nil && !f.Alive() {
				t.Error("the BMC's process ended")
			}
			adminWant(t, e.n, 204, "POST", removeAt, theBMC)
			if f := procs["bmc"]; f != nil {
				processGone(t, f)
			}
			adminWant(t, e.n, 204, "POST", reseatAt, theBMC)
			if bmc {
				if f := e.run(t); filepath.Base(f.Dir) != "bmc" {
					t.Errorf("%s was started", f.Dir)
				}
			}
			if !now.Alive() {
				t.Error("the HMC's process ended with the BMC")
			}
		})
	}
}

// What a controller stores is of the one it was made for: the flash of the first is on no disk once another is in.
func TestEmulatedReplacedLeavesNoCopy(t *testing.T) {
	t.Parallel()
	cfg, p := emuRig(t, true)
	e, _ := emuUp(t, cfg, p)
	names := func() string {
		t.Helper()
		var out bytes.Buffer
		testkit.Must(t, filepath.WalkDir(emuDir(cfg, 1), func(path string, d os.DirEntry, err error) error {
			if err == nil && (d.IsDir() || strings.HasSuffix(path, ".img")) {
				fmt.Fprintln(&out, path)
			}
			return err
		}))
		return out.String()
	}
	was := names()
	for range 2 {
		adminWant(t, e.n, 204, "POST", replaceAt, theBMC)
		e.run(t)
	}
	if got := names(); got != was {
		t.Errorf("the directory holds\n%swant\n%s", got, was)
	}
}
