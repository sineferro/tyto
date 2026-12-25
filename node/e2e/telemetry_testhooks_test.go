// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"bytes"
	"encoding/json"
	"math/big"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/node/nodetest"
)

// telemetry is a served node of a machine whose relayed controller holds a periodic metric report, and what a case
// reads of it: the report and its interval.
type telemetry struct {
	r       *replay
	relayed string
	report  string
	every   time.Duration
}

func telemetryOf(t *testing.T, m *machines.M) *telemetry {
	t.Helper()
	return telemetryOn(t, m, firstModelled(t, m))
}

// telemetryOn is telemetryOf, served by r.
func telemetryOn(t *testing.T, m *machines.M, r *replay) *telemetry {
	t.Helper()
	tm := &telemetry{r: r, relayed: m.RelayID(t), report: m.Behind("MetricReport", 0)}
	var def string
	testkit.Must(t, json.Unmarshal([]byte(m.Declared(t, tm.report, "/MetricReportDefinition/@odata.id")), &def))
	if kind := strings.Trim(m.Declared(t, def, "/MetricReportDefinitionType"), `"`); kind != "Periodic" {
		t.Fatalf("the report is %s, want a periodic one", kind)
	}
	tm.every = intervalOf(t, m.Declared(t, def, "/Schedule/RecurrenceInterval"))
	return tm
}

// advance moves the node clock by d through the operator, as a client of it does.
func (tm *telemetry) advance(t *testing.T, d time.Duration) {
	t.Helper()
	advancedBy(t, tm.r.n, d.String())
}

// now is the node clock's now, as the operator reads it.
func (tm *telemetry) now(t *testing.T) time.Time {
	t.Helper()
	var got struct{ Now time.Time }
	testkit.Must(t, json.Unmarshal([]byte(adminWant(t, tm.r.n, 200, "GET", "/admin/v1/clock", "")), &got))
	return got.Now
}

// stamp is the Timestamp of the report's first entry.
func (tm *telemetry) stamp(t *testing.T) time.Time {
	t.Helper()
	var text string
	testkit.Must(t, json.Unmarshal([]byte(servedLiteral(t, tm.r, tm.report, "/MetricValues/0/Timestamp")), &text))
	at, err := time.Parse(time.RFC3339Nano, text)
	testkit.Must(t, err)
	return at
}

// due is the first refresh of the report's first entry after the clock's now, on the phase of the stamp it holds.
func (tm *telemetry) due(t *testing.T) time.Time {
	t.Helper()
	at, now := tm.stamp(t), tm.now(t)
	return at.Add((now.Sub(at)/tm.every + 1) * tm.every)
}

// body is the report as the node serves it.
func (tm *telemetry) body(t *testing.T) []byte {
	t.Helper()
	got := tm.r.Fetch(t, "GET", tm.report)
	if got.Status != 200 {
		t.Fatalf("GET %s = %d %.200s", tm.report, got.Status, got.Body)
	}
	return got.Body
}

// refresh sets the refresh of controller's reports.
func (tm *telemetry) refresh(t *testing.T, controller, refresh string) (int, string) {
	t.Helper()
	return adminSend(t, tm.r.n, "POST", "/admin/v1/controller/reports",
		`{"controller":"`+controller+`","refresh":"`+refresh+`"}`)
}

func (tm *telemetry) stop(t *testing.T) {
	t.Helper()
	if code, body := tm.refresh(t, tm.relayed, "stopped"); code != 204 {
		t.Fatalf("stopping the reports = %d %s", code, body)
	}
}

