// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/emulated"
	"github.com/sineferro/tyto/emulated/emutest"
	"github.com/sineferro/tyto/internal/qemu/qemutest"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/operator"
	"github.com/sineferro/tyto/testing/machines"
	"github.com/sineferro/tyto/testing/testkit"
	surf "github.com/sineferro/tyto/view/life"
)

const (
	hmcPath = "/redfish/v1/Systems/Board_0" // the relay machine's HMC answers it
	hmcSaid = `{"Name":"the firmware of the HMC"}`
	hmcBody = `{"controller":"hmc"}`
	linkLog = "one connection at a time"
)

// hmcRig is the relay machine with its relayed controller named hmc, emulated by the fake program, and where bmc is true
// the BMC emulated too, with a link to it. The changes of more are made to the machine after those.
func hmcRig(t *testing.T, bmc bool, more ...machines.Change) (rig, *qemutest.Program) {
	t.Helper()
	p := qemutest.NewProgram(t)
	img := filepath.Join(t.TempDir(), "image")
	testkit.Must(t, os.WriteFile(img, emutest.Image(), 0o600))
	sum := sha256.Sum256(emutest.Image())
	file := emutest.Recipe(hex.EncodeToString(sum[:]))
	changes := append(machines.RelayedAs("hmc"), machines.Write("platforms/relay/emulation/hmc.yaml", file))
	if bmc {
		changes = append(changes, machines.Write("platforms/relay/emulation/bmc.yaml",
			file+"    links: [{to: hmc, as: usb-net, bus: usb-bus.0, net: 172.31.13.0/24, peer: 172.31.13.251}]\n"))
	}
	cfg := levelRig(t, "relay", append(changes, more...)...)
	cfg.EmulateHMC = &EmulatedBMC{QEMU: p.Path, Directory: filepath.Join(p.Root, "e"), Image: img}
	if bmc {
		cfg.Emulate = &EmulatedBMC{QEMU: p.Path, Directory: filepath.Join(p.Root, "e"), Image: img}
	}
	cfg.RedfishAddr, cfg.Log = testkit.Loopback(), &guardedBuffer{}
	return cfg, p
}

// hmcUp serves the node of cfg and gives the processes it runs, by the controller whose directory each was started in.
func hmcUp(t *testing.T, cfg rig, p *qemutest.Program, count int) (*emuNode, map[string]*qemutest.Proc) {
	t.Helper()
	clk := emutest.NewSpy(epoch)
	n, err := cfg.New(t, clk)
	if err != nil {
		t.Fatal(err)
	}
	polls := make(chan struct{}, 1)
	if n.behind != nil {
		n.behind.c.OnPollWait(func() {
			select {
			case polls <- struct{}{}:
			default: // one waiting is enough: the poll waits again only once it is taken
			}
		})
	}
	for range count {
		if proof := p.Next(); proof.Alive() {
			t.Fatal("a proof of a command line left its process")
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- n.Serve(ctx) }()
	e := &emuNode{n: n, p: p, clk: clk, polls: polls}
	t.Cleanup(func() {
		cancel()
		if err := nodetest.Within(t, done); err != nil {
			t.Errorf("Serve = %v", err)
		}
	})
	return e, processes(t, e, count)
}

func processes(t *testing.T, e *emuNode, count int) map[string]*qemutest.Proc {
	t.Helper()
	out := map[string]*qemutest.Proc{}
	for range count {
		f := e.run(t)
		out[filepath.Base(f.Dir)] = f
	}
	if len(out) != count {
		t.Fatalf("%d processes in %d directories", count, len(out))
	}
	return out
}

// hmcFirmware plays the HMC's HTTPS service where its emulator forwards it from, and gives the requests it took other than
// for the service root, and a value for each of those.
func hmcFirmware(t *testing.T, n *Node) (got <-chan *http.Request, root <-chan struct{}) {
	t.Helper()
	asked := make(chan *http.Request, 64)
	return asked, hmcServing(t, n, func(w http.ResponseWriter, r *http.Request) {
		asked <- r
		w.Header().Set("X-From", "firmware")
		_, _ = io.WriteString(w, hmcSaid)
	})
}

// hmcServing plays the HMC's HTTPS service with h, which the service root never reaches: a value for each of those. Each
// of wraps is put around the listener of its forward.
func hmcServing(t *testing.T, n *Node, h http.HandlerFunc, wraps ...func(net.Listener) net.Listener) (root <-chan struct{}) {
	t.Helper()
	roots := make(chan struct{}, 64)
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redfish/v1/" {
			roots <- struct{}{}
			_, _ = io.WriteString(w, hmcSaid)
			return
		}
		h(w, r)
	}))
	s.Listener.Close()
	s.Listener = forwardListener(t, n, "hmc", 443)
	for _, wrap := range wraps {
		s.Listener = wrap(s.Listener)
	}
	s.StartTLS()
	t.Cleanup(s.Close)
	return roots
}

