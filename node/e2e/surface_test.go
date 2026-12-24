// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/roost/wire"
	"github.com/sineferro/tyto/node"
	"github.com/sineferro/tyto/node/nodetest"
)

const lifeOf = "  surface-life: {redfish: {restart: 45s}}\n"

// surfaceState is the state of the BMC's Redfish surface, as status lists it.
func surfaceState(t *testing.T, n *node.Node) string {
	t.Helper()
	var doc struct {
		Surfaces []struct{ State string }
	}
	code, b := adminGet(t, n, "/admin/v1/status", adminSecret)
	if err := json.Unmarshal(b, &doc); code != 200 || err != nil || len(doc.Surfaces) != 1 {
		t.Fatalf("status = %d %q (%v), want one surface", code, b, err)
	}
	return doc.Surfaces[0].State
}

func setSurface(t *testing.T, r *replay, state, end string) {
	t.Helper()
	body := `{"controller":"bmc","surface":"redfish","state":"` + state + `"`
	if end != "" {
		body += `,"for":"` + end + `"`
	}
	adminWant(t, r.n, 204, "POST", "/admin/v1/surface/set", body+"}")
}

func TestSurfaceResetRelayed(t *testing.T) {
	t.Parallel()
	t.Run("a reset of a relayed controller does not end the BMC's surface, and the BMC's own reset does", func(t *testing.T) {
		machines.Each(t, []string{machines.Platform, "relay"}, func(t *testing.T, m *machines.M) {
			r := modelServed(t, desyncEdited(t, m, "bmc", "capabilities:\n", "capabilities:\n"+lifeOf))
			setSurface(t, r, "stuck", "")
			adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"`+string(m.RelayAnswerer(t))+`"}`)
			if got := surfaceState(t, r.n); got != "stuck" {
				t.Errorf("the surface is %s after the reset of a relayed controller, want stuck", got)
			}
			adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`)
			if got := surfaceState(t, r.n); got != "up" {
				t.Errorf("the surface is %s after the BMC's reset, want up", got)
			}
		})
	})
}

// surfaced is m's first bundle with the BMC's Redfish surface given a life.
func surfaced(t *testing.T, m *machines.M) *replay {
	t.Helper()
	return modelServed(t, desyncEdited(t, m, "bmc", "capabilities:\n", "capabilities:\n"+lifeOf))
}

// pressed presses the host's power button, and lets the node clock run on until it has taken effect.
func pressed(t *testing.T, r *replay) {
	t.Helper()
	adminWant(t, r.n, 204, "POST", "/admin/v1/machine/button", `{"computer":"host"}`)
	r.clk.Advance(time.Minute)
}

