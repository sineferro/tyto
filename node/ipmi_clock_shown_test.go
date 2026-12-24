// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/roost/wire"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/node/nodetest"
)

const (
	countersAt = "/redfish/v1/TelemetryService/MetricReports/Counters"
	offsetForm = "2006-01-02T15:04:05-07:00"
	sessionsAt = "/redfish/v1/SessionService/Sessions"
)

// ticking gives the log's service of the counted machine a date, and its system a boot progress of before the capture.
var ticking = []machines.Change{
	machines.Replace(countedMachine, "      LogEntryType: SEL\n", "      LogEntryType: SEL\n      "+capturedDate+"\n"),
	machines.Replace(countedMachine, "      PowerState: \"On\"\n", "      PowerState: \"On\"\n"+
		"      BootProgress: {LastState: OSRunning, LastStateTime: \"2025-12-01T07:00:00Z\"}\n"),
}

// clocked is the counted machine with every date that its controller shows.
func clocked(t *testing.T, more ...machines.Change) (*replay, *lan) {
	t.Helper()
	r := modelServed(t, levelRig(t, "counted", append(ticking[:len(ticking):len(ticking)], more...)...))
	return r, lanOf(t, r)
}

func (l *lan) ahead(r *replay, by time.Duration) {
	l.t.Helper()
	l.setsTime("the clock", l.operates(), 0, r.n.clk.Now().Add(by))
}

func wantDate(t *testing.T, what string, got *wire.Response, want time.Time) {
	t.Helper()
	if date, n := wire.Get(got.Headers, "Date"); date != want.UTC().Format(http.TimeFormat) {
		t.Errorf("%s is dated %s, %v, want %v", what, date, n, want)
	}
}

func wantShown(t *testing.T, what string, r *replay, path, pointer, want string) {
	t.Helper()
	if got := servedLiteral(t, r, path, pointer); got != `"`+want+`"` {
		t.Errorf("%s, %s shows %s at %s, want %s", what, path, got, pointer, want)
	}
}

// wantStamp checks when the report's first entry is stamped.
func wantStamp(t *testing.T, what string, r *replay, want time.Time) {
	t.Helper()
	wantShown(t, what, r, countersAt, "/MetricValues/0/Timestamp", want.UTC().Format(time.RFC3339))
}

func wantReached(t *testing.T, what string, r *replay, want time.Time) {
	t.Helper()
	wantShown(t, what, r, theSystem, "/BootProgress/LastStateTime", want.UTC().Format(time.RFC3339))
}

// The Date of each answer is the controller's clock, that of the answer that sets it too, and of one that the controller refuses.
func TestClockDates(t *testing.T) {
	t.Parallel()
	r, l := clocked(t)
	dates := func(what string, want time.Time) {
		t.Helper()
		for _, c := range []struct {
			method, path string
			body         []string
			status       int
		}{
			{"GET", "/redfish/v1", nil, 200}, {"GET", theManager, nil, 200}, {"GET", theSystem, nil, 200},
			{"GET", eventsAt, nil, 200}, {"GET", "/redfish/v1/Absent", nil, 404}, {"GET", sessionsAt, nil, 200},
			{"PUT", theManager, []string{"{}"}, 405}, {"PATCH", theManager, []string{`{"Absent":1}`}, 400},
			{"PATCH", theManager, []string{`{"ServiceIdentification":"row"}`}, 204},
		} {
			got := r.Fetch(t, c.method, c.path, c.body...)
			if got.Status != c.status {
				t.Errorf("%s %s = %d %s, want %d", c.method, c.path, got.Status, got.Body, c.status)
			}
			wantDate(t, what+", the answer to "+c.method+" "+c.path, got, want)
		}
	}
	dates("at first", epoch)
	l.ahead(r, -time.Hour)
	dates("an hour behind", epoch.Add(-time.Hour))
	set := r.Fetch(t, "PATCH", theManager, `{"DateTime":"2031-01-01T00:00:00Z"}`)
	wantDate(t, "the answer to the PATCH that sets the clock", set, time.Date(2031, 1, 1, 0, 0, 0, 0, time.UTC))
}

