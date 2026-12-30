// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sineferro/libhootl/api/endpoint"
	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/start/admission"
	"github.com/sineferro/roost/testing/admitted"
	"github.com/sineferro/roost/testing/fixtures"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/node/blueprint"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/operator"
	surf "github.com/sineferro/tyto/view/life"
)

func TestNodeSupervisor(t *testing.T) {
	for _, c := range []struct {
		name, unit string
		pass       int // the times the node enters unit before it panics there
		provoke    func(t *testing.T, n *Node, token string)
	}{
		{"a panic in the operator listener's handler restarts the node", "admin", 0, func(t *testing.T, n *Node, _ string) {
			req, err := http.NewRequest("GET", "http://"+n.AdminAddr().String()+"/admin/v1/status", nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+adminSecret)
			client := &http.Client{}
			defer client.CloseIdleConnections()
			if resp, err := client.Do(req); err == nil {
				resp.Body.Close()
				t.Errorf("the request whose handler panicked was answered %d, want it aborted", resp.StatusCode)
			}
		}},
		// The loop may not yet have called Accept again after taking the login's connection, so one call passes and
		// the next panics: either way the loop panics holding the first connection, and the cleanup closes it. The
		// second connection is there for a loop that was already waiting in Accept.
		{"a panic in the Redfish listener's accept loop restarts the node", "accept", 1, func(t *testing.T, n *Node, _ string) {
			var c [2]net.Conn
			for i := range c {
				var err error
				if c[i], err = net.Dial("tcp", n.RedfishAddr().String()); err != nil {
					t.Fatal(err)
				}
				defer c[i].Close()
			}
			if err := c[0].SetReadDeadline(time.Now().Add(failsafe)); err != nil {
				t.Fatal(err)
			}
			if b, err := io.ReadAll(c[0]); len(b) != 0 || err != nil {
				t.Errorf("the connection accepted as the loop panicked read %q, %v; want it closed", b, err)
			}
		}},
		{"a panic in the view restarts the node", "redfish", 0, func(t *testing.T, n *Node, token string) {
			c, br := sent(t, n.RedfishAddr().String(), systemsAt, token)
			if status, closed := answerOrClose(t, c, br); status != 0 || !closed {
				t.Errorf("the request whose view panicked was answered %d", status)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			n := supervised(t, 2)
			token := loginToken(t, n)
			panicsAfter(t, 2, c.unit, c.pass)
			c.provoke(t, n, token)
			restarted(t, n, c.unit, token)
		})
	}
	t.Run("a node lists its first 64 failures, and logs every crash marker", func(t *testing.T) {
		cfg := rootCfg(t, testkit.Loopback())
		log := &guardedBuffer{}
		cfg.Capture, cfg.Profiles, cfg.Index, cfg.Log = sessionStore(t, sessionCapture(300)), withRules(t, nil), 2, log
		// Every life ends at once, so each after the eighth in a row is paused first. Each pause the node asks for is
		// let go in full, so a wrong one fails the case rather than holds the node.
		wall := asking{clock.NewDriven(epoch), make(chan time.Duration), make(chan struct{})}
		timeLivesOn(wall)
		t.Cleanup(func() { timeLivesOn(nil) })
		defer close(wall.ended)
		paused, counted := make(chan error, 1), make(chan struct{})
		go func() {
			var first error
			quick := 9
			for ; ; quick++ {
				select {
				case d := <-wall.asked:
					if want := restartPause(quick); d != want && first == nil {
						first = fmt.Errorf("life %d in a row paused %v, want %v", quick, d, want)
					}
					wall.Advance(d)
					continue
				case <-counted:
				}
				break
			}
			if quick != 66 && first == nil {
				first = fmt.Errorf("lives 9 to %d in a row paused, want 9 to 65", quick-1)
			}
			paused <- first
		}()
		n := servingOn(t, cfg, clock.NewDriven(epoch))
		var left atomic.Int32
		left.Store(65)
		faulting(t, func(node int, unit string) {
			if unit == "redfish" && left.Add(-1) >= 0 {
				panic("again")
			}
		})
		for left.Load() > 0 {
			tried(t, n.RedfishAddr().String(), "/redfish/v1")
		}
		servingAgain(t, n.RedfishAddr().String())
		close(counted)
		if err := nodetest.Within(t, paused); err != nil {
			t.Errorf("the lives after the eighth quick one did not each pause: %v", err)
		}
		f := n.Validity().Failures
		if len(f) != 64 || f[63].Marker != "crash-64" {
			t.Errorf("%d failures listed, the last %+v; want the first 64", len(f), f[len(f)-1])
		}
		if !strings.Contains(log.String(), "node 2: crash-65: ") || strings.Contains(log.String(), "crash-66") {
			t.Errorf("the log %q, want 65 crash markers", log.String())
		}
	})
	t.Run("the operator's session timeout outlives a restart; with none, the profile's applies again", func(t *testing.T) {
		for _, override := range []bool{true, false} {
			n := supervised(t, 2)
			if override {
				if code, body := adminSend(t, n, "PUT", "/admin/v1/controller/session-timeout", `{"seconds":60}`); code != 204 {
					t.Fatalf("override = %d %q", code, body)
				}
			}
			panicsOnce(t, 2, "redfish")
			tried(t, n.RedfishAddr().String(), systemsAt)
			servingAgain(t, n.RedfishAddr().String())
			token := loginToken(t, n)
			if code, body := adminSend(t, n, "POST", "/admin/v1/clock/advance", `{"by":"61s"}`); code != 200 {
				t.Fatalf("advance = %d %q", code, body)
			}
			if override {
				refusedWith(t, n, "61 s idle past a 60 s override set before the restart", token)
			} else {
				readsWith(t, n, "61 s idle under the profile's 300 s", token)
			}
		}
	})
	t.Run("a node stopped while it restarts ends cleanly", func(t *testing.T) {
		cfg := rootCfg(t, testkit.Loopback())
		cfg.Index = 2
		n, err := cfg.New(t, clock.NewDriven(epoch))
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		stopped := make(chan struct{})
		faulting(t, func(node int, unit string) {
			if unit == "accept" {
				cancel()
				<-stopped
				panic("a bug while stopping")
			}
		})
		done := make(chan error, 1)
		go func() { done <- n.Serve(ctx) }()
		nodetest.Within(t, ctx.Done())
		close(stopped)
		if err := nodetest.Within(t, done); err != nil {
			t.Errorf("Serve = %v, want nil once its context ended", err)
		}
	})
	t.Run("a crash before the node serves restarts it as it starts, and a later one again", func(t *testing.T) {
		n, err := supervisedConfig(t, 2).New(t, clock.NewDriven(epoch))
		if err != nil {
			t.Fatal(err)
		}
		n.crash(n.life, "admin")
		nodetest.Serving(t, n)
		servingAgain(t, n.RedfishAddr().String())
		token := loginToken(t, n)
		panicsOnce(t, 2, "redfish")
		tried(t, n.RedfishAddr().String(), systemsAt)
		servingAgain(t, n.RedfishAddr().String())
		refusedWith(t, n, "after the second restart", token)
		if f := n.Validity().Failures; len(f) != 2 || f[0].Unit != "admin" || f[1].Unit != "redfish" {
			t.Errorf("failures %+v, want the crash before serving, then the view's", f)
		}
	})
	t.Run("a node that cannot restart stops, listed, and the other nodes serve on", func(t *testing.T) {
		var redfish, restart atomic.Bool
		redfish.Store(true)
		restart.Store(true)
		faulting(t, func(node int, unit string) {
			switch {
			case node != 2:
			case unit == "redfish" && redfish.CompareAndSwap(true, false), unit == "restart" && restart.Load():
				panic("a bug in node 2")
			}
		})
		m := machines.Named(t, "plain")
		table := m.Families(t)
		store, err := importedMachine(t, m, fixtures.CrawlDir, nil, table)
		if err != nil {
			t.Fatal(err)
		}
		rf, admin, stderr := launchedNodes(t, rig{Capture: store, Profiles: table,
			Accounts: []controller.Account{replayAccount}}, Replicas{Count: 2}, true)
		token := loginAt(t, rf[0], replayAccount)
		before := failuresAt(t, admin[1])
		tried(t, rf[1], "/redfish/v1")
		// Node 2 closes its listener once it stops; wait for that, up to the failsafe.
		for end := time.Now().Add(failsafe); time.Now().Before(end); {
			c, err := net.Dial("tcp", rf[1])
			if err != nil {
				break
			}
			c.Close()
		}
		if c, err := net.Dial("tcp", rf[1]); err == nil {
			c.Close()
			t.Error("node 2 still listens after it could not restart")
		}
		if status, _ := getWith(t, rf[0], m.System(), token); status != 200 || before != nil {
			t.Errorf("node 1 answers %d with node 2 down, and node 2 listed %v before; want 200 and none", status, before)
		}
		if log := stderr.String(); !strings.Contains(log, "node 2: crash-1: a panic in its redfish") ||
			!strings.Contains(log, "node 2: crash-2: a panic in its restart; it serves no more") {
			t.Errorf("the log %q, want both of node 2's crash markers", log)
		}
	})
	t.Run("a seed given is each node's and each life's own, and the same for the same node and life", func(t *testing.T) {
		seeded := func(index int) *Node {
			cfg := supervisedConfig(t, index)
			cfg.Seed = []byte("one seed")
			return servingOn(t, cfg, clock.NewDriven(epoch))
		}
		one, again, two := loginToken(t, seeded(1)), loginToken(t, seeded(1)), seeded(2)
		first := loginToken(t, two)
		if one != again || one == first {
			t.Errorf("first tokens: node 1 %q and %q, node 2 %q; want node 1's alike and node 2's its own", one, again,
				first)
		}
		panicsOnce(t, 2, "redfish")
		tried(t, two.RedfishAddr().String(), systemsAt)
		servingAgain(t, two.RedfishAddr().String())
		if next := loginToken(t, two); next == first {
			t.Errorf("node 2's first token after its restart is %q, the one its first life handed out", next)
		}
	})
}

func TestRestartPause(t *testing.T) {
	t.Parallel()
	for quick, want := range map[int]time.Duration{0: 0, 8: 0, 9: 5 * time.Millisecond, 10: 10 * time.Millisecond,
		13: 80 * time.Millisecond, 14: 100 * time.Millisecond, 1000: 100 * time.Millisecond} {
		if got := restartPause(quick); got != want {
			t.Errorf("restartPause(%d) = %v, want %v", quick, got, want)
		}
	}
}

// acceptsOnce is a listener that tells when it has accepted.
type acceptsOnce struct {
	net.Listener
	accepted chan struct{}
}

func (a *acceptsOnce) Accept() (net.Conn, error) {
	c, err := a.Listener.Accept()
	if err == nil {
		select {
		case a.accepted <- struct{}{}:
		default:
		}
	}
	return c, err
}

// noSurface is a surface of none: the node's level states no life for its Redfish service.
func noSurface() *surf.Surface { return nil }

func TestGate(t *testing.T) {
	t.Parallel()
	t.Run("closing the gate closes a connection it accepted that no life took", func(t *testing.T) {
		ln, err := net.Listen("tcp", testkit.Loopback())
		if err != nil {
			t.Fatal(err)
		}
		a := &acceptsOnce{Listener: ln, accepted: make(chan struct{}, 1)}
		g := newGate(a, 0, noSurface, func() {}, func() {})
		c, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		nodetest.Within(t, a.accepted)
		g.close()
		if err := c.SetReadDeadline(time.Now().Add(failsafe)); err != nil {
			t.Fatal(err)
		}
		if b, err := io.ReadAll(c); len(b) != 0 || err != nil {
			t.Errorf("the held connection read %q, %v; want it closed", b, err)
		}
	})
	t.Run("a connection a life took and gave back is the next life's, and closed with the gate when none takes it",
		func(t *testing.T) {
			ln, err := net.Listen("tcp", testkit.Loopback())
			if err != nil {
				t.Fatal(err)
			}
			g := newGate(ln, 0, noSurface, func() {}, func() {})
			given, kept := net.Pipe()
			defer kept.Close()
			g.door(9).(*door).Return(given)
			next := make(chan net.Conn, 1)
			go func() {
				c, _ := g.door(9).Accept()
				next <- c
			}()
			if c := nodetest.Within(t, next); c != given {
				t.Errorf("the next door accepted %v, want the connection given back", c)
			}
			late, client := net.Pipe()
			g.door(9).(*door).Return(late)
			g.close()
			if _, err := client.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
				t.Errorf("a connection given back that no life took reads %v once the gate closed, want it closed", err)
			}
		})
	t.Run("a closed door accepts nothing", func(t *testing.T) {
		ln, err := net.Listen("tcp", testkit.Loopback())
		if err != nil {
			t.Fatal(err)
		}
		g := newGate(ln, 0, noSurface, func() {}, func() {})
		defer g.close()
		d := g.door(9)
		d.Close()
		if c, err := d.Accept(); c != nil || err == nil {
			t.Errorf("a closed door accepted %v, %v", c, err)
		}
	})
}

