// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/ipmi/sel"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller/ipmitable"
	"github.com/sineferro/tyto/controller/update"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/null"
)

// logCapture is a capture of two logs, one of the entries given and one empty, and of a manager that has a clock. An entry is
// its id and its body, and one whose body is empty is a resource that the capture has an error for.
func logCapture(entries [][2]string) tree {
	const log, other = "/log/Entries", "/other/Entries"
	ok := func(body string) Resource { return Resource{Status: 200, Body: []byte(body)} }
	out := tree{"/log": ok(`{"DateTime":"2026-01-01T00:00:00\u002b02:00"}`), other: ok(`{"Members":[]}`),
		"/m": ok(`{"DateTime":"2026-01-01T00:00:00\u002B02:00"}`)}
	var members []string
	for _, e := range entries {
		at := log + "/" + e[0]
		members = append(members, `{"@odata.id":"`+at+`"}`)
		if out[at] = ok(e[1]); e[1] == "" {
			out[at] = Resource{Status: 500, Body: []byte(wholeEntry)}
		}
	}
	out[log] = ok(`{"Members":[` + strings.Join(members, ",") + `]}`)
	return out
}

// logKeeper is a controller whose system event log starts with the entries given and holds so many, and which has another log.
// Both append "cleared" as they are cleared, and the first "noted", which is no record, by an act.
func logKeeper(t *testing.T, capacity int, entries ...[2]string) (*Sim, IPMITable, *clock.Driven) {
	t.Helper()
	return logKeeperAt(t, time.Unix(2000, 0), capacity, entries...)
}

func logKeeperAt(t *testing.T, now time.Time, capacity int, entries ...[2]string) (*Sim, IPMITable, *clock.Driven) {
	t.Helper()
	cleared := platform.LogEntry{On: []platform.LogTrigger{{Event: platform.LogCleared}}, EntryType: "SEL", Severity: "OK",
		Event: &platform.LogEvent{Generator: "0x0020", SensorType: "Event Logging Disabled"}}
	model := platform.LogModel{Capacity: capacity, Full: "wrap",
		Entries: map[string]platform.LogEntry{"cleared": cleared, "noted": {EntryType: "Oem", Severity: "OK"}}}
	clk := clock.NewDriven(now)
	s, err := New(logCapture(entries), testErrs, null.New(clk), clk,
		WithSessions(Sessions{Seed: []byte("log"), Profile: logRules}),
		WithIPMI(IPMISettings{SEL: SEL{Log: "log", ClockAt: Place{"/m", "/DateTime"}}}),
		WithWrites(Writes{Forms: writeForms(), Logs: []EventLog{{"log", "/log", "/log/Entries", model},
			{"other", "/other", "/other/Entries", model}}}), WithBootTime("bmc", 0))
	testkit.Must(t, err)
	return s, IPMITable{s: s, ctx: t.Context(), may: func() error { return nil }}, clk
}

// told is each record of the log by its id and the seconds of its time, oldest first, then the same of the last one, and the
// seconds that the last one was added at.
func told(i IPMITable) string {
	log := i.EventLog()
	of := func(r sel.Record) string { at, _ := r.Time(); return fmt.Sprintf("%d@%d", r.ID(), at.Unix()) }
	var out []string
	for id, more := ipmitable.FirstEvent, true; more && id != ipmitable.LastEvent; {
		var r sel.Record
		if r, id, more = log.Entry(id); more {
			out = append(out, of(r))
		}
	}
	last := "none"
	if r, _, ok := log.Entry(ipmitable.LastEvent); ok {
		last = of(r)
	}
	return fmt.Sprintf("%s; last %s, added %d", strings.Join(out, " "), last, log.Info().Added.Unix())
}

// entryAt is a captured entry of a record whose time is so many seconds of the epoch.
func entryAt(id string, second int) [2]string {
	return [2]string{id, strings.Replace(wholeEntry, "02:00:05", fmt.Sprintf("02:00:%02d", second), 1)}
}

