// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/node/nodetest"
)

// tagged is what the manager's resource answers method under a conditional header, and the entity tag that it has.
func tagged(t *testing.T, r *replay, method, name, value string, body ...string) (int, string) {
	t.Helper()
	extra := slices.Clone(r.Extra)
	if name != "" {
		extra = append(extra, wire.Header{Name: name, Value: value})
	}
	got := r.Send(t, r.Request(method, theManager, extra, body...))
	tag, _ := wire.Get(got.Headers, "ETag")
	return got.Status, tag
}

// The entity tag of the resource that shows the clock is of all else that it shows, so that a client has the time to write under
// it.
func TestClockETag(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "counted"))
	l := lanOf(t, r)
	_, first := tagged(t, r, "GET", "", "")
	if first == "" {
		t.Fatal("the manager has no entity tag")
	}
	holds := func(what, want string) {
		t.Helper()
		for _, name := range []string{"", "If-None-Match"} {
			before := managerTime(t, r)
			advancedBy(t, r.n, "2s")
			status, tag := tagged(t, r, "GET", name, want)
			if status != 200 || tag != want || managerTime(t, r) == before {
				t.Errorf("%s, 2 s on, GET %s answers %d under %s, want %s", what, name, status, tag, want)
			}
		}
	}
	patched := func(what, under, body string, want int) string {
		t.Helper()
		status, _ := tagged(t, r, "PATCH", "If-Match", under, body)
		if status != want {
			t.Errorf("%s, a PATCH under %s = %d, want %d", what, under, status, want)
		}
		_, tag := tagged(t, r, "GET", "", "")
		return tag
	}
	holds("at first", first)
	second := patched("as the time went on", first, `{"ServiceIdentification":"row"}`, 204)
	if second == first {
		t.Error("a change of another property leaves the tag")
	}
	holds("changed", second)
	patched("under the tag of before", first, `{"ServiceIdentification":"aisle"}`, 412)
	if got := patched("of the clock", second, `{"DateTime":"2031-01-01T00:00:00Z"}`, 204); got != second {
		t.Errorf("a PATCH of the clock moves the tag from %s to %s", second, got)
	}
	l.SetsTime("over IPMI", l.Operates(), 0, epoch)
	holds("set over IPMI", second)

	third := patched("of both", second, `{"DateTime":"2031-01-01T00:00:00Z","ServiceIdentification":"hall"}`, 204)
	if third == second {
		t.Error("a PATCH of the clock and another property leaves the tag")
	}
	if got := managerTime(t, r); got != "2031-01-01T02:00:00+02:00" {
		t.Errorf("a PATCH of both sets the clock to %s", got)
	}
	if got := servedLiteral(t, r, theManager, "/ServiceIdentification"); got != `"hall"` {
		t.Errorf("a PATCH of both sets the other property to %s", got)
	}
}

// A pin is of what Redfish shows alone: the controller's clock goes on under it.
func TestClockPinned(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "counted"))
	l := lanOf(t, r)
	s := l.Operates()
	_, before := tagged(t, r, "GET", "", "")
	const pin = `{"controller":"bmc","path":"` + theManager + `","pointer":"/DateTime"`
	adminWant(t, r.n, 204, "POST", "/admin/v1/pins/set", pin+`,"value":"2040-01-01T00:00:00Z"}`)
	advancedBy(t, r.n, "10s")
	cardPulled(t, r.n)
	if got := managerTime(t, r); got != "2040-01-01T00:00:00Z" {
		t.Errorf("pinned, the manager shows %s", got)
	}
	if _, got := tagged(t, r, "GET", "", ""); got == before {
		t.Error("a pin of the clock's place leaves the tag, as what Redfish shows there is another")
	}
	if got := l.Time(s); !got.Equal(epoch.Add(10 * time.Second)) {
		t.Errorf("pinned, the time over IPMI is %v", got)
	}
	l.wantRecords("pinned", s, capturedRecord, datedRecord(5, epoch.Add(10*time.Second), cardOutRecord))
	if got := r.Fetch(t, "PATCH", theManager, `{"DateTime":"2030-01-01T00:00:00Z"}`); got.Status != 204 {
		t.Errorf("a PATCH under the pin = %d %s", got.Status, got.Body)
	}
	adminWant(t, r.n, 204, "POST", "/admin/v1/pins/clear", pin+"}")
	if got := managerTime(t, r); got != "2030-01-01T02:00:00+02:00" {
		t.Errorf("the pin cleared, the manager shows %s, want the clock as set under it", got)
	}
	if _, got := tagged(t, r, "GET", "", ""); got != before {
		t.Errorf("the pin cleared, the tag is %s, want %s", got, before)
	}
}

