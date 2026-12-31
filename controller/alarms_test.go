// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/encoding/jsonwalk"
	"github.com/sineferro/libhootl/ipmi/records"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/machinetest"
)

// alarmed is a controller whose system event log has the entries given, on a machine of eight GPUs with an upper critical limit
// of 90 and an upper fatal one of 105, and a stream that nobody reads yet. The sensor of each GPU has a record of half a degree
// a step, numbered from 0x30.
type alarmed struct {
	*Sim
	t   *testing.T
	m   *machinetest.Machine
	clk *clock.Driven
	on  map[string]platform.Alarm
	tap *stream
}

func hotKey(gpu int, limit string) statekey.Key {
	return statekey.Limit(fmt.Sprintf("gpu%d.temp0", gpu), limit)
}

// stood is the change by which the alarm of a name stands from the epoch on, by key at text.
func stood(name string, key statekey.Key, text string) machine.Change {
	return machine.Change{Key: statekey.Alarm(name, key),
		Value: machine.Value{Text: statekey.SinceText(time.Unix(0, 0), text), Validity: machine.Valid}}
}

// toldIn has an alarm of the name of each entry of model, which the log of a name tells of by that entry as it stands.
func toldIn(log string, model platform.LogModel) Alarms {
	out := Alarms{Own: map[string]platform.Alarm{},
		Told: func(_ platform.Alarm, l platform.AlarmLog, c platform.LogChange) (platform.LogEntry, bool) {
			e, has := model.Entries[l.Entry]
			return e, has && !c.Gone
		}}
	for name := range model.Entries {
		out.Own[name] = platform.Alarm{Log: []platform.AlarmLog{{In: log, Entry: name}}}
	}
	return out
}

// seenIn is toldIn as a log follows it from a machine on that holds nothing.
func seenIn(log string, model platform.LogModel) alarms {
	a := alarms{Alarms: toldIn(log, model)}
	a.look(seqAt(0))
	return a
}

// alarmedBy is a machine of eight GPUs whose log has entries, and whose alarms on are, in that log, by name.
func alarmedBy(t *testing.T, entries map[string]platform.LogEntry, on map[string]platform.Alarm) alarmed {
	t.Helper()
	hw := &platform.Hardware{Alarms: on, Components: map[string]platform.Component{}, Signals: map[string]platform.Signal{},
		Limits: map[string]platform.LimitRule{"hot": {Of: "gpu{i}.temp0", UpperCritical: platform.LimitNumber{Text: "90"},
			UpperFatal: platform.LimitNumber{Text: "105"}}}}
	model := platform.LogModel{Capacity: 64, Full: "wrap", Entries: entries}
	set := &platform.ControllerSet{IPMI: &platform.IPMI{}, Capabilities: platform.Capabilities{
		EventLog: &platform.EventLog{Logs: map[string]platform.LogModel{"log": model}}}}
	state, limits := map[statekey.Key]machine.Value{}, []statekey.Key{}
	for gpu := 1; gpu <= 8; gpu++ {
		signal := fmt.Sprintf("gpu%d.temp0", gpu)
		hw.Components[fmt.Sprintf("gpu%d", gpu)], hw.Signals[signal] = platform.Component{Kind: "gpu"},
			platform.Signal{From: "40"}
		full := &records.Full{Factors: records.Factors{M: 5, ResultExponent: -1}, Maximum: 255}
		full.Owner, full.Number, full.Type, full.EventType = 0x20, uint8(0x2f+gpu), 1, 1
		full.Capabilities.ThresholdAccess, full.ReadingMask = 1, 0x30
		set.IPMI.SDR = append(set.IPMI.SDR, platform.IPMIRecord{Full: full,
			Reading: &platform.IPMIReading{Source: "q:" + signal}})
		for limit, number := range map[string]string{statekey.UpperCritical: "90", statekey.UpperFatal: "105"} {
			state[statekey.LimitNumber(signal, limit)] = machine.Value{Text: number, Validity: machine.Valid}
			limits = append(limits, statekey.Limit(signal, limit))
		}
	}
	clk := clock.NewDriven(time.Date(2026, 3, 4, 12, 0, 5, 0, time.UTC))
	m := machinetest.New(clk, state)
	src := logCapture(nil)
	src["/log"] = Resource{Status: 200, Body: []byte(`{}`)}
	s, err := New(src, testErrs, m, clk, WithIPMI(IPMISettings{SEL: SEL{Log: "log"}}),
		WithSessions(Sessions{Seed: []byte("log"), Profile: logRules}), WithBootTime("bmc", 0),
		WithWrites(Writes{Forms: writeForms(), Events: &Events{Subscriptions: "/subscriptions"},
			Alarms: Alarms{Own: on, Limits: limits, Told: hw.Teller(set).Told},
			Logs:   []EventLog{{"log", "/log", "/log/Entries", model}}}))
	testkit.Must(t, err)
	a := alarmed{s, t, m, clk, on, &stream{feed: make(chan []byte, maxQueued)}}
	s.book.sent.streams = []*stream{a.tap}
	return a
}

