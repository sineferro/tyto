// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/machinetest"
)

// rtcRig is a controller of the computer "host", whose resource /a shows when the machine says the host's boot progress last
// changed, and the machine that says it.
type rtcRig struct {
	t     *testing.T
	clk   *clock.Driven
	m     *machinetest.Machine
	s     *Sim
	since statekey.Key
	rtc   statekey.Key

	reports *Reports // of one entry, due every 100 s
}

// rtcLog has an entry for each change of the fan, and one for the controller's boot.
var rtcLog = EventLog{"log", "/log", "/log/Entries", platform.LogModel{Capacity: 8, Full: "wrap",
	Entries: map[string]platform.LogEntry{"fan": {},
		"up": {On: []platform.LogTrigger{{Event: "controller-reset"}}}}}}

// fan has the fan come to text, which the log tells of.
func (r *rtcRig) fan(text string) { r.m.Publish(machine.Command{}, stood("fan", "fan.power", text)) }

func newRTCRig(t *testing.T) *rtcRig {
	t.Helper()
	clk := clock.NewDriven(time.Unix(2000, 0))
	r := &rtcRig{t: t, clk: clk, since: statekey.Region("host", statekey.BootProgressSince),
		rtc: statekey.Region("host", statekey.ClockOffset)}
	r.m = machinetest.New(clk, map[statekey.Key]machine.Value{r.since: {Text: "1970-01-01T00:10:00Z", Validity: machine.Valid},
		statekey.Quantity("heat"): {Text: "1", Validity: machine.Valid}})
	var err error
	r.reports, err = NewReports(r.m, clk, []Entry{{ID: "/r", Of: "heat", Every: 100 * time.Second, Captured: time.Unix(1900, 0)}})
	testkit.Must(t, err)
	src := logCapture(nil)
	src["/a"] = Resource{Status: 200, Body: []byte(`{"Since":"then"}`)}
	src["/ntp"] = Resource{Status: 200, Body: []byte(`{"On":false}`)}
	r.s, err = New(src, testErrs, r.m, clk, WithBootTime("bmc", 10*time.Second), WithClockOf("host"), WithReports(r.reports),
		WithSessions(Sessions{Seed: []byte("log"), Profile: logRules}),
		WithIPMI(IPMISettings{SEL: SEL{Log: "log", NTPAt: Place{"/ntp", "/On"}}, Devices: []Device{{ID: 1,
			Image:   func(read func(string) string) []byte { return []byte(read("since")) },
			Sources: map[string]TextSource{"since": {Key: r.since}}}},
			OEM: []OEMCommand{{Answer: []OEMField{{TextSource: TextSource{Key: r.since},
				Form: profile.OEMForm{Text: new(40)}}}}}}),
		WithBinding(Binding{At: func(path string) []BoundProperty {
			if path == "/a" {
				return []BoundProperty{{Pointer: "/Since", Key: r.since, Kind: Text}}
			}
			return nil
		}}),
		WithWrites(Writes{Forms: writeForms(), Systems: map[string]string{"/a": "host"}, Logs: []EventLog{rtcLog},
			Alarms: toldIn("log", rtcLog.Model)}))
	testkit.Must(t, err)
	return r
}

// publishes has the machine say that key is text.
func (r *rtcRig) publishes(key statekey.Key, text string) {
	r.m.Publish(machine.Command{}, machine.Change{Key: key, Value: machine.Value{Text: text, Validity: machine.Valid}})
}

// holds has the machine say the RTC is so far ahead.
// withNTP is a controller whose captured NTP is on as on says, on the rig's machine, at a place a PATCH stores where stored.
func (r *rtcRig) withNTP(on string, stored bool) *Sim {
	r.t.Helper()
	rules := map[Place]WriteRule{}
	if stored {
		rules[Place{"/ntp", "/On"}] = WriteRule{Class: WriteStored}
	}
	src := logCapture(nil)
	src["/ntp"] = Resource{Status: 200, Header: []wire.Header{{Name: "Allow", Value: "GET, PATCH"}},
		Body: []byte(`{"On":` + on + `}`)}
	s, err := New(src, testErrs, r.m, clock.NewDriven(time.Unix(2000, 0)), WithBootTime("bmc", 0), WithClockOf("host"),
		WithSessions(Sessions{Seed: []byte("log"), Profile: logRules}),
		WithIPMI(IPMISettings{SEL: SEL{Log: "log", NTPAt: Place{"/ntp", "/On"}}}),
		WithWrites(Writes{Forms: writeForms(), Systems: map[string]string{"/a": "host"}, Logs: []EventLog{rtcLog},
			Alarms:     toldIn("log", rtcLog.Model),
			Properties: rules}))
	testkit.Must(r.t, err)
	return s
}

