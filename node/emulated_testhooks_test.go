// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/emulated"
	"github.com/sineferro/tyto/emulated/emutest"
	"github.com/sineferro/tyto/emulated/ubootenv"
	"github.com/sineferro/tyto/internal/qemu/qemutest"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/operator"
	"github.com/sineferro/tyto/testing/fixtures"
	"github.com/sineferro/tyto/testing/machines"
	"github.com/sineferro/tyto/testing/testkit"
	surf "github.com/sineferro/tyto/view/life"
)

const (
	kib       = 1 << 10
	emuBound  = 10 * time.Second // what the controller waits for a command of its monitor
	emuReady  = 3 * time.Minute  // the recipe's bound for the service to answer
	emuFile   = "platforms/levels/emulation/bmc.yaml"
	emuNICs   = "/redfish/v1/Managers/BMC/EthernetInterfaces"
	feedA     = `{"feed":"feed-a"}`
	hostBody  = `{"computer":"host"}`
	bmcBody   = `{"controller":"bmc"}`
	envAt     = 16 * kib
	envSize   = 4 * kib
	markedAt  = 100 // a byte of the boot flash that the image's first piece covers
	markedWas = 0x5a
)

// emuManager adds to the levels machine the BMC's manager, the only member of the service's manager collection, with one
// network interface, eth0, whose address a replica draws for itself.
func emuManager() []machines.Change {
	const (
		root    = "      Chassis: {\"@odata.id\": /redfish/v1/Chassis}\n"
		before  = "  - path: /redfish/v1/UpdateService\n"
		manager = "  - path: /redfish/v1/Managers\n    style: bmc\n    allow: GET\n" +
			"    collection: {type: ManagerCollection, name: Managers, members: [/redfish/v1/Managers/BMC]}\n" +
			"  - path: /redfish/v1/Managers/BMC\n    style: bmc\n    allow: GET\n    build: Manager\n    version: v1_25_0\n" +
			"    body: {Name: Manager, Id: BMC, ManagerType: BMC, EthernetInterfaces: {\"@odata.id\": " + emuNICs + "}}\n" +
			"  - path: " + emuNICs + "\n    style: bmc\n    allow: GET\n" +
			"    collection: {type: EthernetInterfaceCollection, name: Interfaces, members: [" + emuNICs + "/eth0]}\n" +
			"  - path: " + emuNICs + "/eth0\n    style: bmc\n    allow: GET\n    build: EthernetInterface\n" +
			"    version: v1_12_4\n    body: {Name: Interface, Id: eth0, MACAddress: \"02:00:5E:00:20:01\"}\n"
	)
	return []machines.Change{
		machines.Replace(levelsFile, root, root+"      Managers: {\"@odata.id\": /redfish/v1/Managers}\n"),
		machines.Replace(levelsFile, before, manager+before),
	}
}

// emuRig is the levels machine with an emulation file for its BMC that lists the image it writes, run by the fake program;
// the node's own Redfish and IPMI addresses are any free ones.
func emuRig(t *testing.T, listed bool, more ...machines.Change) (rig, *qemutest.Program) {
	t.Helper()
	p := qemutest.NewProgram(t)
	img := filepath.Join(t.TempDir(), "image")
	testkit.Must(t, os.WriteFile(img, emutest.Image(), 0o600))
	sum := sha256.Sum256(emutest.Image())
	hash := hex.EncodeToString(sum[:])
	if !listed {
		other := sha256.Sum256([]byte("another image"))
		hash = hex.EncodeToString(other[:])
	}
	cfg := levelRig(t, "levels", append([]machines.Change{machines.Write(emuFile, emutest.Recipe(hash))}, more...)...)
	cfg.Emulate = &EmulatedBMC{QEMU: p.Path, Directory: filepath.Join(p.Root, "emu"), Image: img}
	cfg.RedfishAddr, cfg.Log = testkit.Loopback(), &guardedBuffer{}
	return cfg, p
}

// emuNode is a node that emulates its BMC, served until stop is called or the test ends.
type emuNode struct {
	n    *Node
	p    *qemutest.Program
	clk  *emutest.Spy
	stop func()
	// polls gets a value as the readiness poll of an emulated HMC waits for its next try, where hmcUp served the node.
	polls chan struct{}
}