// What stands is told after the entries of the reset, as the guide says.
func TestStandingAfterReset(t *testing.T) {
	t.Parallel()
	entries := hotEntries()
	entries["booted"] = platform.LogEntry{On: []platform.LogTrigger{{Event: "controller-reset"}}, EntryType: "Event",
		Severity: "OK", Message: "Booted"}
	a := alarmedBy(t, entries, hotAlarm(true))
	a.passes(hotKey(1, statekey.UpperCritical), "95.0")
	a.book.rebooted(a.clk.Now())
	a.wants("after a reset", "GPU1 at 95.0 of 90", "Booted", "GPU1 at 95.0 of 90")
}

// passed are the limit k and the alarms that stand by it.
func (a alarmed) passed(k statekey.Key, text string) []machine.Change {
	out := []machine.Change{{Key: k, Value: machine.Value{Text: text, Validity: machine.Valid}}}
	for _, name := range slices.Sorted(maps.Keys(a.on)) {
		if _, fits := a.on[name].Fits(k); fits {
			out = append(out, stood(name, k, text))
		}
	}
	return out
}

func (a alarmed) passes(k statekey.Key, reading string) {
	a.m.Publish(machine.Command{}, a.passed(k, reading)...)
}

func (a alarmed) ends(k statekey.Key, reading string) {
	out := a.passed(k, reading)
	for i := range out {
		out[i].Gone, out[i].Value = true, machine.Value{}
		if reading != "" {
			out[i].Value = machine.Value{Text: reading, Validity: machine.Valid}
		}
	}
	a.m.Publish(machine.Command{}, out...)
}

func (a alarmed) read(path string) string {
	return string(a.Answer(a.t.Context(), &Request{Method: http.MethodGet, Path: path}, Live(a.m.View())).Body)
}

// messages are those of the log's entries, oldest first.
func (a alarmed) messages() []string {
	a.t.Helper()
	var out []string
	for _, item := range memberItems([]byte(a.read("/log/Entries"))) {
		var e struct{ Message string }
		testkit.Must(a.t, json.Unmarshal([]byte(a.read(memberID(item))), &e))
		out = append(out, e.Message)
	}
	return out
}

func (a alarmed) wants(when string, want ...string) {
	a.t.Helper()
	if got := a.messages(); !slices.Equal(got, want) {
		a.t.Errorf("%s the log has %q, want %q", when, got, want)
	}
}

// hotEntries are an entry of any GPU's critical limit and one of the way back.
func hotEntries() map[string]platform.LogEntry {
	entry := platform.LogEntry{EntryType: "SEL", Severity: "Critical", Message: "GPU{i} at {value} of {limit}",
		MessageID: "Example.1.0.Hot", MessageArgs: []string{"GPU{i}", "{value}"}, Origin: "/sensors/{i}",
		Event: &platform.LogEvent{FromSensor: true}}
	back := entry
	back.Severity, back.Message = "OK", "GPU{i} back at {value} of {limit}"
	return map[string]platform.LogEntry{"hot": entry, "hot-clear": back}
}

// says is an alarm past the limit of GPU gpu, which may be a hole, that the log tells of by an entry, and by none as it is over.
func says(gpu, limit, entry string) platform.Alarm {
	return platform.Alarm{When: platform.AlarmCause{Past: "gpu" + gpu + ".temp0." + limit},
		Log: []platform.AlarmLog{{In: "log", Entry: entry}}}
}

