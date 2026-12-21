// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/emulated"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/testing/machines"
	"github.com/sineferro/tyto/testing/testkit"
)

// The live steps run a real firmware image in a real emulator behind a node, and are skipped where the environment names
// neither the emulator nor the image.
const (
	liveQEMU     = "TYTO_TEST_QEMU_ARM"
	liveImage    = "TYTO_TEST_BMC_IMAGE"
	liveCatalina = "TYTO_TEST_CATALINA_IMAGE"

	liveSlack  = 5 * time.Minute // for a boot
	liveSettle = time.Minute     // for the firmware's state to follow the machine's, whose own delays are a few seconds
	system     = "/redfish/v1/Systems/system"
)

// liveBMC is a node that runs a real image of a BMC in front of the host platform's machine, with the firmware's own Redfish
// reached directly.
type liveBMC struct {
	e      *emuNode
	client *http.Client
	base   string
}

// bootFirmware boots image under the emulation file recipe and returns once the firmware answers. The node is the test
// t's to close, so that the steps of a parent test share it.
func bootFirmware(t *testing.T, qemu, image, recipe string) *liveBMC {
	t.Helper()
	file, err := os.ReadFile(recipe)
	testkit.Must(t, err)
	cfg := levelRig(t, "host", machines.Write("platforms/host/emulation/bmc.yaml", withoutParts(string(file))))
	cfg.Emulate = &EmulatedBMC{QEMU: qemu, Directory: filepath.Join(t.TempDir(), "emu"), Image: image}
	cfg.RedfishAddr, cfg.Log = testkit.Loopback(), &guardedBuffer{}
	n, err := cfg.New(t, clock.Real())
	testkit.Must(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- n.Serve(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	f := &liveBMC{e: &emuNode{n: n}, base: "https://" + n.bmc.(*emulatedBMC).c.Addr().String(),
		client: &http.Client{Timeout: time.Minute, Transport: &http.Transport{DisableKeepAlives: true,
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}} //nolint:gosec // the firmware's own certificate
	f.await(t, "the firmware's service", liveSlack, func() bool { code, _ := f.redfish("GET", system, ""); return code == 200 })
	return f
}

var forLevels = regexp.MustCompile(`(?m)^  - levels: \[[^\]]*\]\n    images:`)

// withoutParts is the emulation file for every level, without its parts of the I2C buses, whose signals the host platform does
// not have, and its links to controllers the platform does not have.
func withoutParts(file string) string {
	file = forLevels.ReplaceAllString(file, "  - images:")
	var out []string
	parts := false
	for _, line := range strings.Split(file, "\n") {
		switch {
		case strings.HasPrefix(line, "    i2c:"), strings.HasPrefix(line, "    links:"):
			parts = true
		case parts && !strings.HasPrefix(line, "     "):
			parts = false
		}
		if !parts {
			out = append(out, line)
		}
	}
	return strings.Join(out, "\n")
}

// redfish is a request of the firmware's service, with the account its documentation gives: the code and the body, 0 and nil
// where it did not answer.
func (f *liveBMC) redfish(method, path, body string) (int, map[string]any) {
	req, err := http.NewRequest(method, f.base+path, bytes.NewBufferString(body))
	if err != nil {
		return 0, nil
	}
	req.SetBasicAuth("root", "0penBmc")
	req.Header.Set("Content-Type", "application/json")
	resp, err := f.client.Do(req)
	if err != nil {
		return 0, nil
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

// await polls want until it holds, for as long as bound; the firmware tells of nothing that a test could wait on.
func (f *liveBMC) await(t *testing.T, what string, bound time.Duration, want func() bool) {
	t.Helper()
	for deadline := time.Now().Add(bound); !want(); time.Sleep(500 * time.Millisecond) {
		if time.Now().After(deadline) {
			batches, _, _ := f.e.n.Machine().Events(0)
			for _, b := range batches {
				t.Logf("machine: %s %T %+v", b.Cause.From.Kind, b.Cause.Act, b.Cause.Act)
			}
			t.Logf("node log: %s", f.e.n.cfg.Log.(*guardedBuffer).String())
			t.Fatalf("%s never came", what)
		}
	}
}

// power is the PowerState the firmware gives its system.
func (f *liveBMC) power() string {
	_, body := f.redfish("GET", system, "")
	s, _ := body["PowerState"].(string)
	return s
}

// reset asks the firmware for the reset kind, again for as long as a minute while it answers that its service is unavailable,
// which it does while its own state is still settling.
func (f *liveBMC) reset(t *testing.T, kind string) {
	t.Helper()
	var code int
	f.await(t, "the firmware to take the reset "+kind, time.Minute, func() bool {
		code, _ = f.redfish("POST", system+"/Actions/ComputerSystem.Reset", `{"ResetType":"`+kind+`"}`)
		return code != 503 && code != 0
	})
	if code >= 300 {
		t.Fatalf("the firmware answered %d to the reset %s", code, kind)
	}
}

func (f *liveBMC) follows(t *testing.T, what, state string) {
	t.Helper()
	f.await(t, "the firmware's power state "+state+" after "+what, liveSettle, func() bool { return f.power() == state })
}

// liveSettings is the emulator and the image, or a skip that says which is missing.
func liveSettings(t *testing.T, image string) (qemu, img string) {
	t.Helper()
	if os.Getenv(liveQEMU) == "" || os.Getenv(image) == "" {
		t.Skipf("%s and %s are not both set: they name the ARM system emulator and the firmware image", liveQEMU, image)
	}
	return os.Getenv(liveQEMU), os.Getenv(image)
}

// logged is how many entries of the firmware's event log have text in their message.
func (f *liveBMC) logged(text string) int {
	_, log := f.redfish("GET", system+"/LogServices/EventLog/Entries", "")
	entries, _ := log["Members"].([]any)
	n := 0
	for _, e := range entries {
		if entry, ok := e.(map[string]any); ok {
			if msg, _ := entry["Message"].(string); strings.Contains(msg, text) {
				n++
			}
		}
	}
	return n
}

// booted returns once the host has reached the end of its boot, from which its OS answers a press of the button.
func (f *liveBMC) booted(t *testing.T) {
	t.Helper()
	until(t, f.e, "the host booted", func(v machine.Instant) bool { return machine.BootComplete(v, "host", "OSRunning") })
}

// wentOff says whether the host's power went off after the machine's event seq.
func (f *liveBMC) wentOff(seq uint64) bool {
	batches, _, _ := f.e.n.Machine().Events(seq)
	for _, b := range batches {
		for _, e := range b.Events {
			if e.Key == machine.Region("host", machine.PowerRegion) && e.Value.Text == machine.PowerOff {
				return true
			}
		}
	}
	return false
}

func (f *liveBMC) orders(act machine.Act) int { return ordersOf(f.e, act) }

func TestEmulatedLive(t *testing.T) {
	// The steps share the one boot of the first, which is why it is the parent's to close.
	parent := t
	var fw *liveBMC
	boot := func(t *testing.T) *liveBMC {
		if fw == nil {
			t.Skip("no firmware was booted for it")
		}
		return fw
	}
	m := func(f *liveBMC) *machine.Core { return f.e.n.Machine() }
	press := machine.Power{Computer: "host", Op: machine.Button}
	t.Run("T-EMUC-021", func(t *testing.T) {
		qemu, image := liveSettings(t, liveImage)
		f := bootFirmware(parent, qemu, image, filepath.Join("..", "emulated", "testdata", "sdk.yaml"))
		fw = f
		f.follows(t, "the start", "Off")
		m(f).Do(machine.Command{From: byOperator(), Act: machine.OS{Computer: "host", Response: machine.OSHonours}})
		f.reset(t, "On")
		f.follows(t, "On", "On")
		until(t, f.e, "the host on", powerIs(machine.PowerOn))
		if n := f.orders(press); n != 1 {
			t.Errorf("the machine was pressed %d times for On, want once", n)
		}
		resets := f.orders(machine.Reset{Target: "host", Class: machine.HostReset})
		f.reset(t, "ForceRestart")
		f.await(t, "the machine's reset", liveSettle, func() bool {
			return f.orders(machine.Reset{Target: "host", Class: machine.HostReset}) > resets
		})
		f.follows(t, "ForceRestart", "On")
		if n := f.orders(machine.Reset{Target: "host", Class: machine.HostReset}); n != resets+1 {
			t.Errorf("the machine was reset %d times for ForceRestart, want once", n-resets)
		}
		f.booted(t)
		f.reset(t, "Nmi")
		seq := m(f).View().Seq()
		f.reset(t, "PowerCycle")
		f.await(t, "the machine off for the power cycle", liveSlack, func() bool { return f.wentOff(seq) })
		f.follows(t, "PowerCycle", "On")
		until(t, f.e, "the host on", powerIs(machine.PowerOn))
		f.booted(t)
		f.reset(t, "GracefulShutdown")
		f.follows(t, "GracefulShutdown", "Off")
		until(t, f.e, "the host off", powerIs(machine.PowerOff))
		f.reset(t, "On")
		f.follows(t, "On again", "On")
		m(f).Do(machine.Command{From: byOperator(), Act: machine.OS{Computer: "host", Response: machine.OSIgnores}})
		f.reset(t, "ForceOff")
		f.follows(t, "ForceOff", "Off")
		until(t, f.e, "the host off", powerIs(machine.PowerOff))
	})
	t.Run("T-EMUC-022", func(t *testing.T) {
		f := boot(t)
		m(f).Do(machine.Command{From: byOperator(), Act: machine.OS{Computer: "host", Response: machine.OSHonours}})
		f.reset(t, "On")
		f.follows(t, "On", "On")
		f.booted(t)
		seq, presses := m(f).View().Seq(), f.orders(press)
		resets := f.orders(machine.Reset{Target: "host", Class: machine.HostReset})
		code, _ := f.redfish("POST", "/redfish/v1/Managers/bmc/Actions/Manager.Reset", `{"ResetType":"GracefulRestart"}`)
		if code >= 300 {
			t.Fatalf("the firmware answered %d to the manager's reset", code)
		}
		f.await(t, "the firmware gone", liveSettle, func() bool { code, _ := f.redfish("GET", system, ""); return code != 200 })
		f.await(t, "the firmware back", liveSlack, func() bool { code, _ := f.redfish("GET", system, ""); return code == 200 })
		f.follows(t, "the firmware's restart", "On")
		if got := m(f).View().Seq(); got != seq || f.orders(press) != presses ||
			f.orders(machine.Reset{Target: "host", Class: machine.HostReset}) != resets || !m(f).Powered("host") {
			t.Errorf("the host noticed the firmware's restart: seq %d to %d", seq, got)
		}
	})
	t.Run("T-EMUC-024", func(t *testing.T) {
		f := boot(t)
		m(f).Do(machine.Command{From: byOperator(), Act: machine.OS{Computer: "host", Response: machine.OSHonours}})
		adminWant(t, f.e.n, 204, "POST", "/admin/v1/machine/button-hold", hostBody)
		until(t, f.e, "the host off", powerIs(machine.PowerOff))
		f.follows(t, "the hold", "Off")
		// a press while the hold is shown is the same press to the firmware
		f.await(t, "the hold's line released", emulated.Held+liveSettle, func() bool {
			on, err := f.e.n.bmc.(*emulatedBMC).c.LineLevel("power-button")
			return err == nil && !on
		})
		// the firmware sees a front panel press and does not answer it on its own lines, which the machine would take as a
		// second press, refused or not
		words := logLines(t)
		once := func(what string) {
			t.Helper()
			if n := words.count(emulated.PowerOut) + words.count(emulated.ResetOut); n != 0 {
				t.Errorf("the firmware answered %s on its power or reset line %d times", what, n)
			}
		}
		presses := f.logged("Power Button Pressed")
		adminWant(t, f.e.n, 204, "POST", "/admin/v1/machine/button", hostBody)
		f.follows(t, "the button", "On")
		f.booted(t)
		f.await(t, "the firmware's log of the power button", liveSettle,
			func() bool { return f.logged("Power Button Pressed") > presses })
		once("the power button")
		presses = f.logged("Power Button Pressed")
		resets := f.logged("Reset Button Pressed")
		seq := m(f).View().Seq()
		adminWant(t, f.e.n, 204, "POST", "/admin/v1/machine/reset-button", hostBody)
		f.await(t, "the firmware's log of the reset button", liveSettle,
			func() bool { return f.logged("Reset Button Pressed") > resets })
		until(t, f.e, "the host reset", func(machine.Instant) bool {
			batches, _, _ := m(f).Events(seq)
			return slices.ContainsFunc(batches, func(b machine.Batch) bool { return b.Cause.From.Kind == machine.Operator })
		})
		f.follows(t, "the reset button", "On")
		f.booted(t)
		once("the reset button")
		adminWant(t, f.e.n, 204, "POST", "/admin/v1/machine/button", hostBody)
		until(t, f.e, "the host off", powerIs(machine.PowerOff))
		f.follows(t, "the button", "Off")
		f.await(t, "the firmware's log of the second press", liveSettle,
			func() bool { return f.logged("Power Button Pressed") > presses })
		once("the second press")
	})
	t.Run("T-EMUC-027", func(t *testing.T) {
		qemu, image := os.Getenv(liveQEMU), os.Getenv(liveCatalina)
		if qemu == "" || image == "" {
			t.Skipf("PENDING: %s names no image of the second board, which holds the button until its host ready answers",
				liveCatalina)
		}
		cat := bootFirmware(t, qemu, image, filepath.Join("..", "platform", "testdata", "emulation", "catalina.yaml"))
		cat.follows(t, "the start", "Off")
		m(cat).Do(machine.Command{From: byOperator(), Act: machine.OS{Computer: "host", Response: machine.OSHonours}})
		cat.reset(t, "On")
		cat.follows(t, "On", "On")
		until(t, cat.e, "the host on", powerIs(machine.PowerOn))
		resets := cat.orders(machine.Reset{Target: "host", Class: machine.HostReset})
		cat.reset(t, "ForceRestart")
		cat.await(t, "the machine's reset", liveSettle, func() bool {
			return cat.orders(machine.Reset{Target: "host", Class: machine.HostReset}) > resets
		})
		cat.follows(t, "ForceRestart", "On")
		cat.reset(t, "GracefulShutdown")
		cat.follows(t, "GracefulShutdown", "Off")
		if n := cat.orders(machine.Power{Computer: "host", Op: machine.ButtonHold}); n != 0 {
			t.Errorf("the press the firmware held for the host ready line was taken for a hold %d times", n)
		}
	})
}
