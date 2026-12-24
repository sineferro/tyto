// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/emulated"
	"github.com/sineferro/tyto/emulated/emutest"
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
	return bootMachine(t, "host", qemu, image, recipe, nil, before...)
}

// bootMachine is bootFirmware on the test roost's machine of the name given, whose platform has that name; see, where it
// is not nil, is given the console as it is read.
func bootMachine(t *testing.T, machineName, qemu, image, recipe string, see io.Writer, before ...func(*Node)) *liveBMC {
	t.Helper()
	file, err := os.ReadFile(recipe)
	testkit.Must(t, err)
	cfg := levelRig(t, machineName, liveChanges(machineName, withoutParts(string(file)))...)
	cfg.Emulate = &EmulatedBMC{QEMU: qemu, Directory: filepath.Join(t.TempDir(), "emu"), Image: image,
		record: consoleTo(see, emutest.Record(t, strings.TrimSuffix(filepath.Base(recipe), ".yaml")))}
	cfg.Emulate.forwards = []int{22} // for a journey that acts at the BMC's shell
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

// consoleLatch remembers that the console showed one of its lines: the controller's ring loses a line that the boot writes
// early long before anything answers.
type consoleLatch struct {
	mu    sync.Mutex
	lines []string
	tail  []byte // the end of what was read, so that a line is found across two writes
	found bool
}

func latchOn(lines ...string) *consoleLatch { return &consoleLatch{lines: lines} }

func (l *consoleLatch) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.found {
		return len(p), nil
	}
	l.tail = append(l.tail, p...)
	keep := 0
	for _, line := range l.lines {
		l.found = l.found || bytes.Contains(l.tail, []byte(line))
		keep = max(keep, len(line)-1)
	}
	l.tail = append(l.tail[:0], l.tail[max(0, len(l.tail)-keep):]...)
	return len(p), nil
}

func (l *consoleLatch) seen() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.found
}

// consoleTo writes to each of the writers there is, nil where there is none.
func consoleTo(writers ...io.Writer) io.Writer {
	writers = slices.DeleteFunc(writers, func(w io.Writer) bool { return w == nil })
	if len(writers) == 0 {
		return nil
	}
	return io.MultiWriter(writers...)
}

// dayLines are the lines by which a kernel says that it started on the day of at, or on the next, which a boot may reach.
func dayLines(at time.Time) []string {
	line := func(d time.Time) string { return "setting system clock to " + d.UTC().Format("2006-01-02") }
	return []string{line(at), line(at.Add(24 * time.Hour))}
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
var livePower = []string{"efuse0", "hsc2", "hsc3"}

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
	if !waited(bound, want) {
		f.fail(t, what+" never came")
	}
}

// waited reports whether want held within the bound.
func waited(bound time.Duration, want func() bool) bool {
	for deadline := time.Now().Add(bound); !want(); time.Sleep(500 * time.Millisecond) {
		if time.Now().After(deadline) {
			return false
		}
	}
	return true
}

// fail ends the test with what the machine did and the node logged.
func (f *liveBMC) fail(t *testing.T, msg string) {
	t.Helper()
	batches, _, _ := f.e.n.Machine().Events(0)
	for _, b := range batches {
		t.Logf("machine: %s %T %+v", b.Cause.From.Kind, b.Cause.Act, b.Cause.Act)
	}
	t.Logf("node log: %s", f.e.n.cfg.Log.(*guardedBuffer).String())
	t.Fatal(msg)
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
	var got string
	if !waited(liveSettle, func() bool { got = f.power(); return got == state }) {
		f.fail(t, "the firmware's power state "+state+" after "+what+" never came: it read "+powerName(got))
	}
}

// shows returns once the machine shows want. The firmware brings it about in its own time, after it has accepted the
// request, so the wait is a live one and not that of a node in one process.
func (f *liveBMC) shows(t *testing.T, what string, want func(machine.Instant) bool) {
	t.Helper()
	if m := f.e.n.Machine(); !waited(liveSettle, func() bool { return want(m.View()) }) {
		f.fail(t, "the machine never showed "+what)
	}
}