// hmcAnswers runs the controller's clock one tick of the HMC's readiness poll each time the poll waits for its next try, and
// never while a try is under way, whose own bound is on that clock, until the firmware has been asked for its service root
// and the node has taken its answer. A try that failed is followed by the next.
func hmcAnswers(t *testing.T, e *emuNode, root <-chan struct{}) {
	t.Helper()
	const tick = time.Second // the poll's wait between tries
	deadline := time.After(failsafe)
	for {
		select {
		case <-e.polls:
			e.clk.Advance(tick)
		case <-root:
			for e.n.behind.sf.Status().State != surf.Up {
				select {
				case <-deadline:
					t.Fatal("the HMC answered and the node did not take it")
				default:
				}
				runtime.Gosched()
			}
			return
		case <-deadline:
			t.Fatal("the HMC's service root was not asked")
		}
	}
}

// hmcReady has the HMC's firmware answer, as its controller tells when the service of the run the node started last does.
func hmcReady(e *emuNode) {
	e.n.opmu.Lock()
	run := e.n.behind.run
	e.n.opmu.Unlock()
	e.n.behind.word(emulated.Word{Kind: emulated.Ready, Run: run})
}

// dropping closes the first connection it accepts, as a firmware that is not yet serving does.
type dropping struct {
	net.Listener
	once    sync.Once
	dropped chan struct{}
}

func (d *dropping) Accept() (net.Conn, error) {
	c, err := d.Listener.Accept()
	if err == nil {
		d.once.Do(func() {
			c.Close()
			close(d.dropped)
			c, err = d.Listener.Accept()
		})
	}
	return c, err
}

func TestEmulatedHMCStart(t *testing.T) {
	t.Run("T-EMUC-065", func(t *testing.T) {
		for name, bmc := range map[string]bool{"the HMC alone": false, "both": true} {
			t.Run(name+": a process for each, in a directory of its own", func(t *testing.T) {
				cfg, p := hmcRig(t, bmc)
				count := 1
				if bmc {
					count = 2
				}
				_, procs := hmcUp(t, cfg, p, count)
				for id, f := range procs {
					if want := filepath.Join(p.Root, "e", "node-1", id); f.Dir != want {
						t.Errorf("the %s runs in %s, want %s", id, f.Dir, want)
					}
				}
				if procs["hmc"] == nil || bmc != (procs["bmc"] != nil) {
					t.Errorf("the processes are %v", procs)
				}
			})
		}
		refused := func(t *testing.T, cfg rig, want error) {
			t.Helper()
			_, err := cfg.New(t, clock.NewDriven(epoch))
			var which *EmulationError
			if !errors.Is(err, want) || !errors.As(err, &which) || which.Controller != "hmc" {
				t.Errorf("the start = %v, want %v of the hmc", err, want)
			}
		}
		t.Run("a try of its service that fails is followed by one that makes it ready", func(t *testing.T) {
			cfg, p := hmcRig(t, false)
			e, _ := hmcUp(t, cfg, p, 1)
			dropped := make(chan struct{})
			root := hmcServing(t, e.n, nil, func(l net.Listener) net.Listener {
				return &dropping{Listener: l, dropped: dropped}
			})
			hmcAnswers(t, e, root)
			select {
			case <-dropped:
			default:
				t.Error("the HMC was ready and no try of it had failed")
			}
		})
		t.Run("a topology with no HMC", func(t *testing.T) {
			cfg, _ := hmcRig(t, false)
			other := levelRig(t, "levels")
			other.EmulateHMC, other.RedfishAddr = cfg.EmulateHMC, cfg.RedfishAddr
			refused(t, other, ErrNoController)
		})
		t.Run("a platform with no file for it", func(t *testing.T) {
			cfg, _ := hmcRig(t, false)
			other := levelRig(t, "relay", machines.RelayedAs("hmc")...)
			other.EmulateHMC, other.RedfishAddr = cfg.EmulateHMC, cfg.RedfishAddr
			refused(t, other, ErrNoEmulation)
		})
	})
}