// hotAlarm is what has the hotEntries told.
func hotAlarm(standing bool) map[string]platform.Alarm {
	a := says("{i}", statekey.UpperCritical, "hot")
	a.Log[0].Clear, a.Log[0].Standing = "hot-clear", standing
	return map[string]platform.Alarm{"hot": a}
}

// One entry of the model serves every signal that its key fits, and tells a client, a stream and IPMI of the one that crossed.
func TestCrossingTold(t *testing.T) {
	t.Parallel()
	a := alarmedBy(t, hotEntries(), hotAlarm(false))
	a.passes(hotKey(3, statekey.UpperCritical), "95.0")
	a.clk.Advance(61 * time.Second)
	a.ends(hotKey(3, statekey.UpperCritical), "61.4")
	const entry = `{"@odata.id":"/log/Entries/1","@odata.type":"#LogEntry.v1_15_0.LogEntry","Id":"1",` +
		`"Name":"Log Entry 1","Created":"2026-03-04T12:00:05Z","EntryType":"SEL","Severity":"Critical",` +
		`"Message":"GPU3 at 95.0 of 90","MessageId":"Example.1.0.Hot","MessageArgs":["GPU3","95.0"],` +
		`"GeneratorId":"0x0020","SensorType":"Temperature","SensorNumber":50,"EntryCode":"Upper Critical - going high",` +
		`"Links":{"OriginOfCondition":{"@odata.id":"/sensors/3"}}}`
	if got := a.read("/log/Entries/1"); got != entry {
		t.Errorf("the entry is\n%s, want\n%s", got, entry)
	}
	const event = `"Severity":"Critical","Message":"GPU3 at 95.0 of 90","MessageId":"Example.1.0.Hot",` +
		`"MessageArgs":["GPU3","95.0"],"OriginOfCondition":{"@odata.id":"/sensors/3"}}]}`
	if got := string(<-a.tap.feed); !strings.HasSuffix(got, event+"\n\n") {
		t.Errorf("the event is %s, want its end %s", got, event)
	}
	log := IPMITable{s: a.Sim, ctx: t.Context(), may: func() error { return nil }}.EventLog()
	for id, want := range []string{"010002c51ea869200004013201" + "59beb4", "020002021fa869200004013281" + "597bb4"} {
		if r, _, _ := log.Entry(uint16(id + 1)); hex.EncodeToString(r[:]) != want {
			t.Errorf("record %d is %x, want %s", id+1, r, want)
		}
	}
	if log.Info().Entries != 2 {
		t.Errorf("IPMI counts %d records, want 2", log.Info().Entries)
	}
	a.wants("after the way back", "GPU3 at 95.0 of 90", "GPU3 back at 61.4 of 90")
}

// A signal that lost its reading says nothing of having come back.
func TestCrossingLost(t *testing.T) {
	t.Parallel()
	a := alarmedBy(t, hotEntries(), hotAlarm(false))
	a.passes(hotKey(1, statekey.UpperCritical), "95.0")
	a.ends(hotKey(1, statekey.UpperCritical), "")
	a.wants("with no reading", "GPU1 at 95.0 of 90")
}

// An alarm that becomes another while it stands is over without a word, and one of the platform's that is given back tells as
// before.
func TestAlarmTakenBackUntold(t *testing.T) {
	t.Parallel()
	const k = statekey.Key("f:gpu1.absent")
	entry := func(says string) platform.LogEntry {
		return platform.LogEntry{EntryType: "Event", Severity: "Critical", Message: says}
	}
	out := platform.Alarm{When: platform.AlarmCause{Key: k.String()},
		Log: []platform.AlarmLog{{In: "log", Entry: "out", Clear: "in"}}}
	a := alarmedBy(t, map[string]platform.LogEntry{"out": entry("it is out"), "in": entry("it is in")},
		map[string]platform.Alarm{"out": out})
	given := func(a platform.Alarm) machine.Change {
		return machine.Change{Key: statekey.AlarmSet("out"), Value: machine.Value{Text: a.Text(), Validity: machine.Valid}}
	}
	stands, over := stood("out", k, ""), machine.Change{Key: statekey.Alarm("out", k), Gone: true}
	a.m.Publish(machine.Command{}, stands)
	out.For = platform.Span(time.Hour)
	a.m.Publish(machine.Command{}, over, given(out))
	a.wants("another, which waits", "it is out")
	out.Log = nil
	a.m.Publish(machine.Command{}, given(out))
	a.m.Publish(machine.Command{}, machine.Change{Key: statekey.AlarmSet("out"), Gone: true}, stands)
	a.wants("given back", "it is out", "it is out")
	over.Value.Validity = machine.Valid
	a.m.Publish(machine.Command{}, over)
	a.wants("over", "it is out", "it is out", "it is in")
}