func TestCapturedLog(t *testing.T) {
	t.Parallel()
	const none = "; last none, added -62135596800"
	plain := func(id string) [2]string { return [2]string{id, `{"EntryType":"Event"}`} }
	for _, c := range []struct {
		name     string
		capacity int
		entries  [][2]string
		want     string
	}{
		{"oldest first", 8, [][2]string{entryAt("1", 10), entryAt("2", 20)}, "1@10 2@20; last 2@20, added 20"},
		{"newest first", 8, [][2]string{entryAt("10", 30), entryAt("9", 20), entryAt("2", 10)},
			"2@10 9@20 10@30; last 10@30, added 30"},
		{"newest first, more than it holds", 2, [][2]string{entryAt("3", 30), entryAt("2", 20), entryAt("1", 10)},
			"2@20 3@30; last 3@30, added 30"},
		{"the newest no record", 8, [][2]string{entryAt("1", 10), plain("2")}, "1@10; last 1@10, added 10"},
		{"two of one record id", 8, [][2]string{entryAt("1", 10), entryAt("65535", 20)}, "1@20; last 1@20, added 20"},
		{"an id that is no number", 8, [][2]string{entryAt("1", 10), entryAt("b", 20)}, "1@10; last 1@10, added 10"},
		{"an id past every number", 8, [][2]string{entryAt("1", 10), entryAt("99999999999999999999", 20)},
			"1@10; last 1@10, added 10"},
		{"an answer of an error", 8, [][2]string{entryAt("1", 10), {"2", ""}}, "1@10; last 1@10, added 10"},
		{"no record at all", 8, [][2]string{plain("1")}, none},
	} {
		_, i, _ := logKeeper(t, c.capacity, c.entries...)
		if got := told(i); got != c.want {
			t.Errorf("%s: the log tells %q, want %q", c.name, got, c.want)
		}
	}
}

// A log captured newest first answers Redfish as captured until it grows, and drops its oldest as a ring.
func TestCapturedNewestFirst(t *testing.T) {
	t.Parallel()
	s, i, _ := logKeeper(t, 3, entryAt("3", 30), entryAt("2", 20), entryAt("1", 10))
	listed := func() string {
		body := s.Answer(t.Context(), &Request{Method: http.MethodGet, Path: "/log/Entries"}, Live(s.m.View())).Body
		var ids []string
		for _, item := range memberItems(body) {
			ids = append(ids, lastSegment(memberID(item)))
		}
		return strings.Join(ids, " ")
	}
	if got := listed(); got != "3 2 1" {
		t.Errorf("before it grows the entries are %s, want them as captured", got)
	}
	r := sel.Event{SensorType: 4}.Record()
	for _, want := range []struct{ listed, told string }{
		{"2 3 4", "2@20 3@30 4@2000; last 4@2000, added 2000"}, {"3 4 5", "3@30 4@2000 5@2000; last 5@2000, added 2000"},
	} {
		if _, err := i.AddRecord(r); err != nil {
			t.Fatal(err)
		}
		if got := listed(); got != want.listed {
			t.Errorf("grown, the entries are %s, want %s", got, want.listed)
		}
		if got := told(i); got != want.told {
			t.Errorf("grown, the log tells %q, want %q", got, want.told)
		}
	}
	log := i.EventLog()
	if _, _, ok := log.Entry(2); ok {
		t.Error("the log has a record that the ring dropped")
	}
	if r, next, ok := log.Entry(3); !ok || next != 4 || r.ID() != 3 {
		t.Errorf("the captured record that is left is %x, before %d, %v", r, next, ok)
	}
}

// An entry that is no record is neither the last of IPMI's nor what it was last added to at.
func TestNoRecordAdded(t *testing.T) {
	t.Parallel()
	s, i, _ := logKeeper(t, 8, entryAt("1", 10))
	testkit.Must(t, s.AppendLog("log", "noted"))
	if got := told(i); got != "1@10; last 1@10, added 10" {
		t.Errorf("with a note added the log tells %q", got)
	}
	d := s.Save()
	d.Logs[0].Entries[0] = AppendedEntry{ID: 2, At: time.Unix(60, 0), Record: &sel.Record{2: 2}}
	d.Logs[0].History = &LogHistory{Added: time.Unix(70, 0)} // of one that the log has since let go of
	testkit.Must(t, s.Restore(d))
	if got := told(i); !strings.HasSuffix(got, ", added 70") {
		t.Errorf("restored with a history the log tells %q", got)
	}
	d.Logs[0].Entries[0] = AppendedEntry{ID: 2, Entry: "noted", At: time.Unix(60, 0)}
	d.Logs[0].History = nil // as of a level where the log is not IPMI's
	testkit.Must(t, s.Restore(d))
	if got := told(i); got != "1@10; last 1@10, added 10" {
		t.Errorf("restored with no history the log tells %q", got)
	}
}

