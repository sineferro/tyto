// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/machine"
)

// The controller's register of the host's wires, and the wires of a computer that is on: SLP_S3#, S4# and S5#, SUS_STAT# and
// PLTRST#.
const (
	wireRegister = "0x1e6ee098"
	wiresOn      = 0x37
	sleeps       = 0x07
	pulsed       = 1<<5 | 1<<8  // PLTRST# and HOST_RST_WARN
	bothEdges    = "0x1e6ee118" // has a wire's rise and fall both kept, by a bit for each
	edgeRegister = "0x1e6ee11c"
)

// needsESPI leaves the test pending where the emulator lacks the device: one asked for the help of a device it does not know
// says so and ends as well as one that knows it.
func needsESPI(t *testing.T, qemu string) {
	t.Helper()
	//nolint:gosec // the program that the environment names
	said, _ := exec.CommandContext(t.Context(), qemu, "-device", "espi-extern,help").Output()
	if !strings.Contains(string(said), "espi-extern options:") {
		t.Skipf("PENDING: the emulator that %s names has no eSPI bus to play the host on", liveQEMU)
	}
}

func TestEmulatedLiveESPI(t *testing.T) { t.Run("T-EMUC-205", liveESPI) }

// liveESPI has the image's own driver and its own tool meet the host on the eSPI bus. The steps share one boot.
func liveESPI(t *testing.T) {
	qemu, image := liveSettings(t, liveImage)
	needsESPI(t, qemu)
	rec, err := os.ReadFile(filepath.Join("..", "emulated", "testdata", "sdk.yaml"))
	testkit.Must(t, err)
	recipe := filepath.Join(t.TempDir(), "sdk.yaml")
	testkit.Must(t, os.WriteFile(recipe, []byte(strings.Replace(string(rec), "    kcs: 3\n",
		"    kcs: 3\n    espi: {temperature: card1.temp0}\n", 1)), 0o600))
	f := bootMachine(t, "counted", qemu, image, recipe, nil)
	sh, run := f.shell(t)
	defer sh.close()
	at := func(command string) string {
		out, _ := run(command)
		return string(out)
	}
	// shown waits for the firmware to have the wires of a computer that is on, or of one that is off.
	shown := func(t *testing.T, what string, on bool) {
		t.Helper()
		want := uint64(0)
		if on {
			want = wiresOn
		}
		var got string
		if !waited(liveBoot, func() bool {
			got = strings.TrimSpace(at("devmem " + wireRegister + " 32"))
			v, err := strconv.ParseUint(strings.TrimPrefix(got, "0x"), 16, 32)
			return err == nil && v&wiresOn == want
		}) {
			f.fail(t, "the wires after "+what+" are "+got)
		}
	}
	// edges is which of the host's wires changed since it was last forgotten.
	edges := func(t *testing.T) (changed uint64) {
		t.Helper()
		if !waited(liveBoot, func() (ok bool) {
			v, err := strconv.ParseUint(strings.TrimPrefix(strings.TrimSpace(at("devmem "+edgeRegister+" 32")), "0x"), 16, 32)
			changed = v
			return err == nil
		}) {
			f.fail(t, "the firmware does not tell of the wires' edges")
		}
		return changed
	}
	// oob is the data of the chipset's answer to the image's own tool.
	oob := func(t *testing.T, option string) []string {
		t.Helper()
		var lines []string
		if !waited(liveBoot, func() bool {
			_, answer, found := strings.Cut(at("oob-pch-test -d /dev/aspeed-espi-oob "+option), "Receive RX Packet")
			lines = strings.Split(answer, "\n")
			return found && len(lines) > 2
		}) {
			f.fail(t, "the tool had no answer")
		}
		return strings.Fields(strings.Join(lines[2:], " "))
	}
	host := func(a machine.Act) { act(f.e, a) }
	power := func(op machine.PowerOp) machine.Act { return machine.Power{Computer: "host", Op: op} }
	t.Run("the wires follow the computer", func(t *testing.T) {
		shown(t, "a start with the computer on", true)
		// The pulse of a reset is over before anything could read the wires in it: the controller keeps their edges. This
		// image takes no interrupt of them, so the test may have it keep each and forget them.
		at("devmem " + bothEdges + " 32 0xffffffff; devmem " + edgeRegister + " 32 0xffffffff")
		for range 2 { // what the bus still had for the firmware as the edges were forgotten comes before an answer over it
			oob(t, "-t")
		}
		if got := edges(t); got != 0 {
			t.Fatalf("wires change with nothing going on: %#x", got)
		}
		host(machine.Reset{Target: "host", Class: machine.HostReset})
		f.await(t, "the edges of the reset", liveSettle, func() bool { return edges(t)&pulsed == pulsed })
		if got := edges(t); got&sleeps != 0 {
			t.Errorf("a reset changed the sleep wires: %#x", got)
		}
		shown(t, "a reset", true)
		host(power(machine.Off))
		shown(t, "Off", false)
		host(power(machine.On))
		shown(t, "On again", true)
	})
	t.Run("the tool reads the machine's temperature and clock", func(t *testing.T) {
		for text, want := range map[string]string{"41.0": "29", "58.0": "3a"} {
			host(warmth(text))
			if got := oob(t, "-t"); len(got) != 5 || got[4] != want {
				t.Errorf("at %s the tool shows %v, want its last to be %s", text, got, want)
			}
		}
		if got := oob(t, "-r"); len(got) != 12 || got[11] != time.Now().UTC().Format("06") {
			t.Errorf("the tool shows the clock %v", got)
		}
	})
	t.Run("a firmware that restarts under a running computer finds it on", func(t *testing.T) {
		if code, _ := f.redfish("POST", liveManager+"/Actions/Manager.Reset", `{"ResetType":"GracefulRestart"}`); code >= 300 {
			t.Fatalf("the firmware answered %d to the manager's reset", code)
		}
		f.await(t, "the firmware gone", liveSettle, func() bool { return !f.up() })
		sh.close()
		f.ready(t, "the firmware back")
		shown(t, "the firmware's restart", true)
		host(warmth("33.0"))
		if got := oob(t, "-t"); len(got) != 5 || got[4] != "21" {
			t.Errorf("the tool shows %v", got)
		}
	})
	t.Run("another controller in its place finds it on", func(t *testing.T) {
		adminWant(t, f.e.n, 204, "POST", replaceAt, theBMC)
		sh.close()
		f.await(t, "the firmware gone", liveSettle, func() bool { return !f.up() })
		f.ready(t, "the new controller's firmware")
		shown(t, "the swap", true)
		host(machine.Power{Computer: "host", Op: machine.Off})
		shown(t, "Off", false)
	})
	if log := f.e.n.cfg.Log.(*guardedBuffer).String(); strings.Contains(log, "eSPI") {
		t.Errorf("the log says %q", log)
	}
}