func (r *rtcRig) holds(seconds string) { r.publishes(r.rtc, seconds) }

// forgets has the machine drop all of its history.
func (r *rtcRig) forgets() { r.m.Forget(r.m.View().Seq()) }

func (r *rtcRig) wantStamp(what string, want int64) {
	r.t.Helper()
	if _, at, _ := r.reports.Read("/r"); at.Unix() != want {
		r.t.Errorf("%s: the report's entry is stamped %d, want %d", what, at.Unix(), want)
	}
}

// wantLog checks when the entries of the log are dated.
func (r *rtcRig) wantLog(what string, want ...int64) {
	r.t.Helper()
	var got []int64
	for _, e := range r.s.book.kept()[0].Entries {
		got = append(got, e.At.Unix())
	}
	if !slices.Equal(got, want) {
		r.t.Errorf("%s: the log's entries are dated %d, want %d", what, got, want)
	}
}

func (r *rtcRig) wantTime(what string, want int64) {
	r.t.Helper()
	if got := r.s.Time(Live(r.m.View())).Unix(); got != want {
		r.t.Errorf("%s: the clock is at %d, want %d", what, got, want)
	}
}

func (r *rtcRig) wantSince(what, want string) {
	r.t.Helper()
	got := r.s.Answer(r.t.Context(), &Request{Method: http.MethodGet, Path: "/a"}, Live(r.m.View()))
	if string(got.Body) != `{"Since":"`+want+`"}` {
		r.t.Errorf("%s: the answer is %s, want %s", what, got.Body, want)
	}
}

// The machine's clock is the reference and the RTC's offset, which a client's set is an offset from; NTP has it the reference
// alone, and turned off again it goes on from there.
func TestClockMachine(t *testing.T) {
	t.Parallel()
	t.Run("the clock follows the RTC, and what is its own is added to it", func(t *testing.T) {
		r := newRTCRig(t)
		r.wantTime("at first", 2000)
		r.holds("3600")
		r.wantTime("the RTC an hour ahead", 5600)
		r.s.setClock(func(time.Time) time.Duration { return 7200 * time.Second }) // 2 h ahead of the node's clock
		r.wantTime("set", 9200)
		if got := r.s.Save().ClockAhead; got != time.Hour {
			t.Errorf("the clock is kept %v ahead of the machine clock, want an hour", got)
		}
		r.holds("7200")
		r.wantTime("the RTC set another hour ahead", 9200+3600)
		r.holds("")
		r.wantTime("an offset the machine holds no more", 2000+3600)
	})
	t.Run("NTP has the reference, whatever the RTC, and turned off the clock goes on from there", func(t *testing.T) {
		r := newRTCRig(t)
		r.holds("3600")
		r.s.synchronise()
		r.wantTime("NTP on", 2000)
		r.wantSince("NTP on, a date from before the RTC was set", "1970-01-01T00:10:00Z")
		r.holds("7200")
		r.wantTime("the RTC set under NTP", 2000)
		r.s.unsynchronise()
		r.wantTime("NTP off", 2000)
		r.holds("10800")
		r.wantTime("the RTC set again, NTP off", 2000+3600)
	})
	t.Run("a view is timed once, however the RTC is set while an answer is made on it", func(t *testing.T) {
		r := newRTCRig(t)
		timed := r.s.timing(Live(r.m.View()))
		r.holds("3600")
		if got := r.s.Time(timed).Unix(); got != 2000 {
			t.Errorf("a view that was timed before the set tells %d, want 2000", got)
		}
		r.wantTime("a view taken after it", 5600)
	})
	t.Run("a controller that starts under an offset shows it, and under NTP does not", func(t *testing.T) {
		r := newRTCRig(t)
		r.holds("3600")
		made := func(on string) *Sim { return r.withNTP(on, true) }
		r.s = made("false")
		r.wantTime("a new controller", 5600)
		r.fan("off")
		r.wantLog("a new controller", 5600)
		if got := made("true").Time(Live(r.m.View())).Unix(); got != 2000 {
			t.Errorf("a new controller under NTP has its clock at %d, want 2000", got)
		}
	})
	t.Run("a set by the controller's own firmware turns NTP off, and is kept", func(t *testing.T) {
		r := newRTCRig(t)
		r.holds("3600")
		r.s = r.withNTP("true", true)
		r.s.SetTime(time.Unix(2600, 0))
		r.wantTime("set under NTP", 2600)
		if r.s.ntpOn(r.s.storeNow(), r.m.View()) {
			t.Error("NTP is still on")
		}
		r.s.ntpClock(r.s.storeNow(), r.m.View()) // as every write that lands has it
		r.wantTime("after a write", 2600)
		kept, err := r.s.Prepare(r.s.Save())
		testkit.Must(t, err)
		r.s.Commit(kept)
		r.wantTime("after a restore", 2600)
		r.holds("7200")
		r.wantTime("the RTC set another hour ahead", 2600+3600)
	})
	t.Run("a set by the firmware leaves on an NTP that no PATCH could store off, and what is saved restores", func(t *testing.T) {
		r := newRTCRig(t)
		r.s = r.withNTP("true", false)
		r.s.SetTime(time.Unix(2600, 0))
		if _, err := r.s.Prepare(r.s.Save()); err != nil {
			t.Errorf("the state saved after the set does not restore: %v", err)
		}
		r.wantTime("under NTP", 2000)
	})
	t.Run("a set by the firmware with NTP off is taken, stored by a PATCH or not", func(t *testing.T) {
		r := newRTCRig(t)
		r.s = r.withNTP("false", false)
		r.s.SetTime(time.Unix(2600, 0))
		r.wantTime("set with NTP off", 2600)
	})
	t.Run("a controller that no machine clock moves keeps the reference", func(t *testing.T) {
		r := newRTCRig(t)
		bare, err := New(logCapture(nil), testErrs, r.m, clock.NewDriven(time.Unix(2000, 0)), WithBootTime("bmc", 0),
			WithWrites(Writes{Forms: writeForms(), Logs: []EventLog{oneLog}}))
		testkit.Must(t, err)
		r.holds("3600")
		if got := bare.Time(Live(r.m.View())).Unix(); got != 2000 {
			t.Errorf("the clock is at %d, want 2000", got)
		}
	})
}

