// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"net"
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
	file, err := os.ReadFile(recipe)
	testkit.Must(t, err)
	cfg := levelRig(t, "host", machines.Write("platforms/host/emulation/bmc.yaml", withoutParts(string(file))))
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
// not have, but for a clock chip, which has none, and without its links to controllers the platform does not have.
func withoutParts(file string) string {
	file = forLevels.ReplaceAllString(file, "  - images:")
	var out []string
	parts, clock := false, strings.Contains(file, "kind: clock")
	for _, line := range strings.Split(file, "\n") {
		switch {
		case strings.HasPrefix(line, "    i2c:"), strings.HasPrefix(line, "    links:"):
			parts = true
		case parts && !strings.HasPrefix(line, "     "):
			parts = false
		}
		if !parts || clock && (strings.HasPrefix(line, "    i2c:") || strings.Contains(line, "kind: clock")) {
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
