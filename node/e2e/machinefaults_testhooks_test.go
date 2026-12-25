// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"crypto/tls"
	"encoding/json"
	"errors"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/node"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/view/https"
)

// sensorEntry is the report entry of a sensor, as served: its value and stamp, its stale mark, "none" where it holds none,
// and the sensor's reading.
type sensorEntry struct {
	value, stale, reading string
	stamp                 time.Time
}

func (tm *telemetry) sensorEntry(t *testing.T, sensor string) sensorEntry {
	t.Helper()
	var got struct {
		MetricValues []struct {
			MetricValue, Timestamp, MetricProperty string
			Oem                                    struct {
				Synthetic struct{ MetricValueStale *bool }
			}
		}
	}
	testkit.Must(t, json.Unmarshal(tm.body(t), &got))
	for _, e := range got.MetricValues {
		if strings.TrimSuffix(e.MetricProperty, "#/Reading") != sensor {
			continue
		}
		stale := "none"
		if s := e.Oem.Synthetic.MetricValueStale; s != nil {
			stale = map[bool]string{true: "true", false: "false"}[*s]
		}
		at, err := time.Parse(time.RFC3339Nano, e.Timestamp)
		testkit.Must(t, err)
		return sensorEntry{e.MetricValue, stale, servedLiteral(t, tm.r, sensor, "/Reading"), at}
	}
	t.Fatalf("the report holds no entry of %s", sensor)
	return sensorEntry{}
}

func TestFreeze(t *testing.T) {
	t.Parallel()
	t.Run("T-FAULT-001", func(t *testing.T) {
		machines.Each(t, []string{machines.Platform, "metric-report", "relay"}, func(t *testing.T, m *machines.M) {
			tm := telemetryOf(t, m)
			sensor, signal := m.Sensor(t, m.PlatformAt(t, m.Bundles(t)[0]))
			tm.advance(t, tm.every)
			adminWant(t, tm.r.n, 204, "POST", "/admin/v1/machine/freeze", `{"signal":"`+signal+`"}`)
			frozen := servedLiteral(t, tm.r, sensor, "/Reading")
			was := tm.sensorEntry(t, sensor)
			for i := range 3 {
				tm.advance(t, tm.every)
				got := tm.sensorEntry(t, sensor)
				if got.reading != frozen || !sameNumber(got.value, frozen) {
					t.Errorf("refresh %d of a freeze: the sensor reads %s and its entry %s, want both the %s it froze at", i,
						got.reading, got.value, frozen)
				}
				if !got.stamp.After(was.stamp) || got.stale != was.stale || got.stale == "true" {
					t.Errorf("refresh %d of a freeze: the entry is stamped %s, marked stale %s, want it refreshed past %s and "+
						"marked as before, not stale", i, got.stamp, got.stale, was.stamp)
				}
				was = got
			}
			adminWant(t, tm.r.n, 204, "POST", "/admin/v1/machine/release", `{"signal":"`+signal+`"}`)
			moved := false
			for range 20 {
				tm.advance(t, time.Second)
				moved = moved || servedLiteral(t, tm.r, sensor, "/Reading") != frozen
			}
			if !moved {
				t.Errorf("twenty ticks after the freeze ended the sensor still reads %s, want it sampled again", frozen)
			}
			adminWant(t, tm.r.n, 400, "POST", "/admin/v1/machine/freeze", `{"signal":"nowhere.temp0"}`, "invalid")
		})
	})
}

// riserRoles are the paths of the riser family's roles.
func riserRoles(t *testing.T, m *machines.M) map[string]string {
	t.Helper()
	return m.Families(t).Rules[m.Machine.Family].Roles
}

func TestStickyHealth(t *testing.T) {
	t.Parallel()
	t.Run("T-FAULT-004", func(t *testing.T) {
		for _, c := range []struct {
			machine string
			keeps   bool // whether the platform names the accelerator's chassis as keeping its health
		}{{"riser", true}, {"riser-default", false}} {
			t.Run("machine="+c.machine, func(t *testing.T) {
				m := machines.Named(t, c.machine)
				roles := riserRoles(t, m)
				r := firstModelled(t, m)
				health := func(role string) string { return servedLiteral(t, r, roles[role], "/Status/Health") }
				condition := func(word string) {
					adminWant(t, r.n, 204, "POST", "/admin/v1/machine/condition", `{"component":"accel1","health":"`+word+`"}`)
				}
				condition(statekey.HealthCritical)
				for _, role := range []string{"accelerator", "accelchassis"} {
					if got := health(role); got != `"Critical"` {
						t.Errorf("with a critical condition set, %s shows the health %s, want Critical", role, got)
					}
				}
				condition(statekey.HealthOK)
				if got := health("accelerator"); got != `"OK"` {
					t.Errorf("the condition ended, the processor shows the health %s, want OK", got)
				}
				want := map[bool]string{true: `"Critical"`, false: `"OK"`}[c.keeps]
				if got := health("accelchassis"); got != want {
					t.Errorf("the condition ended, the chassis shows the health %s, want %s", got, want)
				}
			})
		}
	})
}