// Each date is by the clock as the machine had it then, whoever reads the clock and when, and whatever of its history the
// machine has dropped: nothing here reads the clock between a set of the RTC and what is checked.
func TestClockUnread(t *testing.T) {
	t.Parallel()
	t.Run("the machine's dates", func(t *testing.T) {
		r := newRTCRig(t)
		r.holds("3600")
		r.wantSince("from before the set", "1970-01-01T00:10:00Z")
		r.publishes(r.since, "1970-01-01T00:20:00Z host=3600")
		r.holds("7200")
		r.holds("-60")
		r.forgets()
		r.wantSince("from between two sets", "1970-01-01T01:20:00Z")
	})
	t.Run("the machine's dates, that a client's set is between", func(t *testing.T) {
		r := newRTCRig(t)
		r.holds("3600")
		r.publishes(r.since, "1970-01-01T00:20:00Z host=3600")
		r.holds("7200")
		r.s.setClock(func(time.Time) time.Duration { return 0 })
		r.holds("10800")
		r.wantSince("from before the client's set", "1970-01-01T01:20:00Z")
		r.publishes(r.since, "1970-01-01T00:30:00Z host=10800")
		r.holds("0")
		r.wantSince("from after it", "1970-01-01T01:30:00Z")
	})
	t.Run("the refreshes of a report", func(t *testing.T) {
		for what, between := range map[string]func(*rtcRig){"with its history": func(*rtcRig) {}, "without": (*rtcRig).forgets} {
			r := newRTCRig(t)
			r.clk.Advance(150 * time.Second)
			r.holds("3600")
			between(r)
			r.wantStamp(what+", due before the set", 2100)
			r.clk.Advance(100 * time.Second)
			r.holds("7200")
			r.clk.Advance(10 * time.Second)
			r.holds("10800")
			between(r)
			r.wantStamp(what+", due between two sets", 2200+3600)
			r.clk.Advance(40 * time.Second)
			r.holds("60")
			between(r)
			r.wantStamp(what+", due at the instant of a set", 2300+60)
		}
	})
	t.Run("the refreshes of a report, that a client's set is between", func(t *testing.T) {
		r := newRTCRig(t)
		r.clk.Advance(150 * time.Second)
		r.holds("3600")
		r.s.setClock(func(time.Time) time.Duration { return 1800 * time.Second })
		r.holds("7200")
		r.wantStamp("due before both", 2100)
		r.clk.Advance(50 * time.Second)
		r.holds("0")
		r.clk.Advance(time.Second)
		r.holds("3600")
		r.wantStamp("due after them", 2200-1800)
	})
	t.Run("the entries of a log", func(t *testing.T) {
		r := newRTCRig(t)
		r.fan("off")
		r.holds("3600")
		r.fan("on")
		r.clk.Advance(time.Second)
		r.fan("off")
		r.holds("7200")
		r.holds("60")
		r.wantLog("at the instants of the sets", 2000, 5600, 5601)
		r.fan("on")
		r.wantLog("after them", 2000, 5600, 5601, 2061)
	})
	t.Run("the entries of a log after a restore that changes the RTC", func(t *testing.T) {
		r := newRTCRig(t)
		kept, err := r.s.Prepare(r.s.Save())
		testkit.Must(t, err)
		r.s.Restoring()
		r.holds("3600")
		r.s.Commit(kept)
		r.fan("off")
		r.wantLog("restored", 5600)
	})
	t.Run("the entry of the controller's boot, which ends between two sets", func(t *testing.T) {
		for what, between := range map[string]func(*rtcRig){"with its history": func(*rtcRig) {}, "without": (*rtcRig).forgets} {
			r := newRTCRig(t)
			r.holds("3600")
			r.s.book.rebooted(r.clk.Now().Add(10 * time.Second))
			r.s.book.hold() // so that the clock's own timer does not have it look as the boot ends
			r.clk.Advance(20 * time.Second)
			r.holds("7200")
			between(r)
			r.s.book.release()
			r.wantLog(what, 2010+3600)
			r.fan("off")
			r.wantLog(what+", and the next", 2010+3600, 2020+7200)
		}
	})
}