func TestEmulatedHMCRelay(t *testing.T) {
	t.Run("T-EMUC-067", func(t *testing.T) {
		cfg, p := hmcRig(t, false)
		e, procs := hmcUp(t, cfg, p, 1)
		addr := e.n.RedfishAddr().String()
		shut, _ := nodetest.GetWith(t, addr, hmcPath, nodetest.LoginAt(t, addr, replayAccount))
		if shut != http.StatusServiceUnavailable {
			t.Errorf("before the HMC answers: %d, want the BMC's own 503", shut)
		}
		got, root := hmcFirmware(t, e.n)
		hmcAnswers(t, e, root)
		token := nodetest.LoginAt(t, addr, replayAccount)
		if code, body := nodetest.GetWith(t, addr, hmcPath, token); code != 200 || body != hmcSaid {
			t.Fatalf("relayed = %d %q, want the firmware's answer", code, body)
		}
		r := nodetest.Within(t, got)
		if r.URL.Path != hmcPath || r.Header.Get("X-Auth-Token") != "" || r.Header.Get("Authorization") != "" {
			t.Errorf("the HMC was asked %s with the headers %v: the BMC's login is not the HMC's", r.URL.Path, r.Header)
		}
		if code, _ := addFault(t, e.n, `{"kind":"status","status":502,"path":"`+hmcPath+`"}`); code >= 300 {
			t.Fatalf("the fault = %d", code)
		}
		if code, _ := nodetest.GetWith(t, addr, hmcPath, token); code != 502 {
			t.Errorf("under a fault = %d, want 502", code)
		}
		if len(got) != 0 {
			t.Error("the fault's request reached the HMC")
		}
		adminWant(t, e.n, 204, "POST", "/admin/v1/protocol/faults/clear", `{"all":true}`)
		procs["hmc"].Die()
		awaitFailures(t, e.n, 1)
		if code, body := nodetest.GetWith(t, addr, hmcPath, token); code != shut || body == hmcSaid {
			t.Errorf("with the HMC lost = %d %q, want the BMC's own %d", code, body, shut)
		}
	})
}