// The date of a log's service runs with the controller's clock, in the form that it was captured in and under the same entity
// tag, also within the body of another resource, and a client's write there is refused.
func TestClockLogService(t *testing.T) {
	t.Parallel()
	r, l := clocked(t)
	var tags []string
	shows := func(what string, want time.Time) {
		t.Helper()
		wantShown(t, what, r, eventLog, "/DateTime", want.In(time.FixedZone("", 7200)).Format(offsetForm))
		tag, _ := wire.Get(r.Fetch(t, "GET", eventLog).Headers, "ETag")
		if tags = append(tags, tag); tag == "" || tag != tags[0] {
			t.Errorf("%s the service is under the tag %q, want %q", what, tag, tags[0])
		}
	}
	shows("at first", epoch)
	clockAdvanced(t, r.n, "10s")
	shows("10 s on", epoch.Add(10*time.Second))
	l.ahead(r, time.Hour)
	shows("set an hour ahead", epoch.Add(time.Hour+10*time.Second))
	if got := r.Fetch(t, "PATCH", eventLog, `{"DateTime":"2030-01-01T00:00:00Z"}`); got.Status != 405 {
		t.Errorf("a PATCH of the service = %d %s", got.Status, got.Body)
	}
	if strings.Contains(snapshotOf(t, r.n), "/DateTime") {
		t.Error("a snapshot keeps the date of the service")
	}
	const pin = `{"controller":"bmc","path":"` + eventLog + `","pointer":"/DateTime"`
	adminWant(t, r.n, 204, "POST", "/admin/v1/pins/set", pin+`,"value":"2040-01-01T00:00:00Z"}`)
	wantShown(t, "pinned", r, eventLog, "/DateTime", "2040-01-01T00:00:00Z")
}

// Where a level keeps what a client writes at the service's date, that is a setting of its own, as it was before.
func TestClockLogServiceStored(t *testing.T) {
	t.Parallel()
	r, l := clocked(t,
		machines.Replace(countedMachine, "  - path: "+eventLog+"\n    style: bmc\n    allow: GET\n",
			"  - path: "+eventLog+"\n    style: bmc\n    allow: GET, PATCH\n"),
		machines.Replace(countedSet, "resources: ["+theManager+"]", "resources: ["+theManager+", "+eventLog+"]"))
	l.ahead(r, time.Hour)
	wantShown(t, "set", r, eventLog, "/DateTime", "2026-01-01T02:00:00+02:00")
	if got := r.Fetch(t, "PATCH", eventLog, `{"DateTime":"2030-01-01T00:00:00Z"}`); got.Status != 204 {
		t.Errorf("a PATCH of the service = %d %s", got.Status, got.Body)
	}
	wantShown(t, "written", r, eventLog, "/DateTime", "2030-01-01T00:00:00Z")
	if got := l.time(l.operates()); !got.Equal(epoch.Add(time.Hour)) {
		t.Errorf("a PATCH of the service's date sets the clock to %v", got)
	}
}

// An entry of a report is refreshed when it was due before, and stamped by the clock as it then was, whatever it is set to later.
func TestClockReports(t *testing.T) {
	t.Parallel()
	r, l := clocked(t)
	last := time.Date(2026, 3, 4, 5, 6, 10, 0, time.UTC)
	clockAdvanced(t, r.n, "10s")
	l.ahead(r, time.Hour) // nothing has read the report, so that the set itself has it refreshed
	wantStamp(t, "set", r, last)
	clockAdvanced(t, r.n, "2s")
	wantStamp(t, "before it is due", r, last)
	value := servedLiteral(t, r, countersAt, "/MetricValues/0/MetricValue")
	clockAdvanced(t, r.n, "1s")
	wantStamp(t, "due", r, last.Add(time.Hour+10*time.Second))
	if got := servedLiteral(t, r, countersAt, "/MetricValues/0/MetricValue"); got == value {
		t.Errorf("due, the entry's value is %s still", got)
	}
	l.ahead(r, -48*time.Hour)
	wantStamp(t, "set back", r, last.Add(time.Hour+10*time.Second))
	clockAdvanced(t, r.n, "10s")
	wantStamp(t, "refreshed after that", r, last.Add(20*time.Second-48*time.Hour))
}

