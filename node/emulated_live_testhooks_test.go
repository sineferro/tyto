// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"math"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/emulated"
	"github.com/sineferro/tyto/emulated/i2c"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/platform"
	"github.com/sineferro/tyto/testing/machines"
	"github.com/sineferro/tyto/testing/testkit"
)

// The live steps run a real firmware image in a real emulator behind a node, and are skipped where the environment names
// neither the emulator nor the image.
const (
	liveQEMU     = "TYTO_TEST_QEMU_ARM"
	liveImage    = "TYTO_TEST_BMC_IMAGE"
	liveCatalina = "TYTO_TEST_CATALINA_IMAGE"

	liveBoot    = 10 * time.Minute // a boot or restart of the SDK's image took one to over six minutes on a quiet host
	liveSettle  = time.Minute      // for the firmware's state to follow the machine's, whose own delays are a few seconds
	system      = "/redfish/v1/Systems/system"
	liveManager = "/redfish/v1/Managers/bmc"
)

// liveBMC is a node that runs a real image of a BMC in front of the host platform's machine, with the firmware's own Redfish
// reached directly.
type liveBMC struct {
	e      *emuNode
	client *http.Client
	base   string
}

// bootFirmware boots image under the emulation file recipe and returns once the firmware is ready. The node is the test
// t's to close, so that the steps of a parent test share it.
func bootFirmware(t *testing.T, qemu, image, recipe string, before ...func(*Node)) *liveBMC {
	t.Helper()
	return bootMachine(t, "host", qemu, image, recipe, before...)
}