// An emulated controller that is lost runs nothing to reset: whoever asks is refused, and power brings it back.
func TestEmulatedLostReset(t *testing.T) {
	for id, bmc := range map[string]bool{"bmc": true, "hmc": false} {
		t.Run(id, func(t *testing.T) {
			body, count := `{"controller":"`+id+`"}`, 1
			cfg, p := hmcRig(t, bmc)
			if bmc {
				count = 2
			}
			e, procs := hmcUp(t, cfg, p, count)
			procs[id].Die()
			awaitFailures(t, e.n, 1)
			seq := e.n.Machine().View().Seq()
			for _, act := range []string{"reset", "factory-default"} {
				adminWant(t, e.n, 409, "POST", "/admin/v1/controller/"+act, body, "controller-lost")
				adminWant(t, e.n, 200, "POST", "/admin/v1/schedule/add",
					`{"after":"0s","act":"controller-`+act+`","body":`+body+`}`)
				rows := e.n.sched.List().Entries
				if last := rows[len(rows)-1]; last.State != operator.StateFailed || last.Reason != "controller-lost" {
					t.Errorf("the scheduled %s is %s for %q, want failed for controller-lost", act, last.State, last.Reason)
				}
			}
			if now := e.n.Machine().View().Seq(); now != seq {
				t.Error("a reset refused changed the machine")
			}
			operated(t, e.n, "ac-cycle", hostBody)
			for range count {
				if f := e.run(t); filepath.Base(f.Dir) == id {
					procs[id] = f
				}
			}
			adminWant(t, e.n, 204, "POST", "/admin/v1/controller/reset", body)
			procs[id].Await("system_reset")
		})
	}
}

func TestEmulatedHMCActs(t *testing.T) {
	t.Run("T-EMUC-068", func(t *testing.T) {
		t.Run("a reset of one leaves the other running", func(t *testing.T) {
			cfg, p := hmcRig(t, true)
			e, procs := hmcUp(t, cfg, p, 2)
			adminWant(t, e.n, 204, "POST", "/admin/v1/controller/reset", hmcBody)
			procs["hmc"].Await("system_reset")
			adminWant(t, e.n, 204, "POST", "/admin/v1/controller/reset", bmcBody)
			procs["bmc"].Await("system_reset")
			for id, f := range procs {
				if saw := strings.Count(strings.Join(f.Sync(), " "), "system_reset"); saw != 1 || !f.Alive() {
					t.Errorf("the %s was reset %d times, alive %t", id, saw, f.Alive())
				}
			}
		})
		t.Run("a reset to factory of one builds it anew and leaves the other running", func(t *testing.T) {
			cfg, p := hmcRig(t, true)
			e, procs := hmcUp(t, cfg, p, 2)
			adminWant(t, e.n, 204, "POST", "/admin/v1/controller/factory-default", hmcBody)
			gone(t, procs["hmc"])
			if f := e.run(t); filepath.Base(f.Dir) != "hmc" {
				t.Errorf("the process started in %s, want the HMC's", f.Dir)
			}
			if f := procs["bmc"]; !f.Alive() || slices.Contains(f.Sync(), "system_reset") {
				t.Errorf("the BMC was stopped or reset: alive %t", f.Alive())
			}
		})
		for name, bmc := range map[string]bool{"both emulated": true, "a simulated BMC": false} {
			t.Run("an AC cycle stops every emulated controller and starts each again, "+name, func(t *testing.T) {
				cfg, p := hmcRig(t, bmc)
				count := 1
				if bmc {
					count = 2
				}
				e, procs := hmcUp(t, cfg, p, count)
				operated(t, e.n, "ac-cycle", hostBody)
				for _, f := range procs {
					gone(t, f)
				}
				for id, f := range processes(t, e, count) {
					if procs[id] == nil || f.PID == procs[id].PID || f.Dir != procs[id].Dir {
						t.Errorf("the %s came back as %d in %s", id, f.PID, f.Dir)
					}
				}
			})
		}
		t.Run("an AC cycle of an emulated BMC reboots the simulated HMC behind it", func(t *testing.T) {
			cfg, p := hmcRig(t, true)
			cfg.EmulateHMC = nil
			e, _ := hmcUp(t, cfg, p, 1)
			e.n.mu.Lock()
			hmc := e.n.life.relays[hmcID].Owner()
			e.n.mu.Unlock()
			if hmc.Down() {
				t.Fatal("the simulated HMC is down before the cycle")
			}
			operated(t, e.n, "ac-cycle", hostBody)
			if !hmc.Down() {
				t.Error("the simulated HMC did not reboot with the AC cycle")
			}
		})
		t.Run("with the HMC alone emulated, no snapshot, restore or level move of its simulated one", func(t *testing.T) {
			cfg, p := hmcRig(t, false)
			e, _ := hmcUp(t, cfg, p, 1)
			adminWant(t, e.n, 409, "GET", "/admin/v1/snapshot", "", "hmc-emulated-simulated")
			adminWant(t, e.n, 409, "POST", "/admin/v1/restore", `{}`, "hmc-emulated-simulated")
			adminWant(t, e.n, 409, "POST", "/admin/v1/level", `{"bundle":"b2"}`, "hmc-emulated-simulated")
		})
		t.Run("the clock is not moved beside either", func(t *testing.T) {
			cfg, p := hmcRig(t, false)
			e, _ := hmcUp(t, cfg, p, 1)
			adminWant(t, e.n, 409, "POST", "/admin/v1/clock/advance", `{"by":"1s"}`)
		})
	})
}