// emuServed serves the node of cfg on a clock of its own, once its emulator's proof has run and gone. A node that opened
// no emulator at all fails the test at once.
func emuServed(t *testing.T, cfg rig, p *qemutest.Program) *emuNode {
	t.Helper()
	clk := emutest.NewSpy(epoch)
	n, err := cfg.New(t, clk)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Procs) == 0 {
		n.Close()
		t.Fatal("the node opened no emulator")
	}
	if proof := p.Next(); proof.Alive() {
		t.Error("the proof of the command line left its process")
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- n.Serve(ctx) }()
	e := &emuNode{n: n, p: p, clk: clk}
	stopped := false
	e.stop = func() {
		if !stopped {
			stopped = true
			cancel()
			if err := nodetest.Within(t, done); err != nil {
				t.Errorf("Serve = %v", err)
			}
		}
	}
	t.Cleanup(e.stop)
	return e
}

// run is the next process of the emulator, once it has been told to run.
func (e *emuNode) run(t *testing.T) *qemutest.Proc {
	t.Helper()
	f := e.p.Next()
	f.Await("cont")
	f.Sync()
	return f
}

// up serves cfg and takes the process it runs.
func emuUp(t *testing.T, cfg rig, p *qemutest.Program) (*emuNode, *qemutest.Proc) {
	t.Helper()
	e := emuServed(t, cfg, p)
	return e, e.run(t)
}

// resetLater has the operator reset the BMC, off the test's own goroutine, and gives the status it answered.
func resetLater(t *testing.T, n *Node) <-chan int {
	t.Helper()
	got := make(chan int, 1)
	go func() {
		code, _ := nodetest.AdminSend(t, n, "POST", "/admin/v1/controller/reset", bmcBody)
		got <- code
	}()
	return got
}

// awaitFailures returns the failures of n once it lists want of them.
func awaitFailures(t *testing.T, n *Node, want int) []operator.Failure {
	t.Helper()
	deadline := time.Now().Add(failsafe)
	for {
		if f := n.Validity().Failures; len(f) >= want {
			return f
		}
		if time.Now().After(deadline) {
			t.Fatalf("the node lists %d failures, not %d", len(n.Validity().Failures), want)
		}
		runtime.Gosched()
	}
}

// awaitLog returns once the log holds text. Nothing announces what the node writes to it, so this gives up the processor
// until it does.
func awaitLog(t *testing.T, log *guardedBuffer, text string) {
	t.Helper()
	deadline := time.Now().Add(failsafe)
	for !strings.Contains(log.String(), text) {
		if time.Now().After(deadline) {
			t.Fatalf("the log never held %q: %q", text, log.String())
		}
		runtime.Gosched()
	}
}

// gone fails the test unless the process ends.
func gone(t *testing.T, f *qemutest.Proc) {
	t.Helper()
	select {
	case <-f.Gone:
	case <-time.After(failsafe):
		t.Fatal("the process is not gone")
	}
}