// bootStart starts the boot machine of the roost at dir on a driven clock at at, and returns the node and why not.
func bootStart(t *testing.T, dir string, at time.Time) (*Node, error) {
	t.Helper()
	req := admission.Request{Platform: "boot", Bundle: "b1", Capture: &admission.Capture{Machine: "boot"}}
	res, err := admitted.Resolved(dir, req)
	if err != nil {
		t.Fatal(err)
	}
	n, err := New(res, Config{RedfishAddr: testkit.Loopback(),
		Admin:    endpoint.Config{Address: testkit.Loopback(), Token: adminSecret},
		IPMIAddr: testkit.Loopback(), Accounts: []controller.Account{replayAccount}, Seed: []byte("settle")}, clock.NewDriven(at))
	if err == nil {
		t.Cleanup(func() { n.Close() })
	}
	return n, err
}

func startRegion(t *testing.T, n *Node, key statekey.Key) string {
	t.Helper()
	v, ok := n.model.m.View().Value(key)
	if !ok {
		t.Fatalf("the machine holds no %s", key)
	}
	return v.Text
}

// startedAs is the host's power and boot progress, and the node's power, as the node starts.
func startedAs(t *testing.T, n *Node) string {
	t.Helper()
	return startRegion(t, n, hostPow) + " " + startRegion(t, n, hostBoot) + " " + startRegion(t, n, statekey.UnitPower)
}