// A clear appends its entry to the cleared log alone, over either surface.
func TestClearedAlone(t *testing.T) {
	t.Parallel()
	for name, clears := range map[string]func(s *Sim, i IPMITable) error{
		"Redfish": func(s *Sim, _ IPMITable) error { s.book.clear("/log"); return nil },
		"IPMI":    func(_ *Sim, i IPMITable) error { return i.ClearLog() },
	} {
		s, i, _ := logKeeper(t, 8, entryAt("1", 10))
		testkit.Must(t, clears(s, i))
		if got, other := told(i), len(s.book.logs[1].added); got != "2@2000; last 2@2000, added 2000" || other != 0 {
			t.Errorf("cleared over %s the log tells %q, and the other log has %d entries", name, got, other)
		}
	}
}

// Each write of the log and of the clock passes the same gates, one of a record that the log does not keep too: what a lockdown
// or an update's lock stops, or whoever has lost their standing asks for, changes nothing.
func TestLogGates(t *testing.T) {
	t.Parallel()
	writes := map[string]func(i IPMITable) error{
		"an event":       func(i IPMITable) error { _, err := i.AddRecord(sel.Event{SensorType: 4}.Record()); return err },
		"another record": IPMITable.DropRecord,
		"a clear":        IPMITable.ClearLog,
		"a time":         func(i IPMITable) error { return i.SetClock(time.Unix(5000, 0)) },
		"no time":        func(i IPMITable) error { return i.SetClock(time.Time{}) },
	}
	const before = "1@10; last 1@10, added 10"
	for gate, c := range map[string]struct {
		shut func(s *Sim, i *IPMITable)
		want error
	}{
		"a lockdown": {func(s *Sim, _ *IPMITable) { s.locked = true }, ipmitable.ErrState},
		"an update's lock": {func(s *Sim, _ *IPMITable) {
			s.writeRules.Update = &update.Config{Ledger: update.NewLedger(), Busy: "busy",
				Phases: &update.Phases{LockWrites: true, Verify: update.PhaseTime{For: time.Hour}},
				Refusals: map[string]update.Refusal{"busy": {Now: &profile.Refusal{Status: 409, Form: profile.Empty}},
					"bad": {Task: &update.TaskEnd{Phase: update.PhaseVerify}}}}
			s.updates = s.newUpdates(s.writeRules.Update)
			now := s.clk.Now()
			s.updates.RefuseInPhases(s.updates.Begin("push", now), update.Judgement{Refusal: "bad"}, now)
		}, ipmitable.ErrBusy},
		"its standing": {func(_ *Sim, i *IPMITable) { i.may = func() error { return ipmitable.ErrLevel } }, ipmitable.ErrLevel},
	} {
		s, i, _ := logKeeper(t, 8, entryAt("1", 10))
		c.shut(s, &i)
		for write, run := range writes {
			if err := run(i); !errors.Is(err, c.want) {
				t.Errorf("%s: %s: %v, want %v", gate, write, err, c.want)
			}
			if got := told(i); got != before || i.Clock().Unix() != 2000 {
				t.Errorf("%s: after %s the log tells %q and the clock %v", gate, write, got, i.Clock())
			}
		}
	}
}

// A record that the log does not keep needs no room in it and takes none.
func TestRecordDropped(t *testing.T) {
	t.Parallel()
	s, i, _ := logKeeper(t, 1, entryAt("1", 10))
	s.book.logs[0].Model.Full = "stop"
	if err := i.DropRecord(); err != nil {
		t.Errorf("a record dropped: %v", err)
	}
	if got := told(i); got != "1@10; last 1@10, added 10" || i.EventLog().Info().Overflow {
		t.Errorf("after a record dropped the log tells %q, %+v", got, i.EventLog().Info())
	}
}

// The log tells of an event that it dropped as it was full, until it is cleared. One that wraps drops none.
func TestLogOverflow(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		full string
		want bool
	}{{"stop", true}, {"wrap", false}} {
		s, i, _ := logKeeper(t, 1)
		s.book.logs[0].Model.Full = c.full
		for n, want := range []bool{false, c.want} {
			_ = s.AppendLog("log", "noted") // refused by a full log that stops
			if got := i.EventLog().Info().Overflow; got != want {
				t.Errorf("full: %s: with %d events told of, the log says it overflowed: %v, want %v", c.full, n+1, got, want)
			}
		}
		testkit.Must(t, i.ClearLog())
		if i.EventLog().Info().Overflow {
			t.Errorf("full: %s: a cleared log says it overflowed", c.full)
		}
	}
}

