// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/node/nodetest"
)

// physicalActs checks m: each act of the machine's physical side operated, its event caused by the operator,
// its effect in the machine and, where a body shows it, in the body.
func physicalActs(t *testing.T, m *machines.M) {
	pl := m.PlatformAt(t, m.Bundles(t)[0])
	r := firstModelled(t, m)
	n := r.n
	accel, _ := machines.Replaceable(t, pl)
	image := pl.Hardware.Components[accel].Firmware[0]
	host := nodetest.OnlyKey(t, "computers", pl.Hardware.Computers)
	feed := nodetest.OnlyKey(t, "power sources", pl.Hardware.Power.Sources)
	_, signal := m.Sensor(t, pl)
	causedBy := func(what string, bs []machine.Batch, want machine.Act) {
		t.Helper()
		if len(bs) == 0 || !reflect.DeepEqual(bs[0].Cause, machine.Command{From: machine.Source{Kind: machine.Operator},
			Act: want}) {
			t.Errorf("%s published %+v, want a batch caused by the operator's %+v", what, bs, want)
		}
	}
	const serial, version = "SYN-ACC-7001", "9.9"
	bs := operatedBatches(t, n, "replace", fmt.Sprintf(`{"component":%q,"serial":%q}`, accel, serial))
	causedBy("replace", bs, machine.Replace{Component: accel, Serial: serial})
	bs = operatedBatches(t, n, "hold", holding(signal, "37.75"))
	causedBy("hold", bs, machine.SetSignal{Quantity: signal, Text: "37.75"})
	if res := n.Machine().Do(machine.Command{From: machine.Source{Kind: machine.Operator},
		Act: machine.Fault{Target: accel, Name: statekey.FaultAbsent}}); res.Outcome != machine.Applied {
		t.Fatal(res)
	}
	bs = operatedBatches(t, n, "reseat", fmt.Sprintf(`{"component":%q}`, accel))
	causedBy("reseat", bs, machine.Reseat{Component: accel})
	if _, ok := n.Machine().View().Value(statekey.Faulted(accel, statekey.FaultAbsent)); ok {
		t.Error("the reseated accelerator is still off the bus")
	}
	bs = operatedBatches(t, n, "firmware", fmt.Sprintf(`{"component":%q,"firmware":%q,"slot":"pending","version":%q}`, accel,
		image, version))
	causedBy("firmware", bs, machine.WriteSlot{Component: accel, Firmware: image, Slot: statekey.Pending, Version: version})
	if v := machineAt(t, n, statekey.Slot(accel, image, statekey.Pending)); v.Text != version {
		t.Errorf("the written slot holds %+v", v)
	}
	bmc := componentOf(t, pl, "bmc")
	bs = operatedBatches(t, n, "firmware", fmt.Sprintf(`{"component":%q,"firmware":%q,"slot":"pending","version":%q}`, bmc,
		pl.Hardware.Components[bmc].Firmware[0], "7.7"))
	causedBy("firmware", bs, machine.WriteSlot{Component: bmc, Firmware: pl.Hardware.Components[bmc].Firmware[0],
		Slot: statekey.Pending, Version: "7.7"})
	computer := fmt.Sprintf(`{"computer":%q}`, host)
	bs = operatedBatches(t, n, "button-hold", computer)
	causedBy("button-hold", bs, machine.Power{Computer: host, Op: machine.ButtonHold})
	r.clk.Advance(powerOf(t, m))
	if v := machineAt(t, n, statekey.Region(host, statekey.PowerRegion)); v.Text != statekey.PowerOff {
		t.Errorf("the host is %+v after the hold, want off", v)
	}
	bs = operatedBatches(t, n, "button", computer)
	causedBy("button", bs, machine.Power{Computer: host, Op: machine.Button})
	r.clk.Advance(powerOf(t, m))
	if v := machineAt(t, n, statekey.Region(host, statekey.PowerRegion)); v.Text != statekey.PowerOn {
		t.Errorf("the host is %+v after the button, want on", v)
	}
	operatedBatches(t, n, "button-hold", computer)
	r.clk.Advance(powerOf(t, m))
	bs = operatedBatches(t, n, "ac-cycle", computer)
	causedBy("ac-cycle", bs, machine.Reset{Target: host, Class: machine.ACCycle})
	r.clk.Advance(bootOf(t, m, answerer.BMC) + powerOf(t, m))
	if v := machineAt(t, n, statekey.Slot(accel, image, statekey.Active)); v.Text != version {
		t.Errorf("after the AC cycle the accelerator runs %+v, want the image written", v)
	}
	bs = operatedBatches(t, n, "ac-loss", fmt.Sprintf(`{"feed":%q}`, feed))
	causedBy("ac-loss", bs, machine.Feed{Feed: feed})
	if v := machineAt(t, n, statekey.Region(statekey.Unit, statekey.PowerRegion)); v.Text != statekey.ACOff {
		t.Errorf("the node is %+v after the AC loss", v)
	}
	if bs := operatedBatches(t, n, "button", computer); len(bs) != 0 {
		t.Errorf("a button with no AC published %+v, want it carried out to no effect", bs)
	}
	bs = operatedBatches(t, n, "ac-restore", fmt.Sprintf(`{"feed":%q}`, feed))
	causedBy("ac-restore", bs, machine.Feed{Feed: feed, On: true})
	if v := machineAt(t, n, statekey.Region(statekey.Unit, statekey.PowerRegion)); v.Text != statekey.Standby {
		t.Errorf("the node is %+v after the AC restore, want standby", v)
	}
}