func startRowsOf(n *Node, name string) []operator.Sourced {
	return slices.DeleteFunc(slices.Clone(n.Validity().Source), func(s operator.Sourced) bool { return s.Name != name })
}

const (
	hostBoot = statekey.Key("host.boot-progress")
	hostPow  = statekey.Key("host.power")
)

func TestSettledStart(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-235", func(t *testing.T) {
		t.Run("a captured host that is on starts on, booted, by the machine's own events", func(t *testing.T) {
			n, err := bootStart(t, "", epoch)
			if err != nil {
				t.Fatal(err)
			}
			if got := startedAs(t, n); got != "on SystemHardwareInitializationComplete main" {
				t.Errorf("start %q", got)
			}
		})
		t.Run("a captured host that is off starts off with no boot progress", func(t *testing.T) {
			dir := machines.Crafted(t, machines.Replace("machines/boot.yaml", `PowerState: "On"`, `PowerState: "Off"`))
			n, err := bootStart(t, dir, epoch)
			if err != nil {
				t.Fatal(err)
			}
			if got := startedAs(t, n); got != "off none standby" {
				t.Errorf("start %q", got)
			}
		})
		t.Run("a captured host that is off but shows its last boot running starts off, its progress as captured",
			func(t *testing.T) {
				dir := machines.Crafted(t, machines.Replace("machines/boot.yaml", `PowerState: "On"`,
					"PowerState: \"Off\"\n      BootProgress: {LastState: OSRunning}"))
				n, err := bootStart(t, dir, epoch)
				if err != nil {
					t.Fatal(err)
				}
				if got := startedAs(t, n); got != "off OSRunning standby" {
					t.Errorf("start %q", got)
				}
			})
		t.Run("rows that derive no start are refused at that step", func(t *testing.T) {
			dir := machines.Crafted(t, machines.Replace("platforms/boot/controllers/bmc/L1.yaml",
				`source: host.power}`, "source: host.power}\n  - {at: \"/redfish/v1/Nowhere#/Reading\", source: host.power}"))
			_, err := bootStart(t, dir, epoch)
			if m, ok := errors.AsType[*blueprint.ModelError](err); !ok ||
				m.Step != "the tree's rows and hosts derive no start from the capture" {
				t.Errorf("New = %v, want the model refused at its derive", err)
			}
		})
		t.Run("a capture taken in the middle of a POST is refused, not brought to boot complete", func(t *testing.T) {
			dir := machines.Crafted(t, machines.Replace("machines/boot.yaml", `PowerState: "On"`,
				"PowerState: \"On\"\n      BootProgress: {LastState: MemoryInitializationStarted}"))
			_, err := bootStart(t, dir, epoch)
			if kind, _ := admission.KindOf(err); kind != admission.KindModel || !errors.Is(err, machine.ErrMidBoot) {
				t.Errorf("New = %v, want the model refusal for a captured POST state", err)
			}
		})
	})
	t.Run("T-MODEL-238", func(t *testing.T) {
		t.Run("the first snapshot is dated by the node's clock, not by the settle's last instant", func(t *testing.T) {
			at := epoch.Add(17*time.Hour + 3*time.Second)
			n, err := bootStart(t, "", at)
			if err != nil {
				t.Fatal(err)
			}
			if got := n.model.m.View().Now(); !got.Equal(at) {
				t.Errorf("first snapshot at %v, want the clock's %v", got, at)
			}
		})
	})
}