// powerName is a PowerState the firmware gave, named in fixed words: a failure quotes no byte of the firmware's.
func powerName(s string) string {
	switch s {
	case "On", "Off", "PoweringOn", "PoweringOff", "Paused":
		return s
	case "":
		return "no power state"
	}
	return "a power state of no known name"
}

// off returns once the host is off and the firmware has finished taking it off. Its system reads Off from the start of a
// forced off, and until the host's power good falls it drops a power change; it lets its power line go only then.
func (f *liveBMC) off(t *testing.T, what string) {
	t.Helper()
	f.follows(t, what, "Off")
	f.shows(t, "the host off", powerIs(machine.PowerOff))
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

// sensed is one sensor of the firmware's, its reading not a number where it has none.
type sensed struct {
	path, kind, health string
	reading            float64
}

// members are the links of the collection at path.
func (f *liveBMC) members(path string) (out []string) {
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

// sensors are the sensors of every chassis of the firmware's.
func (f *liveBMC) sensors() []sensed {
	var out []sensed
	for _, chassis := range f.members("/redfish/v1/Chassis") {
		for _, path := range f.members(chassis + "/Sensors") {
			one, _ := f.sensor(path)
			out = append(out, one)
		}
	}
	return out
}

// sensor is the sensor at path as the firmware shows it, and the body that says so.
func (f *liveBMC) sensor(path string) (sensed, map[string]any) {
	_, body := f.redfish("GET", path, "")
	status, _ := body["Status"].(map[string]any)
	health, _ := status["Health"].(string)
	kind, _ := body["ReadingType"].(string)
	v, ok := body["Reading"].(float64)
	if !ok {
		v = math.NaN()
	}
	return sensed{path: path, kind: kind, health: health, reading: v}, body
}

// upperLimits are the warning and critical thresholds above the reading that a sensor's body publishes, NaN for one it
// does not.
func upperLimits(body map[string]any) (caution, critical float64) {
	all, _ := body["Thresholds"].(map[string]any)
	of := func(name string) float64 {
		one, _ := all[name].(map[string]any)
		if v, ok := one["Reading"].(float64); ok {
			return v
		}
		return math.NaN()
	}
	return of("UpperCaution"), of("UpperCritical")
}

// pastThreshold is the temperature to drive for those thresholds, and the health the firmware is to show for it: above
// its warning threshold and below its critical one, in whole degrees where one lies between; past its critical one where
// it publishes no warning. With neither it shows nothing to hold it to, and the part is driven between the warning and
// fault limits of its chip: 110 and 125 C for the first part.
func pastThreshold(caution, critical float64) (float64, string) {
	switch {
	case math.IsNaN(caution) && math.IsNaN(critical):
		return 115, ""
	case math.IsNaN(caution):
		return math.Floor(critical) + 1, "Critical"
	}
	next := math.Floor(caution) + 1
	if !(critical > caution) {
		return next, "Warning"
	}
	middle := (caution + critical) / 2
	if v := max(next, math.Floor(middle)); v < critical {
		return v, "Warning"
	}
	return middle, "Warning"
}

// logTemperatures records every temperature sensor that the firmware shows, a reading it lacks as NaN.
func (f *liveBMC) logTemperatures(t *testing.T) {
	t.Helper()
	for _, s := range f.sensors() {
		if s.kind == "Temperature" || strings.Contains(s.path, "temperature") {
			t.Logf("temperature sensor %s reads %v, health %q", s.path, s.reading, s.health)
		}
	}
}

// logPower records what the firmware says of the power after an order, and what its power line does.
func (f *liveBMC) logPower(t *testing.T, after string) {
	t.Helper()
	t.Logf("after %s the system reads %q", after, f.power())
	all := f.members("/redfish/v1/Chassis")
	t.Logf("after %s the firmware lists %d chassis", after, len(all))
	for _, chassis := range all {
		_, body := f.redfish("GET", chassis, "")
		t.Logf("after %s the chassis %s reads PowerState %v", after, chassis, body["PowerState"])
	}
	on, err := f.emulatedOf().LineLevel("power-out")
	t.Logf("after %s the power line is asserted: %v (%v)", after, on, err)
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
	f.shows(t, "the host booted", func(v machine.Instant) bool { return machine.BootComplete(v, "host", "OSRunning") })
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
		f.shows(t, "the host on", powerIs(machine.PowerOn))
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
		f.shows(t, "the host on", powerIs(machine.PowerOn))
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
		f.shows(t, "the host off", powerIs(machine.PowerOff))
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
		f.shows(t, "the host reset", func(machine.Instant) bool {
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
		days := dayLines(time.Now().Add(ahead))
		started := latchOn(days...)
		cat = bootMachine(parent, "host", qemu, image, filepath.Join("..", "platform", "testdata", "emulation", "catalina.yaml"),
			started, func(n *Node) { n.current().SetTime(n.clk.Now().Add(ahead)) })
		if !started.seen() {
			t.Errorf("the kernel did not start with the date of the chip: no %q on the console", days[0])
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
		m(cat).Do(machine.Command{From: byOperator(), Act: machine.OS{Computer: "host", Response: machine.OSHonours}})
		// The image's restore policy starts the host once the firmware is ready, with the same held press as a reset On: a
		// host the firmware started itself is not started again.
		var state string
		if !waited(liveSettle, func() bool { state = cat.power(); return state == "Off" || state == "On" }) {
			cat.fail(t, "the firmware's power state after the start never came: it read "+powerName(state))
		}
		if state == "Off" {
			cat.reset(t, "On")
			cat.follows(t, "On", "On")
		}
		cat.shows(t, "the host on", powerIs(machine.PowerOn))
		cat.booted(t)
		resets := cat.orders(machine.Reset{Target: "host", Class: machine.HostReset})
		cat.reset(t, "ForceRestart")
		cat.await(t, "the machine's reset", liveSettle, func() bool {
			return cat.orders(machine.Reset{Target: "host", Class: machine.HostReset}) > resets
		})
		cat.follows(t, "ForceRestart", "On")
		cat.booted(t)
		cat.reset(t, "GracefulShutdown")
		cat.off(t, "GracefulShutdown")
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
		f.off(t, "the soft shutdown")
	})
	t.Run("T-EMUC-122", func(t *testing.T) {
		f := second(t)
		f.reset(t, "On")
		f.follows(t, "On", "On")
		t.Cleanup(func() {
			// This image runs nothing for a forced off, so it only records what follows one, over longer than the 8 s that a
			// hold of the button takes; the host is taken off by its OS.
			f.reset(t, "ForceOff")
			time.Sleep(30 * time.Second)
			f.logPower(t, "ForceOff")
			if m(f).Powered("host") {
				m(f).Do(machine.Command{From: byOperator(), Act: machine.OS{Computer: "host", Response: machine.OSHonours}})
				f.booted(t)
				f.reset(t, "GracefulShutdown")
			}
			f.off(t, "the cleanup")
		})
		// Each part's temperature, at a value of its own that no other sensor reads, is what the firmware shows.
		for i, of := range livePower {
			m(f).Do(machine.Command{From: byOperator(),
				Act: machine.SetSignal{Quantity: of + "-input.temp", Text: strconv.Itoa(61 + 4*i)}})
		}
		// The readings are recorded once they have had their time to follow, whether or not all of them did.
		follow := func() bool {
			all := f.sensors()
			for i := range livePower {
				if !slices.ContainsFunc(all, func(s sensed) bool { return math.Abs(s.reading-float64(61+4*i)) <= 0.5 }) {
					return false
				}
			}
			return true
		}
		for deadline := time.Now().Add(liveSettle); !follow() && time.Now().Before(deadline); time.Sleep(500 * time.Millisecond) {
		}
		f.logTemperatures(t)
		for i, of := range livePower {
			want := float64(61 + 4*i)
			f.await(t, "a sensor of the firmware's at the temperature of "+of, liveSettle, func() bool {
				return slices.ContainsFunc(f.sensors(), func(s sensed) bool { return math.Abs(s.reading-want) <= 0.5 })
			})
		}
		// The firmware warns by thresholds of its own, which need not be the limits of the part's chip. The first part is the one
		// followed here.
		var path string
		for _, s := range f.sensors() {
			if math.Abs(s.reading-61) <= 0.5 {
				path = s.path
				break
			}
		}
		last, body := f.sensor(path)
		if path == "" || last.health != "OK" {
			t.Fatalf("the sensor of %s reads %+v before its warning threshold", livePower[0], last)
		}
		caution, critical := upperLimits(body)
		t.Logf("the sensor %s publishes UpperCaution %v and UpperCritical %v", path, caution, critical)
		past, want := pastThreshold(caution, critical)
		before := f.logged("")
		got := m(f).Do(machine.Command{From: byOperator(),
			Act: machine.SetSignal{Quantity: livePower[0] + "-input.temp", Text: strconv.FormatFloat(past, 'f', -1, 64)}})
		if got.Outcome != machine.Applied {
			t.Fatalf("the temperature of %s was not set: %+v", livePower[0], got)
		}
		reached := func(want func(sensed) bool) bool {
			for deadline := time.Now().Add(liveSettle); ; time.Sleep(500 * time.Millisecond) {
				if last, _ = f.sensor(path); want(last) {
					return true
				}
				if time.Now().After(deadline) {
					return false
				}
			}
		}
		if !reached(func(s sensed) bool { return math.Abs(s.reading-past) <= 0.5 }) {
			t.Fatalf("the reading never followed the part to %v: last reading %v, health %q", past, last.reading, last.health)
		}
		if want == "" {
			t.Log("the firmware publishes no upper threshold for this sensor")
			// Health may lag the reading; wait for it to move so that what is logged below is where it ends.
			reached(func(s sensed) bool { return s.health != "OK" })
		} else if !reached(func(s sensed) bool { return s.health == want }) {
			t.Fatalf("no %s health at %v, past the threshold: last reading %v, health %q", want, past, last.reading, last.health)
		}
		t.Logf("the sensor %s reads %v, health %q, and the event log gained %d entries", path, last.reading, last.health,
			f.logged("")-before)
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

func TestLiveLimits(t *testing.T) {
	none := math.NaN()
	same := func(a, b float64) bool { return a == b || math.IsNaN(a) && math.IsNaN(b) }
	for _, c := range []struct {
		name, body        string
		caution, critical float64
		drive             float64
		health            string
	}{
		{"both", `{"Thresholds":{"UpperCaution":{"Reading":85},"UpperCritical":{"Reading":95},"LowerCaution":{"Reading":5}}}`,
			85, 95, 90, "Warning"},
		{"a warning alone", `{"Thresholds":{"UpperCaution":{"Reading":85.5}}}`, 85.5, none, 86, "Warning"},
		{"a critical alone", `{"Thresholds":{"UpperCritical":{"Reading":110}}}`, none, 110, 111, "Critical"},
		{"no thresholds", `{"Reading":61}`, none, none, 115, ""},
		{"not numbers", `{"Thresholds":{"UpperCaution":{"Reading":null},"UpperCritical":{"Reading":"95"}}}`,
			none, none, 115, ""},
		{"close", `{"Thresholds":{"UpperCaution":{"Reading":85},"UpperCritical":{"Reading":87}}}`, 85, 87, 86, "Warning"},
		{"no degree between", `{"Thresholds":{"UpperCaution":{"Reading":85},"UpperCritical":{"Reading":86}}}`,
			85, 86, 85.5, "Warning"},
		{"a critical below", `{"Thresholds":{"UpperCaution":{"Reading":85},"UpperCritical":{"Reading":80}}}`,
			85, 80, 86, "Warning"},
	} {
		var body map[string]any
		testkit.Must(t, json.Unmarshal([]byte(c.body), &body))
		caution, critical := upperLimits(body)
		if !same(caution, c.caution) || !same(critical, c.critical) {
			t.Errorf("%s: thresholds %v and %v, want %v and %v", c.name, caution, critical, c.caution, c.critical)
		}
		if v, health := pastThreshold(c.caution, c.critical); v != c.drive || health != c.health {
			t.Errorf("%s: drives %v for health %q; want %v, %q", c.name, v, health, c.drive, c.health)
		}
	}
}

// The live steps cannot run here, but the tree they boot can be read: it must load, keeping the power parts and powering them.
func TestLiveRig(t *testing.T) {
	file, err := os.ReadFile(filepath.Join("..", "platform", "testdata", "emulation", "catalina.yaml"))
	testkit.Must(t, err)
	kept := withoutParts(string(file))
	count := func(s string) int { return strings.Count(kept, s) }
	if count("kind: pmbus") != 3 || count("kind: clock") != 1 || strings.Contains(kept, "kind: sensor") ||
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
	if parts != 3 {
		t.Errorf("%d power parts, want 3", parts)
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

// The live steps' check of an early line of the console, on a firmware that writes more after it than its ring keeps.
func TestConsoleLatch(t *testing.T) {
	const line = "setting system clock to 2028-01-26"
	t.Run("a line that the ring has lost is remembered", func(t *testing.T) {
		started, end := latchOn(line), latchOn("the end")
		cfg, p := emuRig(t, true)
		dir := t.TempDir()
		t.Setenv(emutest.RecordDir, dir)
		cfg.Emulate.record = consoleTo(started, emutest.Record(t, "bmc"), nil, end)
		e, f := emuUp(t, cfg, p)
		f.Write(line + "\n" + strings.Repeat("kernel: more of the boot\n", 80<<10/25) + "the end\n")
		// the ring takes what is read before the writers do
		for deadline := time.Now().Add(failsafe); !end.seen(); runtime.Gosched() {
			if time.Now().After(deadline) {
				t.Fatal("the console was never read to its end")
			}
		}
		if strings.Contains(e.n.bmc.(*emulatedBMC).c.ConsoleText(), line) {
			t.Error("the ring still holds the line: the case does not say anything")
		}
		if !started.seen() {
			t.Error("the line was not remembered")
		}
		recorded, err := filepath.Glob(filepath.Join(dir, "*-bmc-console.log"))
		testkit.Must(t, err)
		if len(recorded) != 1 {
			t.Fatalf("the console was recorded in %q", recorded)
		}
		if b, err := os.ReadFile(recorded[0]); err != nil || !bytes.Contains(b, []byte(line)) {
			t.Errorf("the record does not hold the line: %v", err)
		}
	})
	t.Run("a line is found however it is split across writes, and no other", func(t *testing.T) {
		text := "boot: " + line + " UTC\n"
		for at := range len(text) {
			l := latchOn("another line", line)
			for _, part := range []string{text[:at], text[at:]} {
				_, _ = l.Write([]byte(part))
			}
			if !l.seen() {
				t.Errorf("split at %d the line was not found", at)
			}
		}
		l := latchOn(line)
		for _, b := range []byte(text) {
			_, _ = l.Write([]byte{b})
		}
		if !l.seen() {
			t.Error("a line written byte by byte was not found")
		}
		other := latchOn(line)
		_, _ = other.Write([]byte("setting system clock to 2028-01-2"))
		_, _ = other.Write([]byte("7\n"))
		if other.seen() {
			t.Error("another line was taken for it")
		}
	})
}