// What a client had stored at the clock's place, at a level that shows no clock, does not outlive a move to one that does.
func TestClockOverStored(t *testing.T) {
	t.Parallel()
	const l1 = "platforms/counted/controllers/bmc/L1.yaml"
	for _, stored := range []string{"2033-01-01T00:00:00Z", "2033-01-01", "noon"} {
		for _, way := range []string{"a move", "a restore"} {
			t.Run(way+" over "+stored, func(t *testing.T) {
				t.Parallel()
				r := modelServed(t, levelRig(t, "counted", append(countedApart(), machines.Replace(l1, selLine, ""))...))
				moves := func(bundle string) {
					t.Helper()
					adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"`+bundle+`"}`)
				}
				if got := r.Fetch(t, "PATCH", theManager, `{"DateTime":"`+stored+`"}`); got.Status != 204 {
					t.Fatalf("a PATCH at a level that shows no clock = %d %s", got.Status, got.Body)
				}
				snap := snapshotOf(t, r.n)
				if !strings.Contains(snap, stored) {
					t.Fatal("the level that shows no clock stores nothing")
				}
				moves("b2")
				if way == "a restore" {
					adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snap)
				}
				if got := managerTime(t, r); got != "2026-03-04T07:06:07+02:00" {
					t.Errorf("at the level that shows the clock the manager shows %s", got)
				}
				if strings.Contains(snapshotOf(t, r.n), stored) {
					t.Error("at the level that shows the clock a snapshot has what was stored")
				}
				moves("b1")
				if got := managerTime(t, r); got != "2026-03-04T07:06:07+02:00" {
					t.Errorf("back again, the manager shows %s, want the clock and not what was stored", got)
				}
			})
		}
	}
}

// A node's clock may be where no record can say it: the controller's still reads, can be set, and is kept.
func TestClockOutOfRange(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		at   time.Time
		says int64
	}{
		"before all": {time.Date(1960, 1, 1, 0, 0, 0, 0, time.UTC), 0},
		"after all":  {time.Date(2200, 1, 1, 0, 0, 0, 0, time.UTC), 0xfffffffe},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg, clk := levelRig(t, "counted"), clock.NewDriven(c.at)
			n := servingOn(t, cfg, clk)
			r := &replay{Replay: nodetest.ReplayAt(t, n.RedfishAddr().String()), n: n, clk: clk, store: cfg.Capture}
			l := lanOf(t, r)
			s := l.Operates()
			if got := l.Time(s); got.Unix() != c.says {
				t.Errorf("the time is %v, want %v", got, time.Unix(c.says, 0).UTC())
			}
			cardPulled(t, r.n)
			if got := shownEntries(t, r); !got[len(got)-1].Created.Equal(c.at) {
				t.Errorf("an entry is dated %v, want %v", got[len(got)-1].Created, c.at)
			}
			l.SetsTime("set", s, 0, epoch)
			l.adds("a record", s, 0, "eeee02aaaaaaaa20000412406f01ffff")
			if c.at.After(epoch) { // a report's entry is never of before its capture, with a clock of the controller's or none
				snap := snapshotOf(t, n)
				l.SetsTime("set again", s, 0, epoch.Add(time.Hour))
				adminWant(t, n, 204, "POST", "/admin/v1/restore", snap)
				s = l.Operates()
			}
			if got := l.Time(s); !got.Equal(epoch) {
				t.Errorf("set, the time is %v, want %v", got, epoch)
			}
			l.wantRecords("set", s, capturedRecord, datedRecord(5, time.Unix(c.says, 0), cardOutRecord),
				datedRecord(6, epoch, "20000412406f01ffff"))
			if got := r.Fetch(t, "PATCH", theManager, `{"DateTime":"2030-01-01T00:00:00Z"}`); got.Status != 204 ||
				l.Time(s).Year() != 2030 {
				t.Errorf("a PATCH of the clock = %d %s, and the time is %v", got.Status, got.Body, l.Time(s))
			}
		})
	}
}

// A clock on a resource that another controller answers is refused, as nothing here would show it.
func TestClockRelayed(t *testing.T) {
	t.Parallel()
	const l1 = "platforms/relay/controllers/bmc/L1.yaml"
	for _, c := range []struct {
		path, body string
		want       error
	}{
		{theOnlyLAN, "    body: {Name: BMC NIC", nil},
		{"/redfish/v1/Chassis/Board_0", "    build: Chassis\n    version: v1_29_0\n    body: {Name: Board_0",
			controller.ErrClockPlace},
	} {
		cfg := levelRig(t, "relay",
			machines.Replace(l1, "capabilities:\n", "capabilities:\n  event-log: {logs: {log: {service: "+
				"/redfish/v1/Managers/1/LogServices/Log, capacity: 9, full: wrap, "+
				"entries: {note: {entryType: Oem, severity: OK, message: Note}}}}}\n"),
			machines.Replace(l1, "stated:\n", "ipmi: {sel: {log: log, clockAt: \""+c.path+"#/DateTime\"}}\nstated:\n"),
			machines.Replace("machines/relay.yaml", c.body, c.body+", "+capturedDate))
		n, started := cfg.New(t, clock.NewDriven(epoch))
		if n != nil {
			n.Close()
		}
		for what, err := range map[string]error{"a check": cfg.Check(t), "a start": started} {
			if !errors.Is(err, c.want) {
				t.Errorf("%s of a clock on %s: %v, want %v", what, c.path, err, c.want)
			}
		}
	}
}