func TestPhysicalActsOperated(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-289", func(t *testing.T) {
		machines.Each(t, []string{machines.Platform, "relay"}, physicalActs)
	})
	t.Run("a refused act leaves the machine unchanged, and a replay node has no acts", func(t *testing.T) {
		machines.Each(t, []string{machines.Platform, "relay"}, func(t *testing.T, m *machines.M) {
			pl := m.PlatformAt(t, m.Bundles(t)[0])
			_, signal := m.Sensor(t, pl)
			r := firstModelled(t, m)
			seq := r.n.Machine().View().Seq()
			psu := componentOf(t, pl, "psu")
			for _, c := range [][2]string{{"reseat", `{"component":"nothing"}`}, {"hold", holding(signal, "hot")},
				{"button", `{"computer":"nothing"}`}, {"replace", fmt.Sprintf(`{"component":%q,"serial":"SYN-PSU-1"}`, psu)}} {
				if code, _ := adminSend(t, r.n, "POST", "/admin/v1/machine/"+c[0], c[1]); code != 400 {
					t.Errorf("POST %s %s = %d, want 400", c[0], c[1], code)
				}
			}
			if r.n.Machine().View().Seq() != seq {
				t.Error("a refused act changed the machine")
			}
			rep := replayOf(t, m)
			computer := nodetest.OnlyKey(t, "computers", m.PlatformAt(t, m.Bundles(t)[0]).Hardware.Computers)
			if code, _ := adminSend(t, rep.n, "POST", "/admin/v1/machine/button", `{"computer":"`+computer+`"}`); code != 404 {
				t.Errorf("an act on a replay node = %d, want 404", code)
			}
		})
	})
}