func TestEmulatedStart(t *testing.T) {
	t.Run("T-EMUC-003", func(t *testing.T) {
		t.Run("a platform with no emulation file for the BMC refuses the start", func(t *testing.T) {
			cfg := levelRig(t, "levels")
			cfg.Emulate = &EmulatedBMC{QEMU: "program", Directory: t.TempDir(), Image: "image"}
			if _, err := cfg.New(t, clock.NewDriven(epoch)); !errors.Is(err, ErrNoEmulation) {
				t.Errorf("the start = %v, want ErrNoEmulation", err)
			}
		})
		t.Run("a node that is not modelled refuses the start", func(t *testing.T) {
			cfg := capturedCfg(t, machines.Named(t, "levels"))
			cfg.Emulate = &EmulatedBMC{QEMU: "program", Directory: t.TempDir(), Image: "image"}
			if _, err := cfg.New(t, clock.NewDriven(epoch)); !errors.Is(err, ErrNoEmulation) {
				t.Errorf("the start of a replay = %v, want ErrNoEmulation", err)
			}
		})
		t.Run("a level that no recipe holds for refuses the start", func(t *testing.T) {
			p := qemutest.NewProgram(t)
			m := craftedNamed(t, "levels", machines.Write(emuFile, emutest.Recipe(strings.Repeat("0", 64))))
			cfg := modelledCfg(t, m, "b2")
			cfg.Emulate = &EmulatedBMC{QEMU: p.Path, Directory: t.TempDir(), Image: "image"}
			if _, err := cfg.New(t, clock.NewDriven(epoch)); !errors.Is(err, ErrNoRecipe) {
				t.Errorf("the start at L2 = %v, want ErrNoRecipe", err)
			}
			if len(p.Procs) != 0 {
				t.Error("an emulator ran")
			}
		})
		t.Run("a controller that does not open is ErrEmulated", func(t *testing.T) {
			cfg, _ := emuRig(t, true)
			cfg.Emulate.QEMU = filepath.Join(t.TempDir(), "absent")
			if _, err := cfg.New(t, clock.NewDriven(epoch)); !errors.Is(err, ErrEmulated) || errors.Is(err, ErrNoEmulation) {
				t.Errorf("the start with a program that is not there = %v, want ErrEmulated", err)
			}
		})
		t.Run("an image the recipe lists runs without a warning, and one it does not list runs with one", func(t *testing.T) {
			for listed, warns := range map[bool]bool{true: false, false: true} {
				cfg, p := emuRig(t, listed)
				emuServed(t, cfg, p)
				if got := strings.Contains(cfg.Log.String(), "not listed"); got != warns {
					t.Errorf("an image listed = %t: the log %q warns = %t, want %t", listed, cfg.Log.String(), got, warns)
				}
			}
		})
		t.Run("a bind that fails closes the controller, whose directory is then free", func(t *testing.T) {
			cfg, p := emuRig(t, true)
			taken, err := net.Listen("tcp", testkit.Loopback())
			testkit.Must(t, err)
			defer taken.Close()
			cfg.AdminAddr = taken.Addr().String()
			if _, err := cfg.New(t, clock.NewDriven(epoch)); !errors.Is(err, ErrListen) {
				t.Fatalf("the start = %v, want ErrListen", err)
			}
			if len(p.Procs) == 0 {
				t.Fatal("the node opened no emulator")
			}
			cfg.AdminAddr = testkit.Loopback()
			n, err := cfg.New(t, clock.NewDriven(epoch))
			if err != nil {
				t.Fatalf("the start after it = %v, want the directory free", err)
			}
			n.Close()
		})
	})
	t.Run("the node opens one emulator, as the node it is, and runs it once it serves", func(t *testing.T) {
		cfg, p := emuRig(t, true)
		e, f := emuUp(t, cfg, p)
		if !f.Alive() {
			t.Error("the emulator does not run")
		}
		e.stop()
		gone(t, f)
	})
}

func TestEmulatedSurface(t *testing.T) {
	t.Run("the node listens on its own addresses; the forward is a socket, and the UDP one a loopback port", func(t *testing.T) {
		cfg, p := emuRig(t, true)
		e := emuServed(t, cfg, p)
		a, ok := e.n.RedfishAddr().(*net.TCPAddr)
		if !ok || a.Port == 0 {
			t.Fatalf("the Redfish address is %v", e.n.RedfishAddr())
		}
		u, ok := e.n.IPMIAddr().(*net.UDPAddr)
		if !ok || u.Port == 0 {
			t.Fatalf("the IPMI address is %v", e.n.IPMIAddr())
		}
		c := e.n.bmc.(*emulatedBMC).c
		bmc := filepath.Join(cfg.Emulate.Directory, "node-1", "bmc")
		if f, ok := c.Addr().(*net.UnixAddr); !ok || filepath.Dir(f.Name) != bmc {
			t.Errorf("the forward is %v", c.Addr())
		}
		if f := c.PacketAddr().(*net.UDPAddr); f.IP.String() != "127.0.0.1" || f.Port == u.Port {
			t.Errorf("the UDP forward is %v, beside the node's own %v", f, u)
		}
	})
	t.Run("the clock of the node is neither scaled nor advanced by the operator", func(t *testing.T) {
		cfg, p := emuRig(t, true)
		e, _ := emuUp(t, cfg, p)
		adminWant(t, e.n, 409, "POST", "/admin/v1/clock/scale", `{"scale":2}`)
		adminWant(t, e.n, 409, "POST", "/admin/v1/clock/advance", `{"by":"1s"}`)
		if got := e.n.clk.Now(); !got.Equal(epoch) {
			t.Errorf("the node's clock reads %v after the refusals", got)
		}
	})
}