// Firmware that names no message of a registry has its own words alone, as the public OpenBMC image for Catalina does: one entry
// each way, the numbers in six decimals, and nothing on the stream of its event service.
func TestFirmwareWords(t *testing.T) {
	t.Parallel()
	entry := func(severity, way string) platform.LogEntry {
		return platform.LogEntry{EntryType: "Event", Severity: severity,
			Message: "PDB_P12V_FAN_TEMP_C critical high threshold " + way +
				". Reading={value:6} Threshold={limit:6}."}
	}
	on := says("1", statekey.UpperCritical, "up")
	on.Log[0].Clear = "down"
	a := alarmedBy(t, map[string]platform.LogEntry{"up": entry("Critical", "assert"), "down": entry("OK", "deassert")},
		map[string]platform.Alarm{"hot": on})
	a.book.logs[0].Model.Unsent = true
	const signal = "gpu1.temp0"
	a.passes(hotKey(1, statekey.UpperCritical), "111")
	a.m.Publish(machine.Command{}, machine.Change{Key: statekey.Quantity(signal),
		Value: machine.Value{Text: "113", Validity: machine.Valid}})
	a.ends(hotKey(1, statekey.UpperCritical), "45")
	for id, want := range []string{`"EntryType":"Event","Severity":"Critical","Message":"PDB_P12V_FAN_TEMP_C critical high ` +
		`threshold assert. Reading=111.000000 Threshold=90.000000."}`, `"EntryType":"Event","Severity":"OK",` +
		`"Message":"PDB_P12V_FAN_TEMP_C critical high threshold deassert. Reading=45.000000 Threshold=90.000000."}`} {
		if got := a.read(fmt.Sprintf("/log/Entries/%d", id+1)); !strings.HasSuffix(got, `Z",`+want) {
			t.Errorf("entry %d is %s, want its end %s", id+1, got, want)
		}
	}
	if n := len(a.tap.feed); n != 0 {
		t.Errorf("the stream has %d events of a log whose entries are not sent", n)
	}
	if n := len(a.messages()); n != 2 {
		t.Errorf("%d entries, want one each way", n)
	}
}

// As the controller comes up, an entry that stands is appended for what the machine holds then, and no other is.
func TestStanding(t *testing.T) {
	t.Parallel()
	entries, on := hotEntries(), hotAlarm(true)
	fatal, once := entries["hot"], entries["hot"]
	fatal.Message, once.Message = "GPU{i} fatal", "GPU2 once"
	entries["fatal"], entries["once"] = fatal, once
	on["fatal"], on["once"] = says("{i}", statekey.UpperFatal, "fatal"), says("2", statekey.UpperCritical, "once")
	a := alarmedBy(t, entries, on)
	a.passes(hotKey(1, statekey.UpperCritical), "95.0")
	a.passes(hotKey(2, statekey.UpperCritical), "96.0")
	a.ends(hotKey(1, statekey.UpperCritical), "61.4")
	a.passes(hotKey(2, statekey.UpperFatal), "106.0")
	was := []string{"GPU1 at 95.0 of 90", "GPU2 at 96.0 of 90", "GPU2 once", "GPU1 back at 61.4 of 90", "GPU2 fatal"}
	a.wants("before the reset", was...)

	a.book.rebooted(a.clk.Now().Add(time.Minute))
	a.passes(hotKey(4, statekey.UpperCritical), "97.0") // while it boots
	a.wants("while it boots", was...)
	a.clk.Advance(time.Minute)
	a.passes(hotKey(5, statekey.UpperCritical), "98.0") // once it is up, which is no part of what stood
	a.wants("once it is up", append(was, "GPU2 at 96.0 of 90", "GPU4 at 97.0 of 90", "GPU5 at 98.0 of 90")...)

	p, err := a.Prepare(a.Snapshot())
	testkit.Must(t, err)
	a.Restoring()
	a.passes(hotKey(6, statekey.UpperCritical), "99.0") // as the machine is restored, which is before the commit
	a.Commit(p)
	a.wants("restored", append(was, "GPU2 at 96.0 of 90", "GPU4 at 97.0 of 90", "GPU5 at 98.0 of 90")...)
	a.book.rebooted(a.clk.Now()) // what stands is known after a restore too
	if got := a.messages(); len(got) != 12 {
		t.Errorf("a reset after a restore leaves %q, want the four that stand added", got)
	}
}

