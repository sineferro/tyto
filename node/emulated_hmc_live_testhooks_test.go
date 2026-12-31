// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"context"
	"crypto/tls"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/emulated/emutest"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/node/board"
	"github.com/sineferro/tyto/node/nodetest"
	surf "github.com/sineferro/tyto/view/life"
)

const (
	liveHMC = "TYTO_TEST_HMC_IMAGE"
	// liveHMCAccount is user:password, the HMC firmware's account, which the BMC logs in to it with; optional.
	liveHMCAccount = "TYTO_TEST_HMC_ACCOUNT"
	// liveHMCAsks, where 1, runs the boot that waits for the second board's firmware to ask its peer, which the image
	// named never does under its recipe.
	liveHMCAsks = "TYTO_TEST_HMC_ASKS"
)

// liveEnv is the values of the variables named, or a skip that says which is not set.
func liveEnv(t *testing.T, names ...string) []string {
	t.Helper()
	var out []string
	for _, name := range names {
		v := os.Getenv(name)
		if v == "" {
			t.Skipf("%s is not set: the step runs real firmware", name)
		}
		out = append(out, v)
	}
	return out
}

// liveRecipe is an emulation file of testdata for every level, without its analog inputs, whose signals the relay platform does
// not have, and without what stands under the key drop.
func liveRecipe(t *testing.T, name, drop string) string {
	t.Helper()
	file, err := os.ReadFile(filepath.Join("testdata", "emulation", name))
	testkit.Must(t, err)
	kept := without(forLevels.ReplaceAllString(string(file), "  - images:"), "adc")
	if drop != "" {
		kept = without(kept, drop)
	}
	return kept
}

// without is the emulation file without the key of its recipes.
func without(file, key string) string {
	var out []string
	in := false
	for _, line := range strings.Split(file, "\n") {
		switch {
		case strings.HasPrefix(line, "    "+key+":"):
			in = true
		case in && !strings.HasPrefix(line, "     "):
			in = false
		}
		if !in {
			out = append(out, line)
		}
	}
	return strings.Join(out, "\n")
}

// liveNode serves the relay machine, its relayed controller named hmc, with the controllers given emulated from their
// files.
func liveNode(t *testing.T, qemu string, files, images map[string]string) *emuNode {
	t.Helper()
	changes := machines.RelayedAs("hmc")
	for id, file := range files {
		changes = append(changes, machines.Write("platforms/relay/emulation/"+id+".yaml", file))
	}
	cfg := levelRig(t, "relay", changes...)
	dir := filepath.Join(testkit.SocketDir(t), "e")
	of := func(id string) *EmulatedBMC {
		if images[id] == "" {
			return nil
		}
		e := &EmulatedBMC{QEMU: qemu, Directory: dir, Image: images[id], record: emutest.Record(t, id)}
		if id == "bmc" {
			e.forwards = []int{22} // for a journey that acts at the BMC's shell
		}
		if id == string(hmcID) {
			e.User, e.Password, _ = strings.Cut(os.Getenv(liveHMCAccount), ":")
		}
		return e
	}
	cfg.Emulate, cfg.EmulateHMC = of("bmc"), of("hmc")
	cfg.RedfishAddr, cfg.Log = testkit.Loopback(), &guardedBuffer{}
	n, err := cfg.New(t, clock.Real())
	testkit.Must(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- n.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		defer func() { t.Log(cfg.Log.String()) }()
		nodetest.Within(t, done)
	})
	return &emuNode{n: n}
}

// firmwareUp waits for the firmware of c to have answered.
func firmwareUp(t *testing.T, e *emuNode, c *emulatedBMC) {
	t.Helper()
	(&liveBMC{e: e}).await(t, "the firmware of the "+string(c.id), liveBoot,
		func() bool { return c.Surface().Status().State == surf.Up })
}