// wantPower says what the machine's power read answers for n's computer, on at the start, as a held button turns it off
// and on: the words of the machine's own host.power, a change under way read inside it, before wait steps the clock past it.
func wantPower(t *testing.T, n *Node, wait func()) {
	t.Helper()
	read := func(power string) {
		t.Helper()
		want := fmt.Sprintf(`[{"computer":"host","power":%q}]`, power) + "\n"
		if got := adminOf(t, n, "GET", "/admin/v1/machine/power"); got != want {
			t.Errorf("the machine's power reads %q, want %q", got, want)
		}
		if _, held := machineHolds(t, n); held["host.power"] != power {
			t.Errorf("the machine's host.power is %q beside a power read of %q", held["host.power"], power)
		}
	}
	read(machine.PowerOn)
	operated(t, n, "button-hold", hostBody)
	read(machine.PoweringOff)
	wait()
	read(machine.PowerOff)
	operated(t, n, "button-hold", hostBody)
	read(machine.PoweringOn)
	wait()
	read(machine.PowerOn)
}

func TestEmulatedPower(t *testing.T) {
	t.Run("the machine's power is read, though no snapshot is given", func(t *testing.T) {
		cfg, p := emuRig(t, true)
		e, _ := emuUp(t, cfg, p)
		adminWant(t, e.n, 409, "GET", "/admin/v1/snapshot", "")
		wantPower(t, e.n, func() { e.clk.Advance(10 * time.Minute) })
		if _, held := machineHolds(t, e.n); held["host.power"] != "on" {
			t.Errorf("the state's host.power is %q, want on", held["host.power"])
		}
		if got := adminOf(t, e.n, "GET", "/admin/v1/controller/clocks"); got != "[]\n" {
			t.Errorf("the clocks are %s, want none for a controller whose firmware keeps its own", got)
		}
	})
	t.Run("a simulated controller's node answers the same", func(t *testing.T) {
		n := servedMachine(t, machines.Named(t, "levels"), bundleStep{Bundle: "b1"}, epoch).r.n
		wantPower(t, n, func() { adminWant(t, n, 200, "POST", "/admin/v1/clock/advance", `{"by":"10m"}`) })
	})
	t.Run("an AC loss stops the controller, and an AC restore starts it again", func(t *testing.T) {
		cfg, p := emuRig(t, true)
		e, f := emuUp(t, cfg, p)
		operated(t, e.n, "ac-loss", feedA)
		gone(t, f)
		operated(t, e.n, "ac-restore", feedA)
		again := e.run(t)
		if again.PID == f.PID || !again.Alive() {
			t.Errorf("the controller after the restore is process %d (it was %d), alive %t", again.PID, f.PID, again.Alive())
		}
	})
	t.Run("an AC cycle stops it and starts it", func(t *testing.T) {
		cfg, p := emuRig(t, true)
		e, f := emuUp(t, cfg, p)
		operated(t, e.n, "ac-cycle", hostBody)
		gone(t, f)
		again := e.run(t)
		if again.PID == f.PID || !again.Alive() {
			t.Errorf("the controller after the cycle is process %d (it was %d), alive %t", again.PID, f.PID, again.Alive())
		}
	})
	t.Run("an act that leaves AC as it was leaves the controller running", func(t *testing.T) {
		cfg, p := emuRig(t, true)
		e, f := emuUp(t, cfg, p)
		operated(t, e.n, "button-hold", hostBody)
		// The controller takes its orders in the order they came: a reset that reaches this process came after the act,
		// which did not stop it.
		if code := nodetest.Within(t, resetLater(t, e.n)); code != 204 {
			t.Fatalf("the reset = %d, want 204", code)
		}
		f.Await("system_reset")
	})
	for name, act := range map[string]struct {
		cuts, cycles bool
		outcome      machine.Outcome
	}{
		"a cycle that was refused":                  {true, true, machine.Refused},
		"a feed that went while another kept AC on": {true, false, machine.Applied},
	} {
		t.Run(name+" leaves the controller running", func(t *testing.T) {
			cfg, p := emuRig(t, true)
			e, f := emuUp(t, cfg, p)
			e.n.opmu.Lock()
			e.n.bmc.around(act.cuts, act.cycles, func() machine.Result { return machine.Result{Outcome: act.outcome} })
			e.n.opmu.Unlock()
			adminWant(t, e.n, 204, "POST", "/admin/v1/controller/reset", bmcBody)
			f.Await("system_reset")
		})
	}
	for name, a := range map[string][2]string{
		"an AC cycle of a computer the machine has not": {"ac-cycle", `{"computer":"none"}`},
		"an AC loss of a feed the machine has not":      {"ac-loss", `{"feed":"feed-b"}`},
	} {
		t.Run(name+" is refused, and leaves the controller running", func(t *testing.T) {
			cfg, p := emuRig(t, true)
			e, f := emuUp(t, cfg, p)
			adminWant(t, e.n, 400, "POST", "/admin/v1/machine/"+a[0], a[1])
			adminWant(t, e.n, 204, "POST", "/admin/v1/controller/reset", bmcBody)
			f.Await("system_reset")
		})
	}
	t.Run("the operator's reset of the BMC is the emulator's reset", func(t *testing.T) {
		cfg, p := emuRig(t, true)
		e, f := emuUp(t, cfg, p)
		adminWant(t, e.n, 204, "POST", "/admin/v1/controller/reset", bmcBody)
		f.Await("system_reset")
	})
}