// What the logs hold of alarms is told as of an instant: nothing made after it is, by an event, a boot that ended or a restore.
func TestLoggedAlarms(t *testing.T) {
	t.Parallel()
	entries := hotEntries()
	entries["booted"] = platform.LogEntry{On: []platform.LogTrigger{{Event: "controller-reset"}}, EntryType: "Event",
		Severity: "OK", Message: "Booted"}
	a := alarmedBy(t, entries, hotAlarm(true))
	wants := func(when string, in machine.Instant, want ...string) {
		t.Helper()
		var got []string
		for _, l := range a.LoggedAlarms(in) {
			got = append(got, l.Path+" "+l.At.Format(time.TimeOnly)+" "+l.Alarm+" "+l.Key.Owner()+" "+l.Severity+" "+l.Message)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q", when, got, want)
		}
	}
	first := a.m.View()
	a.passes(hotKey(1, statekey.UpperCritical), "95.0")
	hot := a.m.View()
	a.ends(hotKey(1, statekey.UpperCritical), "61.4")
	a.passes(hotKey(2, statekey.UpperCritical), "96.0")
	past := []string{"/log/Entries/1 12:00:05 hot gpu1.temp0 Critical GPU1 at 95.0 of 90",
		"/log/Entries/2 12:00:05 hot gpu1.temp0 OK GPU1 back at 61.4 of 90",
		"/log/Entries/3 12:00:05 hot gpu2.temp0 Critical GPU2 at 96.0 of 90"}
	wants("before any", first)
	wants("at the first", hot, past[0])
	wants("after all", a.m.View(), past...)
	a.book.rebooted(a.clk.Now().Add(time.Minute))
	booting := a.m.View()
	a.clk.Advance(time.Minute)
	up := append(slices.Clone(past), "/log/Entries/5 12:01:05 hot gpu2.temp0 Critical GPU2 at 96.0 of 90")
	wants("while it boots", booting, past...)
	wants("once it is up", a.m.View(), up...)
	p, err := a.Prepare(a.Snapshot())
	testkit.Must(t, err)
	a.Restoring()
	a.passes(hotKey(6, statekey.UpperCritical), "99.0")
	a.Commit(p)
	wants("before a restore", booting)
	wants("restored", a.m.View(), up...)
}

// A controller that lost sight of what happened, as the machine keeps no such history, still knows what stands.
func TestStandingUnseen(t *testing.T) {
	t.Parallel()
	a := alarmedBy(t, hotEntries(), hotAlarm(true))
	a.passes(hotKey(1, statekey.UpperCritical), "95.0")
	a.m.Forget(a.m.View().Seq())
	a.wants("with the crossing forgotten")
	a.book.rebooted(a.clk.Now())
	a.wants("after a reset", "GPU1 at 95.0 of 90")
}

// A controller that starts on a machine that is past a limit appends nothing.
func TestStartPastALimit(t *testing.T) {
	t.Parallel()
	a := alarmedBy(t, hotEntries(), hotAlarm(true))
	a.passes(hotKey(1, statekey.UpperCritical), "95.0")
	b, err := a.newLogbook(a.writeRules)
	testkit.Must(t, err)
	b.sync()
	if n := len(b.logs[0].added); n != 0 {
		t.Errorf("it appended %d entries, want none", n)
	}
	b.rebooted(a.clk.Now())
	if n := len(b.logs[0].added); n != 1 {
		t.Errorf("after a reset it has %d entries, want the one that stands", n)
	}
}