// A date that the machine holds is shown as the capture writes it there, its offset and its fraction too, when it moves as well.
func TestClockBootProgressForm(t *testing.T) {
	t.Parallel()
	for captured, layout := range map[string]string{
		"2025-12-01T15:00:00+08:00":    offsetForm,
		"2025-12-01T07:00:00+00:00":    offsetForm,
		"2025-12-01T07:00:00.250Z":     "2006-01-02T15:04:05.000Z07:00",
		"2025-12-01T01:30:00.50-05:30": "2006-01-02T15:04:05.00-07:00",
	} {
		t.Run(captured, func(t *testing.T) {
			t.Parallel()
			r, _ := clocked(t, machines.Replace(countedMachine, "2025-12-01T07:00:00Z", captured))
			wantShown(t, "as captured", r, theSystem, "/BootProgress/LastStateTime", captured)
			resetAs(t, r, "ForceOff")
			clockAdvanced(t, r.n, "10s")
			got := servedLiteral(t, r, theSystem, "/BootProgress/LastStateTime")
			at, err := time.Parse(`"`+layout+`"`, got)
			testkit.Must(t, err)
			was, err := time.Parse(time.RFC3339, captured)
			testkit.Must(t, err)
			_, offset := was.Zone()
			if want := at.In(time.FixedZone("", offset)).Format(`"` + layout + `"`); got != want || at.Before(epoch) ||
				at.After(r.n.clk.Now()) {
				t.Errorf("off, the system came to its last state at %s, want it since %v, written as %s", got, epoch, captured)
			}
		})
	}
}

// The time that the system came to its last state stays as the clock had it then.
func TestClockBootProgress(t *testing.T) {
	t.Parallel()
	r, l := clocked(t)
	resetAs(t, r, "ForceOff")
	clockAdvanced(t, r.n, "10s")
	at, err := time.Parse(`"`+time.RFC3339+`"`, servedLiteral(t, r, theSystem, "/BootProgress/LastStateTime"))
	testkit.Must(t, err)
	if at.Before(epoch) || at.After(r.n.clk.Now()) {
		t.Fatalf("off, the system came to its last state at %v", at)
	}
	l.ahead(r, time.Hour)
	wantReached(t, "set", r, at)
	l.ahead(r, 2*time.Hour)
	wantReached(t, "set again", r, at)
	snap := snapshotOf(t, r.n)

	clockAdvanced(t, r.n, "10s")
	resetAs(t, r, "On")
	clockAdvanced(t, r.n, "10m")
	booted, err := time.Parse(`"`+time.RFC3339+`"`, servedLiteral(t, r, theSystem, "/BootProgress/LastStateTime"))
	testkit.Must(t, err)
	if now := r.n.clk.Now().Add(2 * time.Hour); booted.After(now) || now.Sub(booted) > 10*time.Minute {
		t.Errorf("booted, the system came to its last state at %v, and the clock is at %v", booted, now)
	}
	l.ahead(r, 0)
	wantReached(t, "set once more", r, booted)
	adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snap)
	wantReached(t, "restored", r, at)
}

// A time is cut to the second once, as it is shown, so that a clock set between two seconds shows none of them early.
func TestClockBootProgressFraction(t *testing.T) {
	t.Parallel()
	r, l := clocked(t)
	clockAdvanced(t, r.n, "600ms")
	l.ahead(r, time.Hour) // in whole seconds, so that it is 3599.4 s ahead
	clockAdvanced(t, r.n, "200ms")
	resetAs(t, r, "ForceOff")
	clockAdvanced(t, r.n, powerDown.String())
	reached := epoch.Add(time.Hour + powerDown)
	wantReached(t, "set", r, reached)
	l.ahead(r, 2*time.Hour)
	snap := snapshotOf(t, r.n)
	l.ahead(r, 0)
	wantReached(t, "set again", r, reached)
	adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snap)
	wantReached(t, "restored", r, reached)
}