func TestSurfaceStale(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-423", func(t *testing.T) {
		machines.Each(t, []string{machines.Platform, "relay"}, func(t *testing.T, m *machines.M) {
			t.Run("a stale surface shows the power it went stale at, until it has caught up", func(t *testing.T) {
				r := surfaced(t, m)
				if got := servedLiteral(t, r, m.System(), "/PowerState"); got != `"On"` {
					t.Fatalf("the host reads %s before any change, want On", got)
				}
				setSurface(t, r, "stale", "10m")
				pressed(t, r)
				if got := servedLiteral(t, r, m.System(), "/PowerState"); got != `"On"` {
					t.Errorf("a stale surface reads %s after the host went off, want the On it went stale at", got)
				}
				r.clk.Advance(10 * time.Minute)
				if got := servedLiteral(t, r, m.System(), "/PowerState"); got != `"Off"` {
					t.Errorf("a surface caught up reads %s, want the Off the machine holds", got)
				}
			})
			t.Run("an up surface shows the change at once, and a stale one ended by an act shows it too", func(t *testing.T) {
				r := surfaced(t, m)
				pressed(t, r)
				if got := servedLiteral(t, r, m.System(), "/PowerState"); got != `"Off"` {
					t.Errorf("an up surface reads %s after the host went off, want Off", got)
				}
				setSurface(t, r, "stale", "")
				pressed(t, r)
				if got := servedLiteral(t, r, m.System(), "/PowerState"); got != `"Off"` {
					t.Errorf("a stale surface reads %s after the host went on, want the Off it went stale at", got)
				}
				setSurface(t, r, "up", "")
				if got := servedLiteral(t, r, m.System(), "/PowerState"); got != `"On"` {
					t.Errorf("a surface set up reads %s, want the On the machine holds", got)
				}
			})
		})
	})
	t.Run("T-MODEL-425", func(t *testing.T) {
		machines.Each(t, []string{machines.Platform, "relay"}, func(t *testing.T, m *machines.M) {
			r := surfaced(t, m)
			held, other := swapped(t, r, m)
			tagOf := func() string {
				tag, n := value(r.Fetch(t, "GET", m.System()).Headers, "ETag")
				if n != 1 {
					t.Fatalf("the system carries %d ETags, want one", n)
				}
				return tag
			}
			patch := func(order, tag string) *wire.Response {
				return r.Send(t, r.Request("PATCH", m.System(), slices.Concat(r.Extra,
					[]wire.Header{{Name: "If-Match", Value: tag}}),
					`{"Boot":{"BootOrder":`+order+`}}`))
			}
			setSurface(t, r, "stale", "10m")
			seen := tagOf()
			reordered(t, r, m, other)
			if got := orderOf(t, r, m); got != held {
				t.Errorf("a stale surface reads the order %s after a write through it, want the %s it went stale at", got, held)
			}
			if got := tagOf(); got != seen {
				t.Errorf("a stale surface serves the tag %s after a write, want the %s it served", got, seen)
			}
			if got := patch(held, seen); got.Status != 412 || !bytes.Contains(got.Body, []byte("PreconditionFailed")) {
				t.Errorf("a write under the tag a stale surface served = %d %s, want the precondition refusal",
					got.Status, got.Body)
			}
			r.clk.Advance(10 * time.Minute)
			if got := orderOf(t, r, m); got != other {
				t.Errorf("the surface caught up reads %s, want the %s the machine took, the refused write changing nothing",
					got, other)
			}
			if got := patch(held, tagOf()); got.Status/100 != 2 {
				t.Errorf("a write under the tag of a surface caught up = %d %s, want it taken", got.Status, got.Body)
			}
		})
	})
}

func TestSurfaceStuckEnds(t *testing.T) {
	t.Parallel()
	rigs := surfaceRigs(t)
	t.Run("T-MODEL-418", func(t *testing.T) {
		t.Run("a stuck surface with an end restarts, refusing connections, and is up after the restart", func(t *testing.T) {
			r := modelServed(t, rigs(plainLife))
			wantSet(t, r.n, "stuck", "2m")
			row := wantState(t, r.n, "stuck")
			if row.Since != epoch || row.Until == nil || !row.Until.Equal(epoch.Add(2*time.Minute)) || row.By != "act" {
				t.Errorf("status lists %+v, want stuck from the epoch to two minutes on, by act", row)
			}
			advancedBy(t, r.n, "2m")
			row = wantState(t, r.n, "restarting")
			since, until := epoch.Add(2*time.Minute), epoch.Add(2*time.Minute+45*time.Second)
			if !row.Since.Equal(since) || row.Until == nil || !row.Until.Equal(until) {
				t.Errorf("status lists %+v, want restarting from 2m to 2m45s", row)
			}
			wantRefused(t, r.n.RedfishAddr().String(), "restarting")
			advancedBy(t, r.n, "45s")
			if row := wantState(t, r.n, "up"); !row.Since.Equal(epoch.Add(2*time.Minute + 45*time.Second)) {
				t.Errorf("status lists %+v, want up from 2m45s", row)
			}
			if got := r.Fetch(t, "GET", "/redfish/v1"); got.Status != 200 {
				t.Errorf("GET /redfish/v1 after the restart = %d, want 200", got.Status)
			}
		})
		t.Run("one advance across the end and the restart lands up", func(t *testing.T) {
			r := modelServed(t, rigs(plainLife))
			wantSet(t, r.n, "stuck", "2m")
			advancedBy(t, r.n, "2m45s")
			wantState(t, r.n, "up")
			if got := r.Fetch(t, "GET", "/redfish/v1"); got.Status != 200 {
				t.Errorf("GET /redfish/v1 = %d, want 200", got.Status)
			}
		})
		t.Run("a connection held through the end is reset by the restart", func(t *testing.T) {
			r := modelServed(t, rigs(plainLife))
			wantSet(t, r.n, "stuck", "2m")
			hs := startedTLS(t, r.n) // its connect has returned: the kernel holds it for the listener
			advancedBy(t, r.n, "2m45s")
			wantReset(t, <-hs, "the handshake of a connection made while stuck")
		})
		t.Run("an idle connection is reset by a restart that one advance crosses", func(t *testing.T) {
			r := modelServed(t, rigs(plainLife))
			c, br := answered(t, r.n)
			wantSet(t, r.n, "stuck", "2m")
			advancedBy(t, r.n, "2m45s")
			wantState(t, r.n, "up")
			if _, err := io.WriteString(c, "GET /redfish/v1 HTTP/1.1\r\nHost: bmc\r\n\r\n"); err != nil {
				wantReset(t, err, "a request on an idle connection of a surface that restarted")
				return
			}
			_, err := br.ReadString('\n')
			wantReset(t, err, "a request on an idle connection of a surface that restarted")
		})
	})
}