func TestEmulatedWords(t *testing.T) {
	t.Run("T-EMUC-017", func(t *testing.T) {
		t.Run("a monitor that hangs during the operator's reset holds no act, read or tick, and is lost after its bound",
			func(t *testing.T) {
				cfg, p := emuRig(t, true)
				p.Configure(p.Path, qemutest.Conf{Hang: "system_reset"})
				e, f := emuUp(t, cfg, p)
				before := e.clk.Armed(emuBound)
				code := resetLater(t, e.n)
				if got := nodetest.Within(t, code); got != 204 {
					t.Fatalf("the reset = %d, want 204 at once", got)
				}
				f.Await("system_reset")
				e.clk.AwaitArms(t, emuBound, before+1)
				adminWant(t, e.n, 204, "POST", "/admin/v1/machine/button-hold", hostBody)
				e.clk.Advance(3 * time.Second)
				if e.n.model.m.Powered("host") {
					t.Error("the machine did not tick while the monitor hung")
				}
				adminWant(t, e.n, 204, "POST", "/admin/v1/machine/button", hostBody)
				if !e.n.model.m.Powered("host") {
					t.Error("a power-on act was not carried out while the monitor hung")
				}
				adminWant(t, e.n, 200, "GET", "/admin/v1/status", "")
				if got := e.n.clk.Now(); !got.Equal(epoch.Add(3 * time.Second)) {
					t.Errorf("the node's clock reads %v", got)
				}
				if f := e.n.Validity().Failures; len(f) != 0 {
					t.Fatalf("the failures are %+v before the bound", f)
				}
				e.clk.Advance(emuBound)
				got := awaitFailures(t, e.n, 1)
				if len(got) != 1 || got[0].Kind != operator.KindController || got[0].Unit != "bmc" ||
					got[0].Marker != "controller-1" {
					t.Fatalf("the failures are %+v, want the lost controller with its marker", got)
				}
				gone(t, f)
				awaitLog(t, cfg.Log, "controller-1") // listed first, then written: the failure does not announce the line
			})
		t.Run("a process that ends by itself is listed once, and a stop of the node is no failure", func(t *testing.T) {
			cfg, p := emuRig(t, true)
			e, f := emuUp(t, cfg, p)
			f.Die()
			awaitFailures(t, e.n, 1)
			e.stop()
			if got := e.n.Validity().Failures; len(got) != 1 || got[0].Kind != operator.KindController {
				t.Errorf("the failures are %+v, want the one loss", got)
			}
		})
		t.Run("a stop of the node and an AC loss are no loss", func(t *testing.T) {
			cfg, p := emuRig(t, true)
			e, f := emuUp(t, cfg, p)
			operated(t, e.n, "ac-loss", feedA)
			gone(t, f)
			e.stop()
			if got := e.n.Validity().Failures; len(got) != 0 {
				t.Errorf("the failures are %+v", got)
			}
		})
		t.Run("a boot environment that cannot be written is listed as a start not made", func(t *testing.T) {
			cfg, p := emuRig(t, true)
			e, f := emuUp(t, cfg, p)
			operated(t, e.n, "ac-loss", feedA)
			gone(t, f)
			flash, err := os.OpenFile(filepath.Join(emuDir(cfg, 1), "flash0.img"), os.O_WRONLY, 0)
			testkit.Must(t, err)
			full, err := ubootenv.Write(ubootenv.Vars{{Name: "fw", Value: strings.Repeat("v", envSize-40)}}, envSize)
			testkit.Must(t, err)
			_, err = flash.WriteAt(full, envAt)
			flash.Close()
			testkit.Must(t, err)
			operated(t, e.n, "ac-restore", feedA)
			got := awaitFailures(t, e.n, 1)
			if len(got) != 1 || got[0].Kind != operator.KindController || got[0].Unit != "bmc" {
				t.Fatalf("the failures are %+v, want the controller not started", got)
			}
			awaitLog(t, cfg.Log, "was not started: the boot environment")
			if strings.Contains(cfg.Log.String(), "process ended") {
				t.Errorf("the log %q tells a start not made as a loss", cfg.Log.String())
			}
		})
		t.Run("a service that answers after it was logged as not ready is logged as answering", func(t *testing.T) {
			cfg, p := emuRig(t, true)
			e, _ := emuUp(t, cfg, p)
			e.clk.AwaitArms(t, emuReady, 1)
			e.clk.Advance(emuReady)
			awaitLog(t, cfg.Log, "not ready")
			if strings.Contains(cfg.Log.String(), "answered") {
				t.Fatalf("the log %q has the service answer before it did", cfg.Log.String())
			}
			ln, err := net.Listen("unix", e.n.bmc.(*emulatedBMC).c.Addr().String())
			testkit.Must(t, err)
			hit := make(chan struct{}, 1)
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				select {
				case hit <- struct{}{}:
				default:
				}
			}))
			srv.Listener = ln
			srv.StartTLS()
			defer srv.Close()
			for answered := false; !answered; {
				_, armed := e.clk.Seen(time.Second)
				e.clk.Advance(time.Second)
				select {
				case <-hit:
					answered = true
				case <-armed:
				case <-time.After(failsafe):
					t.Fatal("the service did not answer, and no ask was armed")
				}
			}
			awaitLog(t, cfg.Log, "answered, after it was logged as not ready")
		})
		t.Run("a service that answers with no not ready before it is not logged", func(t *testing.T) {
			cfg, p := emuRig(t, true)
			e := emuServed(t, cfg, p)
			e.n.bmc.(*emulatedBMC).word(emulated.Word{Kind: emulated.Ready})
			if strings.Contains(cfg.Log.String(), "answered") {
				t.Errorf("the log %q has the service answer after a not ready that never was", cfg.Log.String())
			}
		})
		t.Run("a service that does not answer in time is logged, and is no failure", func(t *testing.T) {
			cfg, p := emuRig(t, true)
			e, _ := emuUp(t, cfg, p)
			e.clk.AwaitArms(t, emuReady, 1)
			e.clk.Advance(emuReady)
			awaitLog(t, cfg.Log, "not ready")
			if got := e.n.Validity().Failures; len(got) != 0 {
				t.Errorf("the failures are %+v", got)
			}
		})
	})
}