func TestModelSnapshot(t *testing.T) {
	t.Run("the node's snapshot holds each controller's store, report entries and lockdown", func(t *testing.T) {
		machines.Each(t, []string{machines.Platform, "metric-report", "relay"}, func(t *testing.T, m *machines.M) {
			sys, relayed := m.System(), m.RelayID(t)
			r := modelServed(t, storedAt(t, m))
			if got := r.Fetch(t, "PATCH", sys, `{"AssetTag":"kept-tag"}`); got.Status/100 != 2 {
				t.Fatalf("PATCH = %d %s", got.Status, got.Body)
			}
			r.clk.Advance(3 * time.Second)
			if code, _ := adminSend(t, r.n, "POST", "/admin/v1/controller/lockdown", `{"controller":"bmc"}`); code != 204 {
				t.Fatalf("lockdown = %d", code)
			}
			snap := snapshotOf(t, r.n)
			var top struct {
				Format      int
				Machine     json.RawMessage
				Controllers map[string]struct {
					Store    []json.RawMessage
					Reports  []json.RawMessage
					Lockdown bool
				}
			}
			if err := json.Unmarshal([]byte(snap), &top); err != nil {
				t.Fatal(err)
			}
			bmc, behind := top.Controllers["bmc"], top.Controllers[relayed]
			if top.Format != 1 || len(top.Machine) == 0 || len(bmc.Store) != 1 || !bmc.Lockdown || len(behind.Reports) == 0 {
				t.Errorf("snapshot %.400s, want format 1, the machine, the BMC's store and lockdown, the relayed reports",
					snap)
			}
			fresh := modelServed(t, storedAt(t, m))
			if code, body := adminSend(t, fresh.n, "POST", "/admin/v1/restore", snap); code != 204 {
				t.Fatalf("restore = %d %s", code, body)
			}
			if got := servedLiteral(t, fresh, sys, "/AssetTag"); got != `"kept-tag"` {
				t.Errorf("after the restore AssetTag reads %s, want the stored value", got)
			}
			if got := fresh.Fetch(t, "PATCH", sys, `{"AssetTag":"other"}`); got.Status != 403 {
				t.Errorf("a write after the restore = %d, want the lockdown refusal", got.Status)
			}
			if got, want := controllersOf(t, snapshotOf(t, fresh.n)), controllersOf(t, snap); got != want {
				t.Errorf("the restored node's controllers %s, want %s", got, want)
			}
		})
	})
	t.Run("a restore the node could not have saved changes nothing", func(t *testing.T) {
		machines.Each(t, []string{machines.Platform, "sensors", "relay"}, func(t *testing.T, m *machines.M) {
			_, signal := m.Sensor(t, m.PlatformAt(t, m.Bundles(t)[0]))
			r := modelServed(t, storedAt(t, m))
			good, relayed := snapshotOf(t, r.n), m.RelayID(t)
			operated(t, r.n, "hold", holding(signal, heldReading))
			sensor, _ := m.Sensor(t, m.PlatformAt(t, m.Bundles(t)[0]))
			pin := pinJSON(string(answerer.BMC), sensor, "/Reading", "", "", pinnedReading)
			if code := pinAt(t, r.n, "set", pin); code != 204 {
				t.Fatalf("pin = %d", code)
			}
			before, seq, pins := snapshotOf(t, r.n), r.n.Machine().View().Seq(), pinsOf(t, statusBlock(t, r.n)["pins"])
			relayedStore := `"` + relayed + `":{"store":[]`
			foreign := `[{"path":"/redfish/v1","pointer":"/Id","value":"x"}]`
			for name, bad := range map[string]string{
				"format 2": strings.Replace(good, `"format":1`, `"format":2`, 1),
				"a stored place no PATCH could": strings.Replace(good, `"store":[]`,
					`"store":[{"path":"`+m.Chassis()+`","pointer":"/AssetTag","value":"x"}]`, 1),
				"an unknown controller": strings.Replace(good, `"`+relayed+`":`, `"dpu":`, 1),
				"a store the relayed controller cannot hold": strings.Replace(strings.Replace(good, `"lockdown":false`,
					`"lockdown":true`, 1), relayedStore, relayedStore[:len(relayedStore)-2]+foreign, 1),
				"not JSON": good[:len(good)/2],
			} {
				if bad == good {
					t.Fatalf("%s: the edit did not apply", name)
				}
				if code, _ := adminSend(t, r.n, "POST", "/admin/v1/restore", bad); code != 400 {
					t.Errorf("%s: restore = %d, want 400", name, code)
				}
			}
			if got := snapshotOf(t, r.n); got != before {
				t.Error("a refused restore changed the node")
			}
			if got := r.n.Machine().View().Seq(); got != seq {
				t.Errorf("a refused restore left the machine at event %d, want %d", got, seq)
			}
			if got := pinsOf(t, statusBlock(t, r.n)["pins"]); !reflect.DeepEqual(got, pins) {
				t.Errorf("a refused restore left the pins %v, want %v", got, pins)
			}
		})
	})
}

