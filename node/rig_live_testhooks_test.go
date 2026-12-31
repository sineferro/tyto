// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/emulated"
	"github.com/sineferro/tyto/emulated/emutest"
	"github.com/sineferro/tyto/machine"
)

// The account that the image's documentation gives.
const shellUser, shellPassword = "root", "0penBmc"

// The live steps run a real firmware image in a real emulator behind a node, and are skipped where the environment names
// neither the emulator nor the image.
const (
	liveQEMU     = "TYTO_TEST_QEMU_ARM"
	liveImage    = "TYTO_TEST_BMC_IMAGE"
	liveCatalina = "TYTO_TEST_CATALINA_IMAGE"

	liveBoot    = 10 * time.Minute // a boot or restart of the SDK's image took one to over six minutes on a quiet host
	liveSettle  = time.Minute      // for the firmware's state to follow the machine's, whose own delays are a few seconds
	liveSystem  = "/redfish/v1/Systems/system"
	liveManager = "/redfish/v1/Managers/bmc"
)

var forLevels = regexp.MustCompile(`(?m)^  - levels: \[[^\]]*\]\n    images:`)

// liveBMC is a node that runs a real image of a BMC in front of the host platform's machine, with the firmware's own Redfish
// reached directly.
type liveBMC struct {
	e      *emuNode
	client *http.Client
	base   string
}

// await polls want until it holds, for as long as bound; the firmware tells of nothing that a test could wait on.
func (f *liveBMC) await(t *testing.T, what string, bound time.Duration, want func() bool) {
	t.Helper()
	if !waited(bound, want) {
		f.fail(t, what+" never came")
	}
}

// emulatedOf is the node's emulated controller.
func (f *liveBMC) emulatedOf() *emulated.Controller { return f.e.n.bmc.(*emulatedBMC).Emulator() }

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

// reset asks the firmware for the reset kind, again for as long as a minute while it answers that its service is unavailable,
// which it does while its own state is still settling.
func (f *liveBMC) reset(t *testing.T, kind string) {
	t.Helper()
	var code int
	f.await(t, "the firmware to take the reset "+kind, time.Minute, func() bool {
		code, _ = f.redfish("POST", liveSystem+"/Actions/ComputerSystem.Reset", `{"ResetType":"`+kind+`"}`)
		return code != 503 && code != 0
	})
	if code >= 300 {
		t.Fatalf("the firmware answered %d to the reset %s", code, kind)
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

// bootMachine is bootFirmware on the test roost's machine of the name given, whose platform has that name; see, where it
// is not nil, is given the console as it is read.
func bootMachine(t *testing.T, machineName, qemu, image, recipe string, see io.Writer, before ...func(*Node)) *liveBMC {
	t.Helper()
	file, err := os.ReadFile(recipe)
	testkit.Must(t, err)
	if !playsADC(t, qemu) {
		file = []byte(without(string(file), "adc"))
	}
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
	fw := n.bmc.(*emulatedBMC).Emulator().Addr()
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

// liveSettings is the emulator and the image, or a skip that says which is missing.
func liveSettings(t *testing.T, image string) (qemu, img string) {
	t.Helper()
	if os.Getenv(liveQEMU) == "" || os.Getenv(image) == "" {
		t.Skipf("%s and %s are not both set: they name the ARM system emulator and the firmware image", liveQEMU, image)
	}
	return os.Getenv(liveQEMU), os.Getenv(image)
}