// idleParts are the changes that give the boot tree a part that follows AC and a part no event reaches.
func idleParts() []machines.Change {
	const hw = "platforms/boot/hardware.yaml"
	return []machines.Change{
		machines.Replace(hw, "computers:\n  host: {}\n",
			"computers:\n  host: {}\ncomponents:\n  fan8: {kind: fan}\n  fan9: {kind: fan}\n"),
		machines.Replace(hw, "dc-cycle: propagate, ac-cycle: propagate}\n", "dc-cycle: propagate, ac-cycle: propagate}\n"+
			"  fan8: {regions: [power], parentEvents: {ac-loss: propagate, ac-restore: power-on}}\n"+
			"  fan9: {regions: [power], parentEvents: {}}\n"),
	}
}

func TestStartRows(t *testing.T) {
	t.Parallel()
	n, err := bootStart(t, machines.Crafted(t, idleParts()...), epoch)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("T-MODEL-236", func(t *testing.T) {
		t.Run("a region no event reaches and no capture binds is listed at its start", func(t *testing.T) {
			got := startRowsOf(n, "start of fan9.power")
			if len(got) != 1 || got[0].Value != "off" || got[0].From != "provisional" {
				t.Errorf("rows %+v, want one, off, provisional", got)
			}
		})
		t.Run("a region the settle moved, or a capture binds, is not listed", func(t *testing.T) {
			for _, k := range []string{"fan8.power", "host.power", "host.boot-progress", "node.power"} {
				if got := startRowsOf(n, "start of "+k); len(got) != 0 {
					t.Errorf("rows %+v for %s", got, k)
				}
			}
			if got := startRegion(t, n, "fan8.power"); got != "on" {
				t.Errorf("fan8.power %q, want the settle to have switched it on", got)
			}
		})
		t.Run("a region a capture binds and the settle never moved is not listed", func(t *testing.T) {
			off, err := bootStart(t, machines.Crafted(t, append(idleParts(),
				machines.Replace("machines/boot.yaml", `PowerState: "On"`, `PowerState: "Off"`))...), epoch)
			if err != nil {
				t.Fatal(err)
			}
			if got := startRegion(t, off, hostPow); got != "off" {
				t.Fatalf("host.power %q, want the captured off", got)
			}
			if got := startRowsOf(off, "start of host.power"); len(got) != 0 {
				t.Errorf("rows %+v for the captured host power", got)
			}
			if got := startRowsOf(off, "start of fan9.power"); len(got) != 1 {
				t.Errorf("rows %+v, want fan9.power listed beside it", got)
			}
		})
	})
}

