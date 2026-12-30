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
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sineferro/libhootl/api/endpoint"
	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/start/admission"
	"github.com/sineferro/roost/testing/admitted"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/pins"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/operator"
)

var snapshotUpdate = flag.Bool("snapshot.update", false, "rewrite testdata/snapshot.golden")

const snapshotGoldenPath = "testdata/snapshot.golden"

// TestSnapshotGolden pins the bytes of the node's snapshot and of the machine's, as each modelled start of the test
// roost writes them on a driven clock, so that neither writer's output moves unseen.
func TestSnapshotGolden(t *testing.T) {
	t.Parallel()
	starts, err := machines.Starts("")
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	for _, s := range starts {
		res, err := admitted.Resolved("", admission.For(s))
		if err != nil {
			continue
		}
		n, err := New(res, Config{RedfishAddr: testkit.Loopback(),
			Admin:    endpoint.Config{Address: testkit.Loopback(), Token: adminSecret},
			IPMIAddr: testkit.Loopback(), Accounts: []controller.Account{replayAccount}, Seed: []byte("start")},
			clock.NewDriven(epoch))
		if err != nil {
			continue
		}
		if n.model == nil {
			n.Close()
			continue
		}
		var saved bytes.Buffer
		if err := n.model.m.Save(&saved, nil); err != nil {
			t.Fatal(err)
		}
		snap, err := n.snapshot()
		n.Close()
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&out, "== %s %s on %v\nmachine: %s\nnode: %s\n", s.Machine, s.Bundle, s.On, saved.Bytes(), snap)
	}
	if out.Len() == 0 {
		t.Fatal("no start of the test roost is modelled, so there is nothing to pin")
	}
	if *snapshotUpdate {
		if err := os.WriteFile(snapshotGoldenPath, out.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(snapshotGoldenPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(want, out.Bytes()) {
		t.Errorf("the snapshots differ from %s: run with -snapshot.update to see how with git diff", snapshotGoldenPath)
	}
}

func TestACActsBootRelayed(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-298", func(t *testing.T) {
		const wiring = `satellite: {power: host, flash: ["accel*", relayctl]}`
		m := machines.CraftedNamed(t, "relay", machines.Replace("platforms/relay/hardware.yaml", wiring,
			strings.TrimSuffix(wiring, "}")+", boot: 3m}"))
		relayed, behind := m.RelayID(t), m.Path("PortMetrics", 0)
		bmcBoot, own := bootOf(t, m, answerer.BMC), bootOf(t, m, m.RelayAnswerer(t))
		if own <= bmcBoot {
			t.Fatalf("the relayed controller boots in %v, want longer than the BMC's %v", own, bmcBoot)
		}
		pl := m.PlatformAt(t, m.Bundles(t)[0])
		computer := fmt.Sprintf(`{"computer":%q}`, nodetest.OnlyKey(t, "computers", pl.Hardware.Computers))
		feed := feedBody(t, m)
		for _, c := range []struct {
			what string
			acts [][2]string
		}{
			{"AC restored", [][2]string{{"ac-loss", feed}, {"ac-restore", feed}, {"button", computer}}},
			{"AC cycled", [][2]string{{"ac-cycle", computer}}},
		} {
			t.Run("once "+c.what+" a relayed path answers not ready, and its reports pause, until its own boot ends",
				func(t *testing.T) {
					clk := clock.NewDriven(epoch)
					r, _ := stoppable(t, modelledCfg(t, m, m.Bundles(t)[0]), clk)
					rep, id := relayedEntry(t, r, relayed)
					for _, a := range c.acts {
						operated(t, r.n, a[0], a[1])
					}
					_, held, _ := rep.Read(id)
					want := m.NotReady(t)
					clk.Advance(bmcBoot)
					for _, at := range []time.Duration{0, own - bmcBoot - time.Nanosecond} {
						clk.Advance(at)
						if got := r.Fetch(t, "GET", behind); got.Status != 503 || !bytes.Equal(got.Body, want) {
							t.Errorf("a relayed read %v after the BMC booted = %d %.200s, want the not-ready form",
								clk.Now().Sub(epoch), got.Status, got.Body)
						}
						if _, refreshed, _ := rep.Read(id); !refreshed.Equal(held) {
							t.Errorf("the relayed report entry refreshed at %v as its controller boots", refreshed)
						}
					}
					clk.Advance(time.Nanosecond)
					r.n.mu.Lock()
					rc := r.n.life.relays[answerer.ID(relayed)].Owner()
					r.n.mu.Unlock()
					if rc.Down() {
						t.Error("the relayed controller is down once its own boot has ended")
					}
					clk.Advance(own)
					if got := r.Fetch(t, "GET", behind); got.Status != 200 {
						t.Errorf("a relayed read once its controller and host booted = %d, want 200", got.Status)
					}
					if _, refreshed, _ := rep.Read(id); !refreshed.After(held) {
						t.Errorf("the relayed report entry is held at %v after its controller booted", refreshed)
					}
				})
		}
	})
}