func TestSurfaceCrashedKeeps(t *testing.T) {
	t.Parallel()
	rigs := surfaceRigs(t)
	t.Run("a crash at the node", func(t *testing.T) {
		t.Run("a crash ends the sessions, changes neither the machine nor the controller, lists no failure", func(t *testing.T) {
			r := modelServed(t, rigs(plainLife))
			token := tokenOf(t, r)
			before := snapshotOf(t, r.n)
			wantSet(t, r.n, "crashed", "")
			wantSet(t, r.n, "up", "")
			if got := readWith(t, r, levelsHost, token); got != 401 {
				t.Errorf("the session made before the crash reads %d after it, want 401", got)
			}
			if after := snapshotOf(t, r.n); after != before {
				t.Error("the snapshot changed across a crash that took no time")
			}
			if f := r.n.Validity().Failures; len(f) != 0 {
				t.Errorf("a modelled crash listed the failures %+v", f)
			}
		})
	})
	t.Run("one advance crosses what the schedule begins", func(t *testing.T) {
		for state, want := range map[string]int{`"crashed","for":"1m"`: 401, `"stuck","for":"1m"`: 401, `"restarting"`: 200} {
			r := modelServed(t, rigs(plainLife))
			token := tokenOf(t, r)
			scheduled(t, r.n, "1m", "surface-set", `{"controller":"bmc","surface":"redfish","state":`+state+`}`)
			advancedBy(t, r.n, "5m")
			wantState(t, r.n, "up")
			if got := readWith(t, r, levelsHost, token); got != want {
				t.Errorf("after %s and its restart the session made before reads %d, want %d", state, got, want)
			}
		}
	})
}

func TestSurfaceRestored(t *testing.T) {
	t.Parallel()
	rigs := surfaceRigs(t)
	t.Run("T-MODEL-430", func(t *testing.T) {
		t.Run("a restore ends the state of the surface, and counts the load afresh", func(t *testing.T) {
			r := modelServed(t, rigs("{restart: 45s, triggers: [{when: {requests: 3, within: 1h}, state: stuck}]}"))
			snap := snapshotOf(t, r.n)
			for range 3 {
				r.Fetch(t, "GET", "/redfish/v1")
			}
			wantSet(t, r.n, "crashed", "")
			adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snap)
			wantState(t, r.n, "up")
			for range 3 {
				if got := r.Fetch(t, "GET", "/redfish/v1"); got.Status != 200 {
					t.Fatalf("GET after the restore = %d, want 200", got.Status)
				}
			}
			wantState(t, r.n, "up")
		})
		t.Run("a node whose surface has a life of its own saves the snapshot of one without", func(t *testing.T) {
			with, without := modelServed(t, rigs(plainLife)), modelServed(t, levelsRig(t))
			wantSet(t, with.n, "stuck", "10m")
			if a, b := snapshotOf(t, with.n), snapshotOf(t, without.n); a != b {
				t.Errorf("the snapshot of a node with a stuck surface differs from that of one with none:\n%.300s\n%.300s", a, b)
			}
		})
	})
}

