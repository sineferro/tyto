// SPDX-License-Identifier: BSD-3-Clause

package roostrun

import (
	"context"
	"errors"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/testing/await"
	"github.com/sineferro/roost/start/admission"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/emulated/emutest"
	"github.com/sineferro/tyto/node"
	"github.com/sineferro/tyto/scenario"
)

const emulationFile = "platforms/levels/emulation/bmc.yaml"

// scenarioFile writes a scenario of the levels machine into the roost at dir.
func scenarioFile(t *testing.T, dir, name, body string) {
	t.Helper()
	head := "apiVersion: roost/v1\nkind: Scenario\nroles: [system]\nmachines:\n  levels: {start: {bundle: b1}}\n"
	testkit.Must(t, machines.Write("scenarios/"+name+".yaml", head+body)(dir))
}

const reads = "steps:\n  - session:\n      login: admin\n      requests:\n" +
	"        - {method: GET, path: \"{system}\", expect: {status: 200}}\n"

// emulatedRoost is the copied roost whose levels platform has an emulation file.
func emulatedRoost(t *testing.T) string {
	t.Helper()
	dir := copied(t)
	testkit.Must(t, machines.Write(emulationFile, emutest.Recipe(strings.Repeat("0", 64)))(dir))
	return dir
}

// dressed is servedOn for an engine set as on an emulated node, whose firmware has the run's own account.
func dressed(t *testing.T, w *world, name, bundle string) (*Emulated, *engine) {
	t.Helper()
	x, e := emulation(), servedOn(t, w, name, bundle)
	x.User, x.Password = adminUser, adminPass
	x.dress(e)
	return x, e
}

// booted notes each node an emulated run made, and stands a simulated one in for it, with the firmware's account.
type booted struct {
	made  []node.Config
	nodes []*node.Node
	on    func(*node.Node) // what is done to each node as it is made
}

func standIn(t *testing.T, password string) *booted {
	t.Helper()
	was := newNode
	t.Cleanup(func() { newNode = was })
	b := &booted{}
	newNode = func(rs *admission.Resolved, cfg node.Config, clk clock.Clock) (*node.Node, error) {
		b.made = append(b.made, cfg)
		if _, driven := clk.(*clock.Driven); driven {
			t.Error("an emulated node runs on a driven clock")
		}
		// The machine takes seconds to power a computer: they pass faster than the run's own waits.
		fast := clock.NewScaled(clk)
		testkit.Must(t, fast.SetScale(100))
		cfg.Emulate = nil
		cfg.Accounts = []controller.Account{{UserName: "root", Password: password, RoleID: "Administrator"}}
		n, err := was(rs, cfg, fast)
		if err == nil {
			b.nodes = append(b.nodes, n)
			if b.on != nil {
				b.on(n)
			}
		}
		return n, err
	}
	return b
}

// emulation is the run's settings: the firmware's account, and the system at the path the simulated machine has it.
func emulation() *Emulated {
	return &Emulated{QEMU: "emulator", Image: "image", User: "root", Password: "firmware-password",
		Roles: map[string]string{"system": "/redfish/v1/Systems/Self"}}
}

// acting is a client that does what it is given, as a step of the scenario runs it.
type acting func()

func (a acting) Run(context.Context, scenario.Call, ...string) (scenario.Ran, error) {
	a()
	return scenario.Ran{}, nil
}

// quickAgree shortens the wait for the firmware to show the machine's power, for a case where it never does.
func quickAgree(t *testing.T) {
	was := agreeWithin
	t.Cleanup(func() { agreeWithin = was })
	agreeWithin = 100 * time.Millisecond
}

// stops turns the computer off through the firmware's service, and runs finds it on.
const (
	stops = "steps:\n  - session: {login: admin, requests: [{method: POST, " +
		"path: \"{system}/Actions/ComputerSystem.Reset\", body: {ResetType: ForceOff}, expect: {outcome: ok}}]}\n" +
		"  - wait: {request: {method: GET, path: \"{system}\"}, expect: {at: {/PowerState: \"Off\"}}, " +
		"polls: 300, every: 100ms}\n"
	runs = "steps:\n  - wait: {request: {method: GET, path: \"{system}\"}, expect: {at: {/PowerState: \"On\"}}, polls: 1}\n"
)