// A relayed controller that panics, in a read under way, while it is held across an AC act stays down with its reports
// halted: the boot the act gives it does not resume them.
func TestACActsKeepPanicHalted(t *testing.T) {
	t.Run("T-MODEL-299", func(t *testing.T) {
		machines.Each(t, []string{machines.Platform, "relay"}, func(t *testing.T, m *machines.M) {
			relayed, behind := m.RelayID(t), m.Path("PortMetrics", 0)
			inside, panics, listed := make(chan struct{}), make(chan struct{}), make(chan struct{})
			var armed atomic.Bool
			faulting(t, func(_ int, unit string) {
				switch {
				case unit == relayed && armed.CompareAndSwap(true, false):
					close(inside)
					<-panics
					panic("the relayed controller, mid-read")
				case unit == "act":
					close(panics)
					<-listed
				case unit == "listed":
					close(listed)
				}
			})
			clk := clock.NewDriven(epoch)
			r, _ := stoppable(t, modelledCfg(t, m, m.Bundles(t)[0]), clk)
			rep, id := relayedEntry(t, r, relayed)
			_, held, _ := rep.Read(id)
			pl := m.PlatformAt(t, m.Bundles(t)[0])
			computer := fmt.Sprintf(`{"computer":%q}`, nodetest.OnlyKey(t, "computers", pl.Hardware.Computers))
			armed.Store(true)
			read := make(chan int, 1)
			go func() { read <- r.StatusOf("GET", behind) }()
			nodetest.Within(t, inside)
			operated(t, r.n, "ac-cycle", computer)
			if got := nodetest.Within(t, read); got != 503 {
				t.Errorf("the read the relayed controller panicked in = %d, want 503", got)
			}
			clk.Advance(10 * bootOf(t, m, m.RelayAnswerer(t)))
			if _, at, _ := rep.Read(id); !at.Equal(held) {
				t.Errorf("the controller that panicked while held has its report entry refreshed at %v, want it held at %v",
					at, held)
			}
		})
	})
}

// A panic in an act that holds the controllers leaves none of them held: an act that comes before the restart is carried
// out, and the node restarts.
func TestActPanicReleases(t *testing.T) {
	for _, c := range []struct {
		what, act, body string
		bricked         bool
	}{
		{what: "an AC cycle", act: "ac-cycle", body: `{"computer":"host"}`},
		{what: "a replacement of a dark BMC", act: "replace", body: `{"component":"bmc","serial":"SN-0002"}`, bricked: true},
	} {
		t.Run(c.what, func(t *testing.T) {
			r := replaceable(t)
			if c.bricked {
				bmcBricked(t, r)
			}
			restarting, goOn := make(chan struct{}), make(chan struct{})
			var once atomic.Bool
			faulting(t, func(_ int, unit string) {
				switch {
				case unit == "act" && once.CompareAndSwap(false, true):
					panic("a bug in the act")
				case unit == "restart":
					close(restarting)
					<-goOn
				}
			})
			if code, _, err := nodetest.AdminSent(r.n, "POST", "/admin/v1/machine/"+c.act, c.body); err == nil {
				t.Fatalf("the act that panicked = %d, want a connection closed", code)
			}
			nodetest.Within(t, restarting)
			second := make(chan func(string), 1)
			go func() { second <- r.n.current().Hold() }()
			nodetest.Within(t, second)("")
			close(goOn)
			servingAgain(t, r.n.RedfishAddr().String())
		})
	}
}