func TestSurfaceStatus(t *testing.T) {
	t.Parallel()
	rigs := surfaceRigs(t)
	t.Run("T-MODEL-434", func(t *testing.T) {
		t.Run("status lists no surfaces of a node whose set states none, nor of a replay", func(t *testing.T) {
			for name, r := range map[string]*replay{"a modelled node": modelServed(t, levelsRig(t)),
				"a replay": replaying(t, sessionStore(t, sessionCapture(300)), withRules(t, nil))} {
				if got := adminWant(t, r.n, 200, "GET", "/admin/v1/status", ""); strings.Contains(got, "surfaces") {
					t.Errorf("status of %s names surfaces: %.300s", name, got)
				}
			}
		})
		t.Run("status lists an up surface, and its state once set", func(t *testing.T) {
			r := modelServed(t, rigs(plainLife))
			if row := wantState(t, r.n, "up"); !row.Since.Equal(epoch) || row.Until != nil || row.By != "" || row.Trigger != nil {
				t.Errorf("status lists %+v for a surface up since the start, want no end or cause", row)
			}
			wantSet(t, r.n, "stale", "1h")
			row := wantState(t, r.n, "stale")
			if row.By != "act" || row.Until == nil || !row.Until.Equal(epoch.Add(time.Hour)) {
				t.Errorf("status lists %+v, want stale by act for an hour", row)
			}
			wantSet(t, r.n, "up", "")
			if row := wantState(t, r.n, "up"); row.By != "" || row.Trigger != nil || row.Until != nil {
				t.Errorf("status lists %+v for a surface set up, want no end or cause", row)
			}
		})
	})
}

func TestSurfaceAct(t *testing.T) {
	t.Parallel()
	rigs := surfaceRigs(t)
	t.Run("T-MODEL-433", func(t *testing.T) {
		const head = `{"controller":"bmc","surface":"redfish","state":`
		r := modelServed(t, rigs(plainLife))
		for name, c := range map[string]struct {
			body    string
			want    int
			because string
		}{
			"a state that is none":         {head + `"asleep"}`, 400, "bad-body"},
			"a surface that is none":       {`{"controller":"bmc","surface":"ipmi","state":"stuck"}`, 400, "no-surface"},
			"a controller that is none":    {`{"controller":"none","surface":"redfish","state":"stuck"}`, 400, "no-controller"},
			"an end of an up surface":      {head + `"up","for":"1m"}`, 400, "bad-body"},
			"an end of a restarting one":   {head + `"restarting","for":"1m"}`, 400, "bad-body"},
			"an end of none":               {head + `"stuck","for":"0s"}`, 400, "bad-body"},
			"a negative end":               {head + `"stuck","for":"-1s"}`, 400, "bad-body"},
			"an end past the longest":      {head + `"stuck","for":"25h"}`, 400, "bad-body"},
			"an end that is no duration":   {head + `"stuck","for":"soon"}`, 400, "bad-body"},
			"a null end":                   {head + `"stuck","for":null}`, 400, "bad-body"},
			"no state":                     {`{"controller":"bmc","surface":"redfish"}`, 400, "bad-body"},
			"a member it does not take":    {head + `"stuck","count":1}`, 400, "bad-body"},
			"the longest end":              {head + `"stuck","for":"24h"}`, 204, ""},
			"a restart, which ends itself": {head + `"restarting"}`, 204, ""},
			"up":                           {head + `"up"}`, 204, ""},
		} {
			t.Run(name, func(t *testing.T) {
				adminWant(t, r.n, c.want, "POST", "/admin/v1/surface/set", c.body, c.because)
			})
		}
		t.Run("a node whose set states no surface life is in conflict, and a replay has no such act", func(t *testing.T) {
			plain := modelServed(t, levelsRig(t))
			adminWant(t, plain.n, 409, "POST", "/admin/v1/surface/set", head+`"stuck"}`, "surface-absent")
			rep := replaying(t, sessionStore(t, sessionCapture(300)), withRules(t, nil))
			adminWant(t, rep.n, 404, "POST", "/admin/v1/surface/set", head+`"stuck"}`)
		})
		t.Run("a surface of the controller held aside at the level is in conflict", func(t *testing.T) {
			r := modelServed(t, levelRig(t, "levels", surfacing(levelsL1, plainLife)))
			wantSet(t, r.n, "stuck", "")
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
			adminWant(t, r.n, 409, "POST", "/admin/v1/surface/set", head+`"stuck"}`, "surface-absent")
			if got := adminWant(t, r.n, 200, "GET", "/admin/v1/status", ""); strings.Contains(got, "surfaces") {
				t.Errorf("status names surfaces at a level whose set states none: %.300s", got)
			}
		})
		t.Run("a controller dark at the node's level is in conflict", func(t *testing.T) {
			r := modelServed(t, levelRig(t, "pair"))
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
			if got := darkOf(t, r.n); !slices.Equal(got, []string{"far"}) {
				t.Fatalf("the dark controllers are %v, want far", got)
			}
			adminWant(t, r.n, 409, "POST", "/admin/v1/surface/set", `{"controller":"far","surface":"redfish","state":"stuck"}`,
				"surface-absent")
		})
		t.Run("the act may be scheduled", func(t *testing.T) {
			r := modelServed(t, rigs(plainLife))
			id := scheduled(t, r.n, "1m", "surface-set", head+`"crashed"}`)
			advancedBy(t, r.n, "1m")
			if e := slotOf(t, r.n, id); e.State != "fired" {
				t.Fatalf("the entry is %+v, want fired", e)
			}
			wantState(t, r.n, "crashed")
		})
	})
}

