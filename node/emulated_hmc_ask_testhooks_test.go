// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"bufio"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/emulated/emutest"
	"github.com/sineferro/tyto/internal/qemu/qemutest"
	"github.com/sineferro/tyto/node/board"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/operator"
)

// hopHeads are a client's login, cookie and hop-by-hop lines, none of which the HMC is given, and one it is.
const hopHeads = "Cookie: session=client\r\nUpgrade: h2c\r\nTE: trailers\r\nKeep-Alive: timeout=5\r\n" +
	"Proxy-Authorization: Basic eDp5\r\nConnection: keep-alive, X-Hop\r\nX-Hop: 1\r\nX-Kept: 1\r\n"

// relayedWith asks the node at addr for the HMC's path with token and the header lines extra, and gives the status and the
// body's length.
func relayedWith(t *testing.T, addr, token, extra string) (int, int) {
	t.Helper()
	resp, size := relayedAnswer(t, addr, token, extra)
	return resp.StatusCode, size
}

// relayedAnswer is relayedWith giving the answer as the client read it, its body drained.
func relayedAnswer(t *testing.T, addr, token, extra string) (*http.Response, int) {
	t.Helper()
	c, err := tls.Dial("tcp", addr, &tls.Config{InsecureSkipVerify: true}) //nolint:gosec // the node's own test certificate
	testkit.Must(t, err)
	defer c.Close()
	testkit.Must(t, c.SetDeadline(time.Now().Add(failsafe)))
	_, err = io.WriteString(c, "GET "+hmcPath+" HTTP/1.1\r\nHost: bmc\r\nX-Auth-Token: "+token+"\r\n"+extra+"\r\n")
	testkit.Must(t, err)
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	testkit.Must(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	testkit.Must(t, err)
	return resp, len(body)
}

// seenAt is a request the fake firmware took, with the address it came from.
type seenAt struct {
	h      http.Header
	remote string
}

func TestEmulatedHMCAsk(t *testing.T) {
	t.Parallel()
	t.Run("the BMC asks an emulated HMC", func(t *testing.T) {
		for name, user := range map[string]string{"with the HMC's account": "relay", "with no account": ""} {
			t.Run(name+", the BMC logs in to the HMC as its settings say on each request, and passes nothing of the "+
				"client's login or the hop, over one connection", func(t *testing.T) {
				cfg, p := hmcRig(t, false)
				cfg.EmulateHMC.User, cfg.EmulateHMC.Password = user, "s3cret"
				e, _ := hmcUp(t, cfg, p, 1)
				seen := make(chan seenAt, 8)
				root := hmcServing(t, e.n, func(w http.ResponseWriter, r *http.Request) {
					seen <- seenAt{r.Header.Clone(), r.RemoteAddr}
					_, _ = io.WriteString(w, hmcSaid)
				})
				hmcAnswers(t, e, root)
				addr := e.n.RedfishAddr().String()
				token := nodetest.LoginAt(t, addr, replayAccount)
				want := ""
				if user != "" {
					want = "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":s3cret"))
				}
				var remotes []string
				for range 2 {
					if code, _ := relayedWith(t, addr, token, hopHeads); code != 200 {
						t.Fatalf("relayed = %d", code)
					}
					r := nodetest.Within(t, seen)
					remotes = append(remotes, r.remote)
					if got := r.h.Get("Authorization"); got != want {
						t.Errorf("the HMC was asked with the login %q, want %q", got, want)
					}
					for _, name := range []string{"X-Auth-Token", "Cookie", "Upgrade", "Te", "Keep-Alive", "Proxy-Authorization",
						"X-Hop"} {
						if v := r.h.Values(name); len(v) != 0 {
							t.Errorf("the HMC was given %s: %q", name, v)
						}
					}
					if r.h.Get("X-Kept") != "1" {
						t.Errorf("the HMC was not given the request's own header: %v", r.h)
					}
				}
				if remotes[0] != remotes[1] {
					t.Errorf("two requests came from %v, want one connection", remotes)
				}
			})
		}
		t.Run("the firmware's answer comes back without what is its hop's", func(t *testing.T) {
			cfg, p := hmcRig(t, false)
			e, _ := hmcUp(t, cfg, p, 1)
			hop := []string{"Keep-Alive", "Proxy-Authenticate", "Proxy-Status", "TE", "Trailer", "Upgrade", "X-Firm-Hop"}
			root := hmcServing(t, e.n, func(w http.ResponseWriter, _ *http.Request) {
				for _, name := range hop {
					w.Header().Set(name, "x")
				}
				w.Header().Set("Connection", "X-Firm-Hop")
				w.Header().Set("X-From", "firmware")
				_, _ = io.WriteString(w, hmcSaid)
			})
			hmcAnswers(t, e, root)
			addr := e.n.RedfishAddr().String()
			resp, _ := relayedAnswer(t, addr, nodetest.LoginAt(t, addr, replayAccount), "")
			if resp.StatusCode != 200 || resp.Header.Get("X-From") != "firmware" {
				t.Fatalf("relayed = %d %v, want the firmware's own header kept", resp.StatusCode, resp.Header)
			}
			for _, name := range append(hop, "Connection") {
				if v := resp.Header.Values(name); len(v) != 0 {
					t.Errorf("the client was given %s: %q", name, v)
				}
			}
		})
		t.Run("an answer of the most a body holds is relayed, and one byte more is not", func(t *testing.T) {
			cfg, p := hmcRig(t, false)
			e, _ := hmcUp(t, cfg, p, 1)
			root := hmcServing(t, e.n, func(w http.ResponseWriter, r *http.Request) {
				size, _ := strconv.Atoi(r.Header.Get("X-Size"))
				_, _ = io.WriteString(w, strings.Repeat("a", size))
			})
			hmcAnswers(t, e, root)
			addr := e.n.RedfishAddr().String()
			token := nodetest.LoginAt(t, addr, replayAccount)
			if code, size := relayedWith(t, addr, token, "X-Size: "+strconv.Itoa(board.AskMaxBody)+"\r\n"); code != 200 ||
				size != board.AskMaxBody {
				t.Errorf("at the cap = %d with %d bytes", code, size)
			}
			if code, _ := relayedWith(t, addr, token, "X-Size: "+strconv.Itoa(board.AskMaxBody+1)+"\r\n"); code != 503 {
				t.Errorf("past the cap = %d, want the BMC's own 503", code)
			}
		})
		t.Run("an HMC that does not answer within the bound is the BMC's own 503", func(t *testing.T) {
			cfg, p := hmcRig(t, false)
			e, _ := hmcUp(t, cfg, p, 1)
			arrived, release := make(chan struct{}, 1), make(chan struct{})
			t.Cleanup(func() { close(release) })
			root := hmcServing(t, e.n, func(w http.ResponseWriter, r *http.Request) {
				arrived <- struct{}{}
				select {
				case <-release:
				case <-r.Context().Done():
				}
			})
			hmcAnswers(t, e, root)
			addr := e.n.RedfishAddr().String()
			token := nodetest.LoginAt(t, addr, replayAccount)
			armed := e.clk.Armed(board.AskBound)
			done := make(chan int, 1)
			go func() {
				code, _ := relayedWith(t, addr, token, "")
				done <- code
			}()
			nodetest.Within(t, arrived)
			e.clk.AwaitArms(t, board.AskBound, armed+1)
			e.clk.Advance(board.AskBound)
			if code := nodetest.Within(t, done); code != 503 {
				t.Errorf("past the bound = %d, want the BMC's own 503", code)
			}
		})
	})
}

func TestEmulatedHMCRefused(t *testing.T) {
	t.Parallel()
	t.Run("a refused HMC leaves the rest running", func(t *testing.T) {
		t.Run("with the HMC alone emulated, the simulated acts that name it are refused by name, and the BMC's land",
			func(t *testing.T) {
				cfg, p := hmcRig(t, false)
				e, _ := hmcUp(t, cfg, p, 1)
				const hmcPin = `{"controller":"hmc","path":"` + hmcPath + `","pointer":"/Name"`
				const bmcPin = `{"controller":"bmc","path":"/redfish/v1","pointer":"/Name"`
				for _, c := range []struct{ path, body string }{
					{"/admin/v1/pins/set", hmcPin + `,"value":"x"}`},
					{"/admin/v1/pins/clear", hmcPin + `}`},
					{"/admin/v1/desync/arm", `{"controller":"hmc","effect":"power-on"}`},
					{"/admin/v1/controller/apply-fails", `{"controller":"hmc","message":"A.1.Failed"}`},
					{"/admin/v1/controller/log", `{"controller":"hmc","log":"sel","entry":"note"}`},
					{"/admin/v1/controller/reports", `{"controller":"hmc","refresh":"stopped"}`},
				} {
					adminWant(t, e.n, 409, "POST", c.path, c.body, "hmc-emulated-simulated")
				}
				adminWant(t, e.n, 204, "POST", "/admin/v1/controller/factory-default", hmcBody)
				adminWant(t, e.n, 204, "POST", "/admin/v1/pins/set", bmcPin+`,"value":"x"}`)
				adminWant(t, e.n, 204, "POST", "/admin/v1/pins/clear", bmcPin+`}`)
				adminWant(t, e.n, 409, "POST", "/admin/v1/desync/arm", `{"controller":"bmc","effect":"power-on"}`, "no-desync")
			})
		t.Run("a simulated HMC taken down does not shut the relay to the emulated one", func(t *testing.T) {
			cfg, p := hmcRig(t, false)
			e, _ := hmcUp(t, cfg, p, 1)
			got, root := hmcFirmware(t, e.n)
			hmcAnswers(t, e, root)
			l := e.n.lifeNow()
			l.relays[hmcID].halt()
			addr := e.n.RedfishAddr().String()
			if code, body := nodetest.GetWith(t, addr, hmcPath, nodetest.LoginAt(t, addr, replayAccount)); code != 200 ||
				body != hmcSaid {
				t.Errorf("relayed = %d %q, want the firmware's answer", code, body)
			}
			nodetest.Within(t, got)
		})
	})
}

func TestEmulatedHMCLinkToBMC(t *testing.T) {
	t.Parallel()
	t.Run("from an emulated HMC to the simulated BMC, which answers on the stream as any client, its login included",
		func(t *testing.T) {
			p := qemutest.NewProgram(t)
			img := filepath.Join(t.TempDir(), "image")
			testkit.Must(t, os.WriteFile(img, emutest.Image(), 0o600))
			sum := sha256.Sum256(emutest.Image())
			file := emutest.Recipe(hex.EncodeToString(sum[:])) +
				"    links: [{to: bmc, as: usb-net, bus: usb-bus.0, net: 172.31.13.0/24, peer: 172.31.13.254}]\n"
			cfg := levelRig(t, "relay", append(machines.RelayedAs("hmc"),
				machines.Write("platforms/relay/emulation/hmc.yaml", file))...)
			cfg.EmulateHMC = &EmulatedBMC{QEMU: p.Path, Directory: filepath.Join(p.Root, "e"), Image: img}
			cfg.RedfishAddr, cfg.Log = testkit.Loopback(), &guardedBuffer{}
			hmcUp(t, cfg, p, 1)
			c, err := net.Dial("unix", filepath.Join(p.Root, "e", "node-1", "hmc", "link0.sock"))
			testkit.Must(t, err)
			defer c.Close()
			testkit.Must(t, c.SetDeadline(time.Now().Add(failsafe)))
			br := bufio.NewReader(c)
			for path, want := range map[string]int{"/redfish/v1/": 200, "/redfish/v1/Managers": 401} {
				_, err = io.WriteString(c, "GET "+path+" HTTP/1.1\r\nHost: peer\r\n\r\n")
				testkit.Must(t, err)
				resp, err := http.ReadResponse(br, nil)
				testkit.Must(t, err)
				_, err = io.Copy(io.Discard, resp.Body)
				testkit.Must(t, err)
				resp.Body.Close()
				if resp.StatusCode != want {
					t.Errorf("the BMC on the link answered %s with %d, want %d", path, resp.StatusCode, want)
				}
			}
		})
}

func TestEmulatedLinkPanic(t *testing.T) {
	t.Run("a panic of the simulated BMC as it answers a link is its life's crash, and the node carries on", func(t *testing.T) {
		p := qemutest.NewProgram(t)
		img := filepath.Join(t.TempDir(), "image")
		testkit.Must(t, os.WriteFile(img, emutest.Image(), 0o600))
		sum := sha256.Sum256(emutest.Image())
		file := emutest.Recipe(hex.EncodeToString(sum[:])) +
			"    links: [{to: bmc, as: usb-net, bus: usb-bus.0, net: 172.31.13.0/24, peer: 172.31.13.254}]\n"
		cfg := levelRig(t, "relay", append(machines.RelayedAs("hmc"),
			machines.Write("platforms/relay/emulation/hmc.yaml", file))...)
		cfg.EmulateHMC = &EmulatedBMC{QEMU: p.Path, Directory: filepath.Join(p.Root, "e"), Image: img}
		cfg.RedfishAddr, cfg.Log = testkit.Loopback(), &guardedBuffer{}
		e, procs := hmcUp(t, cfg, p, 1)
		var once sync.Once
		OnCrashPoint(func(_ int, unit string) {
			if unit == "redfish" {
				once.Do(func() { panic("a panic answering a link") })
			}
		})
		t.Cleanup(func() { OnCrashPoint(nil) })
		ask := func() (*http.Response, error) {
			c, err := net.Dial("unix", filepath.Join(p.Root, "e", "node-1", "hmc", "link0.sock"))
			testkit.Must(t, err)
			defer c.Close()
			testkit.Must(t, c.SetDeadline(time.Now().Add(failsafe)))
			_, err = io.WriteString(c, "GET /redfish/v1/ HTTP/1.1\r\nHost: peer\r\n\r\n")
			testkit.Must(t, err)
			return http.ReadResponse(bufio.NewReader(c), nil)
		}
		if resp, err := ask(); err == nil {
			t.Errorf("the request that panicked = %d, want the stream closed", resp.StatusCode)
		}
		if f := awaitFailures(t, e.n, 1); f[0].Kind != operator.KindPanic || f[0].Unit != "redfish" {
			t.Errorf("failures = %+v, want the panic of the Redfish service", f)
		}
		if code, _ := nodetest.GetWith(t, e.n.RedfishAddr().String(), "/redfish/v1/", ""); code != 200 {
			t.Errorf("the node's next life answers %d", code)
		}
		if resp, err := ask(); err != nil || resp.StatusCode != 200 {
			t.Errorf("the next life on the link: %v, %v", resp, err)
		}
		if !procs["hmc"].Alive() {
			t.Error("the HMC's emulator ended with the BMC's life")
		}
	})
}

func TestEmulatedHMCHeldWrite(t *testing.T) {
	t.Parallel()
	for name, act := range map[string]func(*testing.T, *emuNode){
		"an AC cycle":        func(t *testing.T, e *emuNode) { operated(t, e.n, "ac-cycle", hostBody) },
		"an AC loss":         func(t *testing.T, e *emuNode) { operated(t, e.n, "ac-loss", feedA) },
		"a reset of the HMC": func(t *testing.T, e *emuNode) { testkit.Must(t, e.n.call("hmc", operator.CallReset)) },
		"a reset of it to factory": func(t *testing.T, e *emuNode) {
			testkit.Must(t, e.n.call("hmc", operator.CallFactoryDefault))
		},
	} {
		t.Run(name+" does not wait for a write that the HMC's firmware never answers", func(t *testing.T) {
			cfg, p := hmcRig(t, false)
			e, _ := hmcUp(t, cfg, p, 1)
			got, stop := make(chan struct{}, 1), make(chan struct{})
			root := hmcServing(t, e.n, func(http.ResponseWriter, *http.Request) { got <- struct{}{}; <-stop })
			t.Cleanup(func() { close(stop) }) // before the service closes, which waits for its handlers
			hmcAnswers(t, e, root)
			addr := e.n.RedfishAddr().String()
			token := nodetest.LoginAt(t, addr, replayAccount)
			c, err := tls.Dial("tcp", addr, &tls.Config{InsecureSkipVerify: true}) //nolint:gosec // the node's own certificate
			testkit.Must(t, err)
			defer c.Close()
			testkit.Must(t, c.SetDeadline(time.Now().Add(failsafe)))
			_, err = io.WriteString(c, "PATCH "+hmcPath+" HTTP/1.1\r\nHost: bmc\r\nX-Auth-Token: "+token+
				"\r\nContent-Type: application/json\r\nContent-Length: 2\r\n\r\n{}")
			testkit.Must(t, err)
			nodetest.Within(t, got)
			done := make(chan struct{})
			go func() { defer close(done); act(t, e) }()
			nodetest.Within(t, done) // the clock stands, so the request's own bound never ends it
			_, _ = c.Read(make([]byte, 1))
			free := make(chan struct{})
			go func() { defer close(free); e.n.current().Pause()() }()
			nodetest.Within(t, free) // the write has given the BMC's turn back
		})
	}
}

func TestEmulatedLinkDoor(t *testing.T) {
	t.Parallel()
	t.Run("a link's request to a simulated relayed controller passes the life's door as any request does",
		func(t *testing.T) {
			cfg, p := hmcRig(t, true)
			cfg.EmulateHMC = nil
			e, _ := hmcUp(t, cfg, p, 1)
			c, err := net.Dial("unix", filepath.Join(p.Root, "e", "node-1", "bmc", "link0.sock"))
			testkit.Must(t, err)
			defer c.Close()
			testkit.Must(t, c.SetDeadline(time.Now().Add(failsafe)))
			br := bufio.NewReader(c)
			ask := func() (*http.Response, error) {
				_, err := io.WriteString(c, "GET "+hmcPath+" HTTP/1.1\r\nHost: peer\r\n\r\n")
				testkit.Must(t, err)
				return http.ReadResponse(br, nil)
			}
			resp, err := ask()
			testkit.Must(t, err)
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			e.n.mu.Lock()
			door := e.n.life.door
			e.n.mu.Unlock()
			door.mu.Lock()
			door.moved = true // the life the link asks of has been left for another
			door.mu.Unlock()
			if resp, err := ask(); err == nil {
				t.Errorf("past a door the node moved through = %d, want the stream closed", resp.StatusCode)
			}
		})
}

func TestEmulatedLinkShut(t *testing.T) {
	t.Parallel()
	t.Run("a simulated relayed controller whose relay is not open answers nothing on the link", func(t *testing.T) {
		cfg, p := hmcRig(t, true)
		cfg.EmulateHMC = nil
		e, _ := hmcUp(t, cfg, p, 1)
		e.n.mu.Lock()
		rl := e.n.life.relays[hmcID]
		e.n.mu.Unlock()
		rl.mu.Lock()
		rl.host, rl.ready = "unbooted", "complete" // opens only once a computer the machine lacks has booted
		rl.mu.Unlock()
		c, err := net.Dial("unix", filepath.Join(p.Root, "e", "node-1", "bmc", "link0.sock"))
		testkit.Must(t, err)
		defer c.Close()
		testkit.Must(t, c.SetDeadline(time.Now().Add(failsafe)))
		_, err = io.WriteString(c, "GET "+hmcPath+" HTTP/1.1\r\nHost: peer\r\n\r\n")
		testkit.Must(t, err)
		if resp, err := http.ReadResponse(bufio.NewReader(c), nil); err == nil {
			t.Errorf("a relay not open = %d, want the stream closed", resp.StatusCode)
		}
	})
}

func TestEmulatedLinkStall(t *testing.T) {
	t.Parallel()
	for name, simulated := range map[string]bool{
		"a stream the emulated peer takes nothing of is closed at the bound":                        false,
		"a stream whose far end takes no answer of the simulated controller is closed at the bound": true,
	} {
		t.Run(name, func(t *testing.T) {
			cfg, p := hmcRig(t, true)
			chunk, runs := make([]byte, 64<<10), 2
			if simulated {
				cfg.EmulateHMC = nil
				chunk, runs = []byte("GET "+hmcPath+" HTTP/1.1\r\nHost: peer\r\n\r\n"), 1
			}
			e, _ := hmcUp(t, cfg, p, runs)
			if !simulated {
				held := make(chan net.Conn, 1)
				serveForward(t, e.n, "hmc", 80, func(c net.Conn) { held <- c }) // never read
				hmcReady(e)
				defer func() {
					select {
					case c := <-held:
						c.Close()
					default:
					}
				}()
			}
			c, err := net.Dial("unix", filepath.Join(p.Root, "e", "node-1", "bmc", "link0.sock"))
			testkit.Must(t, err)
			defer c.Close()
			armed := e.clk.Armed(linkStall)
			closed := make(chan struct{})
			go func() { // reads nothing: a write fails only once the node has closed its end
				defer close(closed)
				for {
					if _, err := c.Write(chunk); err != nil {
						return
					}
				}
			}()
			e.clk.AwaitArms(t, linkStall, armed+1)
			for {
				_, next := e.clk.Seen(linkStall)
				if now := e.clk.Armed(linkStall); now > armed {
					armed = now
					e.clk.Advance(linkStall)
				}
				select {
				case <-closed:
					return
				case <-next:
				case <-time.After(failsafe):
					t.Fatal("the stream stayed open")
				}
			}
		})
	}
}

func TestEmulatedHMCWriteFresh(t *testing.T) {
	t.Parallel()
	t.Run("a write that the firmware takes and breaks off is not sent again", func(t *testing.T) {
		cfg, p := hmcRig(t, false)
		e, _ := hmcUp(t, cfg, p, 1)
		var writes atomic.Int32
		root := hmcServing(t, e.n, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet {
				writes.Add(1)
				panic(http.ErrAbortHandler) // it closes the connection with no answer
			}
			_, _ = io.WriteString(w, hmcSaid)
		})
		hmcAnswers(t, e, root)
		addr := e.n.RedfishAddr().String()
		token := nodetest.LoginAt(t, addr, replayAccount)
		for _, method := range []string{http.MethodDelete, http.MethodPut} {
			writes.Store(0)
			if code, _ := relayedWith(t, addr, token, ""); code != 200 { // it leaves a connection to send the write on
				t.Fatalf("the read = %d", code)
			}
			c, err := tls.Dial("tcp", addr, &tls.Config{InsecureSkipVerify: true}) //nolint:gosec // the node's test certificate
			testkit.Must(t, err)
			testkit.Must(t, c.SetDeadline(time.Now().Add(failsafe)))
			_, err = io.WriteString(c, method+" "+hmcPath+" HTTP/1.1\r\nHost: bmc\r\nX-Auth-Token: "+token+
				"\r\nContent-Type: application/json\r\nContent-Length: 2\r\n\r\n{}")
			testkit.Must(t, err)
			resp, err := http.ReadResponse(bufio.NewReader(c), nil)
			testkit.Must(t, err)
			resp.Body.Close()
			c.Close()
			if n := writes.Load(); n != 1 || resp.StatusCode != 503 {
				t.Errorf("the firmware had the %s %d times, and the client was answered %d", method, n, resp.StatusCode)
			}
		}
	})
}