// TestOperatorErrors holds each way the node refuses or fails an operator request to the status the operator answers
// it with, through the listener: a request naming nothing the node has is 400, the node's state refusing it 409, and
// the node unable to answer 500.
func TestOperatorErrors(t *testing.T) {
	t.Run("T-MODEL-090", func(t *testing.T) {
		s := servedMachine(t, machines.Named(t, "levels"), bundleStep{Bundle: "b1"}, epoch)
		n := s.r.n
		pin := func(value string) string { return pinJSON("bmc", systemsAt, "/Members@odata.count", "", "", value) }
		t.Run("a snapshot the node cannot take is a 500", func(t *testing.T) {
			if code, _ := adminSend(t, n, "GET", "/admin/v1/snapshot", ""); code != 200 {
				t.Fatalf("a snapshot = %d, want 200", code)
			}
			failSnapshots(true)
			t.Cleanup(func() { failSnapshots(false) })
			if code, body := adminSend(t, n, "GET", "/admin/v1/snapshot", ""); code != 500 || body != "" {
				t.Errorf("a snapshot that failed = %d %q, want a bare 500", code, body)
			}
		})
		t.Run("a pin the table has no room for is a 409, and one that fits is set", func(t *testing.T) {
			big := `"` + strings.Repeat("x", 3000) + `"`
			adminWant(t, n, 204, "POST", "/admin/v1/pins/set", pin(big))
			adminWant(t, n, 204, "POST", "/admin/v1/pins/clear", pinJSON("bmc", systemsAt, "/Members@odata.count", "", "", ""))
			filler := `"` + strings.Repeat("f", 8188) + `"`
			for i := range 8 {
				target := pins.Target{Controller: "bmc", Path: fmt.Sprintf("/filler/%d", i), Pointer: "/a"}
				if err := n.pins.Set([]byte(`{"a":1}`), pins.Pin{Target: target, Value: []byte(filler)}); err != nil {
					t.Fatalf("filling the table: %v", err)
				}
			}
			adminWant(t, n, 409, "POST", "/admin/v1/pins/set", pin(big), "pins-full")
			adminWant(t, n, 400, "POST", "/admin/v1/pins/clear", pinJSON("bmc", systemsAt, "/Members@odata.count", "", "", ""),
				"no-entry")
		})
		t.Run("a snapshot this node could not have taken is a 400", func(t *testing.T) {
			adminWant(t, n, 400, "POST", "/admin/v1/restore", `{"format":1}`, "not-snapshot")
		})
	})
}

// twoStates serves the relay machine with its system's asset tag a stored setting, and gives snapshots of two states
// that differ both in the machine and in the BMC's store: "On/a" and "Off/b", as seenOf reads them. The node is left in
// the second.
func twoStates(t *testing.T) (r *replay, sys, on, off string) {
	t.Helper()
	return twoStatesOf(t, machines.Named(t, "relay"))
}

// twoStatesOf is twoStates on m, a relay machine.
func twoStatesOf(t *testing.T, m *machines.M) (r *replay, sys, on, off string) {
	t.Helper()
	sys = m.System()
	withClasses(t, map[controller.Place]controller.WriteRule{{Path: sys, Pointer: "/AssetTag"}: {
		Class: controller.WriteStored}})
	r = firstModelled(t, m)
	tagged := func(tag string) {
		if got := r.Fetch(t, "PATCH", sys, `{"AssetTag":"`+tag+`"}`); got.Status/100 != 2 {
			t.Fatalf("PATCH = %d %s", got.Status, got.Body)
		}
	}
	tagged("a")
	if on = snapshotOf(t, r.n); seenOf(t, r.Fetch(t, "GET", sys).Body) != "On/a" {
		t.Fatal("the first state is not On/a")
	}
	computer := nodetest.OnlyKey(t, "computers", m.PlatformAt(t, m.Bundles(t)[0]).Hardware.Computers)
	operated(t, r.n, "button-hold", `{"computer":"`+computer+`"}`)
	for range 120 {
		if strings.HasPrefix(seenOf(t, r.Fetch(t, "GET", sys).Body), "Off/") {
			break
		}
		r.clk.Advance(time.Second)
	}
	tagged("b")
	if off = snapshotOf(t, r.n); seenOf(t, r.Fetch(t, "GET", sys).Body) != "Off/b" {
		t.Fatal("the second state is not Off/b")
	}
	return r, sys, on, off
}

// seenOf is the power state and asset tag a system's body shows, as "<PowerState>/<AssetTag>".
func seenOf(t *testing.T, body []byte) string {
	t.Helper()
	var sys struct{ PowerState, AssetTag string }
	if err := json.Unmarshal(body, &sys); err != nil {
		t.Fatalf("the system's body %.200q: %v", body, err)
	}
	return sys.PowerState + "/" + sys.AssetTag
}