// holding stands holds in for the reading of an emulated node's power line, which a stand-in node has none of.
func holding(t *testing.T, holds func(*node.Node) bool) {
	was := holdsPower
	t.Cleanup(func() { holdsPower = was })
	holdsPower = holds
}

func closed(n *node.Node) bool {
	c, err := net.DialTimeout("tcp", n.RedfishAddr().String(), time.Second)
	if err == nil {
		c.Close()
	}
	return err != nil
}

func TestEmulated(t *testing.T) {
	t.Run("the node runs the BMC from the image, in a directory that is gone after, and one boot serves a bundle's scenarios",
		func(t *testing.T) {
			dir, b := emulatedRoost(t), standIn(t, "firmware-password")
			scenarioFile(t, dir, "a-reads", reads)
			scenarioFile(t, dir, "b-reads", reads)
			e := emulation()
			e.NoSandbox, e.Log = true, &strings.Builder{}
			var out []Result
			var stillUp []bool
			err := Run(t.Context(), Options{Roost: dir, Scenarios: []string{"a-reads", "b-reads", "holds"}, Jobs: 8, Emulated: e},
				func(r Result) {
					out = append(out, r)
					if r.Scenario == "holds" && r.Machine == "replay" {
						stillUp = append(stillUp, !closed(b.nodes[0]))
					}
				})
			if err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"a-reads", "b-reads", "holds"} {
				want(t, one(t, out, name, "levels"), Pass, "")
			}
			if len(b.made) != 1 {
				t.Fatalf("%d nodes were made, want one for the three scenarios", len(b.made))
			}
			got := b.made[0].Emulate
			if got == nil || got.QEMU != "emulator" || got.Image != "image" || got.Directory == "" || !got.NoSandbox {
				t.Fatalf("the node emulates %+v", got)
			}
			if b.made[0].Log != e.Log {
				t.Error("the node does not log where the run says")
			}
			if _, err := os.Stat(got.Directory); !os.IsNotExist(err) {
				t.Errorf("the controller's directory is still there: %v", err)
			}
			if !slices.Equal(stillUp, []bool{false}) {
				t.Errorf("the node was up %v once its machine's scenarios had ended, want closed", stillUp)
			}
		})
	t.Run("another bundle is another boot", func(t *testing.T) {
		b := standIn(t, "firmware-password")
		rs, err := ran(t, Options{Roost: emulatedRoost(t), Scenarios: []string{"holds", "start-b2"}, Emulated: emulation()})
		if err != nil {
			t.Fatal(err)
		}
		want(t, one(t, rs, "holds", "levels"), Pass, "")
		if len(b.made) != 2 {
			t.Errorf("%d nodes were made, want one for each bundle: %v", len(b.made), rs)
		}
	})
	t.Run("the start reads the firmware's system and the require the capture's, and a power not shown fails the start",
		func(t *testing.T) {
			standIn(t, "firmware-password")
			quickAgree(t)
			e := emulation()
			e.Roles = map[string]string{"system": "/redfish/v1/UpdateService/FirmwareInventory/Active"}
			rs, err := ran(t, Options{Roost: emulatedRoost(t), Scenarios: []string{"holds", "require-met"}, Emulated: e})
			if err != nil {
				t.Fatal(err)
			}
			want(t, one(t, rs, "holds", "levels"), Fail, whyDisagrees)
			if r := one(t, rs, "require-met", "levels"); r.Status == NotApplicable {
				t.Errorf("a require was judged on the firmware's paths: %+v", r)
			}
		})
	t.Run("a scenario starts with no fault and no scheduled act that an earlier one left", func(t *testing.T) {
		dir := emulatedRoost(t)
		standIn(t, "firmware-password")
		scenarioFile(t, dir, "a-leaves", "steps:\n"+
			"  - operator: {act: protocol-faults-add, body: {kind: status, method: GET, path: \"{system}\", status: 503}}\n"+
			"  - operator: {act: schedule-add, body: {after: 1h, act: machine-button, body: {computer: host}}}\n")
		scenarioFile(t, dir, "b-finds", reads+"  - operator: {act: schedule-clear, body: {id: 1}, expect: {status: 409}}\n")
		rs, err := ran(t, Options{Roost: dir, Scenarios: []string{"a-leaves", "b-finds"}, Emulated: emulation()})
		if err != nil {
			t.Fatal(err)
		}
		want(t, one(t, rs, "a-leaves", "levels"), Pass, "")
		want(t, one(t, rs, "b-finds", "levels"), Pass, "")
	})
	t.Run("a scenario starts with the computer as the node was made, brought there through the machine", func(t *testing.T) {
		dir, b := emulatedRoost(t), standIn(t, "firmware-password")
		scenarioFile(t, dir, "a-stops", stops)
		scenarioFile(t, dir, "b-runs", runs)
		rs, err := ran(t, Options{Roost: dir, Scenarios: []string{"a-stops", "b-runs"}, Emulated: emulation()})
		if err != nil {
			t.Fatal(err)
		}
		want(t, one(t, rs, "a-stops", "levels"), Pass, "")
		want(t, one(t, rs, "b-runs", "levels"), Pass, "")
		if len(b.made) != 1 {
			t.Errorf("%d nodes were made, want one for both", len(b.made))
		}
	})
	t.Run("a computer that was off as the node was made is off at each start", func(t *testing.T) {
		dir, b := emulatedRoost(t), standIn(t, "firmware-password")
		b.on = func(n *node.Node) {
			testkit.Must(t, n.Power(false))
			testkit.Must(t, settle(t.Context(), clock.Real(), n, func() bool { return false }))
		}
		scenarioFile(t, dir, "a-finds", "steps:\n  - wait: {request: {method: GET, path: \"{system}\"}, "+
			"expect: {at: {/PowerState: \"Off\"}}, polls: 1}\n")
		rs, err := ran(t, Options{Roost: dir, Scenarios: []string{"a-finds"}, Emulated: emulation()})
		if err != nil {
			t.Fatal(err)
		}
		want(t, one(t, rs, "a-finds", "levels"), Pass, "")
	})
	t.Run("a start waits for the firmware to let its power line go before it powers the computer", func(t *testing.T) {
		dir := emulatedRoost(t)
		standIn(t, "firmware-password")
		held := 3
		holding(t, func(n *node.Node) bool {
			if n.Powered() || held == 0 {
				return false
			}
			held--
			return true
		})
		scenarioFile(t, dir, "a-stops", stops)
		scenarioFile(t, dir, "b-runs", runs)
		rs, err := ran(t, Options{Roost: dir, Scenarios: []string{"a-stops", "b-runs"}, Emulated: emulation()})
		if err != nil {
			t.Fatal(err)
		}
		want(t, one(t, rs, "b-runs", "levels"), Pass, "")
		if held != 0 {
			t.Errorf("the computer was powered with the line still to be read as held %d more times", held)
		}
	})
	t.Run("a power line that is never let go fails the start, with no power act", func(t *testing.T) {
		quickAgree(t)
		w := worldAt(t, emulatedRoost(t))
		x, e := dressed(t, w, "levels", "b1")
		holding(t, func(*node.Node) bool { return true })
		on := e.cur.n.Powered()
		if why := x.start(t.Context(), e, &boot{s: e.cur, on: !on}); why != whyHeld {
			t.Errorf("the start = %q, want %q", why, whyHeld)
		}
		if e.cur.n.Powered() != on {
			t.Error("the computer was powered while the firmware held its line")
		}
	})
	t.Run("the wait for rest wakes at the machine's change, with no time passed", func(t *testing.T) {
		clk, node := clock.NewDriven(time.Unix(1000, 0)), newRestless(false)
		done := make(chan error, 1)
		go func() { done <- settle(t.Context(), clk, node, func() bool { return false }) }()
		testkit.Must(t, clk.BlockUntil(1, 5*time.Second))
		stillWaiting(t, done, "with the machine unsettled")
		node.set(true)
		returned(t, done, "once the machine settled")
	})
	t.Run("a held line of a machine at rest is read again after the poll, and not before", func(t *testing.T) {
		clk, node := clock.NewDriven(time.Unix(1000, 0)), newRestless(true)
		var held atomic.Bool
		held.Store(true)
		done := make(chan error, 1)
		go func() { done <- settle(t.Context(), clk, node, held.Load) }()
		testkit.Must(t, clk.BlockUntil(2, 5*time.Second)) // the bound's timer and the poll's
		held.Store(false)
		stillWaiting(t, done, "with no time passed since the line was let go")
		clk.Advance(linePoll)
		returned(t, done, "at the poll after the line was let go")
	})
	t.Run("the wait for rest ends at its bound, and not before", func(t *testing.T) {
		clk := clock.NewDriven(time.Unix(1000, 0))
		done := make(chan error, 1)
		go func() { done <- settle(t.Context(), clk, newRestless(false), func() bool { return false }) }()
		testkit.Must(t, clk.BlockUntil(1, 5*time.Second))
		clk.Advance(agreeWithin - 1)
		stillWaiting(t, done, "just before the bound")
		clk.Advance(1)
		if err := await.Within(t, done, "the end of the wait"); !errors.Is(err, errNotReady) {
			t.Errorf("the wait ended with %v, want %v", err, errNotReady)
		}
	})
	t.Run("a start on a machine that does not come to rest fails", func(t *testing.T) {
		quickAgree(t)
		w := worldAt(t, emulatedRoost(t))
		x, e := dressed(t, w, "levels", "b1")
		// The node's clock is driven and stands still, so the computer stays on its way down.
		testkit.Must(t, e.cur.n.Power(false))
		if why := x.start(t.Context(), e, &boot{s: e.cur, on: true}); why != whyPowerNot {
			t.Errorf("the start = %q, want %q", why, whyPowerNot)
		}
	})
	t.Run("a start where the power act is not taken fails", func(t *testing.T) {
		w := worldAt(t, emulatedRoost(t))
		x, e := dressed(t, w, "levels", "b1")
		// The firmware answers, and the machine brought to the start is one with no computer to power.
		other := servedOn(t, w, "replay", "")
		if why := x.start(t.Context(), e, &boot{s: other.cur, on: true}); why != whyPowerNot {
			t.Errorf("the start = %q, want %q", why, whyPowerNot)
		}
	})
	t.Run("a boot with no directory for the controller fails each scenario", func(t *testing.T) {
		dir, b := emulatedRoost(t), standIn(t, "firmware-password")
		scenarioFile(t, dir, "a-reads", reads)
		t.Setenv("TMPDIR", dir+"/absent")
		rs, err := ran(t, Options{Roost: dir, Scenarios: []string{"a-reads", "holds"}, Emulated: emulation()})
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"a-reads", "holds"} {
			want(t, one(t, rs, name, "levels"), Fail, "run could not be made (node: other)")
		}
		if len(b.made) != 0 {
			t.Errorf("%d nodes were made", len(b.made))
		}
	})
	t.Run("a run cut short during a boot gives no result for it", func(t *testing.T) {
		b := standIn(t, "firmware-password")
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		b.on = func(*node.Node) { cancel() }
		var out []Result
		err := Run(ctx, Options{Roost: emulatedRoost(t), Scenarios: []string{"holds"}, Emulated: emulation()}, func(r Result) {
			if r.Machine == "levels" {
				out = append(out, r)
			}
		})
		if !errors.Is(err, context.Canceled) || len(out) != 0 {
			t.Errorf("the run ended with %v and gave %v, want the cancel alone", err, out)
		}
	})
	t.Run("the firmware's paths are over the machine's, which stay as they were", func(t *testing.T) {
		w := worldAt(t, emulatedRoost(t))
		e := servedOn(t, w, "levels", "b1")
		(&Emulated{Roles: map[string]string{"system": "/firmware"}}).dress(e)
		e.m = &machine{roles: map[string]string{"system": "/machine", "manager": "/manager"}}
		for name, got := range map[string]map[string]string{"the steps": e.target().Roles, "the start": e.roles()} {
			if !maps.Equal(got, map[string]string{"system": "/firmware", "manager": "/manager"}) {
				t.Errorf("the paths of %s are %v", name, got)
			}
		}
		if e.m.roles["system"] != "/machine" {
			t.Errorf("the machine's paths became %v", e.m.roles)
		}
		e.m = &machine{}
		if got := e.roles(); got["system"] != "/firmware" {
			t.Errorf("a machine with no paths has %v", got)
		}
	})
	t.Run("a firmware that stops answering its service root is lost: its node is closed, and the scenarios after fail",
		func(t *testing.T) {
			w := worldAt(t, emulatedRoost(t))
			x, e := dressed(t, w, "levels", "b1")
			b := &boot{s: e.cur, on: true}
			if why := x.start(t.Context(), e, b); why != "" {
				t.Fatalf("a firmware that answers did not start: %s", why)
			}
			e.cur.close()
			x.Ready = 100 * time.Millisecond
			if why := x.start(t.Context(), e, b); why != whyLost || b.why != whyLost || b.s != nil {
				t.Errorf("the start = %q, and the boot fails %q with node %v; want both %q and none", why, b.why, b.s, whyLost)
			}
		})
	t.Run("a run cut short while a boot is up ends the emulated node and leaves nothing", func(t *testing.T) {
		dir, b := emulatedRoost(t), standIn(t, "firmware-password")
		scenarioFile(t, dir, "a-cuts", "steps:\n  - {client: {name: stub, auth: basic, args: [x], expect: {exit: 0}}}\n")
		scenarioFile(t, dir, "b-reads", reads)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		reg := NewRegistry()
		reg.install["stub"] = func(context.Context) (scenario.Client, func(), error) { return acting(cancel), nil, nil }
		err := Run(ctx, Options{Roost: dir, Scenarios: []string{"a-cuts", "b-reads"}, Emulated: emulation(), Tools: reg},
			func(Result) {})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("the run ended with %v, want the cancel", err)
		}
		if len(b.nodes) != 1 || !closed(b.nodes[0]) {
			t.Fatalf("%d nodes were made, or the node was left up", len(b.nodes))
		}
		if _, err := os.Stat(b.made[0].Emulate.Directory); !os.IsNotExist(err) {
			t.Errorf("the controller's directory is still there: %v", err)
		}
	})
	t.Run("what an emulated node cannot run is n/a, and no node is made for it", func(t *testing.T) {
		dir, b := emulatedRoost(t), standIn(t, "firmware-password")
		scenarioFile(t, dir, "scales", "steps:\n  - operator: {act: clock-scale, body: {scale: 2}}\n")
		scenarioFile(t, dir, "scheduled", "schedule:\n  - {after: 1h, act: machine-button, body: {computer: host}}\n"+reads)
		rs, err := ran(t, Options{Roost: dir, Scenarios: []string{"scales", "scheduled", "holds"}, Emulated: emulation()})
		if err != nil {
			t.Fatal(err)
		}
		want(t, one(t, rs, "scales", "levels"), NotApplicable, "step 0: unoffered clock-scale")
		want(t, one(t, rs, "scheduled", "levels"), NotApplicable, whySchedules)
		want(t, one(t, rs, "holds", "replay"), NotApplicable, whyNoEmulation)
		if len(b.made) != 1 {
			t.Errorf("%d nodes were made, want the one of holds", len(b.made))
		}
	})
	t.Run("a platform with no emulation file is n/a", func(t *testing.T) {
		b := standIn(t, "firmware-password")
		rs, err := ran(t, Options{Roost: copied(t), Scenarios: []string{"holds"}, Emulated: emulation()})
		if err != nil {
			t.Fatal(err)
		}
		want(t, one(t, rs, "holds", "levels"), NotApplicable, whyNoEmulation)
		if len(b.made) != 0 {
			t.Errorf("%d nodes were made", len(b.made))
		}
	})
	t.Run("a firmware that does not answer in time fails each scenario, and is not booted again", func(t *testing.T) {
		dir, b := emulatedRoost(t), standIn(t, "another-password")
		scenarioFile(t, dir, "a-reads", reads)
		e := emulation()
		e.Ready = 10 * time.Millisecond
		rs, err := ran(t, Options{Roost: dir, Scenarios: []string{"a-reads", "holds"}, Emulated: e})
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"a-reads", "holds"} {
			want(t, one(t, rs, name, "levels"), Fail, "run could not be made (boot: not ready)")
		}
		if len(b.nodes) != 1 || !closed(b.nodes[0]) {
			t.Errorf("%d nodes were made, or the node was left up", len(b.nodes))
		}
	})
	t.Run("a node that cannot be made fails each scenario, and is not tried again", func(t *testing.T) {
		b := standIn(t, "firmware-password")
		calls := 0
		newNode = func(*admission.Resolved, node.Config, clock.Clock) (*node.Node, error) {
			calls++
			return nil, node.ErrEmulated
		}
		dir := emulatedRoost(t)
		scenarioFile(t, dir, "a-reads", reads)
		rs, err := ran(t, Options{Roost: dir, Scenarios: []string{"a-reads", "holds"}, Emulated: emulation()})
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"a-reads", "holds"} {
			want(t, one(t, rs, name, "levels"), Fail, "run could not be made (node: other)")
		}
		if calls != 1 || len(b.made) != 0 {
			t.Errorf("the node was tried %d times", calls)
		}
	})
	t.Run("a host VM and an emulated controller are not run together", func(t *testing.T) {
		_, err := ran(t, Options{Roost: emulatedRoost(t), VM: &VMHost{}, Emulated: emulation()})
		if err == nil {
			t.Error("ran")
		}
	})
}