// A restore resumes the machine as it was at the save at the node's own now, whatever clock that is: what was pending
// keeps what was left of it at the save, and history keeps its instants, even ones after now.
func TestRestoreAcrossClocks(t *testing.T) {
	t.Parallel()
	m := machines.Named(t, "relay")
	t.Run("a lock and a report entry", func(t *testing.T) {
		sys, relayed := m.System(), m.RelayID(t)
		cfg := modelledCfg(t, m, m.Bundles(t)[0])
		ahead := modelServed(t, cfg)
		ahead.clk.Advance(time.Hour)
		wrong := *ahead
		wrong.Account.Password = "wrong-pw-0000"
		threshold, err := strconv.Atoi(m.DeclaredMember(t, "/redfish/v1/AccountService", "AccountLockoutThreshold"))
		if err != nil || threshold <= 0 {
			t.Fatalf("the account service states no lockout threshold: %v", err)
		}
		for range threshold {
			if got := wrong.Fetch(t, "GET", sys); got.Status != 401 {
				t.Fatalf("a read with a wrong password = %d, want 401", got.Status)
			}
		}
		if !lockedOut(t, ahead, sys) {
			t.Fatal("the account is not locked after as many failures as its threshold")
		}
		snap := snapshotOf(t, ahead.n)
		held := reportsAt(t, snap, relayed)
		behind := modelServed(t, cfg)
		if code, body := adminSend(t, behind.n, "POST", "/admin/v1/restore", snap); code != 204 {
			t.Fatalf("a restore onto a clock an hour behind = %d %s, want 204", code, body)
		}
		if !lockedOut(t, behind, sys) {
			t.Error("the lock held at the save does not hold once restored onto a clock behind it")
		}
		behind.clk.Advance(lockout(t, m) - time.Second)
		if !lockedOut(t, behind, sys) {
			t.Error("the lock ended before what was left of it at the save had passed")
		}
		if got := reportsAt(t, snapshotOf(t, behind.n), relayed); got != held {
			t.Errorf("the report entries are dated %s once restored, want %s as saved", got, held)
		}
		behind.clk.Advance(time.Second)
		if got := behind.Fetch(t, "GET", sys); got.Status != 200 {
			t.Errorf("a read once what was left of the lock had passed = %d, want 200", got.Status)
		}
		behind.clk.Advance(2 * time.Minute)
		if got := reportsAt(t, snapshotOf(t, behind.n), relayed); got == held || got > behind.clk.Now().Format(time.RFC3339) {
			t.Errorf("the report entries are dated %s after the next refreshes, want refreshed at the node's now", got)
		}
	})
}

// lockedOut says whether r's account is refused with its own password.
func lockedOut(t *testing.T, r *replay, path string) bool {
	t.Helper()
	return r.Fetch(t, "GET", path).Status == 401
}

// lockout is how long m's accounts stay locked.
func lockout(t *testing.T, m *machines.M) time.Duration {
	t.Helper()
	d, err := time.ParseDuration(m.DeclaredMember(t, "/redfish/v1/AccountService", "AccountLockoutDuration") + "s")
	if err != nil || d <= 0 {
		t.Fatalf("the account service states no lockout: %v", err)
	}
	return d
}

// reportsAt is the instant of the first report entry of controller id that snap holds.
func reportsAt(t *testing.T, snap, id string) string {
	t.Helper()
	var top struct {
		Controllers map[string]struct{ Reports []struct{ At string } }
	}
	if err := json.Unmarshal([]byte(snap), &top); err != nil || len(top.Controllers[id].Reports) == 0 {
		t.Fatalf("the snapshot holds no report entry of %s: %v", id, err)
	}
	return top.Controllers[id].Reports[0].At
}