// A Task starts and ends at what the clock was then, which a set between the two shows, and the operator's list of the updates
// has the node's times.
func TestClockTasks(t *testing.T) {
	t.Parallel()
	const locked = "    busy: busy\n    lock: [writes]\n"
	const phases = "    phases: {verify: {for: 10s}, apply: {for: 90s}}\n"
	for name, c := range map[string]struct {
		phases, image    string
		started, running string // what the answer has the Task be
		ends             time.Duration
	}{
		"of an image that is taken at once":         {"", "tyto-synthetic-image-A", "Completed", "", 0},
		"of one that is refused at once":            {"", "of no name", "Exception", "", 0},
		"of one that is refused as its verify ends": {phases, "of no name", "Running", "Exception", 10 * time.Second},
		"of one that verifies":                      {phases, "tyto-synthetic-image-A", "Running", "", 0},
		"of one that locks the writes":              {locked + phases, "tyto-synthetic-image-A", "Running", "", 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := updating(t, "", machines.Replace(updateSet, "      bad-image: {now:",
				"      busy: {now: {status: 409, form: redfish, messageId: ResourceInUse}}\n      bad-image: {now:"),
				machines.Replace(updateSet, "    mismatch: unknown-image\n", "    mismatch: unknown-image\n"+c.phases),
				machines.Replace(updateSet, "ipmi: {}\n", "  event-log: {logs: {log: {service: /redfish/v1/Log, capacity: 2, "+
					"full: wrap, entries: {note: {entryType: Oem, severity: OK, message: Note}}}}}\nipmi: {sel: {log: log}}\n"),
				machines.Replace("machines/update.yaml", "      UpdateService: {",
					"      Log: {\"@odata.id\": /redfish/v1/Log}\n      UpdateService: {"),
				machines.Replace("machines/update.yaml", "\nresources:\n", "\nresources:\n"+
					"  - path: /redfish/v1/Log\n    style: bmc\n    allow: GET\n    build: LogService\n    version: v1_9_0\n"+
					"    body: {Name: Log, Entries: {\"@odata.id\": /redfish/v1/Log/Entries}}\n"+
					"  - path: /redfish/v1/Log/Entries\n    style: bmc\n    allow: GET\n"+
					"    collection: {type: LogEntryCollection, name: Entries, members: []}\n"))
			l := lanOf(t, r)
			l.ahead(r, time.Hour)
			req := r.Request("POST", "/redfish/v1/UpdateService/update", r.Extra)
			req.Headers = append(req.Headers, wire.Header{Name: "Content-Type", Value: "application/octet-stream"},
				wire.Header{Name: "Content-Length", Value: strconv.Itoa(len(c.image))})
			req.Body = strings.NewReader(c.image)
			got := r.Send(t, req)
			wantDate(t, "the answer", got, epoch.Add(time.Hour))
			type made struct {
				TaskState          string
				StartTime, EndTime time.Time
			}
			var task made
			testkit.Must(t, json.Unmarshal(got.Body, &task))
			want := made{TaskState: c.started, StartTime: epoch.Add(time.Hour)}
			if c.started != "Running" {
				want.EndTime = want.StartTime
			}
			if got.Status != 202 || task != want {
				t.Errorf("the update = %d, its Task %+v, want %+v", got.Status, task, want)
			}
			if strings.Contains(c.phases, "lock:") {
				busy := r.Fetch(t, "PATCH", theManager, "{}")
				if busy.Status != 409 {
					t.Errorf("a write during the update = %d %s", busy.Status, busy.Body)
				}
				wantDate(t, "a write that the update refuses", busy, epoch.Add(time.Hour))
				return
			}
			l.ahead(r, -time.Hour)
			at, _ := wire.Get(got.Headers, "Location")
			if c.running != "" {
				clockAdvanced(t, r.n, c.ends.String())
				want.TaskState, want.EndTime = c.running, epoch.Add(c.ends-time.Hour)
			}
			read := r.Fetch(t, "GET", at)
			task = made{}
			testkit.Must(t, json.Unmarshal(read.Body, &task))
			if task != want {
				t.Errorf("after the clock is set back the Task is %+v, want %+v", task, want)
			}
			wantDate(t, "the Task", read, epoch.Add(c.ends-time.Hour))
			if want.EndTime.IsZero() {
				return
			}
			var updates struct {
				Runs []struct{ Started, Ended time.Time }
			}
			testkit.Must(t, json.Unmarshal([]byte(nodetest.AdminRead(t, r.n, "/admin/v1/updates")), &updates))
			if us := updates.Runs; len(us) != 1 || !us[0].Started.Equal(epoch) || !us[0].Ended.Equal(epoch.Add(c.ends)) {
				t.Errorf("the updates are %+v, want one from %v to %v", updates, epoch, epoch.Add(c.ends))
			}
		})
	}
}