// relayLife is the relay machine with its BMC's Redfish surface given a life of its own.
func relayLife(t *testing.T) rig {
	t.Helper()
	return levelRig(t, "relay", machines.Replace("platforms/relay/controllers/bmc/L1.yaml", "  boot-order: {}\n",
		"  boot-order: {}\n  surface-life: {redfish: "+plainLife+"}\n"))
}

// heldOn gives a channel that receives each time the hook on sets fires for the listener at addr.
func heldOn(t *testing.T, on func(func(net.Addr)), addr net.Addr) <-chan struct{} {
	t.Helper()
	ch := make(chan struct{}, 1)
	on(func(local net.Addr) {
		if local.String() == addr.String() {
			select {
			case ch <- struct{}{}:
			default:
			}
		}
	})
	t.Cleanup(func() { on(nil) })
	return ch
}

// received waits for what ch gives, failing the test with why past the failsafe.
func received[T any](t *testing.T, ch <-chan T, why string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(nodetest.Failsafe):
		t.Fatal(why)
	}
	var zero T
	return zero
}

// While the BMC's surface answers nothing, stuck or hung, the machine runs on and its signals tick; the operator
// answers; and the relayed controller behind the BMC runs on: a reset of it made before boots while the BMC answers
// nothing, and its report, once the BMC answers again, shows a refresh made meanwhile. A request made to the BMC while
// it answers nothing is held, known held before the clock moves; one held by a stuck surface is answered once it is up,
// and one a hang took stays unanswered after the hang ends.
func TestHungController(t *testing.T) {
	t.Parallel()
	m := machines.Named(t, "relay")
	report, relayed := m.Behind("MetricReport", 0), m.RelayID(t)
	stamp := func(t *testing.T, r *replay) time.Time {
		t.Helper()
		var text string
		testkit.Must(t, json.Unmarshal([]byte(servedLiteral(t, r, report, "/MetricValues/0/Timestamp")), &text))
		at, err := time.Parse(time.RFC3339Nano, text)
		testkit.Must(t, err)
		return at
	}
	every := intervalOf(t, m.Declared(t, m.Behind("MetricReportDefinition", 0), "/Schedule/RecurrenceInterval"))
	if boot := bootOf(t, m, m.RelayAnswerer(t)); boot >= 3*every {
		t.Fatalf("the relayed controller boots in %v, want it within the three report intervals the fault holds", boot)
	}
	// runsOn arms the fault, checks the machine and the operator under it for three report intervals, then ends it, and
	// checks the relayed controller ran on.
	runsOn := func(t *testing.T, r *replay, arm, end func()) {
		t.Helper()
		before := stamp(t, r)
		adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"`+relayed+`"}`)
		seq := r.n.Machine().View().Seq()
		arm()
		advancedBy(t, r.n, (3 * every).String())
		if r.n.Machine().View().Seq() == seq {
			t.Error("under the fault the machine stood still")
		}
		adminWant(t, r.n, 200, "GET", "/admin/v1/status", "")
		end()
		if got := stamp(t, r); !got.After(before.Add(every)) {
			t.Errorf("after the fault the report is stamped %v, want a refresh the relayed controller made during it, "+
				"after %v", got, before.Add(every))
		}
	}
	t.Run("T-FAULT-006", func(t *testing.T) {
		t.Run("a stuck surface", func(t *testing.T) {
			r := modelServed(t, relayLife(t))
			var hs <-chan error
			runsOn(t, r, func() {
				wantSet(t, r.n, "stuck", "")
				held := heldOn(t, node.OnAccepted, r.n.RedfishAddr())
				hs = startedTLS(t, r.n)
				received(t, held, "the stuck surface holds no handshake made under it")
			}, func() {
				wantState(t, r.n, "stuck")
				select {
				case err := <-hs:
					t.Errorf("a handshake made while stuck ended (%v) before the surface was up, want it held", err)
				default:
				}
				wantSet(t, r.n, "up", "")
				if err := received(t, hs, "a handshake held while stuck never ended once the surface was up"); err != nil {
					t.Errorf("a handshake held while stuck ended with %v once the surface was up, want it done", err)
				}
			})
		})
		t.Run("the protocol hang on every path", func(t *testing.T) {
			r := firstModelled(t, m)
			var hung *tls.Conn
			runsOn(t, r, func() {
				adminWant(t, r.n, 200, "POST", "/admin/v1/protocol/faults/add", `{"kind":"hang"}`)
				held := heldOn(t, https.OnHeld, r.n.RedfishAddr())
				hung, _ = sent(t, r.n.RedfishAddr().String(), report, "")
				received(t, held, "the hang holds no request made under it")
			}, func() {
				adminWant(t, r.n, 204, "POST", "/admin/v1/protocol/faults/clear", `{"all":true}`)
			})
			// A hang never answers what it took, the fault's end included: what was held is the client's to give up.
			testkit.Must(t, hung.SetReadDeadline(time.Now()))
			if n, err := hung.Read(make([]byte, 1)); n != 0 || !errors.Is(err, os.ErrDeadlineExceeded) {
				t.Errorf("the request held by the hang read %d bytes and %v once the fault ended, want it still held", n, err)
			}
		})
	})
}