// A record that a client adds is sent to a subscriber, dated on the controller's clock and under a message's id, which DMTF
// has in every event.
func TestRecordSent(t *testing.T) {
	t.Parallel()
	s, i, clk := logKeeper(t, 8)
	sub := &subscription{queue: make(chan []byte, 2)}
	s.book.sent = &sender{clk: clk, subs: []*subscription{sub}}
	testkit.Must(t, i.SetClock(time.Unix(5000, 0)))
	for _, kind := range []uint8{4, 0xc1} {
		if _, err := i.AddRecord(sel.Event{SensorType: kind, EventType: 1, Data: [3]byte{2}}.Record()); err != nil {
			t.Fatal(err)
		}
	}
	for n, want := range []string{"Fan: Lower Critical - going low", "0xc1: Lower Critical - going low"} {
		if len(sub.queue) == 0 {
			t.Fatalf("the subscriber was sent %d events, want 2", n)
		}
		var got struct {
			Events []struct {
				MessageID         string `json:"MessageId"`
				Severity, Message string
				EventTimestamp    string
				OriginOfCondition map[string]string
			}
		}
		if err := json.Unmarshal(<-sub.queue, &got); err != nil || len(got.Events) != 1 {
			t.Fatalf("the event is %+v, %v", got, err)
		}
		if e := got.Events[0]; e.MessageID != "ResourceEvent.1.0.ResourceCreated" || e.Severity != "OK" || e.Message != want ||
			e.EventTimestamp != "1970-01-01T03:23:20+02:00" ||
			e.OriginOfCondition["@odata.id"] != "/log/Entries/"+strconv.Itoa(n+1) {
			t.Errorf("the event tells %+v", e)
		}
	}
}

// A time set is that time until a second of it has gone by, wherever in a second the node's clock is.
func TestClockSetOnTheSecond(t *testing.T) {
	t.Parallel()
	s, i, clk := logKeeper(t, 8)
	clk.Advance(700 * time.Millisecond)
	testkit.Must(t, i.SetClock(time.Unix(5000, 0)))
	for _, step := range []struct {
		by   time.Duration
		want int64
	}{{0, 5000}, {999 * time.Millisecond, 5000}, {time.Millisecond, 5001}} {
		clk.Advance(step.by)
		if got := i.Clock().Unix(); got != step.want {
			t.Errorf("%v on, the clock says %d, want %d", step.by, got, step.want)
		}
	}
	// The capture's date has an escape, which is nothing of its form.
	body := s.Answer(t.Context(), &Request{Method: http.MethodGet, Path: "/m"}, Live(s.m.View())).Body
	if got, want := string(body), `{"DateTime":"1970-01-01T03:23:21+02:00"}`; got != want {
		t.Errorf("the manager is %s, want %s", got, want)
	}
}

// A clock that was set is restored wherever the node's is, and however far from it.
func TestClockRestored(t *testing.T) {
	t.Parallel()
	for _, now := range []time.Time{time.Date(1890, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2250, 1, 1, 0, 0, 0, 0, time.UTC)} {
		s, i, _ := logKeeperAt(t, now, 8)
		for _, at := range []time.Time{time.Unix(0, 0), time.Unix(0xfffffffe, 0)} {
			testkit.Must(t, i.SetClock(at))
			d := s.Save()
			testkit.Must(t, i.SetClock(time.Unix(5000, 0)))
			testkit.Must(t, s.Restore(d))
			if got := i.Clock(); !got.Equal(at) {
				t.Errorf("on a node at %v the clock set to %v is restored as %v", now, at, got)
			}
		}
	}
}

// Whether NTP is on is a setting, and no place that something else shows a value at says so, since nothing would synchronise the
// clock as that changed.
func TestNTPPlaceFree(t *testing.T) {
	t.Parallel()
	src, at := logCapture(nil), Place{"/m", "/On"}
	src["/m"] = Resource{Status: 200, Body: []byte(`{"On":true}`)}
	clk := clock.NewDriven(time.Unix(2000, 0))
	for _, claimed := range [][]Place{nil, {at}} {
		_, err := New(src, testErrs, null.New(clk), clk,
			WithSessions(Sessions{Seed: []byte("log"), Profile: logRules}),
			WithIPMI(IPMISettings{SEL: SEL{Log: "log", NTPAt: at}}),
			WithWrites(Writes{Forms: writeForms(), Claimed: claimed, Logs: []EventLog{{"log", "/log", "/log/Entries",
				platform.LogModel{Capacity: 8, Full: "wrap"}}}}), WithBootTime("bmc", 0))
		if refused := errors.Is(err, ErrNTPPlace); refused != (claimed != nil) || !refused && err != nil {
			t.Errorf("with the places %v claimed: %v", claimed, err)
		}
	}
}