func TestEmulatedHMCLink(t *testing.T) {
	linked := func(t *testing.T, p *qemutest.Program) (net.Conn, *bufio.Reader) {
		t.Helper()
		c, err := net.Dial("unix", filepath.Join(p.Root, "e", "node-1", "bmc", "link0.sock"))
		testkit.Must(t, err)
		t.Cleanup(func() { c.Close() })
		testkit.Must(t, c.SetDeadline(time.Now().Add(failsafe)))
		return c, bufio.NewReader(c)
	}
	t.Run("T-EMUC-066", func(t *testing.T) {
		t.Run("to a simulated controller, which answers on the stream as its own tree", func(t *testing.T) {
			cfg, p := hmcRig(t, true)
			cfg.EmulateHMC = nil
			hmcUp(t, cfg, p, 1)
			c, br := linked(t, p)
			for range 2 {
				_, err := io.WriteString(c, "GET "+hmcPath+" HTTP/1.1\r\nHost: peer\r\n\r\n")
				testkit.Must(t, err)
				resp, err := http.ReadResponse(br, nil)
				testkit.Must(t, err)
				body, err := io.ReadAll(resp.Body)
				testkit.Must(t, err)
				resp.Body.Close()
				if resp.StatusCode != 200 || !strings.Contains(string(body), `"Board_0"`) {
					t.Fatalf("the HMC on the link = %d %s", resp.StatusCode, body)
				}
			}
		})
		echo := func(c net.Conn) { go func() { _, _ = io.Copy(c, c); c.Close() }() }
		const sent = "no request at all \x00\xff\r\n"
		t.Run("to an emulated one, byte for byte to where it forwards the link's port from", func(t *testing.T) {
			cfg, p := hmcRig(t, true)
			e, procs := hmcUp(t, cfg, p, 2)
			want := "hostfwd=unix:" + filepath.Join(p.Root, "e", "node-1", "hmc", "80.sock") + "-:80"
			if !strings.Contains(strings.Join(procs["hmc"].Args, " "), want) {
				t.Errorf("the HMC's emulator was run with %q, without %s", procs["hmc"].Args, want)
			}
			serveForward(t, e.n, "hmc", 80, echo)
			hmcReady(e)
			c, br := linked(t, p)
			_, err := io.WriteString(c, sent)
			testkit.Must(t, err)
			got := make([]byte, len(sent))
			if _, err := io.ReadFull(br, got); err != nil || string(got) != sent {
				t.Errorf("the HMC's end echoed %q, %v", got, err)
			}
		})
		t.Run("to an emulated one whose firmware does not answer, not at all", func(t *testing.T) {
			cfg, p := hmcRig(t, true)
			e, _ := hmcUp(t, cfg, p, 2)
			serveForward(t, e.n, "hmc", 80, echo)
			c, br := linked(t, p)
			_, err := io.WriteString(c, sent)
			testkit.Must(t, err)
			if got, err := io.ReadAll(br); err != nil || len(got) != 0 {
				t.Errorf("the stream gave %q, %v; want it closed with nothing from the forward", got, err)
			}
		})
	})
}