// What only times things is none of the clock's: no session ends, no boot does, and what the simulator tells of itself is as the
// node has it.
func TestClockMeasuresNothing(t *testing.T) {
	t.Parallel()
	for name, by := range map[string]time.Duration{"ahead": 100000 * time.Hour, "behind": -100000 * time.Hour} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, l := clocked(t)
			none := *r
			none.Account.UserName = ""
			login := none.Fetch(t, "POST", sessionsAt,
				`{"UserName":"`+replayAccount.UserName+`","Password":"`+replayAccount.Password+`"}`)
			token, _ := wire.Get(login.Headers, "X-Auth-Token")
			s := l.operates()
			l.setsTime("the clock", s, 0, r.n.clk.Now().Add(by))
			if got := tokenStatus(t, r.n, token); got != 200 {
				t.Errorf("a read in the session of before = %d", got)
			}
			l.time(s)
			var log []controller.LogEntry
			testkit.Must(t, json.Unmarshal([]byte(nodetest.AdminRead(t, r.n, "/admin/v1/requests")), &log))
			if n := len(log); n == 0 || !log[n-1].At.Equal(epoch) {
				t.Errorf("the requests are %+v, want the last at %v", log, epoch)
			}
			adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`)
			testkit.Must(t, r.n.clk.Advance(r.n.model.bootTime("bmc")-time.Second))
			if !r.n.current().Down() {
				t.Error("a second before its boot ends the controller is up")
			}
			wantDate(t, "its not-ready answer", r.Fetch(t, "PATCH", theManager, `{"ServiceIdentification":"a"}`),
				r.n.clk.Now().Add(by))
			testkit.Must(t, r.n.clk.Advance(time.Second))
			if r.n.current().Down() {
				t.Error("its boot ended, the controller is down")
			}
		})
	}
}

// A snapshot keeps the stamps beside the clock, on a node whose own clock is another too. One of before the stamps were kept
// loads, and one of a controller whose clock was never set is as it always was.
func TestClockRestored(t *testing.T) {
	t.Parallel()
	r, l := clocked(t)
	clockAdvanced(t, r.n, "10s")
	if snap := snapshotOf(t, r.n); strings.Contains(snap, `"shown"`) || strings.Contains(snap, `"dated"`) {
		t.Errorf("with the clock never set the snapshot has stamps of it: %s", snap)
	}
	l.ahead(r, time.Hour)
	clockAdvanced(t, r.n, "10s")
	stamp := time.Date(2026, 3, 4, 6, 6, 20, 0, time.UTC)
	wantStamp(t, "refreshed", r, stamp)
	snap := snapshotOf(t, r.n)
	l.ahead(r, 5*time.Hour)
	adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snap)
	wantStamp(t, "restored", r, stamp)
	const kept = `,"shown":"2026-03-04T06:06:20Z"`
	if strings.Count(snap, kept) != 4 {
		t.Fatalf("the snapshot does not hold the stamp of each of the 4 entries: %s", snap)
	}
	adminWant(t, r.n, 400, "POST", "/admin/v1/restore", strings.Replace(snap, kept, `,"shown":"noon"`, 1))
	adminWant(t, r.n, 204, "POST", "/admin/v1/restore", strings.ReplaceAll(snap, kept, ""))
	wantStamp(t, "restored from before", r, stamp.Add(-time.Hour))
	if got := l.time(l.operates()); !got.Equal(epoch.Add(time.Hour + 20*time.Second)) {
		t.Errorf("restored from before, the clock is at %v", got)
	}

	clk := clock.NewDriven(epoch.Add(-24 * time.Hour))
	cfg := levelRig(t, "counted", ticking...)
	early := &replay{Replay: nodetest.Replay{Account: replayAccount}, n: servingOn(t, cfg, clk), clk: clk, store: cfg.Capture}
	early.Client = wireClient(t, early.n.RedfishAddr().String())
	adminWant(t, early.n, 204, "POST", "/admin/v1/restore", snap)
	wantStamp(t, "on an earlier node", early, stamp)
	lanOf(t, early).ahead(early, 3*time.Hour)
	wantStamp(t, "on an earlier node, set", early, stamp)
	clockAdvanced(t, early.n, "10s")
	wantStamp(t, "on an earlier node, refreshed", early, time.Date(2026, 3, 3, 8, 6, 10, 0, time.UTC))
}

// A stale Redfish service shows each time as it stood, and dates its answers by the clock as it is.
func TestClockStaleDates(t *testing.T) {
	t.Parallel()
	r, l := clocked(t, machines.Replace(countedSet, "\nipmi:\n", "\n  surface-life: {redfish: {restart: 30s}}\nipmi:\n"))
	resetAs(t, r, "ForceOff")
	clockAdvanced(t, r.n, "10s")
	l.ahead(r, time.Hour)
	clockAdvanced(t, r.n, "10s")
	before := map[string]string{}
	for path, pointer := range map[string]string{eventLog: "/DateTime", theSystem: "/BootProgress/LastStateTime",
		countersAt: "/MetricValues/0/Timestamp", theManager: "/DateTime"} {
		before[path+"#"+pointer] = servedLiteral(t, r, path, pointer)
	}
	adminWant(t, r.n, 204, "POST", "/admin/v1/surface/set", `{"controller":"bmc","surface":"redfish","state":"stale"}`)
	resetAs(t, r, "On")
	clockAdvanced(t, r.n, "10s")
	l.ahead(r, 5*time.Hour)
	for at, want := range before {
		path, pointer, _ := strings.Cut(at, "#")
		if got := servedLiteral(t, r, path, pointer); got != want {
			t.Errorf("stale, %s shows %s, want %s", at, got, want)
		}
		wantDate(t, "stale, "+path, r.Fetch(t, "GET", path), r.n.clk.Now().Add(5*time.Hour))
	}
}

// Two controllers of one machine keep clocks of their own. A set of the BMC's moves the Date of what it relays, which it sends,
// less what that answer runs behind, and none of the times that the other controller's resources tell, be it relayed or inlined
// by the BMC.
func TestClockOfEachController(t *testing.T) {
	t.Parallel()
	const (
		far   = "/redfish/v1/Managers/Far_0"
		notes = far + "/LogServices/Notes"
		sets  = "platforms/pair/controllers/"

		farSystem = "/redfish/v1/Systems/Far_0"
	)
	service := func(path, style, date string) string {
		when := ""
		if style == "far" {
			when = "    when: [\"!dark-far\"]\n"
		}
		return "  - path: " + path + "\n" + when + "    style: " + style + "\n    allow: GET\n    build: LogService\n" +
			"    version: v1_9_0\n    body: {Name: Log, " + date + ", Entries: {\"@odata.id\": " + path + "/Entries}}\n" +
			"  - path: " + path + "/Entries\n" + when + "    style: " + style + "\n    allow: GET\n" +
			"    collection: {type: LogEntryCollection, name: Entries, members: []}\n"
	}
	log := func(name, path string) string {
		return "  event-log: {logs: {" + name + ": {service: " + path + ", capacity: 9, full: wrap, " +
			"entries: {note: {entryType: Oem, severity: OK, message: Note}}}}}\n"
	}
	const own = "/redfish/v1/Managers/1/LogServices/Own"
	r := modelServed(t, levelRig(t, "pair",
		machines.Replace("machines/pair.yaml", "    body: {Name: Far_0, ManagerType: BMC, FirmwareVersion: FAR-L1}\n",
			"    body: {Name: Far_0, ManagerType: BMC, FirmwareVersion: FAR-L1, LogServices: {Members: [{\"@odata.id\": "+
				notes+"}]}}\n"+service(notes, "far", capturedDate)+service(own, "bmc", capturedDate)),
		machines.Replace("machines/pair.yaml", "ManagerType: BMC, FirmwareVersion: \"1.0\"}",
			"ManagerType: BMC, FirmwareVersion: \"1.0\", "+capturedDate+", LogServices: {Members: "+
				"[{\"@odata.id\": "+own+"}, {\"@odata.id\": "+notes+"}]}}"),
		machines.Replace("machines/pair.yaml", "      Name: Far_0\n",
			"      Name: Far_0\n      BootProgress: {LastState: OSRunning, LastStateTime: \"2025-12-01T07:00:00Z\"}\n"),
		machines.Replace("families/pair.yaml", "  writes:\n    precondition",
			"  queries:\n    expand: {\"\": {value: {levels: 1}, from: manual}}\n  writes:\n    precondition"),
		machines.Replace(sets+"bmc/L1.yaml", "  reset: {}\n", "  reset: {}\n  surface-life: {redfish: {restart: 30s}}\n"+
			log("own", own)),
		machines.Replace(sets+"bmc/L1.yaml", "stated:\n",
			"ipmi: {sel: {log: own, clockAt: \"/redfish/v1/Managers/1#/DateTime\"}}\nstated:\n"),
		machines.Replace(sets+"far/L1.yaml", "stated:\n", "capabilities:\n"+log("notes", notes)+
			"stated:\n  - {at: \""+farSystem+"#/PowerState\", source: host.power, shared: true}\n")))
	l := lanOf(t, r)
	l.ahead(r, time.Hour)
	for _, c := range []struct{ controller, log string }{{"bmc", "own"}, {"far", "notes"}} {
		adminWant(t, r.n, 204, "POST", "/admin/v1/controller/log",
			`{"controller":"`+c.controller+`","log":"`+c.log+`","entry":"note"}`)
	}
	for path, want := range map[string]struct{ clock, date time.Time }{
		own:   {epoch.Add(time.Hour), epoch.Add(time.Hour)},
		notes: {epoch, epoch.Add(time.Hour - 5*time.Second)},
	} {
		shown := want.clock.In(time.FixedZone("", 7200)).Format(offsetForm)
		wantShown(t, "the BMC's clock set", r, path, "/DateTime", shown)
		wantShown(t, "the BMC's clock set", r, path+"/Entries/1", "/Created", shown)
		wantDate(t, path, r.Fetch(t, "GET", path), want.date)
		wantDate(t, "a miss below "+path, r.Fetch(t, "GET", path+"/Absent"), want.date)
	}

	resetAs(t, r, "ForceOff")
	clockAdvanced(t, r.n, powerDown.String())
	same := func() {
		t.Helper()
		for path, held := range map[string][]string{"/redfish/v1/Managers/1?$expand=.": {own, notes},
			"/redfish/v1/Systems?$expand=.": {farSystem}} {
			whole := r.Fetch(t, "GET", path)
			for _, at := range held {
				if one := string(r.Fetch(t, "GET", at).Body); !strings.Contains(string(whole.Body), strings.TrimSpace(one)) {
					t.Errorf("%s = %d %s, which does not hold %s as that is read, %s", path, whole.Status, whole.Body, at, one)
				}
			}
		}
	}
	same()
	adminWant(t, r.n, 204, "POST", "/admin/v1/surface/set", `{"controller":"bmc","surface":"redfish","state":"stale"}`)
	clockAdvanced(t, r.n, "10s")
	same()
	wantShown(t, "stale", r, farSystem, "/BootProgress/LastStateTime", epoch.Add(powerDown).UTC().Format(time.RFC3339))
}

// An answer tells one time, whoever sets the clock as it is made.
func TestClockOneReading(t *testing.T) {
	t.Parallel()
	r, _ := clocked(t)
	table := r.n.current().IPMITable(t.Context(), func() error { return nil })
	stop, done := make(chan struct{}), make(chan error, 1)
	go func() {
		for n := 0; ; n++ {
			select {
			case <-stop:
				done <- nil
				return
			default:
				if err := table.SetClock(epoch.Add(time.Duration(n%2) * time.Hour)); err != nil {
					done <- err
					return
				}
			}
		}
	}()
	defer func() {
		close(stop)
		testkit.Must(t, <-done)
	}()
	for range 300 {
		got := r.Fetch(t, "GET", theManager)
		var body struct{ DateTime time.Time }
		testkit.Must(t, json.Unmarshal(got.Body, &body))
		if date, _ := wire.Get(got.Headers, "Date"); date != body.DateTime.UTC().Format(http.TimeFormat) {
			t.Fatalf("an answer of %s tells %v", date, body.DateTime)
		}
	}
}