func TestStamped(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 3, 4, 5, 6, 7, 250_000_000, time.UTC)
	for lit, want := range map[string]string{
		`"2026-01-01T00:00:00Z"`:             `"2026-03-04T05:06:07Z"`,
		`"2026-01-01T00:00:00.000+02:00"`:    `"2026-03-04T07:06:07.250+02:00"`,
		`"2026-01-01T00:00:00\u002b02:00"`:   `"2026-03-04T07:06:07+02:00"`,
		`"\u0032026-01-01T00:00:00.0\u005a"`: `"2026-03-04T05:06:07.2Z"`,
		`"2026-01-01"`:                       "",
		`"2026-01-01T00:00:00`:               "",
		`null`:                               "",
	} {
		if got, ok := stamped([]byte(lit), at); string(got) != want || ok != (want != "") {
			t.Errorf("as %s was the date is %s, %v, want %s", lit, got, ok, want)
		}
	}
}

// FuzzStamped holds a date that is written as another was to a JSON string of that instant, to the second.
func FuzzStamped(f *testing.F) {
	for _, lit := range []string{`"2026-01-01T00:00:00Z"`, `"2026-01-01T00:00:00.000-07:00"`, `"2026-01-01T00:00:00\u002b02:00"`,
		`"2026-01-01"`, `null`, `"`} {
		f.Add([]byte(lit), int64(1_000_000_007))
	}
	f.Fuzz(func(t *testing.T, lit []byte, second int64) {
		at := time.Unix(second&0xffffffff, 0)
		out, ok := stamped(lit, at)
		if _, _, dated := dateIn(lit); dated != ok {
			t.Fatalf("%q is a date: %v, and one is written as it was: %v", lit, dated, ok)
		}
		if _, got, dated := dateIn(out); ok && (!dated || !got.Equal(at)) {
			t.Fatalf("%v as %q was is %q", at, lit, out)
		}
	})
}

// wholeEntry is a captured entry that gives all of a record, its event of 1 January 1970.
const wholeEntry = `{"EntryType":"SEL","Created":"1970-01-01T02:00:05+02:00","GeneratorId":"0x0120","SensorType":"Fan",` +
	`"SensorNumber":255,"MessageId":"0x81A1b2c3"}`

func TestRecordOf(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, was, now, want string }{
		{"a whole one", "", "", "0000020500000020010404ff81a1b2c3"},
		{"an OEM's sensor", `"Fan"`, `"OEM","OemSensorType":"0xc1"`, "00000205000000200104c1ff81a1b2c3"},
		{"a sensor by its code", `"Fan"`, `"0x23"`, "0000020500000020010423ff81a1b2c3"},
		{"an assertion", "0x81", "0x6f", "0000020500000020010404ff6fa1b2c3"},
		{"a date before all", "1970", "1960", "0000020000000020010404ff81a1b2c3"},

		{"another type", `"SEL"`, `"Event"`, ""},
		{"no date", `"1970-01-01T02:00:05+02:00"`, `"today"`, ""},
		{"no generator", `"GeneratorId":"0x0120",`, "", ""},
		{"a generator of one byte", "0x0120", "0x20", ""},
		{"a sensor of no type", `"Fan"`, `"Door"`, ""},
		{"an OEM's of no type", `"Fan"`, `"OEM"`, ""},
		{"no sensor number", `"SensorNumber":255,`, "", ""},
		{"a sensor number too high", "255", "256", ""},
		{"a message of a registry", "0x81A1b2c3", "Synth.1.0.FanFailed", ""},
		{"no object", wholeEntry, `[]`, ""},
		{"a name of another case", `"SensorNumber"`, `"sensornumber"`, ""},
		{"a name twice", `"SensorNumber":255,`, `"SensorNumber":255,"SensorNumber":1,`, ""},
	} {
		r, ok := recordOf([]byte(strings.Replace(wholeEntry, c.was, c.now, 1)))
		if got := hex.EncodeToString(r[:]); ok != (c.want != "") || ok && got != c.want {
			t.Errorf("%s is the record %s, %v, want %q", c.name, got, ok, c.want)
		}
	}
}