// The refreshes a boot misses, and the first one after it, are the controller's to pin; here the operator's reset of a
// relayed controller serves its report in the not-ready form while the machine moves on.
func TestReportsThroughControllerReset(t *testing.T) {
	t.Parallel()
	t.Run("T-TELEM-001", func(t *testing.T) {
		machines.Each(t, []string{machines.Platform, "metric-report", "relay"}, func(t *testing.T, m *machines.M) {
			tm := telemetryOf(t, m)
			seq := tm.r.n.Machine().View().Seq()
			adminWant(t, tm.r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"`+tm.relayed+`"}`)
			if got := tm.r.Fetch(t, "GET", tm.report); got.Status != 503 || !bytes.Equal(got.Body, m.NotReady(t)) {
				t.Errorf("while its controller boots the report = %d %.200s, want the not-ready form", got.Status, got.Body)
			}
			tm.advance(t, bootOf(t, m, m.RelayAnswerer(t)))
			if tm.r.n.Machine().View().Seq() == seq {
				t.Error("the machine stood still while the controller booted")
			}
			tm.body(t)
		})
	})
}

// A reboot of the controller restarts its report service, so each way the node reboots or replaces it ends a stop; a
// restore ends it too, as no snapshot holds one. Not parallel: the crash hook is the process's.
func TestReportsStopEnded(t *testing.T) {
	for _, c := range []struct {
		name string
		on   func(t *testing.T, m *machines.M) *replay
		end  func(t *testing.T, m *machines.M, tm *telemetry)
	}{
		{"a restore", nil, func(t *testing.T, _ *machines.M, tm *telemetry) {
			adminWant(t, tm.r.n, 204, "POST", "/admin/v1/restore", snapshotOf(t, tm.r.n))
		}},
		{"the node's restart after a panic", nil, func(t *testing.T, m *machines.M, tm *telemetry) {
			addr := tm.r.n.RedfishAddr().String()
			panicsOnce(t, 1, "redfish")
			tried(t, addr, systemsAt)
			servingAgain(t, addr)
			tm.r.Client = wireClient(t, addr)
			tm.advance(t, bootOf(t, m, m.RelayAnswerer(t)))
		}},
		{"an AC cycle", nil, func(t *testing.T, m *machines.M, tm *telemetry) {
			adminWant(t, tm.r.n, 204, "POST", "/admin/v1/machine/ac-cycle", `{"computer":"host"}`)
			tm.advance(t, bootOf(t, m, answerer.BMC)+bootOf(t, m, m.RelayAnswerer(t)))
		}},
		{"an AC loss and restore", nil, func(t *testing.T, m *machines.M, tm *telemetry) {
			adminWant(t, tm.r.n, 204, "POST", "/admin/v1/machine/ac-loss", `{"feed":"feed-a"}`)
			tm.advance(t, time.Minute)
			adminWant(t, tm.r.n, 204, "POST", "/admin/v1/machine/ac-restore", `{"feed":"feed-a"}`)
			tm.advance(t, bootOf(t, m, answerer.BMC))
			adminWant(t, tm.r.n, 204, "POST", "/admin/v1/machine/button", `{"computer":"host"}`)
			tm.advance(t, bootOf(t, m, m.RelayAnswerer(t)))
		}},
		{"a move to another level", func(t *testing.T, m *machines.M) *replay {
			b1 := filepath.Join(m.Roost, "platforms", m.Machine.Platform, "bundles", "b1.yaml")
			was, err := os.ReadFile(b1)
			testkit.Must(t, err)
			dir := machines.Crafted(t, machines.Write(filepath.Join("platforms", m.Machine.Platform, "bundles", "b2.yaml"),
				strings.Replace(string(was), `bios.fw: "1.0"`, `bios.fw: "1.1"`, 1)))
			return levelledIn(t, dir, m.Machine.Platform, nil)
		}, func(t *testing.T, _ *machines.M, tm *telemetry) {
			adminWant(t, tm.r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
		}},
	} {
		t.Run(c.name+" ends a stop", func(t *testing.T) {
			machines.Each(t, []string{machines.Platform, "metric-report", "relay"}, func(t *testing.T, m *machines.M) {
				var tm *telemetry
				if c.on != nil {
					tm = telemetryOn(t, m, c.on(t, m))
				} else {
					tm = telemetryOf(t, m)
				}
				tm.stop(t)
				c.end(t, m, tm)
				due := tm.due(t)
				tm.advance(t, due.Sub(tm.now(t)))
				if got := tm.stamp(t); !got.Equal(due) {
					t.Errorf("after %s, the entry is stamped %v, want the next refresh due, %v", c.name, got, due)
				}
			})
		})
	}
}

// Not parallel: the crash hook is the process's.
func TestReportsStoppedDown(t *testing.T) {
	t.Run("a stop on a crashed relayed controller is taken and revives nothing; the reset that does drops it",
		func(t *testing.T) {
			machines.Each(t, []string{machines.Platform, "metric-report", "relay"}, func(t *testing.T, m *machines.M) {
				tm := telemetryOf(t, m)
				var armed atomic.Bool
				faulting(t, func(_ int, unit string) {
					if unit == tm.relayed && armed.CompareAndSwap(true, false) {
						panic("the relayed controller, mid-request")
					}
				})
				armed.Store(true)
				if got := tm.r.Fetch(t, "GET", tm.report); got.Status != 503 || armed.Load() {
					t.Fatalf("the request the relayed controller was to panic in = %d (entered %v), want 503", got.Status,
						!armed.Load())
				}
				tm.stop(t)
				boot := bootOf(t, m, m.RelayAnswerer(t))
				tm.advance(t, boot+tm.every)
				if got := tm.r.Fetch(t, "GET", tm.report); got.Status != 503 {
					t.Errorf("a boot after the stop, the crashed controller's report = %d, want it still down", got.Status)
				}
				adminWant(t, tm.r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"`+tm.relayed+`"}`)
				tm.advance(t, boot)
				due := tm.due(t)
				tm.advance(t, due.Sub(tm.now(t)))
				if got := tm.stamp(t); !got.Equal(due) {
					t.Errorf("after the reset that revived it, the entry is stamped %v, want the refresh due, %v", got, due)
				}
			})
		})
}