// A reset takes the BMC down: it answers no read and every write not ready until its boot ends. A scenario cannot say
// the write's answer, since a client reads the root first and is dropped before it writes.
func TestControllerResetBoot(t *testing.T) {
	machines.Each(t, []string{machines.Platform, "relay"}, func(t *testing.T, m *machines.M) {
		r := modelServed(t, storedAt(t, m))
		if code, _ := adminSend(t, r.n, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`); code != 204 {
			t.Fatalf("reset = %d", code)
		}
		r.wantWriteNotReady(t, "PATCH", m.System(), `{"AssetTag":"booting"}`)
		r.wantDropped(t, "GET", "/redfish/v1")
		r.clk.Advance(bootOf(t, m, answerer.BMC) - time.Nanosecond)
		r.wantDropped(t, "GET", "/redfish/v1")
		r.clk.Advance(time.Nanosecond)
		if got := r.Fetch(t, "PATCH", m.System(), `{"AssetTag":"booted"}`).Status; got/100 != 2 {
			t.Errorf("a write once the BMC has booted = %d, want it applied", got)
		}
	})
}

// entryOf is the Timestamp of the report's first entry, as r serves it.
func entryOf(t *testing.T, r *replay, report string) time.Time {
	t.Helper()
	got := r.Fetch(t, "GET", report)
	var rep struct {
		MetricValues []struct{ Timestamp string }
	}
	if err := json.Unmarshal(got.Body, &rep); err != nil || len(rep.MetricValues) == 0 {
		t.Fatalf("the report %d %.200s: %v", got.Status, got.Body, err)
	}
	at, err := time.Parse(time.RFC3339Nano, rep.MetricValues[0].Timestamp)
	if err != nil {
		t.Fatal(err)
	}
	return at
}

func TestModelRestore(t *testing.T) {
	t.Parallel()
	t.Run("a restore's report entries stand over the history it replaced", func(t *testing.T) {
		machines.Each(t, []string{machines.Platform, "metric-report", "relay"}, func(t *testing.T, m *machines.M) {
			report := m.Behind("MetricReport", 0)
			r := firstModelled(t, m)
			r.clk.Advance(time.Minute)
			at := entryOf(t, r, report)
			snap := snapshotOf(t, r.n)
			r.clk.Advance(5 * time.Minute)
			if later := entryOf(t, r, report); !later.After(at) {
				t.Fatalf("the entry stands at %v after the minutes, want it refreshed past %v", later, at)
			}
			if code, body := adminSend(t, r.n, "POST", "/admin/v1/restore", snap); code != 204 {
				t.Fatalf("restore = %d %s", code, body)
			}
			if got := entryOf(t, r, report); !got.Equal(at) {
				t.Errorf("restored, the entry stands at %v, want %v", got, at)
			}
			r.clk.Advance(time.Minute)
			if got := entryOf(t, r, report); !got.After(at) {
				t.Errorf("a tick after the restore the entry stands at %v, want it refreshed past %v", got, at)
			}
		})
	})
	t.Run("a restore lacking a quantity a report entry shows is refused, and changes nothing", func(t *testing.T) {
		machines.Each(t, []string{machines.Platform, "metric-report", "relay", "ports"}, func(t *testing.T, m *machines.M) {
			counter := m.Path("PortMetrics", 0) + "#/TXBytes"
			r := firstModelled(t, m)
			before, seq := snapshotOf(t, r.n), r.n.Machine().View().Seq()
			var top map[string]any
			if err := json.Unmarshal([]byte(before), &top); err != nil {
				t.Fatal(err)
			}
			state := top["machine"].(map[string]any)["state"].(map[string]any)
			gone := statekey.Quantity(counter)
			if _, ok := state[gone.String()]; !ok {
				t.Fatalf("the machine holds no %s, the count a report entry shows", gone)
			}
			delete(state, gone.String())
			bad, err := json.Marshal(top)
			if err != nil {
				t.Fatal(err)
			}
			if code, _ := adminSend(t, r.n, "POST", "/admin/v1/restore", string(bad)); code != 400 {
				t.Errorf("restore without %s = %d, want 400", gone, code)
			}
			if got := snapshotOf(t, r.n); got != before {
				t.Error("a refused restore changed the node")
			}
			if got := r.n.Machine().View().Seq(); got != seq {
				t.Errorf("a refused restore published events: the machine is at event %d, want %d", got, seq)
			}
		})
	})
	t.Run("a refused restore leaves a booting BMC booting", func(t *testing.T) {
		machines.Each(t, []string{machines.Platform, "relay"}, func(t *testing.T, m *machines.M) {
			relayed := string(m.RelayAnswerer(t))
			r := firstModelled(t, m)
			snap := snapshotOf(t, r.n)
			if code, _ := adminSend(t, r.n, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`); code != 204 {
				t.Fatal(code)
			}
			bad := strings.Replace(snap, `"`+relayed+`":{"store":[]`,
				`"`+relayed+`":{"store":[{"path":"/redfish/v1","pointer":"/Id","value":"x"}]`, 1)
			if bad == snap {
				t.Fatal("the edit did not apply")
			}
			if code, _ := adminSend(t, r.n, "POST", "/admin/v1/restore", bad); code != 400 {
				t.Fatalf("a bad restore = %d", code)
			}
			r.wantWriteNotReady(t, "PATCH", m.System(), `{"AssetTag":"x"}`)
		})
	})
	t.Run("restores at once each land whole", func(t *testing.T) {
		machines.Each(t, []string{machines.Platform, "sensors"}, func(t *testing.T, m *machines.M) {
			_, signal := m.Sensor(t, m.PlatformAt(t, m.Bundles(t)[0]))
			r := firstModelled(t, m)
			var snaps [2]string
			for i, v := range []string{"31", "45"} {
				operated(t, r.n, "hold", holding(signal, v))
				snaps[i] = snapshotOf(t, r.n)
			}
			var wg sync.WaitGroup
			for i := range 2 {
				wg.Go(func() {
					for range 20 {
						if code, body := adminSend(t, r.n, "POST", "/admin/v1/restore", snaps[i]); code != 204 {
							t.Errorf("restore = %d %s", code, body)
						}
					}
				})
			}
			nodetest.Joined(t, &wg)
			held := machineAt(t, r.n, statekey.Held(signal)).Text
			if v := machineAt(t, r.n, statekey.Quantity(signal)).Text; v != held || held != "31" && held != "45" {
				t.Errorf("after restores at once the signal reads %s held at %s, want one snapshot's whole", v, held)
			}
		})
	})
}