// bootMachine is bootFirmware on the test roost's machine of the name given, whose platform has that name.
func bootMachine(t *testing.T, machineName, qemu, image, recipe string, before ...func(*Node)) *liveBMC {
	t.Helper()
	file, err := os.ReadFile(recipe)
	testkit.Must(t, err)
	cfg := levelRig(t, machineName, liveChanges(machineName, withoutParts(string(file)))...)
	cfg.Emulate = &EmulatedBMC{QEMU: qemu, Directory: filepath.Join(t.TempDir(), "emu"), Image: image}
	cfg.RedfishAddr, cfg.Log = testkit.Loopback(), &guardedBuffer{}
	n, err := cfg.New(t, clock.Real())
	testkit.Must(t, err)
	for _, f := range before {
		f(n)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- n.Serve(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	fw := n.bmc.(*emulatedBMC).c.Addr()
	f := &liveBMC{e: &emuNode{n: n}, base: "https://127.0.0.1",
		client: &http.Client{Timeout: time.Minute, Transport: &http.Transport{DisableKeepAlives: true,
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, fw.Network(), fw.String())
			},
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}} //nolint:gosec // the firmware's own certificate
	f.ready(t, "the firmware's service")
	return f
}

// ready waits until the firmware's manager is enabled, which it is once the firmware's own start has finished: its service
// answers before then, when its power control may not yet take a power change.
func (f *liveBMC) ready(t *testing.T, what string) {
	t.Helper()
	f.await(t, what, liveBoot, func() bool {
		_, body := f.redfish("GET", liveManager, "")
		status, _ := body["Status"].(map[string]any)
		return status["State"] == "Enabled"
	})
}

var forLevels = regexp.MustCompile(`(?m)^  - levels: \[[^\]]*\]\n    images:`)

// withoutParts is the emulation file for every level, without its parts of the I2C buses, whose signals the host platform does
// not have, but for a clock chip, which has none, and the PMBus parts, whose components liveChanges gives the platform; and
// without its links to controllers the platform does not have.
func withoutParts(file string) string {
	file = forLevels.ReplaceAllString(file, "  - images:")
	var out, entry []string
	keep := func() {
		joined := strings.Join(entry, "\n")
		if strings.Contains(joined, "kind: clock") || strings.Contains(joined, "kind: pmbus") {
			out = append(out, entry...)
		}
		entry = nil
	}
	list := "" // the list left out, or the i2c one under way
	for _, line := range strings.Split(file, "\n") {
		if list != "" && !strings.HasPrefix(line, "     ") {
			keep()
			list = ""
		}
		switch {
		case strings.HasPrefix(line, "    i2c:"):
			list = "i2c"
			out = append(out, line)
		case strings.HasPrefix(line, "    links:"):
			list = "links"
		case list == "i2c":
			if strings.HasPrefix(line, "      - ") || strings.HasPrefix(line, "      #") {
				keep()
			}
			entry = append(entry, line)
		case list == "":
			out = append(out, line)
		}
	}
	keep()
	return strings.Join(out, "\n")
}

// livePower are the components that are the power parts of the second board. Each has a second component, its input side,
// with no power region: a part measures its input volts and its temperature with its load off.
var livePower = []string{"efuse0", "hsc0", "hsc1", "hsc2", "hsc3"}

// liveChanges are the changes of the test roost that run the emulation file on the platform named, with the power parts the
// file names as components of it, powered while the host is, each with a signal for each reading.
func liveChanges(machineName, file string) []machines.Change {
	changes := []machines.Change{machines.Write("platforms/"+machineName+"/emulation/bmc.yaml", file)}
	if !strings.Contains(file, "kind: pmbus") {
		return changes
	}
	var parts, signals, charts strings.Builder
	for _, of := range livePower {
		parts.WriteString("  " + of + ": {kind: hsc}\n")
		charts.WriteString("  " + of + ": {parent: host, regions: [power], parentEvents: {ac-loss: propagate, " +
			"ac-restore: propagate, standby: propagate, power-on: propagate, power-off: propagate, dc-cycle: propagate, " +
			"ac-cycle: propagate, host-reset: propagate}}\n")
		parts.WriteString("  " + of + "-input: {kind: hsc}\n")
		for _, r := range []string{"-input.vin", ".vout", ".iout", ".pin", "-input.temp"} {
			signals.WriteString("  " + of + r + ": {from: \"noise(12.0, 0.0)\"}\n")
		}
	}
	hw := "platforms/" + machineName + "/hardware.yaml"
	return append(changes,
		machines.Replace(hw, "power:\n  sources",
			"components:\n"+parts.String()+"signals:\n"+signals.String()+"power:\n  sources"),
		machines.Replace(hw, "statechart:\n", "statechart:\n"+charts.String()))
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

// off returns once the host is off and the firmware has finished taking it off. Its system reads Off from the start of a
// forced off, and until the host's power good falls it drops a power change; it lets its power line go only then.
func (f *liveBMC) off(t *testing.T, what string) {
	t.Helper()
	f.follows(t, what, "Off")
	until(t, f.e, "the host off", powerIs(machine.PowerOff))
	f.await(t, "the firmware's power line released after "+what, liveSettle, func() bool {
		on, err := f.e.n.bmc.(*emulatedBMC).c.LineLevel("power-out")
		return err == nil && !on
	})
}

// liveSettings is the emulator and the image, or a skip that says which is missing.
func liveSettings(t *testing.T, image string) (qemu, img string) {
	t.Helper()
	if os.Getenv(liveQEMU) == "" || os.Getenv(image) == "" {
		t.Skipf("%s and %s are not both set: they name the ARM system emulator and the firmware image", liveQEMU, image)
	}
	return os.Getenv(liveQEMU), os.Getenv(image)
}

// sensed is one sensor of the firmware's.
type sensed struct {
	path, health string
	reading      float64
}

// sensors are the sensors of every chassis of the firmware's that have a reading.
func (f *liveBMC) sensors() []sensed {
	members := func(path string) (out []string) {
		_, body := f.redfish("GET", path, "")
		list, _ := body["Members"].([]any)
		for _, m := range list {
			if link, ok := m.(map[string]any); ok {
				if id, ok := link["@odata.id"].(string); ok {
					out = append(out, id)
				}
			}
		}
		return out
	}
	var out []sensed
	for _, chassis := range members("/redfish/v1/Chassis") {
		for _, path := range members(chassis + "/Sensors") {
			_, body := f.redfish("GET", path, "")
			status, _ := body["Status"].(map[string]any)
			health, _ := status["Health"].(string)
			if v, ok := body["Reading"].(float64); ok {
				out = append(out, sensed{path: path, health: health, reading: v})
			}
		}
	}
	return out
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

// inband is a request of the firmware over the interface that its recipe gives the host, which must answer with completion code
// 0 and the data's length at least min.
func (f *liveBMC) inband(t *testing.T, netFn, cmd uint8, data []byte, min int) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	r, err := f.e.n.bmc.(*emulatedBMC).c.Ask(ctx, emulated.Request{NetFn: netFn, Cmd: cmd, Data: data})
	if err != nil || r.Code != 0 || len(r.Data) < min {
		t.Fatalf("request %#x of netfn %#x: code %#x, %d bytes, %v", cmd, netFn, r.Code, len(r.Data), err)
	}
	return r.Data
}

func TestEmulatedLive(t *testing.T) {
	// The steps share the one boot of the first, which is why it is the parent's to close.
	parent := t
	var fw, cat *liveBMC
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
		f.await(t, "the machine off for the power cycle", liveSettle, func() bool { return f.wentOff(seq) })
		f.follows(t, "PowerCycle", "On")
		until(t, f.e, "the host on", powerIs(machine.PowerOn))
		f.booted(t)
		f.reset(t, "GracefulShutdown")
		f.off(t, "GracefulShutdown")
		f.reset(t, "On")
		f.follows(t, "On again", "On")
		m(f).Do(machine.Command{From: byOperator(), Act: machine.OS{Computer: "host", Response: machine.OSIgnores}})
		f.reset(t, "ForceOff")
		f.off(t, "ForceOff")
	})
	t.Run("T-EMUC-022", func(t *testing.T) {
		f := boot(t)
		m(f).Do(machine.Command{From: byOperator(), Act: machine.OS{Computer: "host", Response: machine.OSHonours}})
		f.reset(t, "On")
		f.follows(t, "On", "On")
		f.booted(t)
		seq, presses := m(f).View().Seq(), f.orders(press)
		resets := f.orders(machine.Reset{Target: "host", Class: machine.HostReset})
		code, _ := f.redfish("POST", liveManager+"/Actions/Manager.Reset", `{"ResetType":"GracefulRestart"}`)
		if code >= 300 {
			t.Fatalf("the firmware answered %d to the manager's reset", code)
		}
		f.await(t, "the firmware gone", liveSettle, func() bool { code, _ := f.redfish("GET", system, ""); return code != 200 })
		f.ready(t, "the firmware back")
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
		f.off(t, "the button")
		f.await(t, "the firmware's log of the second press", liveSettle,
			func() bool { return f.logged("Power Button Pressed") > presses })
		once("the second press")
	})
	t.Run("T-EMUC-050", func(t *testing.T) {
		f := boot(t)
		for i := range 100 {
			f.inband(t, 6, 0x01, nil, 11)                                          // Get Device ID
			f.inband(t, 0, 0x01, nil, 3)                                           // Get Chassis Status
			if got := f.inband(t, 0, 0x09, []byte{5, 0, 0}, 7); got[1]&0x7f != 5 { // Get System Boot Options
				t.Fatalf("round %d: the boot options answered parameter %d", i, got[1])
			}
		}
		for _, on := range []bool{false, true} {
			if on {
				f.reset(t, "On")
			}
			f.await(t, "the chassis status to agree with the machine", liveSettle, func() bool {
				return f.inband(t, 0, 0x01, nil, 3)[0]&1 == 1 == m(f).Powered("host") && m(f).Powered("host") == on
			})
		}
	})
	t.Run("T-EMUC-052", func(t *testing.T) {
		f := boot(t)
		f.await(t, "the host booted", liveSettle, func() bool { return machine.BootComplete(m(f).View(), "host", "OSRunning") })
		f.reset(t, "ForceOff")
		f.off(t, "ForceOff")
		code, _ := f.redfish("PATCH", system, `{"Boot":{"BootSourceOverrideEnabled":"Once","BootSourceOverrideTarget":"Pxe"}}`)
		if code >= 300 {
			t.Fatalf("the firmware answered %d to the override", code)
		}
		target := func() string { x, _ := m(f).View().Value(machine.Region("host", machine.BootTarget)); return x.Text }
		taken := func() int {
			batches, _, _ := m(f).Events(0)
			n := 0
			for _, b := range batches {
				for _, e := range b.Events {
					if e.Key == machine.Region("host", machine.BootTarget) && e.Value.Text == "Pxe" {
						n++
					}
				}
			}
			return n
		}
		overrideNow := func() string {
			_, body := f.redfish("GET", system, "")
			boot, _ := body["Boot"].(map[string]any)
			s, _ := boot["BootSourceOverrideEnabled"].(string)
			return s
		}
		f.reset(t, "On")
		f.follows(t, "On", "On")
		f.await(t, "the host to take the request", liveSettle, func() bool { return taken() >= 1 })
		f.await(t, "the firmware to forget it", liveSettle, func() bool { return overrideNow() == "Disabled" })
		f.booted(t)
		f.reset(t, "ForceOff")
		f.off(t, "ForceOff")
		f.reset(t, "On")
		f.follows(t, "On again", "On")
		f.booted(t)
		if n, got := taken(), target(); n != 1 || got != "" {
			t.Errorf("the request was taken %d times, and the host holds %q after the second start", n, got)
		}
	})
	// The second board's steps share one boot, started on a date that is not the wall's.
	t.Run("T-EMUC-036", func(t *testing.T) {
		qemu, image := os.Getenv(liveQEMU), os.Getenv(liveCatalina)
		if qemu == "" || image == "" {
			t.Skipf("PENDING: %s names no image of the second board, which keeps its date in a clock chip", liveCatalina)
		}
		day := func() string { return "setting system clock to " + time.Now().Add(ahead).UTC().Format("2006-01-02") }
		before := day()
		cat = bootFirmware(parent, qemu, image, filepath.Join("..", "platform", "testdata", "emulation", "catalina.yaml"),
			func(n *Node) { n.current().SetTime(n.clk.Now().Add(ahead)) })
		// The boot may pass midnight, so either day is the chip's.
		if console := cat.emulatedOf().ConsoleText(); !strings.Contains(console, before) && !strings.Contains(console, day()) {
			t.Errorf("the kernel did not start with the date of the chip: no %q on the console", before)
		}
		cat.dated(t, "the start")
	})
	t.Run("T-EMUC-027", func(t *testing.T) {
		qemu, image := os.Getenv(liveQEMU), os.Getenv(liveCatalina)
		if qemu == "" || image == "" {
			t.Skipf("PENDING: %s names no image of the second board, which holds the button until its host ready answers",
				liveCatalina)
		}
		if cat == nil {
			cat = bootFirmware(parent, qemu, image, filepath.Join("..", "platform", "testdata", "emulation", "catalina.yaml"))
		}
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
	second := func(t *testing.T) *liveBMC {
		if cat == nil {
			t.Skipf("PENDING: %s names no image of the second board, whose host talks to its firmware over SMBus", liveCatalina)
		}
		return cat
	}
	t.Run("T-EMUC-055", func(t *testing.T) {
		f := second(t)
		for range 100 {
			f.inband(t, 6, 0x01, nil, 11)            // Get Device ID
			f.inband(t, 6, 0x08, nil, 16)            // Get Device GUID
			f.inband(t, 0, 0x09, []byte{5, 0, 0}, 7) // Get System Boot Options
		}
		m(f).Do(machine.Command{From: byOperator(), Act: machine.OS{Computer: "host", Response: machine.OSHonours}})
		f.reset(t, "On")
		f.follows(t, "On", "On")
		f.booted(t)
		f.inband(t, 0, 0x02, []byte{5}, 0) // Chassis Control: soft shutdown
		until(t, f.e, "the host off", powerIs(machine.PowerOff))
	})
	t.Run("T-EMUC-122", func(t *testing.T) {
		f := second(t)
		f.reset(t, "On")
		f.follows(t, "On", "On")
		t.Cleanup(func() {
			f.reset(t, "ForceOff")
			f.off(t, "ForceOff")
		})
		// Each part's temperature, at a value of its own that no other sensor reads, is what the firmware shows.
		for i, of := range livePower {
			m(f).Do(machine.Command{From: byOperator(),
				Act: machine.SetSignal{Quantity: of + "-input.temp", Text: strconv.Itoa(61 + 4*i)}})
		}
		for i, of := range livePower {
			want := float64(61 + 4*i)
			f.await(t, "a sensor of the firmware's at the temperature of "+of, liveSettle, func() bool {
				return slices.ContainsFunc(f.sensors(), func(s sensed) bool { return math.Abs(s.reading-want) <= 0.5 })
			})
		}
		// Between the part's warning and fault limits: the firmware shows it as a warning, where the reading before was none.
		// The first part is the one whose temperature limits its chip starts at: 110 and 125 C.
		const past = 115.0
		at := func(v float64) (sensed, bool) {
			for _, s := range f.sensors() {
				if math.Abs(s.reading-v) <= 0.5 {
					return s, true
				}
			}
			return sensed{}, false
		}
		if s, ok := at(61); !ok || s.health != "OK" {
			t.Fatalf("the sensor of %s reads %+v before its warning limit", livePower[0], s)
		}
		before := f.logged("")
		m(f).Do(machine.Command{From: byOperator(),
			Act: machine.SetSignal{Quantity: livePower[0] + "-input.temp", Text: strconv.Itoa(int(past))}})
		var held sensed
		f.await(t, "a warning of the temperature past the part's warning limit", liveSettle, func() bool {
			s, ok := at(past)
			held = s
			return ok && s.health == "Warning"
		})
		t.Logf("the sensor %s reads health %q, and the event log gained %d entries", held.path, held.health, f.logged("")-before)
	})
	t.Run("T-EMUC-058", func(t *testing.T) {
		f := second(t)
		c := f.e.n.bmc.(*emulatedBMC).c
		ask := func() (emulated.Reply, error) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			return c.Ask(ctx, emulated.Request{NetFn: 6, Cmd: 0x01})
		}
		if r, err := ask(); err != nil || r.Code != 0 {
			t.Fatalf("before the reset: %+v, %v", r, err)
		}
		code, _ := f.redfish("POST", liveManager+"/Actions/Manager.Reset", `{"ResetType":"GracefulRestart"}`)
		if code >= 300 {
			t.Fatalf("the firmware answered %d to the manager's reset", code)
		}
		failed := false
		f.await(t, "an answer again, with no restart of the node's own", liveBoot, func() bool {
			r, err := ask()
			if err != nil || r.Code != 0 {
				failed = true
				return false
			}
			return failed
		})
	})
}

// The live steps cannot run here, but the tree they boot can be read: it must load, keeping the power parts and powering them.
func TestLiveRig(t *testing.T) {
	file, err := os.ReadFile(filepath.Join("..", "platform", "testdata", "emulation", "catalina.yaml"))
	testkit.Must(t, err)
	kept := withoutParts(string(file))
	count := func(s string) int { return strings.Count(kept, s) }
	if count("kind: pmbus") != 5 || count("kind: clock") != 1 || strings.Contains(kept, "kind: sensor") ||
		strings.Contains(kept, "links:") {
		t.Fatalf("the file kept:\n%s", kept)
	}
	sdk, err := os.ReadFile(filepath.Join("..", "emulated", "testdata", "sdk.yaml"))
	testkit.Must(t, err)
	c := levelRig(t, "host", liveChanges("host", withoutParts(string(sdk)))...)
	c.Log = &guardedBuffer{}
	_, err = c.New(t, clock.Real())
	testkit.Must(t, err)

	c = levelRig(t, "host", liveChanges("host", kept)...)
	c.Log = &guardedBuffer{}
	clk := clock.NewDriven(epoch)
	n, err := c.New(t, clk)
	testkit.Must(t, err)
	on := machine.Command{From: byOperator(), Act: machine.Power{Computer: "host", Op: machine.On}}
	if got := n.Machine().Do(on); got.Outcome != machine.Applied {
		t.Fatalf("the host was not turned on: %+v", got)
	}
	clk.Advance(time.Minute)
	recipe := n.modelNow().pl.Emulation["bmc"].Recipes[0]
	view, parts := n.Machine().View(), 0
	for _, x := range recipe.I2C {
		if x.Kind != platform.PartPMBus {
			continue
		}
		parts++
		if got := powerOf(x, view); !got.Present || !got.On || got.Valid != [i2c.Readings]bool{true, true, true, true, true} {
			t.Errorf("%s shows %+v: its readings would all be refused", x.Of, got)
		}
	}
	if parts != 5 {
		t.Errorf("%d power parts, want 5", parts)
	}
	off := machine.Command{From: byOperator(), Act: machine.Power{Computer: "host", Op: machine.Off}}
	if got := n.Machine().Do(off); got.Outcome != machine.Applied {
		t.Fatalf("the host was not turned off: %+v", got)
	}
	clk.Advance(time.Minute)
	view = n.Machine().View()
	for _, x := range recipe.I2C {
		if x.Kind != platform.PartPMBus {
			continue
		}
		got := powerOf(x, view)
		if !got.Present || got.On || got.Valid != [i2c.Readings]bool{i2c.VIN: true, i2c.TEMP: true} {
			t.Errorf("%s with its load off shows %+v: want its input volts and temperature alone", x.Of, got)
		}
	}
}