func TestReportsStopped(t *testing.T) {
	t.Parallel()
	t.Run("T-TELEM-002", func(t *testing.T) {
		machines.Each(t, []string{machines.Platform, "metric-report", "relay"}, func(t *testing.T, m *machines.M) {
			tm := telemetryOf(t, m)
			tm.advance(t, tm.every)
			sensor := m.Path("Sensor", 0)
			held, live := tm.body(t), servedLiteral(t, tm.r, sensor, "/Reading")
			tm.stop(t)
			tm.advance(t, 5*tm.every)
			if got := tm.body(t); !bytes.Equal(got, held) {
				t.Errorf("five refreshes on, the stopped report reads %s, want the %s served before the stop, nothing marked",
					got, held)
			}
			if got := servedLiteral(t, tm.r, sensor, "/Reading"); got == live {
				t.Errorf("a live sensor reads %s five refreshes on, want it moved on", got)
			}
			if code, body := tm.refresh(t, tm.relayed, "running"); code != 204 {
				t.Fatalf("resuming the reports = %d %s", code, body)
			}
			if got := tm.body(t); !bytes.Equal(got, held) {
				t.Errorf("just resumed, the report reads %s, want the %s it held: the refreshes missed stay missed", got, held)
			}
			due := tm.due(t)
			tm.advance(t, due.Sub(tm.now(t)))
			if got := tm.stamp(t); !got.Equal(due) {
				t.Errorf("resumed, the entry is stamped %v, want the next refresh due, %v", got, due)
			}
		})
	})
	t.Run("a scheduled stop fires through the schedule", func(t *testing.T) {
		machines.Each(t, []string{machines.Platform, "metric-report", "relay"}, func(t *testing.T, m *machines.M) {
			tm := telemetryOf(t, m)
			adminWant(t, tm.r.n, 200, "POST", "/admin/v1/schedule/add", `{"after":"1s","act":"controller-reports",`+
				`"body":{"controller":"`+tm.relayed+`","refresh":"stopped"}}`)
			tm.advance(t, time.Second)
			was := tm.stamp(t)
			tm.advance(t, 3*tm.every)
			if got := tm.stamp(t); !got.Equal(was) {
				t.Errorf("after the scheduled stop the entry is stamped %v, want the %v it held", got, was)
			}
		})
	})
	t.Run("the act is refused for a controller the node lacks, and one that holds no report", func(t *testing.T) {
		machines.Each(t, []string{machines.Platform, "metric-report", "relay"}, func(t *testing.T, m *machines.M) {
			tm := telemetryOf(t, m)
			for _, c := range []struct {
				controller string
				want       int
				because    string
			}{{"nowhere", 400, "no-controller"}, {"bmc", 409, "no-reports"}} {
				if code, got := tm.refresh(t, c.controller, "stopped"); code != c.want || got != nodetest.Refused(c.because) {
					t.Errorf("stopping the reports of %s = %d %q, want %d %s", c.controller, code, got, c.want, c.because)
				}
			}
		})
	})
}

// shown is one metric report entry as the node serves it: its value and Timestamp, and the resource and pointer its
// MetricProperty names, a sensor's Reading where it names no pointer.
type shown struct{ value, stamp, path, pointer string }