// FuzzRecordOf holds what a captured entry gives to a record of an event, whose fields are the entry's.
func FuzzRecordOf(f *testing.F) {
	f.Add([]byte(wholeEntry))
	f.Add([]byte(`{"EntryType":"SEL","SensorType":"OEM","OemSensorType":"0xC1","SensorNumber":0}`))
	f.Fuzz(func(t *testing.T, body []byte) {
		r, ok := recordOf(body)
		if !ok {
			return
		}
		at, dated := r.Time()
		if !r.OfEvent() || !dated || r.ID() != 0 || r.Event().Record().Logged(0, at) != r {
			t.Errorf("%q is the record %x", body, r)
		}
	})
}

// beforeTheLog is a controller whose machine did something at at that its log, which is the system event log, has yet to take.
func beforeTheLog(at time.Time) *Sim {
	model := platform.LogModel{Capacity: 8, Full: "wrap", Entries: map[string]platform.LogEntry{
		"out": {Event: &platform.LogEvent{Generator: "0x0020", SensorType: "Temperature", Direction: "assert"}}}}
	g := &grown{EventLog: EventLog{Name: "log", Service: "/log", Model: model}, next: 1, sel: &recorded{}}
	clk := clock.NewDriven(at.Add(time.Minute))
	out := machine.Batch{At: at, Events: []machine.Event{{Seq: 1, Change: stood("out", "f:p.absent", "")}}}
	m := &history{batches: []machine.Batch{out}, whole: true}
	own := &wallClock{}
	return &Sim{writeRules: &Writes{}, m: m, clk: clk, clock: own, shows: shownClock{at: Place{"/m", "/DateTime"}},
		book: &logbook{m: m, clk: clk, clock: own, logs: []*grown{g}, seen: seenIn("log", model)}}
}

// A command finds what the machine did before it in the log, whether or not the log has followed it there, and what it
// changes comes after that.
func TestLogCommandsCatchUp(t *testing.T) {
	t.Parallel()
	at := time.Unix(1000, 0)
	for name, run := range map[string]func(i IPMITable) error{
		"a read":               func(i IPMITable) error { i.EventLog(); return nil },
		"a clock set":          func(i IPMITable) error { return i.SetClock(at.Add(time.Hour)) },
		"a clock synchronised": func(i IPMITable) error { i.s.synchronise(); return nil },
		"a clock patched": func(i IPMITable) error {
			if left := i.s.setsClock([]StoredValue{{i.s.shows.at, json.RawMessage(`"1980-01-01T00:00:00Z"`)}}); len(left) != 0 {
				return ErrClockPlace
			}
			return nil
		},
	} {
		s := beforeTheLog(at)
		g := s.book.logs[0]
		if err := run(IPMITable{s: s, ctx: t.Context(), may: func() error { return nil }}); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if len(g.added) != 1 || !g.added[0].At.Equal(at) {
			t.Errorf("after %s the log has %+v, want the event at %v", name, g.added, at)
		}
	}
}

// A clear over either surface takes what the machine did before it, so that none of that comes after the clear.
func TestClearTakesWhatCameBefore(t *testing.T) {
	t.Parallel()
	for name, clears := range map[string]func(s *Sim) error{
		"Redfish": func(s *Sim) error { s.book.clear("/log"); return nil },
		"IPMI": func(s *Sim) error {
			return IPMITable{s: s, ctx: t.Context(), may: func() error { return nil }}.ClearLog()
		},
	} {
		s := beforeTheLog(time.Unix(1000, 0))
		testkit.Must(t, clears(s))
		s.book.sync()
		if g := s.book.logs[0]; len(g.added) != 0 || g.next != 2 {
			t.Errorf("cleared over %s the log has %+v and the next id %d, want the event gone with the clear", name,
				g.added, g.next)
		}
	}
}

// A change of the firmware that empties the log is a clear, on the controller's clock.
func TestFirmwareErases(t *testing.T) {
	t.Parallel()
	now := time.Unix(1000, 0)
	for clears, want := range map[bool]time.Time{true: now.Add(time.Hour), false: {}} {
		g := &grown{EventLog: EventLog{Model: platform.LogModel{Capacity: 8, FirmwareClears: clears}}, next: 5, sel: &recorded{}}
		own := &wallClock{}
		own.now.Store(&reading{ahead: time.Hour})
		(&Sim{clock: own, book: &logbook{clk: clock.NewDriven(now), logs: []*grown{g}}}).FirmwareChanged()
		if !g.history.Erased.Equal(want) || (g.next == 1) != clears {
			t.Errorf("a log that firmware clears: %v, was cleared at %v, its next id %d", clears, g.history.Erased, g.next)
		}
	}
}