var (
	startRoost  = flag.String("start.roost", "", "the roost whose starts TestStartGolden records, in place of the test roost")
	startGolden = flag.String("start.golden", "", "write the starts there, for another roost, instead of comparing")
	startUpdate = flag.Bool("start.update", false, "rewrite testdata/start.golden")
)

const startGoldenPath = "testdata/start.golden"

// TestStartGolden pins what every start of a roost's machines holds when it starts: each machine value, the regions left at
// their default and the run-validity block, so that a change to how a start is resolved shows as a changed value.
func TestStartGolden(t *testing.T) {
	t.Parallel()
	starts, err := machines.Starts(*startRoost)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	for _, s := range starts {
		fmt.Fprintf(&out, "== %s %s on %v\n", s.Machine, s.Bundle, s.On)
		out.WriteString(startedOn(t, *startRoost, admission.For(s)))
	}
	switch {
	case *startGolden != "":
		if err := os.WriteFile(*startGolden, out.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
	case *startUpdate:
		if err := os.WriteFile(startGoldenPath, out.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	default:
		want, err := os.ReadFile(startGoldenPath)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(want, out.Bytes()) {
			t.Errorf("the starts differ from %s: run with -start.update to see how with git diff", startGoldenPath)
		}
	}
}

// startedOn is how a node serving the start req of the roost at dir starts, as text.
func startedOn(t *testing.T, dir string, req admission.Request) string {
	t.Helper()
	res, err := admitted.Resolved(dir, req)
	var n *Node
	if err == nil {
		n, err = New(res, Config{RedfishAddr: testkit.Loopback(),
			Admin:    endpoint.Config{Address: testkit.Loopback(), Token: adminSecret},
			IPMIAddr: testkit.Loopback(), Accounts: []controller.Account{replayAccount}, Seed: []byte("start")},
			clock.NewDriven(epoch))
	}
	if err != nil {
		kind, _ := admission.KindOf(err)
		return fmt.Sprintf("refused: %s\n", kind)
	}
	defer n.Close()
	var out bytes.Buffer
	if n.model != nil {
		var saved bytes.Buffer
		if err := n.model.m.Save(&saved, nil); err != nil {
			t.Fatal(err)
		}
		var snap struct {
			State     json.RawMessage `json:"state"`
			Scheduled json.RawMessage `json:"scheduled"`
		}
		if err := json.Unmarshal(saved.Bytes(), &snap); err != nil {
			t.Fatal(err)
		}
		out.WriteString("state: ")
		indented(t, &out, snap.State)
		out.WriteString("scheduled: ")
		indented(t, &out, snap.Scheduled)
	}
	block, err := json.Marshal(n.Validity())
	if err != nil {
		t.Fatal(err)
	}
	out.WriteString("run-validity: ")
	indented(t, &out, block)
	return out.String()
}

// indented writes a JSON block one fact to a line: an object member, or an array element, with what it holds compacted.
func indented(t *testing.T, out *bytes.Buffer, raw []byte) {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	open, err := dec.Token()
	if err != nil {
		t.Fatal(err)
	}
	if open != json.Delim('{') {
		compacted(t, out, raw)
		out.WriteByte('\n')
		return
	}
	out.WriteString("{\n")
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			t.Fatal(err)
		}
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(out, " %q: ", key)
		if len(v) > 0 && v[0] == '[' && !bytes.Equal(v, []byte("[]")) {
			var elems []json.RawMessage
			if err := json.Unmarshal(v, &elems); err != nil {
				t.Fatal(err)
			}
			out.WriteString("[\n")
			for _, e := range elems {
				out.WriteString("  ")
				compacted(t, out, e)
				out.WriteByte('\n')
			}
			out.WriteString(" ]\n")
			continue
		}
		compacted(t, out, v)
		out.WriteByte('\n')
	}
	out.WriteString("}\n")
}