// NTP ends with the clock going on from the reference, at another controller of another level too, and what it had dated stays.
func TestClockKeptUnderNTP(t *testing.T) {
	t.Parallel()
	r := newRTCRig(t)
	r.s.synchronise()
	r.holds("3600")
	r.publishes(r.since, "1970-01-01T00:20:00Z host=3600")
	kept := r.s.Save()
	testkit.Must(t, r.s.Restore(kept))
	r.wantTime("restored where NTP is off", 2000)
	r.wantSince("restored, a date of under NTP", "1970-01-01T00:20:00Z")
	r.holds("3660")
	r.wantTime("the RTC a minute on", 2060)
	r.s.synchronise()
	r.holds("")
	if d := r.s.Save(); d.ClockAhead != 0 || len(d.Dated) != 1 || d.Dated[0].Shown.Unix() != 1200 {
		t.Errorf("under NTP with the RTC right again %v ahead and the dates %+v are kept, want none and the one", d.ClockAhead,
			d.Dated)
	}
}

// What was read of the machine ahead of two sets, the guest's and then a client's, is not told by the client's alone.
func TestClockReadAcrossSets(t *testing.T) {
	t.Parallel()
	r := newRTCRig(t)
	snap := r.m.View()
	r.clk.Advance(time.Second)
	r.holds("3600")
	r.s.setClock(func(time.Time) time.Duration { return time.Minute })
	if view, at := r.s.Time(Live(snap)).Unix(), r.s.clock.tell(snap.Now()).Unix(); view != 2060 || at != 2060 {
		t.Errorf("a view and an instant of before the sets tell %d and %d, want 2060", view, at)
	}
	late := newRTCRig(t)
	late.fan("off")
	late.clk.Advance(time.Second)
	late.holds("3600")
	late.s.clock.turn(time.Minute-time.Hour, false, late.m.View(), nil) // as the logs have yet to take what came before
	late.wantLog("an entry of before the sets", 2060)
}

// A date that an IPMI table takes from the machine is by the controller's clock as it was then, and nothing of how the
// machine writes it; one that no clock has moved is as the machine has it.
func TestClockInTables(t *testing.T) {
	t.Parallel()
	r := newRTCRig(t)
	table := r.s.IPMITable(t.Context(), func() error { return nil })
	for _, c := range []struct{ held, want string }{
		{"1970-01-01T01:10:00.5+01:00", "1970-01-01T01:10:00.5+01:00"},
		{"1970-01-01T00:10:00.5Z host=3600", "1970-01-01T01:10:00.5Z"},
		{"1970-01-01T00:10:00.5Z other=3600", "1970-01-01T00:10:00.5Z"},
	} {
		r.publishes(r.since, c.held)
		if got := string(table.Device(1)); got != c.want {
			t.Errorf("held as %s, a device has %q, want %q", c.held, got, c.want)
		}
		if got := strings.TrimRight(string(table.OEMAnswer(0)), "\x00"); got != c.want {
			t.Errorf("held as %s, an OEM command answers %q, want %q", c.held, got, c.want)
		}
	}
}