func (tm *telemetry) entries(t *testing.T) []shown {
	t.Helper()
	var got struct {
		MetricValues []struct{ MetricValue, Timestamp, MetricProperty string }
	}
	testkit.Must(t, json.Unmarshal(tm.body(t), &got))
	var out []shown
	for _, e := range got.MetricValues {
		path, pointer, found := strings.Cut(e.MetricProperty, "#")
		if !found {
			pointer = "/Reading"
		}
		out = append(out, shown{e.MetricValue, e.Timestamp, path, pointer})
	}
	if len(out) < 2 {
		t.Fatalf("the report holds %d entries, want two or more", len(out))
	}
	return out
}

// isNumber says whether a, a JSON number or a string of one, holds a number.
func isNumber(a string) bool {
	_, ok := new(big.Rat).SetString(strings.Trim(a, `"`))
	return ok
}

// sameNumber says whether a and b, each a JSON number or a string of one, are one number, read exactly.
func sameNumber(a, b string) bool {
	x, okA := new(big.Rat).SetString(strings.Trim(a, `"`))
	y, okB := new(big.Rat).SetString(strings.Trim(b, `"`))
	return okA && okB && x.Cmp(y) == 0
}

// Each entry equals what its resource showed at the entry's Timestamp, and a live read differs from it by no more than
// the resource moved over one interval. The walk reads every resource at each whole second across two intervals and
// checks each entry against the readings it recorded: a stronger reading than holding every quantity still, as it needs
// no hold and fails where a refresh falls between seconds.
func TestReportEntriesAtTheirStamps(t *testing.T) {
	t.Parallel()
	t.Run("T-TELEM-003", func(t *testing.T) {
		machines.Each(t, []string{machines.Platform, "metric-report", "relay"}, func(t *testing.T, m *machines.M) {
			tm := telemetryOf(t, m)
			tm.advance(t, tm.every) // past the start, where each entry is still the capture's
			var ticks []time.Time
			live := map[time.Time][]string{} // what each entry's resource showed, at each tick read
			checked, bounded := map[int]int{}, map[int]int{}
			moved, moves := map[int]bool{}, map[int]bool{} // an entry that differed from its live read; a resource that changed
			for tick := 0; tick <= 2*int(tm.every/time.Second); tick++ {
				if tick > 0 {
					tm.advance(t, time.Second)
				}
				now, es := tm.now(t), tm.entries(t)
				ticks = append(ticks, now)
				for _, e := range es {
					live[now] = append(live[now], servedLiteral(t, tm.r, e.path, e.pointer))
				}
				for i, e := range es {
					at, err := time.Parse(time.RFC3339Nano, e.stamp)
					testkit.Must(t, err)
					if at.After(now) || now.Sub(at) >= tm.every {
						t.Fatalf("at %v entry %d is stamped %v, want its last refresh, within one interval", now, i, at)
					}
					if was, ok := live[at]; ok {
						checked[i]++
						if !sameNumber(e.value, was[i]) {
							t.Errorf("at %v entry %d reads %s stamped %v, when its resource showed %s", now, i, e.value, at,
								was[i])
						}
					}
					if now.Sub(ticks[0]) >= tm.every-time.Second {
						bounded[i]++
						lo, hi := spanOf(t, live, ticks, now.Add(-tm.every), i)
						d := new(big.Rat).Sub(numberOf(t, e.value), numberOf(t, live[now][i]))
						if d.Abs(d).Cmp(hi.Sub(hi, lo)) > 0 {
							t.Errorf("at %v entry %d reads %s, live %s: further apart than its resource moved in one interval",
								now, i, e.value, live[now][i])
						}
					}
					moved[i] = moved[i] || !sameNumber(e.value, live[now][i])
					moves[i] = moves[i] || !sameNumber(live[now][i], live[ticks[0]][i])
				}
			}
			anyMoves := false
			for i := range tm.entries(t) {
				anyMoves = anyMoves || moves[i]
				if checked[i] == 0 || bounded[i] == 0 {
					t.Errorf("entry %d took no refresh in two intervals", i)
				}
				if moves[i] && !moved[i] {
					t.Errorf("entry %d never differed from its moving resource between refreshes", i)
				}
			}
			if !anyMoves {
				t.Error("no entry's resource moved; the case proves nothing")
			}
		})
	})
}

// spanOf is the least and greatest reading of entry i's resource at the ticks after since.
func spanOf(t *testing.T, live map[time.Time][]string, ticks []time.Time, since time.Time, i int) (lo, hi *big.Rat) {
	t.Helper()
	for _, at := range ticks {
		if !at.After(since) {
			continue
		}
		v := numberOf(t, live[at][i])
		if lo == nil || v.Cmp(lo) < 0 {
			lo = v
		}
		if hi == nil || v.Cmp(hi) > 0 {
			hi = v
		}
	}
	return lo, hi
}