func compacted(t *testing.T, out *bytes.Buffer, raw []byte) {
	t.Helper()
	if err := json.Compact(out, raw); err != nil {
		t.Fatal(err)
	}
}

// notReadyFor is the not-ready body the family gives the relayed controller id.
func notReadyFor(t *testing.T, m *machines.M, id string) []byte {
	t.Helper()
	p, _ := m.Families(t).Select(profile.Key{Family: m.Machine.Family})
	body := p.Relays[id].NotReady.V
	if body == "" {
		t.Fatalf("the family gives %s no not-ready answer", id)
	}
	return []byte(body)
}

// adminReset resets the controller id through the operator API and returns its status.
func adminReset(t *testing.T, n *Node, id string) int {
	t.Helper()
	code, _ := adminSend(t, n, "POST", "/admin/v1/controller/reset", `{"controller":"`+id+`"}`)
	return code
}

// A panic in one relayed controller is its crash alone: the other relay answers on from the same controller, the
// exposing controller is the one it was, and the operator's reset revives the crashed relay and no other.
func TestPairCrashIsolation(t *testing.T) {
	m := pairOf(t)
	var armed atomic.Bool
	faulting(t, func(_ int, unit string) {
		if unit == nearID && armed.CompareAndSwap(true, false) {
			panic("near, mid-request")
		}
	})
	var log guardedBuffer
	cfg := modelledCfg(t, m, m.Bundles(t)[0])
	cfg.Log = &log
	clk := clock.NewDriven(epoch)
	r, _ := stoppable(t, cfg, clk)
	marks := marksOf(m.Families(t), cfg.Capture)
	held := func() (bmc, near, far any) {
		r.n.mu.Lock()
		defer r.n.mu.Unlock()
		l := r.n.life
		return l.ctl, l.relays[nearID].Owner(), l.relays[farID].Owner()
	}
	bmc0, near0, far0 := held()

	armed.Store(true)
	if got := r.Fetch(t, "GET", nearPath); got.Status != 503 {
		t.Errorf("the request near panicked in = %d, want 503", got.Status)
	}
	if armed.Load() {
		t.Fatal("near was never entered")
	}
	if got := r.Fetch(t, "GET", nearPath); got.Status != 503 || !bytes.Equal(got.Body, notReadyFor(t, m, nearID)) {
		t.Errorf("near once down = %d %.120s, want 503 in its own not-ready form", got.Status, got.Body)
	}
	far := r.Fetch(t, "GET", farPath)
	if far.Status != 200 {
		t.Errorf("far while near is down = %d, want it answering", far.Status)
	}
	answeredBy(t, marks, "GET "+farPath, far, answerer.ID(farID))
	if fs := r.n.Validity().Failures; len(fs) != 1 || fs[0].Kind != "panic" || fs[0].Unit != nearID {
		t.Fatalf("failures %+v, want near's panic alone", fs)
	}
	if bmc, _, far1 := held(); bmc != bmc0 || far1 != far0 {
		t.Error("the crash of near replaced the exposing controller or far's")
	}

	if code := adminReset(t, r.n, nearID); code != 204 {
		t.Fatalf("reset of near = %d", code)
	}
	if got := r.Fetch(t, "GET", nearPath); got.Status != 503 || !bytes.Equal(got.Body, notReadyFor(t, m, nearID)) {
		t.Errorf("near while its revived controller boots = %d %.120s, want its not-ready form", got.Status, got.Body)
	}
	clk.Advance(bootOf(t, m, nearID))
	if got := r.Fetch(t, "GET", nearPath); got.Status != 200 {
		t.Errorf("near once booted = %d, want it relaying", got.Status)
	}
	bmc1, near1, far1 := held()
	if bmc1 != bmc0 || far1 != far0 || near1 == near0 {
		t.Errorf("after the reset: the exposing controller kept %v, far's kept %v, near's replaced %v; want only near's replaced",
			bmc1 == bmc0, far1 == far0, near1 != near0)
	}
}

// asking is a driven clock that tells of each timer asked of it, once the timer is set, until ended.
type asking struct {
	*clock.Driven
	asked chan time.Duration
	ended chan struct{}
}

func (c asking) NewTimer(d time.Duration) clock.Timer {
	t := c.Driven.NewTimer(d)
	select {
	case c.asked <- d:
	case <-c.ended:
	}
	return t
}