// A snapshot holds what an entry says of an alarm, whatever becomes of the alarm; a restore appends nothing.
func TestAlarmsSaved(t *testing.T) {
	t.Parallel()
	a := alarmedBy(t, hotEntries(), hotAlarm(false))
	a.passes(hotKey(3, statekey.UpperCritical), "95.0")
	was := a.read("/log/Entries/1")
	text, err := a.Snapshot().Encode()
	testkit.Must(t, err)
	const of = `,"of":{"alarm":"hot","key":"l:gpu3.temp0.upper-critical","entryType":"SEL","severity":"Critical",` +
		`"message":"GPU3 at 95.0 of 90","messageId":"Example.1.0.Hot","messageArgs":["GPU3","95.0"],"origin":"/sensors/3",` +
		`"event":{"generator":"0x0020","sensorType":"Temperature","sensorNumber":50,"eventType":1,"direction":"assert",` +
		`"data":"59beb4"}}`
	const kept = `"entry":"hot","at":"2026-03-04T12:00:05Z"` + of + `}`
	if !strings.Contains(string(text), kept) {
		t.Errorf("the state is %s, want %s in it", text, kept)
	}
	read := func(text string) Durable {
		t.Helper()
		d, err := ReadDurable(jsonwalk.New([]byte(text)), 8, 8, 8)
		testkit.Must(t, err)
		return d
	}
	testkit.Must(t, a.Restore(read(string(text))))
	if got := a.read("/log/Entries/1"); got != was {
		t.Errorf("restored, the entry is %s, want %s", got, was)
	}
	a.ends(hotKey(3, statekey.UpperCritical), "61.4")
	a.wants("cooled after the restore", "GPU3 at 95.0 of 90", "GPU3 back at 61.4 of 90")

	// One that only an alarm can fill, and that tells of none, is not kept.
	testkit.Must(t, a.Restore(read(strings.Replace(string(text), of, "", 1))))
	if got := a.messages(); len(got) != 0 {
		t.Errorf("of no alarm the log has %q, want none", got)
	}
}

// An operator's act has no reading to fill an entry with.
func TestAppendUnfilled(t *testing.T) {
	t.Parallel()
	a := alarmedBy(t, hotEntries(), hotAlarm(false))
	if err := a.AppendLog("log", "hot"); err != ErrLogEntry { //nolint:errorlint // the sentinel itself
		t.Errorf("the act gives %v, want %v", err, ErrLogEntry)
	}
	a.wants("after the act")
}

// Every GPU that passes two limits at once, and the health that each has of it, reach a stream that is slow to read, in order.
func TestManyCrossings(t *testing.T) {
	t.Parallel()
	entries, on := hotEntries(), hotAlarm(false)
	entries["ill"] = platform.LogEntry{EntryType: "Event", Severity: "Critical", Message: "GPU{i} is {value}"}
	on["fatal"] = says("{i}", statekey.UpperFatal, "hot")
	on["ill"] = platform.Alarm{When: platform.AlarmCause{Key: "gpu{i}.health", Is: "critical"},
		Log: []platform.AlarmLog{{In: "log", Entry: "ill"}}}
	a := alarmedBy(t, entries, on)
	var changes []machine.Change
	for gpu := 1; gpu <= 8; gpu++ {
		for _, k := range []statekey.Key{hotKey(gpu, statekey.UpperCritical), hotKey(gpu, statekey.UpperFatal),
			statekey.Region(fmt.Sprintf("gpu%d", gpu), statekey.HealthRegion)} {
			text := "106.0"
			if k.Class() == statekey.RegionKey {
				text = statekey.HealthCritical
			}
			changes = append(changes, a.passed(k, text)...)
		}
	}
	a.m.Publish(machine.Command{}, changes...)
	want := a.messages()
	if len(want) != 24 || a.tap.closed {
		t.Fatalf("the log has %d entries, want 24, and the stream is closed: %v", len(want), a.tap.closed)
	}
	for id, message := range want {
		got := string(<-a.tap.feed)
		if !strings.HasPrefix(got, fmt.Sprintf("id: %d\n", id+1)) || !strings.Contains(got, message) {
			t.Errorf("event %d is %s, want it to say %q", id+1, got, message)
		}
	}
}