func TestLiveHMC(t *testing.T) {
	t.Run("T-EMUC-064", func(t *testing.T) {
		// This image configures no aggregation source under the recipe and asks its peer nothing, prompted or not.
		const pending = "PENDING: the firmware asks nothing over its link within a boot; the recipe gives it no peer to aggregate"
		if os.Getenv(liveHMCAsks) != "1" {
			t.Skip(pending + " (" + liveHMCAsks + "=1 boots it and waits)")
		}
		env := liveEnv(t, liveQEMU, liveCatalina)
		asked := make(chan string, 1)
		note := func(path string) {
			select {
			case asked <- path:
			default:
			}
		}
		askingLinks.set(note)
		defer askingLinks.set(nil)
		recipe := liveRecipe(t, "catalina.yaml", "i2c")
		e := liveNode(t, env[0], map[string]string{"bmc": recipe}, map[string]string{"bmc": env[1]})
		// The link is dark while the host is off or booting, as the relayed controller is on the host's power.
		m := e.n.Machine()
		m.Do(machine.Command{From: byOperator(), Act: machine.OS{Computer: "host", Response: machine.OSHonours}})
		on := machine.Command{From: byOperator(), Act: machine.Power{Computer: "host", Op: machine.On}}
		if got := m.Do(on); got.Outcome != machine.Applied {
			t.Fatalf("the host's power on was %v", got.Outcome)
		}
		complete := e.n.modelNow().host.Complete
		// The firmware is not up yet, so the host's BIOS waits out its ask, which alone takes machine.BIOSWait.
		(&liveBMC{e: e}).shows(t, "the host booted",
			func(v machine.Instant) bool { return machine.BootComplete(v, "host", complete) })
		select {
		case path := <-asked:
			t.Logf("the firmware asked %s over its link", path)
		case <-time.After(liveBoot):
			t.Skip(pending)
		}
	})
	t.Run("T-EMUC-069", func(t *testing.T) {
		// The stand-in knows nothing of the machine's paths: the BMC asks it for one that the simulated HMC answers with
		// Board_0, and whatever it answers is its own. With its account given, the answer is no refusal of a login.
		t.Run("behind a simulated BMC, the HMC's firmware answers what the BMC relays to it", func(t *testing.T) {
			env := liveEnv(t, liveQEMU, liveHMC)
			e := liveNode(t, env[0], map[string]string{"hmc": liveRecipe(t, "gb200nvl.yaml", "")},
				map[string]string{"hmc": env[1]})
			firmwareUp(t, e, e.n.behind)
			addr := e.n.RedfishAddr().String()
			// The BMC gives the firmware board.AskBound to answer, longer than nodetest.GetWith waits.
			req, err := http.NewRequest("GET", "https://"+addr+hmcPath, http.NoBody)
			testkit.Must(t, err)
			req.Header.Set("X-Auth-Token", nodetest.LoginAt(t, addr, replayAccount))
			client := &http.Client{Timeout: 2 * board.AskBound, Transport: &http.Transport{DisableKeepAlives: true,
				TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}} //nolint:gosec // the node's own certificate
			resp, err := client.Do(req)
			testkit.Must(t, err)
			defer resp.Body.Close()
			raw, err := io.ReadAll(resp.Body)
			testkit.Must(t, err)
			code, body := resp.StatusCode, string(raw)
			switch {
			case code == http.StatusServiceUnavailable:
				t.Errorf("relayed = %d %q, the BMC's own word for a silent HMC", code, body)
			case strings.Contains(body, "Board_0"):
				t.Errorf("relayed = %d %q, the simulated HMC's answer", code, body)
			case os.Getenv(liveHMCAccount) != "" && code == http.StatusUnauthorized:
				t.Errorf("relayed = %d with the HMC's account given", code)
			}
		})
		// No public image with a link aggregates its HMC, so the request is made at the BMC's shell: it is spliced to the HMC
		// emulator's forward of the port the link names, whatever the HMC's firmware does with it there.
		t.Run("both emulated, each firmware answers and the BMC's link is spliced to the forward of the HMC's port",
			func(t *testing.T) {
				env := liveEnv(t, liveQEMU, liveCatalina, liveHMC)
				spliced := make(chan int, 1)
				note := func(port int) {
					select {
					case spliced <- port:
					default:
					}
				}
				board.OnSpliced(note)
				defer board.OnSpliced(nil)
				e := liveNode(t, env[0], map[string]string{"bmc": liveRecipe(t, "catalina.yaml", "i2c"),
					"hmc": liveRecipe(t, "gb200nvl.yaml", "")}, map[string]string{"bmc": env[1], "hmc": env[2]})
				firmwareUp(t, e, e.n.bmc.(*emulatedBMC))
				firmwareUp(t, e, e.n.behind)
				f := &liveBMC{e: e}
				kept, try := f.shell(t)
				defer kept.close()
				f.await(t, "the splice of the BMC's link to the HMC's forward", liveSettle*3, func() bool {
					out, err := try("curl -sS -m 5 http://172.31.13.251/redfish/v1 2>&1; echo") // the link's peer
					t.Logf("asked over the link: %q, %v", out, err)
					return len(spliced) > 0
				})
				if port := <-spliced; port != 80 {
					t.Errorf("the link reached the HMC's port %d, want 80", port)
				}
			})
	})
}