// readLater reads path on a connection of its own, and gives what seenOf makes of the answer: "" for none.
func (r *replay) readLater(t *testing.T, path string) <-chan string {
	t.Helper()
	c, req := wireClient(t, r.n.RedfishAddr().String()), r.Request("GET", path, r.Extra)
	got := make(chan string, 1)
	go func() {
		var body bytes.Buffer
		resp, _, err := c.Do(context.Background(), req, func(_ *wire.Response, b io.Reader) error {
			_, err := io.Copy(&body, b)
			return err
		})
		if err != nil || resp.Status != 200 {
			got <- ""
			return
		}
		var sys struct{ PowerState, AssetTag string }
		if json.Unmarshal(body.Bytes(), &sys) != nil {
			got <- ""
			return
		}
		got <- sys.PowerState + "/" + sys.AssetTag
	}()
	return got
}

// restoreLater asks n's operator to restore snap, and gives the status it answered: 0 for none.
func restoreLater(n *Node, snap string) <-chan int {
	got := make(chan int, 1)
	go func() {
		code, _, _ := nodetest.AdminSent(n, "POST", "/admin/v1/restore", snap)
		got <- code
	}()
	return got
}

// operable fails the test where the node's operator API no longer answers a snapshot or an act.
func operable(t *testing.T, n *Node) {
	t.Helper()
	if code, _, err := nodetest.AdminSent(n, "GET", "/admin/v1/snapshot", ""); code != 200 {
		t.Errorf("a snapshot after the panic = %d %v, want 200", code, err)
	}
	if code, _, err := nodetest.AdminSent(n, "POST", "/admin/v1/clock/advance", `{"by":"1s"}`); code != 200 {
		t.Errorf("a clock advance after the panic = %d %v, want 200", code, err)
	}
}

