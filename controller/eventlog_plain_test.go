// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"net/http"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/null"
)

// A log whose entries have no placeholder, no origin and no limit gives a client, a destination, IPMI and a snapshot these bytes
// and no others.
func TestPlainLogBytes(t *testing.T) {
	t.Parallel()
	model := platform.LogModel{Capacity: 8, Full: "wrap", Entries: map[string]platform.LogEntry{
		"off": {EntryType: "SEL", Severity: "Warning",
			Message: "The host is off.", MessageID: "Example.1.0.Off", MessageArgs: []string{"host"},
			Event: &platform.LogEvent{Generator: "0x0020", SensorType: "Temperature", SensorNumber: 7, EventType: 0x6f,
				Direction: "assert", Data: "00"}},
		"back": {EntryType: "Event", Severity: "OK",
			Message: "The supply is back."}}}
	clk := clock.NewDriven(time.Unix(2000, 0).UTC())
	s, err := New(logCapture(nil), testErrs, null.New(clk), clk, WithIPMI(IPMISettings{SEL: SEL{Log: "log"}}),
		WithSessions(Sessions{Seed: []byte("log"), Profile: logRules}),
		WithWrites(Writes{Forms: writeForms(), Logs: []EventLog{{"log", "/log", "/log/Entries", model}},
			Alarms: toldIn("log", model), Events: &Events{Subscriptions: "/subscriptions"}}), WithBootTime("bmc", 0))
	testkit.Must(t, err)
	tap := &stream{feed: make(chan []byte, maxQueued)}
	sub := &subscription{id: 1, ctx: "mine", queue: make(chan []byte, maxQueued)}
	s.book.sent.streams, s.book.sent.subs = []*stream{tap}, []*subscription{sub}
	s.book.m = &history{whole: true, at: 2, batches: []machine.Batch{{At: clk.Now(), Events: []machine.Event{
		{Seq: 1, Change: stood("off", "host.power", "off")}, {Seq: 2, Change: stood("back", "f:psu1.absent", "")}}}}}
	read := func(path string) string {
		return string(s.Answer(t.Context(), &Request{Method: http.MethodGet, Path: path}, Live(s.m.View())).Body)
	}
	kept, err := Durable{Logs: s.book.kept()}.Encode()
	testkit.Must(t, err)
	r, _, _ := IPMITable{s: s, ctx: t.Context(), may: func() error { return nil }}.EventLog().Entry(1)
	const first = `"EventType":"Alert","EventId":"1","EventTimestamp":"1970-01-01T02:33:20+02:00","Severity":"Warning",` +
		`"Message":"The host is off.","MessageId":"Example.1.0.Off","MessageArgs":["host"],` +
		`"OriginOfCondition":{"@odata.id":"/log/Entries/1"}}]}`
	for _, c := range []struct{ name, got, want string }{
		{"the entry with a record", read("/log/Entries/1"), `{"@odata.id":"/log/Entries/1",` +
			`"@odata.type":"#LogEntry.v1_15_0.LogEntry","Id":"1",` +
			`"Name":"Log Entry 1","Created":"1970-01-01T02:33:20+02:00","EntryType":"SEL","Severity":"Warning",` +
			`"Message":"The host is off.","MessageId":"Example.1.0.Off","MessageArgs":["host"],"GeneratorId":"0x0020",` +
			`"SensorType":"Temperature","SensorNumber":7,"EntryCode":"Assert"}`},
		{"the entry without", read("/log/Entries/2"), `{"@odata.id":"/log/Entries/2",` +
			`"@odata.type":"#LogEntry.v1_15_0.LogEntry","Id":"2",` +
			`"Name":"Log Entry 2","Created":"1970-01-01T02:33:20+02:00","EntryType":"Event","Severity":"OK",` +
			`"Message":"The supply is back."}`},
		{"the event pushed", string(<-sub.queue), `{"@odata.type":"#Event.v1_7_0.Event",` +
			`"Id":"1","Name":"Event Array","Context":"mine",` +
			`"Events":[{` + first},
		{"the events streamed", string(<-tap.feed) + string(<-tap.feed), "id: 1\ndata: " +
			`{"@odata.type":"#Event.v1_7_0.Event","Id":"1","Name":"Event Array",` +
			`"Events":[{` + first + "\n\nid: 2\ndata: " + `{"@odata.type":"#Event.v1_7_0.Event","Id":"2","Name":"Event Array",` +
			`"Events":[{"EventType":"Alert","EventId":"2","EventTimestamp":"1970-01-01T02:33:20+02:00","Severity":"OK",` +
			`"Message":"The supply is back.","OriginOfCondition":{"@odata.id":"/log/Entries/2"}}]}` + "\n\n"},
		{"the record", string(r[:]), "\x01\x00\x02\xd0\a\x00\x00 \x00\x04\x01\ao\x00\xff\xff"},
		{"the snapshot", string(kept), `{"store":[],"reports":[],` +
			`"lockdown":false,"accounts":[],"nextAccount":0,"logs":[{"name":"log",` +
			`"captured":0,"next":3,"entries":[{"id":1,"entry":"off","at":"1970-01-01T00:33:20Z",` +
			`"of":{"alarm":"off","key":"host.power","entryType":"SEL","severity":"Warning","message":"The host is off.",` +
			`"messageId":"Example.1.0.Off","messageArgs":["host"],"event":{"generator":"0x0020","sensorType":"Temperature",` +
			`"sensorNumber":7,"eventType":111,"direction":"assert","data":"00"}}},` +
			`{"id":2,"entry":"back","at":"1970-01-01T00:33:20Z","of":{"alarm":"back",` +
			`"key":"f:psu1.absent","entryType":"Event","severity":"OK","message":` +
			`"The supply is back."}}],"added":"1970-01-01T00:33:20Z"}]}`},
	} {
		if c.got != c.want {
			t.Errorf("%s is\n%q, want\n%q", c.name, c.got, c.want)
		}
	}
}