// A booting firmware is asked again after a pause, not at once.
func TestEmulatedReadyPoll(t *testing.T) {
	w := worldAt(t, emulatedRoost(t))
	_, e := dressed(t, w, "levels", "b1")
	clk := clock.NewDriven(time.Unix(1000, 0))
	asked, done := 0, make(chan error, 1)
	go func() {
		done <- e.awaitReady(t.Context(), clk, time.Hour, "/redfish/v1", func(*http.Response) bool {
			asked++
			return asked == 2
		})
	}()
	testkit.Must(t, clk.BlockUntil(2, 5*time.Second)) // the bound and the pause
	clk.Advance(readyPoll)
	testkit.Must(t, <-done)
}

// A firmware that does not answer is waited for as long as the bound says, and no longer.
func TestEmulatedReadyBound(t *testing.T) {
	w := worldAt(t, emulatedRoost(t))
	_, e := dressed(t, w, "levels", "b1")
	clk := clock.NewDriven(time.Unix(1000, 0))
	done := make(chan error, 1)
	go func() {
		done <- e.awaitReady(t.Context(), clk, readyPoll/2, "/redfish/v1", func(*http.Response) bool { return false })
	}()
	testkit.Must(t, clk.BlockUntil(2, 5*time.Second)) // the bound and the pause
	clk.Advance(readyPoll / 2)
	if err := await.Within(t, done, "the end of the wait"); !errors.Is(err, errNotReady) {
		t.Errorf("the wait ended with %v, want %v", err, errNotReady)
	}
}

// The system's resource is read for its power state no further than its bound.
func TestEmulatedPowerState(t *testing.T) {
	for pad, took := range map[int]bool{0: true, 1 << 20: false} {
		body := `{"Pad":"` + strings.Repeat("x", pad) + `","PowerState":"On"}`
		if got := powerIs("On")(&http.Response{Body: io.NopCloser(strings.NewReader(body))}); got != took {
			t.Errorf("a body padded by %d is taken = %v, want %v", pad, got, took)
		}
	}
}

// The firmware follows the machine with delays of its own, so a poll waits its whole length, whatever the machine does.
func TestEmulatedAdvance(t *testing.T) {
	clk := clock.NewDriven(time.Unix(1000, 0))
	e := &engine{advance: firmwareAdvance(clk)}
	done := operating(e, scenario.WaitAdvance, `{"by":"10s"}`)
	testkit.Must(t, clk.BlockUntil(1, 5*time.Second))
	clk.Advance(10*time.Second - time.Nanosecond)
	select {
	case code := <-done:
		t.Fatalf("the poll answered %d short of its length", code)
	default:
	}
	clk.Advance(time.Nanosecond)
	answered(t, done, 200, "at its length")
}
