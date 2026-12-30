// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/emulated/emutest"
	"github.com/sineferro/tyto/internal/qemu/qemutest"
	"github.com/sineferro/tyto/machine"
)

// postRig is a node of the machine and platform given, whose emulated BMC's firmware watches the host's POST codes.
func postRig(t *testing.T, name string, changes ...machines.Change) (*emuNode, *qemutest.Proc) {
	t.Helper()
	p := qemutest.NewProgram(t)
	p.Configure(p.Path, qemutest.Conf{Snoops: true})
	img := filepath.Join(t.TempDir(), "image")
	testkit.Must(t, os.WriteFile(img, emutest.Image(), 0o600))
	sum := sha256.Sum256(emutest.Image())
	file := emutest.Recipe(hex.EncodeToString(sum[:])) + "    post-codes: true\n"
	cfg := levelRig(t, name, append(changes, machines.Write("platforms/"+name+"/emulation/bmc.yaml", file))...)
	cfg.Emulate = &EmulatedBMC{QEMU: p.Path, Directory: filepath.Join(p.Root, "emu"), Image: img}
	cfg.RedfishAddr, cfg.Log = testkit.Loopback(), &guardedBuffer{}
	return emuUp(t, cfg, p)
}

// posts requires that the next codes the firmware is given are want.
func posts(t *testing.T, f *qemutest.Proc, want ...byte) {
	t.Helper()
	for i, b := range want {
		select {
		case got := <-f.Codes():
			if got.Byte != b {
				t.Fatalf("code %d is %#x, want %#x", i, got.Byte, b)
			}
		case <-time.After(failsafe):
			t.Fatalf("code %d, %#x, never came", i, b)
		}
	}
}

// codedLevels are the changes that have each level of the levels machine state codes of its own.
func codedLevels() []machines.Change {
	codes := func(set, first, second string) machines.Change {
		const acts = "  reset: {acts:"
		return machines.Replace("platforms/levels/controllers/bmc/"+set, acts, fmt.Sprintf(
			"  post-code: {resource: \"{system}\", pointer: /SKU, \"off\": \"00\", init: [%q, %q]}\n", first, second)+acts)
	}
	return []machines.Change{machines.Replace("machines/levels.yaml", "      Model: LEVELS-SYSTEM\n",
		"      Model: LEVELS-SYSTEM\n      SKU: \"BB\"\n"), codes("L1.yaml", "11", "12"), codes("L2.yaml", "21", "22")}
}

// reaches moves the clock until the host's POST is at state, and requires that the firmware is given its code then: a clock
// that moved on without it would run its wait out.
func (e *emuNode) reaches(t *testing.T, f *qemutest.Proc, state string, code byte) {
	t.Helper()
	e.walks(t, state)
	posts(t, f, code)
}

// walks moves the clock until the host's POST is at state, whatever the firmware does.
func (e *emuNode) walks(t *testing.T, state string) {
	t.Helper()
	for range 30 {
		if bootIs(state)(e.n.Machine().View()) {
			return
		}
		e.clk.Advance(clockStep)
		e.n.Machine().Do(machine.Command{From: byOperator(), Act: machine.Tick{}}) // refused, once what fell due is done
	}
	t.Fatalf("the POST never came to %s", state)
}

// The POST states of a machine whose capture names none.
const (
	postEarly, postMemory = "PrimaryProcessorInitializationStarted", "MemoryInitializationStarted"
)

var hostReset = machine.Reset{Target: "host", Class: machine.HostReset}

// done is the end of the host's boot.
func (e *emuNode) done() string { return e.n.modelNow().host.Complete }

func (e *emuNode) orders(t *testing.T, act machine.Act) {
	t.Helper()
	if r := e.n.Machine().Do(machine.Command{From: byOperator(), Act: act}); r.Outcome != machine.Applied {
		t.Fatalf("%+v: %+v", act, r)
	}
}

// none requires that no code waits for the test, once the feed has given what the machine did and the fake has said all.
func none(t *testing.T, f *qemutest.Proc) {
	t.Helper()
	f.Heard()
	select {
	case got := <-f.Codes():
		t.Fatalf("a code %#x came", got.Byte)
	default:
	}
}

func TestEmulatedPostCodes(t *testing.T) {
	t.Parallel()
	t.Run("T-EMUC-189", func(t *testing.T) {
		t.Run("each boot gives the codes that the set states, and one before the node none", func(t *testing.T) {
			e, f := postRig(t, "stage")
			for range 2 {
				e.orders(t, hostReset)
				e.reaches(t, f, postEarly, 1)
				e.reaches(t, f, postMemory, 2)
				e.reaches(t, f, e.done(), 0xaa)
			}
			none(t, f)
		})
		t.Run("a firmware that takes no code holds up no boot, and no reset of the host", func(t *testing.T) {
			e, f := postRig(t, "stage")
			f.TakeCodes(false)
			for range 2 {
				e.orders(t, hostReset)
				e.walks(t, postEarly)
				e.walks(t, e.done())
			}
			posts(t, f, 1) // the port was written, and what it holds is what was not taken
		})
		t.Run("a boot that hangs leaves its code the last, and goes on from there", func(t *testing.T) {
			e, f := postRig(t, "stage")
			hang := machine.Fault{Target: "host", Name: statekey.FaultPostHang, Arg: postMemory}
			e.orders(t, hang)
			e.orders(t, hostReset)
			e.reaches(t, f, postEarly, 1)
			e.reaches(t, f, postMemory, 2)
			e.clk.Advance(clockStep)
			e.clk.Advance(clockStep)
			none(t, f)
			hang.Clear, hang.Arg = true, ""
			e.orders(t, hang)
			e.reaches(t, f, e.done(), 0xaa)
		})
		t.Run("a BMC that comes back in a POST has the codes from there on", func(t *testing.T) {
			e, f := postRig(t, "levels", codedLevels()...)
			e.orders(t, machine.Fault{Target: "host", Name: statekey.FaultPostHang, Arg: postEarly})
			e.orders(t, hostReset)
			e.reaches(t, f, postEarly, 0x11)
			adminWant(t, e.n, 204, "POST", replaceAt, theBMC)
			processGone(t, f)
			g := e.run(t)
			e.orders(t, machine.Fault{Target: "host", Name: statekey.FaultPostHang, Clear: true})
			e.reaches(t, g, postMemory, 0x12)
			e.reaches(t, g, e.done(), 0xbb)
			none(t, g)
		})
		t.Run("a new level's set gives its own codes", func(t *testing.T) {
			e, f := postRig(t, "levels", codedLevels()...)
			e.orders(t, hostReset)
			e.reaches(t, f, postEarly, 0x11)
			selfMove(t, e.n, "b2")
			e.reaches(t, f, postMemory, 0x22)
			e.reaches(t, f, e.done(), 0xbb)
			none(t, f)
		})
		t.Run("a set without them gives none, and the log says so", func(t *testing.T) {
			e, f := postRig(t, "levels")
			log := e.n.cfg.Log.(*guardedBuffer)
			for deadline := time.Now().Add(failsafe); !strings.Contains(log.String(), "states no POST codes"); runtime.Gosched() {
				if time.Now().After(deadline) {
					t.Fatalf("the log:\n%s", log.String())
				}
			}
			fedAfter(t, e, hostReset)
			none(t, f)
		})
	})
}