func TestEmulatedSilent(t *testing.T) {
	t.Run("T-EMUC-187", func(t *testing.T) {
		t.Run("a firmware that restarts and does not answer again is logged once, and is no failure", func(t *testing.T) {
			cfg, p := emuRig(t, true)
			e, f := emuUp(t, cfg, p)
			b := e.n.bmc.(*emulatedBMC)
			ln, err := net.Listen("unix", b.c.Addr().String())
			testkit.Must(t, err)
			var status atomic.Int32
			status.Store(http.StatusOK)
			hit := make(chan struct{}, 1) // an answer
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				code := int(status.Load())
				w.WriteHeader(code)
				if code != http.StatusOK {
					return
				}
				select {
				case hit <- struct{}{}:
				default:
				}
			}))
			srv.Listener = ln
			srv.StartTLS()
			defer srv.Close()
			e.clk.AwaitArms(t, emuReady, 1)
			askedUntil(t, e, hit, func() bool { return b.sf.Status().State == surf.Up })
			b.word(emulated.Word{Kind: emulated.Silent, Run: b.run + 1})
			if log := cfg.Log.String(); strings.Contains(log, "has not answered again") || strings.Contains(log, "console.log") {
				t.Fatalf("the log %q has a silence before the firmware restarted, or of a run that is not the node's", log)
			}
			status.Store(http.StatusServiceUnavailable)
			f.GuestReset()
			e.clk.AwaitArms(t, emuReady, 2)
			e.clk.Advance(emuReady)
			awaitLog(t, cfg.Log, "the service of the BMC answered before its firmware restarted and has not answered again "+
				"within the recipe's bound of 3m0s\n")
			awaitLog(t, cfg.Log, "console.log")
			if got := strings.Count(cfg.Log.String(), "has not answered again"); got != 1 {
				t.Errorf("logged %d times", got)
			}
			if got := e.n.Validity().Failures; len(got) != 0 || b.sf.Status().State != surf.Up {
				t.Errorf("the node did more than log: failures %+v, surface %v", got, b.sf.Status().State)
			}
			status.Store(http.StatusOK)
			const again = "the service of the BMC answered again, after it was logged as not answering since its firmware " +
				"restarted"
			askedUntil(t, e, hit, func() bool { return strings.Contains(cfg.Log.String(), again) })
			if log := cfg.Log.String(); strings.Contains(log, "after it was logged as not ready") {
				t.Errorf("the log %q words the answer as one after a not ready", log)
			}
		})
	})
}