// It binds a port another node let go, which a case running beside it could take: it runs alone.
func TestSurfacePort(t *testing.T) {
	rigs := surfaceRigs(t)
	t.Run("a crashed surface keeps its port, whatever the address the node is bound to", func(t *testing.T) {
		own := testkit.Loopback()
		host, _, _ := net.SplitHostPort(own)
		for _, c := range []struct {
			name, addr string
			hosts      []string
		}{
			{"a loopback address of its own", own, []string{host}}, {"[::1]:0", "[::1]:0", []string{"::1"}},
			{"[::]:0", "[::]:0", []string{"127.0.0.1", "::1"}}, {":0", ":0", []string{"127.0.0.1", "::1"}},
		} {
			addr, hosts := c.addr, c.hosts
			t.Run(c.name, func(t *testing.T) {
				cfg := rigs(plainLife)
				cfg.RedfishAddr = addr
				r := modelServed(t, cfg)
				port := strconv.Itoa(r.n.RedfishAddr().(*net.TCPAddr).Port)
				// A connection that the listener took holds the port beside it, and is no reason to let go of it.
				for _, h := range hosts {
					c, err := net.Dial("tcp", net.JoinHostPort(h, port))
					testkit.Must(t, err)
					defer c.Close()
				}
				if got := r.Fetch(t, "GET", "/redfish/v1"); got.Status != 200 { // on a later connection, so those are taken
					t.Fatalf("GET /redfish/v1 = %d, want 200", got.Status)
				}
				wantSet(t, r.n, "crashed", "")
				for _, h := range hosts {
					wantRefused(t, net.JoinHostPort(h, port), "crashed")
				}
				wantHeld(t, r.n.RedfishAddr().String())
				wantSet(t, r.n, "up", "")
				for _, h := range hosts {
					c, err := net.Dial("tcp", net.JoinHostPort(h, port))
					testkit.Must(t, err)
					c.Close()
				}
			})
		}
	})
	t.Run("a second node on the port of one serving is refused, the port listened on or kept", func(t *testing.T) {
		r := modelServed(t, rigs(plainLife))
		cfg := rigs(plainLife)
		cfg.RedfishAddr = r.n.RedfishAddr().String()
		for _, state := range []string{"up", "stuck", "crashed"} {
			wantSet(t, r.n, state, "")
			if n, err := cfg.New(t, clock.NewDriven(epoch)); !errors.Is(err, node.ErrListen) {
				if n != nil {
					n.Close()
				}
				t.Errorf("a second node on the port of one %s = %v, want ErrListen", state, err)
			}
		}
	})
	t.Run("of nodes started at once on one port, one has it, and it alone can keep it", func(t *testing.T) {
		cfg := rigs(plainLife)
		for range 50 {
			ln, err := net.Listen("tcp", testkit.Loopback())
			testkit.Must(t, err)
			cfg.RedfishAddr = ln.Addr().String()
			testkit.Must(t, ln.Close())
			nodes, errs := make([]*node.Node, 2), make([]error, 2)
			start := make(chan struct{})
			var wg sync.WaitGroup
			for i := range nodes {
				wg.Go(func() {
					<-start
					nodes[i], errs[i] = cfg.New(t, clock.NewDriven(epoch))
				})
			}
			close(start)
			nodetest.Joined(t, &wg)
			bound := 0
			for i, n := range nodes {
				if n != nil {
					bound++
					n.Close()
				} else if e, ok := errors.AsType[*node.ListenError](errs[i]); !ok || e.Listener != node.RedfishListener {
					t.Fatalf("the node refused = %v, want its Redfish listener's refusal", errs[i])
				}
			}
			if bound != 1 {
				t.Fatalf("%d nodes have the port, want 1", bound)
			}
		}
	})
	t.Run("the port is free once the node has ended, whatever its surface", func(t *testing.T) {
		for _, states := range [][]string{{"up"}, {"stuck"}, {"crashed"}, {"crashed", "up", "crashed", "up"}} {
			state := strings.Join(states, " then ")
			n, err := rigs(plainLife).New(t, clock.NewDriven(epoch))
			testkit.Must(t, err)
			ctx, cancel := context.WithCancel(context.Background())
			served := make(chan error, 1)
			go func() { served <- n.Serve(ctx) }()
			for _, st := range states {
				wantSet(t, n, st, "")
			}
			addr := n.RedfishAddr().String()
			cancel()
			testkit.Must(t, nodetest.Within(t, served))
			n.Close()
			cfg := rigs(plainLife)
			cfg.RedfishAddr = addr
			next, err := cfg.New(t, clock.NewDriven(epoch))
			if err != nil {
				t.Errorf("a node on the port of one that ended %s = %v, want it served", state, err)
				continue
			}
			ctx2, cancel2 := context.WithCancel(context.Background())
			again := make(chan error, 1)
			go func() { again <- next.Serve(ctx2) }()
			if c, err := net.Dial("tcp", addr); err != nil {
				t.Errorf("the second node on the port of one that ended %s took no connection: %v", state, err)
			} else {
				c.Close()
			}
			cancel2()
			testkit.Must(t, nodetest.Within(t, again))
			next.Close()
		}
	})
	t.Run("a crashed surface refuses at a level the node moved to", func(t *testing.T) {
		r := modelServed(t, levelRig(t, "levels", surfacing(levelsL2, plainLife)))
		adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
		wantSet(t, r.n, "crashed", "")
		wantRefused(t, r.n.RedfishAddr().String(), "crashed")
	})
	t.Run("a move from a crashed surface is answered with the port listened on", func(t *testing.T) {
		r := modelServed(t, rigs(plainLife))
		wantSet(t, r.n, "crashed", "")
		adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
		c, err := net.Dial("tcp", r.n.RedfishAddr().String())
		testkit.Must(t, err)
		c.Close()
	})
	t.Run("a move of a node without AC, its clock moved on, is answered", func(t *testing.T) {
		r := modelServed(t, rigs(plainLife))
		operated(t, r.n, "ac-loss", feedBody(t, machines.Named(t, "levels")))
		advancedBy(t, r.n, "1m")
		adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
		wantState(t, r.n, "up")
	})
}