// A restore is one instant to the node's clients, as a move to another level is: the requests under way end on the state
// before it, those that come meanwhile wait and are answered on the state it restored, and the operator's clock goes on.
func TestRestoreBarrier(t *testing.T) {
	t.Run("a restore waits for the requests under way and holds those that come meanwhile, the clock going on",
		func(t *testing.T) {
			r, sys, on, _ := twoStates(t)
			s := stopping(t, "redfish", "drain", "barred")
			under := r.readLater(t, sys)
			nodetest.Within(t, s.At["redfish"])
			restored := restoreLater(r.n, on)
			select {
			case <-s.At["drain"]:
			case code := <-restored:
				t.Fatalf("the restore answered %d with a request under way", code)
			case <-time.After(failsafe):
				t.Fatal("the restore never waited for the request under way")
			}
			if got := nodetest.Within(t, advanceLater(r.n, "1s")); got != 200 {
				t.Errorf("a clock advance while the restore waits = %d, want 200", got)
			}
			next := r.readLater(t, sys)
			nodetest.Within(t, s.At["barred"])
			s.LetAll()
			if got := nodetest.Within(t, restored); got != 204 {
				t.Errorf("the restore = %d, want 204", got)
			}
			if got := nodetest.Within(t, under); got != "Off/b" {
				t.Errorf("the request under way read %q, want the state before the restore", got)
			}
			if got := nodetest.Within(t, next); got != "On/a" {
				t.Errorf("the request that came while the restore waited read %q, want the state it restored", got)
			}
		})
	t.Run("a restore refused never shuts the door on the requests under way, so cuts no body streaming in", func(t *testing.T) {
		m := machines.Named(t, "relay")
		r := firstModelled(t, m)
		var snap map[string]json.RawMessage
		testkit.Must(t, json.Unmarshal([]byte(snapshotOf(t, r.n)), &snap))
		var ctls map[string]map[string]json.RawMessage
		testkit.Must(t, json.Unmarshal(snap["controllers"], &ctls))
		ctls[string(answerer.BMC)]["moved"] = json.RawMessage(`["nowhere"]`)
		var err error
		snap["controllers"], err = json.Marshal(ctls)
		testkit.Must(t, err)
		refused, err := json.Marshal(snap)
		testkit.Must(t, err)
		bodies := map[string]string{"no snapshot": `{"format":1}`, "a state its controller refuses": string(refused)}
		for name, body := range bodies {
			s := stopping(t, "redfish", "drain")
			under := r.readLater(t, m.System())
			nodetest.Within(t, s.At["redfish"])
			select {
			case code := <-restoreLater(r.n, body):
				if code != 400 {
					t.Errorf("%s: the restore = %d, want 400", name, code)
				}
			case <-s.At["drain"]:
				t.Errorf("%s: the restore waited for the request under way, which it would cut", name)
			case <-time.After(failsafe):
				t.Fatalf("%s: the restore never answered", name)
			}
			s.LetAll()
			if got := nodetest.Within(t, under); got == "" {
				t.Errorf("%s: the request under way was not answered", name)
			}
		}
	})
	t.Run("a crash while the restore waits refuses it as the node's failure, and the node is as it was", func(t *testing.T) {
		r, sys, on, _ := twoStates(t)
		held, let, draining := make(chan struct{}), make(chan struct{}), make(chan struct{})
		var once, drained atomic.Bool
		faulting(t, func(node int, unit string) {
			switch {
			case node != 1:
			case unit == "redfish" && once.CompareAndSwap(false, true):
				close(held)
				<-let
				panic("a bug in the redfish")
			case unit == "drain" && drained.CompareAndSwap(false, true):
				close(draining)
			}
		})
		free := sync.OnceFunc(func() { close(let) })
		defer free()
		under := r.Later(t, "GET", "/redfish/v1")
		nodetest.Within(t, held)
		restored := restoreLater(r.n, on)
		nodetest.Within(t, draining)
		free()
		if got := nodetest.Within(t, under); got != 0 {
			t.Errorf("the read whose answer panicked = %d, want none", got)
		}
		if got := nodetest.Within(t, restored); got != 500 {
			t.Errorf("the restore a crash overtook = %d, want 500", got)
		}
		servingAgain(t, r.n.RedfishAddr().String())
		if got := seenOf(t, r.Fetch(t, "GET", sys).Body); got != "Off/b" {
			t.Errorf("after the refused restore the node reads %s, want the state before it", got)
		}
	})
	t.Run("a crashed node that has not restarted yet refuses a restore and its check as the node's failure", func(t *testing.T) {
		r, _, on, _ := twoStates(t)
		crash := nodetest.PanicsAfter(1, "redfish", 0)
		down, let := make(chan struct{}), make(chan struct{})
		var once atomic.Bool
		faulting(t, func(node int, unit string) {
			if node == 1 && unit == "restart" && once.CompareAndSwap(false, true) {
				close(down)
				<-let
			}
			crash(node, unit)
		})
		free := sync.OnceFunc(func() { close(let) })
		defer free()
		nodetest.Within(t, r.Later(t, "GET", "/redfish/v1"))
		nodetest.Within(t, down)
		for _, call := range []string{"restore", "restore/check"} {
			if code, _, err := nodetest.AdminSent(r.n, "POST", "/admin/v1/"+call, on); code != 500 {
				t.Errorf("%s of a crashed node = %d %v, want 500", call, code, err)
			}
		}
		free()
		servingAgain(t, r.n.RedfishAddr().String())
		adminWant(t, r.n, 204, "POST", "/admin/v1/restore/check", on)
	})
	t.Run("a restore waits for a level move under way, and goes on once it is done", func(t *testing.T) {
		r := modelServed(t, levelsRig(t))
		snap, image := snapshotOf(t, r.n), imageOf(t, r)
		s := stopping(t, "redfish", "drain")
		under := r.Later(t, "GET", "/redfish/v1")
		nodetest.Within(t, s.At["redfish"])
		moved := levelLater(r.n, "b2")
		nodetest.Within(t, s.At["drain"])
		done, code := make(chan struct{}), 0
		go func() {
			defer close(done)
			code = <-restoreLater(r.n, snap)
		}()
		if !parked(t, done, "node.(*Node).restore") {
			t.Error("the restore went on while a level move held the node")
		}
		s.LetAll()
		if got := nodetest.Within(t, under); got != 200 {
			t.Errorf("the request under way = %d, want 200", got)
		}
		if got := nodetest.Within(t, moved); got != 204 {
			t.Errorf("the level move = %d, want 204", got)
		}
		if nodetest.Within(t, done); code != 204 {
			t.Errorf("the restore that waited for the move = %d, want 204", code)
		}
		if got := imageOf(t, r); got != image {
			t.Errorf("after the restore the image is %s, want the snapshot's %s", got, image)
		}
	})
	t.Run("an act that makes a firmware slot active is answered while a restore waits for the requests under way",
		func(t *testing.T) {
			r := modelServed(t, levelsRig(t))
			snap := snapshotOf(t, r.n)
			s := stopping(t, "redfish", "drain")
			under := r.Later(t, "GET", "/redfish/v1")
			nodetest.Within(t, s.At["redfish"])
			restored := restoreLater(r.n, snap)
			nodetest.Within(t, s.At["drain"])
			acted := make(chan int, 1)
			go func() {
				code, _, _ := nodetest.AdminSent(r.n, "POST", "/admin/v1/machine/firmware",
					`{"component":"bmc","firmware":"image","slot":"active","version":"IMG-ALPHA-STD-L2.bin"}`)
				acted <- code
			}()
			if got := nodetest.Within(t, acted); got != 204 {
				t.Errorf("the act while the restore waits = %d, want 204", got)
			}
			s.LetAll()
			if got := nodetest.Within(t, under); got != 200 {
				t.Errorf("the request under way = %d, want 200", got)
			}
			if got := nodetest.Within(t, restored); got != 204 {
				t.Errorf("the restore = %d, want 204", got)
			}
		})
	t.Run("a panic while a restore takes the state restarts the node, which serves and answers acts", func(t *testing.T) {
		r, _, on, _ := twoStates(t)
		panicsOnce(t, 1, "restoring")
		if got := nodetest.Within(t, restoreLater(r.n, on)); got == 204 {
			t.Error("the restore that panicked was answered as taken")
		}
		servingAgain(t, r.n.RedfishAddr().String())
		operable(t, r.n)
	})
	t.Run("a node shut down while a restore waits for the requests under way refuses it as the node's failure",
		func(t *testing.T) {
			clk := clock.NewDriven(epoch)
			n, err := levelsRig(t).New(t, clk)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			served := make(chan error, 1)
			go func() { served <- n.Serve(ctx) }()
			r := &replay{Replay: nodetest.ReplayAt(t, n.RedfishAddr().String()), n: n, clk: clk}
			snap := snapshotOf(t, n)
			s := stopping(t, "redfish", "drain")
			under := r.Later(t, "GET", "/redfish/v1")
			nodetest.Within(t, s.At["redfish"])
			restored := make(chan error, 1)
			go func() { restored <- n.restore([]byte(snap)) }()
			nodetest.Within(t, s.At["drain"])
			cancel()
			s.LetAll()
			if err := nodetest.Within(t, restored); !errors.Is(err, operator.ErrUnavailable) || !errors.Is(err, errShutdown) {
				t.Errorf("the restore = %v, want it refused as the node's shutdown", err)
			}
			nodetest.Within(t, under)
			nodetest.Within(t, served)
		})
	t.Run("a request let in as a restore opens the door reads the state restored, not a stale surface's copy",
		func(t *testing.T) {
			m := craftedRelay(t, machines.Replace("platforms/relay/controllers/bmc/L1.yaml", "capabilities:\n",
				"capabilities:\n  surface-life: {redfish: {restart: 45s}}\n"))
			r, sys, on, _ := twoStatesOf(t, m)
			wantSet(t, r.n, "stale", "")
			s := stopping(t, "redfish", "drain", "barred", "reopened")
			under := r.Later(t, "GET", sys)
			nodetest.Within(t, s.At["redfish"])
			restored := restoreLater(r.n, on)
			nodetest.Within(t, s.At["drain"])
			next := r.readLater(t, sys)
			nodetest.Within(t, s.At["barred"])
			s.Let["barred"]()
			s.Let["drain"]()
			s.Let["redfish"]()
			nodetest.Within(t, s.At["reopened"])
			if got := nodetest.Within(t, next); !strings.HasPrefix(got, "On/") {
				t.Errorf("the request let in as the door opened read %q, want the restored On", got)
			}
			s.LetAll()
			nodetest.Within(t, under)
			if got := nodetest.Within(t, restored); got != 204 {
				t.Errorf("the restore = %d, want 204", got)
			}
		})
	t.Run("readers across restores never see the machine of one snapshot with the controllers of another", func(t *testing.T) {
		r, sys, on, off := twoStates(t)
		stop := make(chan struct{})
		var wg sync.WaitGroup
		mixed := make(chan string, 4)
		for range 4 {
			wg.Go(func() {
				for {
					select {
					case <-stop:
						return
					default:
					}
					var got string
					select {
					case got = <-r.readLater(t, sys):
					case <-time.After(failsafe):
						got = "no answer within the failsafe"
					}
					if got != "On/a" && got != "Off/b" {
						select {
						case mixed <- got:
						default:
						}
						return
					}
				}
			})
		}
		for i := range 40 {
			adminWant(t, r.n, 204, "POST", "/admin/v1/restore", []string{on, off}[i%2])
		}
		close(stop)
		nodetest.Joined(t, &wg)
		close(mixed)
		for got := range mixed {
			t.Errorf("a read across the restores saw %q, want On/a or Off/b", got)
		}
	})
}