// A modelled node's time is the node clock's, whether or not its machine has changed since.
func TestNodeClockOnQuietMachine(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-232", func(t *testing.T) {
		quiet, ticking := 0, 0
		machines.Sample(t, []string{machines.Platform}, func(t *testing.T, m *machines.M) {
			const timeout = 10 * time.Minute
			const span = timeout + time.Second
			r := firstModelled(t, m)
			adminWant(t, r.n, 204, "PUT", "/admin/v1/controller/session-timeout",
				fmt.Sprintf(`{"seconds":%d}`, int(timeout.Seconds())))
			login, _ := json.Marshal(map[string]string{"UserName": r.Account.UserName, "Password": r.Account.Password})
			created := r.Fetch(t, "POST", "/redfish/v1/SessionService/Sessions", string(login))
			token, _ := value(created.Headers, "X-Auth-Token")
			if created.Status != 201 || token == "" {
				t.Fatalf("a session create = %d, want 201 with a token", created.Status)
			}
			withToken := func() int {
				req := &wire.Request{Method: "GET", Target: m.System(),
					Headers: []wire.Header{{Name: "Host", Value: "bmc"}, {Name: "X-Auth-Token", Value: token}}}
				return r.Send(t, req).Status
			}
			lastLog := func() time.Time {
				l := requestLog(t, r.n)
				if len(l) == 0 {
					t.Fatal("the request log is empty")
				}
				return l[len(l)-1].At
			}
			before := date(t, r.Fetch(t, "GET", m.System()))
			if got := withToken(); got != 200 {
				t.Fatalf("GET with the session's token = %d, want 200", got)
			}
			loggedBefore, seq := lastLog(), r.n.Machine().View().Seq()

			r.clk.Advance(span)
			after := date(t, r.Fetch(t, "GET", m.System()))
			loggedAfter := lastLog()
			if got := withToken(); got != 401 {
				t.Errorf("GET with the session's token after %v = %d, want 401: it idled out", span, got)
			}
			if after.Sub(before) != span {
				t.Errorf("Date moved %v across %v, want it to follow the clock", after.Sub(before), span)
			}
			if loggedAfter.Sub(loggedBefore) != span {
				t.Errorf("the request log's last instant moved %v across %v, want the clock's",
					loggedAfter.Sub(loggedBefore), span)
			}
			if r.n.Machine().View().Seq() == seq {
				quiet++
			} else {
				ticking++
			}
		})
		if quiet == 0 {
			t.Error("no machine stood still across the advance, so the case proved nothing about one that does")
		}
		if ticking == 0 {
			t.Error("no machine moved across the advance, so the case proved nothing about one that does")
		}
	})
}