// A place that shows the health that the limits of a signal give has the worst of those passed, in the words of its row, and is
// well where none is.
func TestHealthOfLimits(t *testing.T) {
	t.Parallel()
	b := BoundProperty{Pointer: "/Status/Health", Kind: Text, LimitsOf: "gpu1.temp0",
		Words: map[string]string{"ok": "OK", "warning": "Warning", "critical": "Failing"}}
	for _, c := range []struct {
		passed []string
		want   string
	}{
		{nil, `"OK"`}, {[]string{statekey.UpperCaution}, `"Warning"`}, {[]string{statekey.LowerCaution}, `"Warning"`},
		{[]string{statekey.UpperCaution, statekey.UpperCritical}, `"Failing"`}, {[]string{statekey.LowerFatal}, `"Failing"`},
		{[]string{statekey.LowerCaution, statekey.LowerFatal}, `"Failing"`},
	} {
		state := map[statekey.Key]machine.Value{hotKey(2, statekey.UpperFatal): {Text: "106", Validity: machine.Valid}}
		for _, limit := range c.passed {
			state[hotKey(1, limit)] = machine.Value{Text: "1", Validity: machine.Valid}
		}
		snap := machinetest.New(clock.NewDriven(time.Unix(0, 0)), state).View()
		s := &Sim{binding: &Binding{At: func(string) []BoundProperty { return []BoundProperty{b} }}, clock: &wallClock{}}
		if got := string(s.withReadings("/s", []byte(`{"Status":{"Health":"OK"}}`), Live(snap), nil)); got !=
			`{"Status":{"Health":`+c.want+`}}` {
			t.Errorf("past %v the resource is %s, want %s", c.passed, got, c.want)
		}
	}
	b.Least = statekey.HealthWarning
	for passed, want := range map[string]string{"": "Warning", statekey.UpperCaution: "Warning",
		statekey.UpperCritical: "Failing"} {
		state := map[statekey.Key]machine.Value{}
		if passed != "" {
			state[hotKey(1, passed)] = machine.Value{Text: "1", Validity: machine.Valid}
		}
		snap := machinetest.New(clock.NewDriven(time.Unix(0, 0)), state).View()
		if v, _ := b.value(snap); b.Words[v.Text] != want {
			t.Errorf("one no better than a warning is %s past %q, want %s", b.Words[v.Text], passed, want)
		}
	}
}

// A place that an alarm sets shows what the alarm says while that stands: of two, what the last to stand says.
func TestAlarmSetsAPlace(t *testing.T) {
	t.Parallel()
	setting := func(key, at, to string) platform.Alarm {
		return platform.Alarm{When: platform.AlarmCause{Key: key},
			Set: []platform.AlarmSet{{At: at, To: platform.AlarmValue{RawMessage: json.RawMessage(to)}}}}
	}
	state := map[statekey.Key]machine.Value{}
	for name, a := range map[string]platform.Alarm{"a": setting("f:gpu{i}.absent", "/gpu{i}#/Alert", `"out"`),
		"b": setting("f:gpu{i}.dark", "/gpu1#/Alert", `"dark"`), "c": setting("f:fan.absent", "/gpu1#/On", "false")} {
		text, err := json.Marshal(a)
		testkit.Must(t, err)
		state[statekey.AlarmSet(name)] = machine.Value{Text: string(text), Validity: machine.Valid}
	}
	stands := func(name string, key statekey.Key, at int64) {
		state[statekey.Alarm(name, key)] = machine.Value{Text: statekey.SinceText(time.Unix(at, 0), ""), Validity: machine.Valid}
	}
	const body = `{"Alert":"none","On":true}`
	shows := func(path, want string) {
		t.Helper()
		s := &Sim{binding: &Binding{At: func(string) []BoundProperty { return nil },
			Kept: func(p string) string { return strings.TrimSuffix(p, "/") }}, clock: &wallClock{}}
		snap := machinetest.New(clock.NewDriven(time.Unix(0, 0)), state).View()
		if got := string(s.withReadings(path, []byte(body), Live(snap), nil)); got != want {
			t.Errorf("%s shows %s, want %s", path, got, want)
		}
	}
	shows("/gpu1", body)
	stands("b", "f:gpu1.dark", 5)
	stands("a", "f:gpu1.absent", 9)
	stands("a", "f:gpu3.absent", 9)
	shows("/gpu1", `{"Alert":"out","On":true}`)
	shows("/gpu3/", `{"Alert":"out","On":true}`)
	shows("/gpu2", body)
	stands("b", "f:gpu1.dark", 9)
	shows("/gpu1", `{"Alert":"dark","On":true}`) // of two that came at once the last by name
	stands("c", "f:fan.absent", 9)
	shows("/gpu1", `{"Alert":"dark","On":false}`)
}