// askedUntil moves the clock on by the poll's period, each time once the service answered or the poll armed its next ask,
// until the service answered, and then returns once done holds.
func askedUntil(t *testing.T, e *emuNode, hit <-chan struct{}, done func() bool) {
	t.Helper()
	for {
		_, armed := e.clk.Seen(time.Second)
		e.clk.Advance(time.Second)
		select {
		case <-hit:
			for deadline := time.Now().Add(failsafe); !done(); runtime.Gosched() {
				if time.Now().After(deadline) {
					t.Fatal("the service answered, and what follows never came")
				}
			}
			return
		case <-armed:
		case <-time.After(failsafe):
			t.Fatal("the service did not answer, and no ask was armed")
		}
	}
}

// envOf is the variables of the boot flash in dir, as the controller left them.
func envOf(t *testing.T, dir string) map[string]string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "flash0.img"))
	testkit.Must(t, err)
	vars, ok := ubootenv.Read(b[envAt : envAt+envSize])
	if !ok {
		t.Fatalf("the boot flash in %s holds no environment", dir)
	}
	out := map[string]string{}
	for _, v := range vars {
		out[v.Name] = v.Value
	}
	return out
}

func emuDir(cfg rig, index int) string {
	return filepath.Join(cfg.Emulate.Directory, fmt.Sprintf("node-%d", index), "bmc")
}

// emuReplicas binds two replicas of cfg and serves them, until the test ends; each has run its emulator once it returns.
func emuReplicas(t *testing.T, cfg rig, p *qemutest.Program) []*Node {
	t.Helper()
	nodes, err := cfg.Bind(t, Replicas{Count: 2, Deployment: "lab", Deployed: true}, clock.NewDriven(epoch))
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Procs) < len(nodes) {
		closeAll(nodes)
		t.Fatal("the nodes opened no emulator each")
	}
	for range nodes {
		p.Next() // each node's proof
	}
	for _, n := range nodes {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- n.Serve(ctx) }()
		t.Cleanup(func() {
			cancel()
			nodetest.Within(t, done)
		})
	}
	for range nodes {
		f := p.Next()
		f.Await("cont")
		f.Sync()
	}
	return nodes
}