// A status fault answers from where it sits. One on a path a relayed controller answers cannot answer while that
// controller boots or its relay is shut: the BMC's not-ready form is what a client reads, as for any read, and the
// fault keeps its count. One on a path the BMC answers answers whatever the relay's state.
func TestStatusFaultWhereItSits(t *testing.T) {
	t.Parallel()
	m := machines.Named(t, "relay")
	relayed, board, sys := m.RelayID(t), m.Relayed(0), m.System()
	r := firstModelled(t, m)
	notReady := func(what string) {
		t.Helper()
		got := r.Fetch(t, "GET", board)
		if _, n := value(got.Headers, "Retry-After"); got.Status != 503 || n != 0 || string(got.Body) != string(m.NotReady(t)) {
			t.Errorf("%s: the relayed path = %d %q, want the not-ready form, no fault's", what, got.Status, got.Body)
		}
		if got := r.Fetch(t, "GET", sys); got.Status != 503 {
			t.Errorf("%s: the BMC's own path = %d, want its fault's 503", what, got.Status)
		}
	}
	faulted := func(what string) {
		t.Helper()
		got := r.Fetch(t, "GET", board)
		if after, _ := value(got.Headers, "Retry-After"); got.Status != 429 || after != "5" {
			t.Errorf("%s: the relayed path = %d, Retry-After %q, want the fault's 429", what, got.Status, after)
		}
		if got := r.Fetch(t, "GET", board); got.Status != 200 {
			t.Errorf("%s: the relayed path once the fault's count is used = %d, want 200", what, got.Status)
		}
	}
	armed(t, r.n, `{"kind":"status","path":"`+sys+`","status":503}`)
	armed(t, r.n, `{"kind":"status","path":"`+board+`","status":429,"retryAfter":"5","count":1}`)
	adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"`+relayed+`"}`)
	notReady("while the relayed controller boots")
	r.clk.Advance(bootOf(t, m, answerer.ID(relayed)))
	faulted("once it has booted")

	computer := nodetest.OnlyKey(t, "computers", m.PlatformAt(t, m.Bundles(t)[0]).Hardware.Computers)
	operated(t, r.n, "button-hold", `{"computer":"`+computer+`"}`)
	for range 120 {
		if r.Fetch(t, "GET", board).Status == 503 {
			break
		}
		r.clk.Advance(time.Second)
	}
	f := armed(t, r.n, `{"kind":"status","path":"`+board+`","status":429,"retryAfter":"5","count":1}`)
	notReady("while the relay is shut")
	for _, l := range faultList(t, r.n) {
		if l.ID == f.ID && l.Applied != 0 {
			t.Errorf("the fault on the relayed path is listed applied %d times while the relay is shut, want none", l.Applied)
		}
	}
	for _, e := range requestLog(t, r.n) {
		if e.Path == board && e.Status == 503 && e.Fault != "" {
			t.Errorf("the request log marks a not-ready read of the relayed path with the fault %q, want none", e.Fault)
		}
	}
}