// numberOf is a, a JSON number or a string of one, read exactly.
func numberOf(t *testing.T, a string) *big.Rat {
	t.Helper()
	x, ok := new(big.Rat).SetString(strings.Trim(a, `"`))
	if !ok {
		t.Fatalf("%s is no number", a)
	}
	return x
}

// A node starts serving each report entry as its capture shows it, value and Timestamp, and refreshes it at its next
// refresh.
func TestReportEntriesStartAsCaptured(t *testing.T) {
	t.Parallel()
	machines.Each(t, []string{machines.Platform, "metric-report", "relay"}, func(t *testing.T, m *machines.M) {
		tm := telemetryOf(t, m)
		start := tm.now(t)
		for i, e := range tm.entries(t) {
			at := "/MetricValues/" + strconv.Itoa(i)
			if v, stamp := `"`+e.value+`"`, `"`+e.stamp+`"`; v != m.Declared(t, tm.report, at+"/MetricValue") ||
				stamp != m.Declared(t, tm.report, at+"/Timestamp") {
				t.Errorf("entry %d starts as %s stamped %s, want it as captured", i, v, stamp)
			}
		}
		tm.advance(t, tm.every)
		for i, e := range tm.entries(t) {
			if at, err := time.Parse(time.RFC3339Nano, e.stamp); err != nil || !at.After(start) {
				t.Errorf("entry %d is stamped %s an interval on, want its refresh since the start", i, e.stamp)
			}
		}
	})
}

// The relayed controller's family states an invalid value and a stale mark: an entry whose quantity cannot be read
// takes both at its next refresh, keeps them through a snapshot and a reset of its controller, and drops both at the
// first refresh after it can be read again.
func TestReportEntryInvalid(t *testing.T) {
	t.Parallel()
	machines.Each(t, []string{machines.Platform, "metric-report", "relay"}, func(t *testing.T, m *machines.M) {
		tm := telemetryOf(t, m)
		const at = "/MetricValues/1"
		readOn := func(r *replay) (string, string) {
			return servedLiteral(t, r, tm.report, at+"/MetricValue"),
				servedLiteral(t, r, tm.report, at+"/Oem/Synthetic/MetricValueStale")
		}
		read := func() (string, string) { return readOn(tm.r) }
		valid, _ := read()
		if res := tm.r.n.Machine().Do(machine.Command{From: machine.Source{Kind: machine.Operator},
			Act: machine.Fault{Target: "chassis", Name: statekey.FaultAbsent}}); res.Outcome != machine.Applied {
			t.Fatal(res)
		}
		if v, mark := read(); v != valid || mark != "false" {
			t.Errorf("before its next refresh the entry reads %s, marked %s; want %s held, unmarked", v, mark, valid)
		}
		tm.advance(t, tm.every)
		if v, mark := read(); v != `"nan"` || mark != "true" {
			t.Errorf("refreshed with its quantity absent the entry reads %s, marked %s; want \"nan\", marked", v, mark)
		}
		snap, taken := snapshotOf(t, tm.r.n), tm.now(t)
		adminWant(t, tm.r.n, 204, "POST", "/admin/v1/machine/reseat", `{"component":"chassis"}`)
		adminWant(t, tm.r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"`+tm.relayed+`"}`)
		tm.advance(t, bootOf(t, m, answerer.ID(tm.relayed)))
		if v, mark := read(); v != `"nan"` || mark != "true" {
			t.Errorf("after its controller's reset the entry reads %s, marked %s; want \"nan\", marked, until it refreshes",
				v, mark)
		}
		fresh := &telemetry{r: firstModelled(t, m)}
		fresh.advance(t, taken.Sub(fresh.now(t))) // a report entry is never restored ahead of the node's clock
		adminWant(t, fresh.r.n, 204, "POST", "/admin/v1/restore", snap)
		if v, mark := readOn(fresh.r); v != `"nan"` || mark != "true" {
			t.Errorf("restored, the entry reads %s, marked %s; want \"nan\", marked", v, mark)
		}
		tm.advance(t, tm.every)
		if v, mark := read(); !isNumber(v) || mark != "false" {
			t.Errorf("refreshed once its quantity is back the entry reads %s, marked %s; want a number, unmarked", v, mark)
		}
	})
}