func TestEmulatedReplicas(t *testing.T) {
	t.Run("T-EMUC-006", func(t *testing.T) {
		t.Run("each replica has its own directory, storage and addresses, the addresses its capture shows", func(t *testing.T) {
			cfg, p := emuRig(t, true, emuManager()...)
			nodes := emuReplicas(t, cfg, p)
			var eth0 []string
			for i, n := range nodes {
				dir := emuDir(cfg, i+1)
				for _, f := range []string{"flash0.img", "flash1.img"} {
					if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
						t.Errorf("node %d: %v", i+1, err)
					}
				}
				served := textOf(objectAt(n.tree, emuNICs+"/eth0"), "MACAddress")
				hw, err := net.ParseMAC(served)
				if err != nil {
					t.Fatalf("node %d serves the address %q", i+1, served)
				}
				env := envOf(t, dir)
				if env["ethaddr"] != hw.String() {
					t.Errorf("node %d: ethaddr is %q, its capture shows %q", i+1, env["ethaddr"], hw)
				}
				if want := fmt.Sprintf("02:00:00:b0:%02x:01", i+1); env["eth1addr"] != want {
					t.Errorf("node %d: eth1addr is %q, want the one made of its number and the port's place, %q",
						i+1, env["eth1addr"], want)
				}
				eth0 = append(eth0, env["ethaddr"])
			}
			if eth0[0] == eth0[1] {
				t.Errorf("both replicas have the address %s", eth0[0])
			}
		})
		t.Run("a capture with no interface for a port gives each replica its own made address", func(t *testing.T) {
			cfg, p := emuRig(t, true)
			emuReplicas(t, cfg, p)
			for i := 1; i <= 2; i++ {
				env := envOf(t, emuDir(cfg, i))
				for port, place := range map[string]int{"ethaddr": 0, "eth1addr": 1} {
					if want := fmt.Sprintf("02:00:00:b0:%02x:%02x", i, place); env[port] != want {
						t.Errorf("node %d: %s is %q, want %q", i, port, env[port], want)
					}
				}
			}
		})
		t.Run("the second start of one node finds its own flash, and the first's end frees it", func(t *testing.T) {
			cfg, p := emuRig(t, true)
			e, f := emuUp(t, cfg, p)
			flash := filepath.Join(emuDir(cfg, 1), "flash0.img")
			b, err := os.ReadFile(flash)
			testkit.Must(t, err)
			if b[markedAt] == markedWas {
				t.Fatalf("the flash holds the marker byte already")
			}
			b[markedAt] = markedWas
			testkit.Must(t, os.WriteFile(flash, b, 0o600))
			e.stop()
			gone(t, f)
			emuUp(t, cfg, p)
			if got, err := os.ReadFile(flash); err != nil || got[markedAt] != markedWas {
				t.Errorf("the flash after the second start: byte %#x, %v; want the one the first left", got[markedAt], err)
			}
		})
	})
}

// A runner that brings the computer to a state is told where the machine would not take it.
func TestPowerRefused(t *testing.T) {
	refused := func(t *testing.T, n *Node) {
		t.Helper()
		if err := n.Power(true); !errors.Is(err, ErrPower) {
			t.Errorf("Power = %v, want %v", err, ErrPower)
		}
	}
	t.Run("a machine with no AC", func(t *testing.T) {
		cfg, p := emuRig(t, true)
		e, f := emuUp(t, cfg, p)
		operated(t, e.n, "ac-loss", feedA)
		gone(t, f)
		refused(t, e.n)
	})
	t.Run("a node whose BMC powers no computer", func(t *testing.T) {
		n := replayMachine(t, pairOf(t), fixtures.CrawlDir).n
		refused(t, n)
		if n.Powered() {
			t.Error("a computer that is not there is powered")
		}
	})
}

// A runner that shares one emulated node between scenarios clears what each left with these two acts.
func TestEmulatedClears(t *testing.T) {
	cfg, p := emuRig(t, true)
	e, _ := emuUp(t, cfg, p)
	adminWant(t, e.n, 200, "POST", "/admin/v1/schedule/add", `{"after":"1h","act":"machine-button","body":{"computer":"host"}}`)
	adminWant(t, e.n, 200, "POST", "/admin/v1/protocol/faults/add", `{"kind":"reset"}`)
	adminWant(t, e.n, 204, "POST", "/admin/v1/protocol/faults/clear", `{"all":true}`)
	adminWant(t, e.n, 204, "POST", "/admin/v1/schedule/clear", `{"all":true}`)
	adminWant(t, e.n, 409, "POST", "/admin/v1/schedule/clear", `{"id":1}`)
	if code, body := nodetest.AdminSend(t, e.n, "GET", "/admin/v1/protocol/faults", ""); code != 200 ||
		strings.TrimSpace(string(body)) != "[]" {
		t.Errorf("the faults after the clear = %d %s, want none", code, body)
	}
}
