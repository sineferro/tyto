// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/operator"
	"github.com/sineferro/tyto/testing/ipmiclient"
	"github.com/sineferro/tyto/testing/machines"
	"github.com/sineferro/tyto/testing/testkit"
)

// The commands of the event log, and where the counted machine shows the log and the controller's clock.
const (
	getLogInfo  = 0x40
	reserveLog  = 0x42
	getLogEntry = 0x43
	addLogEntry = 0x44
	clearLog    = 0x47
	getLogTime  = 0x48
	setLogTime  = 0x49

	eventLog    = theManager + "/LogServices/Events"
	eventsAt    = eventLog + "/Entries"
	clearAction = eventLog + "/Actions/LogService.ClearLog"

	selLine    = "  sel: {log: events, clockAt: \"/redfish/v1/Managers/1#/DateTime\"}\n"
	noteLine   = "          note: {entryType: Oem, severity: OK, message: Operator note}\n"
	clearEntry = "          emptied: {on: [{event: log-cleared}], entryType: SEL, severity: OK, message: Log cleared, " +
		"event: {generator: \"0x0020\", sensorType: Event Logging Disabled, sensorNumber: 0x51, eventType: 0x6f, " +
		"direction: assert, data: \"02\"}}\n"

	powerDown = 2 * time.Second // of the counted host

	// The records that the counted machine's log starts with, and those that its model states, without an id and a time.
	capturedRecord = "030002f0aa5569200004013001575a5a"
	cardOutRecord  = "2000042540ef00ffff"
	cardInRecord   = "20000425406f00ffff"
	powerOffRecord = "20010422416f86a1b2"
)

// dated is a record of type 02h under an id, of an instant and of what follows.
func dated(id uint16, at time.Time, rest string) string {
	b := binary.LittleEndian.AppendUint16(nil, id)
	b = binary.LittleEndian.AppendUint32(append(b, 2), uint32(at.Unix())) //nolint:gosec // a test's time
	return hex.EncodeToString(b) + rest
}

// selInfo is what Get SEL Info tells.
type selInfo struct {
	entries       int
	added, erased uint32
	support       byte
}

func (l *lan) logInfo(s *ipmiclient.Session) selInfo {
	l.t.Helper()
	b := l.answers("the log", s, 0, storageFn, getLogInfo)
	if len(b) != 14 || b[0] != 0x51 || b[3] != 0xff || b[4] != 0xff {
		l.t.Fatalf("the log is % x, want the free space FFFFh", b)
	}
	return selInfo{int(binary.LittleEndian.Uint16(b[1:])),
		binary.LittleEndian.Uint32(b[5:]), binary.LittleEndian.Uint32(b[9:]), b[13]}
}

// records are those of the log, each read whole by the id that the one before gives, in hex.
func (l *lan) records(s *ipmiclient.Session) []string {
	l.t.Helper()
	if l.logInfo(s).entries == 0 {
		l.answers("the first of an empty log", s, 0xcb, storageFn, getLogEntry, 0, 0, 0, 0, 0, 0xff)
		l.answers("the last of an empty log", s, 0xcb, storageFn, getLogEntry, 0, 0, 0xff, 0xff, 0, 0xff)
		return nil
	}
	var out []string
	for id := []byte{0, 0}; !bytes.Equal(id, []byte{0xff, 0xff}); {
		b := l.answers("a record", s, 0, storageFn, getLogEntry, 0, 0, id[0], id[1], 0, 0xff)
		if len(b) != 18 || len(out) > 4096 {
			l.t.Fatalf("record %d is % x", len(out), b)
		}
		id, out = b[:2], append(out, hex.EncodeToString(b[2:]))
	}
	return out
}

func (l *lan) wantRecords(what string, s *ipmiclient.Session, want ...string) {
	l.t.Helper()
	if got := l.records(s); !slices.Equal(got, want) {
		l.t.Errorf("%s the records are\n%s\nwant\n%s", what, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func (l *lan) reserves(s *ipmiclient.Session) []byte {
	l.t.Helper()
	return l.answers("a reservation", s, 0, storageFn, reserveLog)
}

// clears is a Clear SEL under a reservation, with the code wanted.
func (l *lan) clears(what string, s *ipmiclient.Session, code uint8, reservation []byte) {
	l.t.Helper()
	l.answers(what, s, code, storageFn, clearLog, append(bytes.Clone(reservation), 'C', 'L', 'R', 0xaa)...)
}

// adds is an Add SEL Entry of a record in hex, with the code wanted, and gives the id.
func (l *lan) adds(what string, s *ipmiclient.Session, code uint8, record string) uint16 {
	l.t.Helper()
	b, err := hex.DecodeString(record)
	testkit.Must(l.t, err)
	id := l.answers(what, s, code, storageFn, addLogEntry, b...)
	if code != 0 {
		return 0
	}
	return binary.LittleEndian.Uint16(id)
}

func (l *lan) time(s *ipmiclient.Session) time.Time {
	l.t.Helper()
	return time.Unix(int64(binary.LittleEndian.Uint32(l.answers("the time", s, 0, storageFn, getLogTime))), 0).UTC()
}

func (l *lan) setsTime(what string, s *ipmiclient.Session, code uint8, at time.Time) {
	l.t.Helper()
	stamp := uint32(at.Unix()) //nolint:gosec // a test's time
	l.answers(what, s, code, storageFn, setLogTime, binary.LittleEndian.AppendUint32(nil, stamp)...)
}

// shownEntry is an entry of the log as Redfish shows it.
type shownEntry struct {
	ID                                                               string `json:"Id"`
	Created                                                          time.Time
	EntryType, Severity, Message, GeneratorID, SensorType, EntryCode string
	MessageID, OemSensorType                                         string
	SensorNumber                                                     int
}

// shownEntries are those of the log, in the order of its collection.
func shownEntries(t *testing.T, r *replay) []shownEntry {
	t.Helper()
	var coll struct {
		Members []struct {
			ID string `json:"@odata.id"`
		}
	}
	testkit.Must(t, json.Unmarshal(r.fetch(t, "GET", eventsAt).Body, &coll))
	var out []shownEntry
	for _, m := range coll.Members {
		got := r.fetch(t, "GET", m.ID)
		var e shownEntry
		if got.Status != 200 || json.Unmarshal(got.Body, &e) != nil {
			t.Fatalf("GET %s = %d %s", m.ID, got.Status, got.Body)
		}
		out = append(out, e)
	}
	return out
}

func pulls(t *testing.T, r *replay)   { operated(t, r.n, "remove", `{"component":"card1"}`) }
func reseats(t *testing.T, r *replay) { operated(t, r.n, "reseat", `{"component":"card1"}`) }

// managerTime is the manager's DateTime.
func managerTime(t *testing.T, r *replay) string {
	t.Helper()
	return strings.Trim(servedLiteral(t, r, theManager, "/DateTime"), `"`)
}

func TestIPMIEventLog(t *testing.T) {
	t.Parallel()
	t.Run("T-IPMI-040", func(t *testing.T) {
		t.Parallel()
		t.Run("events", readsEvents)
		t.Run("ids past the last of a record", pastLastID)
	})
	t.Run("T-IPMI-041", func(t *testing.T) {
		t.Parallel()
		t.Run("a log whose model states nothing for a clear", func(t *testing.T) { t.Parallel(); addsAndClears(t, "") })
		t.Run("one whose model states an entry", func(t *testing.T) { t.Parallel(); addsAndClears(t, clearEntry) })
	})
	t.Run("T-IPMI-042", func(t *testing.T) {
		t.Parallel()
		const event = "eeee02aaaaaaaa20000412406f01ffff"
		full := func(t *testing.T, changes ...machines.Change) (*replay, *lan, *ipmiclient.Session) {
			r := modelServed(t, levelRig(t, "counted", changes...))
			l := lanOf(t, r)
			s := l.operates()
			for n := range 4 {
				if got := l.adds("a record", s, 0, event); int(got) != 5+n {
					t.Errorf("record %d added has the id %d", n, got)
				}
			}
			if got := l.logInfo(s); got.entries != 5 || got.support != 0x02 {
				t.Errorf("full, the log is %+v", got)
			}
			return r, l, s
		}
		t.Run("a log that stops", func(t *testing.T) {
			t.Parallel()
			r, l, s := full(t)
			before := l.records(s)
			l.adds("one more", s, 0xd0, event)
			pulls(t, r)
			l.wantRecords("past its capacity", s, before...)
			if got := l.logInfo(s); got.support != 0x82 {
				t.Errorf("past its capacity the log is %+v, want its overflow", got)
			}
			l.clears("a clear", s, 0, l.reserves(s))
			if got := l.logInfo(s); got.support != 0x02 {
				t.Errorf("cleared, the log is %+v, want no overflow", got)
			}
		})
		t.Run("a ring", func(t *testing.T) {
			t.Parallel()
			r, l, s := full(t, machines.Replace(countedSet, "full: stop", "full: wrap"))
			if got := l.adds("one more", s, 0, event); got != 9 {
				t.Errorf("one more has the id %d, want 9", got)
			}
			pulls(t, r) // which drops the captured entry that has no record
			if got := l.records(s); len(got) != 6 || got[0] != dated(5, epoch, event[14:]) ||
				got[5] != dated(10, epoch, cardOutRecord) {
				t.Errorf("past its capacity the records are %q", got)
			}
			if got := l.logInfo(s); got.entries != 6 || got.support != 0x02 {
				t.Errorf("past its capacity the log is %+v", got)
			}
		})
	})
	t.Run("T-IPMI-043", sameOnBoth)
	t.Run("T-IPMI-044", oneClock)
}

// readsEvents reads the log after three events, whole and in parts.
func readsEvents(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "counted"))
	l := lanOf(t, r)
	s := l.in(replayAccount)
	captured := binary.LittleEndian.Uint32([]byte{0xf0, 0xaa, 0x55, 0x69})
	if got, want := l.logInfo(s), (selInfo{1, captured, 0xffffffff, 0x02}); got != want {
		t.Errorf("at first the log is %+v, want %+v", got, want)
	}
	l.wantRecords("at first", s, capturedRecord)
	advanced(t, r.n, "10s")
	pulls(t, r)
	advanced(t, r.n, "20s")
	reseats(t, r)
	advanced(t, r.n, "5s")
	powered(t, r, "ForceOff")
	advanced(t, r.n, "10s")
	out, in := epoch.Add(10*time.Second), epoch.Add(30*time.Second)
	off := epoch.Add(35*time.Second + powerDown)
	want := []string{capturedRecord, dated(5, out, cardOutRecord), dated(6, in, cardInRecord), dated(7, off, powerOffRecord)}
	l.wantRecords("after three events", s, want...)
	added := uint32(off.Unix()) //nolint:gosec // a test's time
	if got, want := l.logInfo(s), (selInfo{4, added, 0xffffffff, 0x02}); got != want {
		t.Errorf("after three events the log is %+v, want %+v", got, want)
	}
	reservation := l.reserves(s)
	for _, record := range want {
		var parts []byte
		id, _ := hex.DecodeString(record[:4])
		for offset := byte(0); offset < 16; offset += 5 {
			b := l.answers("a part", s, 0, storageFn, getLogEntry, reservation[0], reservation[1], id[0], id[1], offset, 5)
			parts = append(parts, b[2:]...)
		}
		if got := hex.EncodeToString(parts); got != record {
			t.Errorf("in parts the record is %s, want %s", got, record)
		}
	}
}

// pastLastID has the ids go past the last that a record can have, where they start again at 1 and the newer of two entries has
// the id.
func pastLastID(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "counted"))
	l := lanOf(t, r)
	pulls(t, r)
	snap := snapshotOf(t, r.n)
	// The ids from 65534 on: the last of a record, and then 1 and on, past that of the captured entry, 3.
	high := strings.Replace(strings.Replace(snap, `"next":6`, `"next":65536`, 1), `{"id":5,"entry":"card-out"`,
		`{"id":65534,"entry":"card-out"`, 1)
	if strings.Count(high, "6553") != 2 {
		t.Fatalf("the snapshot has no such ids: %s", snap)
	}
	adminWant(t, r.n, 204, "POST", "/admin/v1/restore", high)
	s := l.operates()
	l.wantRecords("with a high id", s, capturedRecord, dated(65534, epoch, cardOutRecord))
	if got := l.adds("a record", s, 0, "eeee02aaaaaaaa20000412406f01ffff"); got != 2 {
		t.Errorf("the entry 65536 is the record %d, want 2", got)
	}
	reseats(t, r)
	l.wantRecords("past the last id", s, dated(65534, epoch, cardOutRecord), dated(2, epoch, "20000412406f01ffff"),
		dated(3, epoch, cardInRecord))
	if got := l.logInfo(s); got.entries != 3 {
		t.Errorf("past the last id the log is %+v, want 3 records", got)
	}
}

// addsAndClears adds records and clears the log, whose model states entry besides.
func addsAndClears(t *testing.T, entry string) {
	r := modelServed(t, levelRig(t, "counted", machines.Replace(countedSet, noteLine, entry+noteLine)))
	l := lanOf(t, r)
	advanced(t, r.n, "10s")
	user, s := l.in(replayAccount), l.operates()
	at := epoch.Add(10 * time.Second)
	for n, record := range []string{"eeee02aaaaaaaa4100042148efa1b2c3", "eeee02ffffffff010203040506070809"} {
		if got := l.adds("a record", s, 0, record); int(got) != 5+n {
			t.Errorf("record %d added has the id %d", n, got)
		}
	}
	added := []string{capturedRecord, dated(5, at, "4100042148efa1b2c3"), dated(6, at, "010203040506070809")}
	for _, kind := range []string{"03", "c0", "ff"} {
		if got := l.adds("of type "+kind, s, 0, "eeab"+kind+"aaaaaaaa010203040506070809"); got != 0xabee {
			t.Errorf("a record of type %s has the id %#x, want the one that it came with", kind, got)
		}
	}
	l.wantRecords("added", s, added...)

	stale := l.reserves(s)
	l.adds("another", s, 0, "eeee02aaaaaaaa20000412406f01ffff")
	added = append(added, dated(7, at, "20000412406f01ffff"))
	l.clears("a clear after a record was added", s, 0xc5, stale)
	lockdown := func(act string) {
		t.Helper()
		adminWant(t, r.n, 204, "POST", "/admin/v1/controller/"+act, `{"controller":"bmc"}`)
	}
	lockdown("lockdown")
	for _, kind := range []string{"02", "c0"} {
		stale = l.reserves(s)
		l.adds("in lockdown, of type "+kind, s, 0xcd, "eeab"+kind+"aaaaaaaa010203040506070809")
		l.clears("a clear after a record was refused", s, 0xc5, stale)
	}
	lockdown("unlock")
	stale = l.reserves(s)
	pulls(t, r)
	added = append(added, dated(8, at, cardOutRecord))
	held := l.reserves(user)
	l.clears("a clear under the reservation before", s, 0xc5, stale)
	l.clears("a clear as a user", user, 0xd6, held)
	l.adds("a record as a user", user, 0xd6, "eeee02aaaaaaaa20000412406f01ffff")
	lockdown("lockdown")
	l.clears("a clear in lockdown", s, 0xcd, held)
	lockdown("unlock")
	l.wantRecords("after what was refused", s, added...)

	advanced(t, r.n, "5s")
	l.clears("a clear", s, 0, held)
	erased := uint32(epoch.Add(15 * time.Second).Unix()) //nolint:gosec // a test's time
	next := uint16(9)
	var want []string
	if entry != "" {
		want, next = []string{dated(9, epoch.Add(15*time.Second), "20000410516f02ffff")}, 10
	}
	l.wantRecords("cleared", s, want...)
	stamp := uint32(at.Unix()) //nolint:gosec // a test's time
	if entry != "" {
		stamp = erased
	}
	if got := l.logInfo(s); got.erased != erased || got.added != stamp || got.entries != len(want) {
		t.Errorf("cleared, the log is %+v, want it cleared at %d and added to at %d", got, erased, stamp)
	}
	if got := len(shownEntries(t, r)); got != len(want) {
		t.Errorf("cleared, Redfish shows %d entries, want %d", got, len(want))
	}
	if got := l.adds("a record", s, 0, "eeee02aaaaaaaa20000412406f01ffff"); got != next {
		t.Errorf("after a clear a record has the id %d, want %d", got, next)
	}
	held = l.reserves(s)
	if got := r.fetch(t, "POST", clearAction, "{}"); got.Status/100 != 2 {
		t.Fatalf("ClearLog = %d %s", got.Status, got.Body)
	}
	if got := len(l.records(s)); got != len(want) {
		t.Errorf("cleared over Redfish the log has %d records, want %d", got, len(want))
	}
	l.clears("a clear after one over Redfish", s, 0, held)
	l.clears("another", s, 0xc5, held)
}

// What the machine, the operator and Redfish do to the log leaves a reservation as it was: parts read across it are of one
// record for as long as the log has that, and a clear takes what is there.
func TestIPMILogReservationHolds(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "counted"))
	l := lanOf(t, r)
	s := l.operates()
	held := l.reserves(s)
	part := func(what string, code, offset byte) string {
		t.Helper()
		b := l.answers(what, s, code, storageFn, getLogEntry, held[0], held[1], 3, 0, offset, 8)
		if code != 0 {
			return ""
		}
		return hex.EncodeToString(b[2:])
	}
	first := part("the first half", 0, 0)
	pulls(t, r)
	adminWant(t, r.n, 204, "POST", "/admin/v1/controller/log", `{"controller":"bmc","log":"events","entry":"note"}`)
	if got := first + part("the second half", 0, 8); got != capturedRecord {
		t.Errorf("read across two entries the record is %s, want %s", got, capturedRecord)
	}
	if got := r.fetch(t, "POST", clearAction, "{}"); got.Status/100 != 2 {
		t.Fatalf("ClearLog = %d %s", got.Status, got.Body)
	}
	part("the half of a record that is gone", 0xcb, 8)
	reseats(t, r)
	l.clears("a clear after all that", s, 0, held)
	l.wantRecords("cleared", s)
}

// sameOnBoth reads the log over both surfaces after events and what a client adds.
func sameOnBoth(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "counted", machines.Replace(countedSet, "capacity: 6", "capacity: 20")))
	l := lanOf(t, r)
	s := l.operates()
	advanced(t, r.n, "10s")
	pulls(t, r)
	adminWant(t, r.n, 204, "POST", "/admin/v1/controller/log", `{"controller":"bmc","log":"events","entry":"note"}`)
	advanced(t, r.n, "10s")
	reseats(t, r)
	l.adds("a threshold", s, 0, "eeee02aaaaaaaa41000401300159a1b2")
	l.adds("an OEM's sensor", s, 0, "eeee02aaaaaaaa200004c1ff8301ffff")
	l.adds("an OEM's record, which is dropped", s, 0, "eeeed5aaaaaaaa010203040506070809")

	out, in := epoch.Add(10*time.Second), epoch.Add(20*time.Second)
	want := []shownEntry{
		{ID: "3", Created: time.Unix(0x6955aaf0, 0), EntryType: "SEL", Severity: "Warning", Message: "Captured temperature event",
			GeneratorID: "0x0020", SensorType: "Temperature", SensorNumber: 0x30, MessageID: "0x01575a5a",
			EntryCode: "Upper Non-critical - going high"},
		{ID: "4", Created: time.Unix(0x6955aaf0+1800, 0), EntryType: "Event", Severity: "OK", Message: "Captured note"},
		{ID: "5", Created: out, EntryType: "SEL", Severity: "Critical", Message: "Card removed", GeneratorID: "0x0020",
			SensorType: "Entity Presence", SensorNumber: 0x40, EntryCode: "Deassert"},
		{ID: "6", Created: out, EntryType: "Oem", Severity: "OK", Message: "Operator note"},
		{ID: "7", Created: in, EntryType: "SEL", Severity: "OK", Message: "Card inserted", GeneratorID: "0x0020",
			SensorType: "Entity Presence", SensorNumber: 0x40, EntryCode: "Assert"},
		{ID: "8", Created: in, EntryType: "SEL", Severity: "OK", Message: "Temperature: Upper Critical - going high",
			GeneratorID: "0x0041", SensorType: "Temperature", SensorNumber: 0x30, MessageID: "0x0159a1b2",
			EntryCode: "Upper Critical - going high"},
		{ID: "9", Created: in, EntryType: "SEL", Severity: "OK", Message: "0xc1: Deassert", GeneratorID: "0x0020",
			SensorType: "OEM", OemSensorType: "0xc1", SensorNumber: 0xff, MessageID: "0x8301ffff", EntryCode: "Deassert"},
	}
	got := shownEntries(t, r)
	for i := range got {
		got[i].Created = got[i].Created.UTC()
	}
	for i := range want {
		want[i].Created = want[i].Created.UTC()
	}
	if !slices.Equal(got, want) {
		t.Errorf("Redfish shows\n%+v\nwant\n%+v", got, want)
	}
	var mirrored, records []string
	for _, e := range got {
		if e.ID != "4" && e.ID != "6" { // which state no event
			mirrored = append(mirrored, fmt.Sprint(e.ID, " ", e.Created.Unix()))
		}
	}
	for _, record := range l.records(s) {
		b, _ := hex.DecodeString(record)
		records = append(records, fmt.Sprint(binary.LittleEndian.Uint16(b), " ", binary.LittleEndian.Uint32(b[3:])))
	}
	if !slices.Equal(records, mirrored) {
		t.Errorf("the records are %q, want Redfish's %q", records, mirrored)
	}
}

// oneClock sets the controller's clock over each surface, and reads it over both.
func oneClock(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "counted"))
	l := lanOf(t, r)
	s := l.operates()
	const form = "2006-01-02T15:04:05-07:00"
	both := func(what string, want time.Time) {
		t.Helper()
		shown := want.In(time.FixedZone("", 7200)).Format(form)
		if got := l.time(s); !got.Equal(want) {
			t.Errorf("%s the time is %v, want %v", what, got, want)
		}
		if got := managerTime(t, r); got != shown {
			t.Errorf("%s the manager shows %s, want %s", what, got, shown)
		}
	}
	both("at first", epoch)
	advanced(t, r.n, "10s")
	both("after 10 s", epoch.Add(10*time.Second))
	pulls(t, r)

	later := epoch.Add(1000 * time.Hour)
	l.setsTime("forward", s, 0, later)
	both("set forward", later)
	advanced(t, r.n, "5s")
	both("5 s on", later.Add(5*time.Second))
	reseats(t, r)

	earlier := time.Date(1999, 1, 2, 3, 4, 5, 0, time.UTC)
	got := r.fetch(t, "PATCH", theManager, `{"DateTime":"1999-01-02T03:04:05Z"}`)
	if got.Status/100 != 2 {
		t.Fatalf("a PATCH of DateTime = %d %s", got.Status, got.Body)
	}
	both("set back over Redfish", earlier)
	advanced(t, r.n, "7s")
	both("7 s on", earlier.Add(7*time.Second))
	if strings.Contains(snapshotOf(t, r.n), "/DateTime") {
		t.Error("a snapshot keeps the time that was set, which goes on")
	}
	powered(t, r, "ForceOff")
	advanced(t, r.n, "10s")
	l.wantRecords("with the clock set twice", s, capturedRecord, dated(5, epoch.Add(10*time.Second), cardOutRecord),
		dated(6, later.Add(5*time.Second), cardInRecord), dated(7, earlier.Add(7*time.Second+powerDown), powerOffRecord))
	if got := shownEntries(t, r); len(got) != 5 || !got[4].Created.Equal(earlier.Add(7*time.Second+powerDown)) {
		t.Errorf("Redfish shows %+v, want the last dated by the controller's clock", got)
	}

	for _, v := range []string{`"noon"`, `"2106-02-07T06:28:16Z"`, `"1969-12-31T23:59:59Z"`, `"0xff"`} {
		if got := r.fetch(t, "PATCH", theManager, `{"DateTime":`+v+`}`); got.Status != 400 {
			t.Errorf("a PATCH of DateTime to %s = %d %s, want 400", v, got.Status, got.Body)
		}
	}
	l.setsTime("no time", s, 0xc9, time.Unix(0xffffffff, 0))
	l.setsTime("as a user", l.in(replayAccount), 0xd6, later)
	adminWant(t, r.n, 204, "POST", "/admin/v1/controller/lockdown", `{"controller":"bmc"}`)
	l.setsTime("in lockdown", s, 0xcd, later)
	both("after what was refused", earlier.Add(17*time.Second))
}

// The log, its history and the clock go on over all but a clear, and a restore gives them as the snapshot has them.
func TestIPMIEventLogKept(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]func(t *testing.T, r *replay, snap string){
		"a reset of the controller": func(t *testing.T, r *replay, _ string) {
			adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`)
			booted(t, r.n)
		},
		"a loss of AC": func(t *testing.T, r *replay, _ string) {
			operated(t, r.n, "ac-loss", `{"feed":"feed-a"}`)
			operated(t, r.n, "ac-restore", `{"feed":"feed-a"}`)
			booted(t, r.n)
		},
		"a factory default": func(t *testing.T, r *replay, _ string) {
			adminWant(t, r.n, 204, "POST", "/admin/v1/controller/factory-default", `{"controller":"bmc"}`)
			booted(t, r.n)
		},
		"a restart of the IPMI service": func(t *testing.T, r *replay, _ string) {
			ipmiSet(t, r.n, "crashed", 204)
			ipmiSet(t, r.n, "up", 204)
		},
		"a restore": func(t *testing.T, r *replay, snap string) {
			l := lanOf(t, r)
			s := l.operates()
			l.setsTime("another time", s, 0, epoch)
			l.clears("a clear", s, 0, l.reserves(s))
			adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snap)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			wantKept(t, modelServed(t, levelRig(t, "counted", overflows, countedLifed)), c)
		})
	}
}

func TestIPMIEventLogMoved(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "counted", append([]machines.Change{overflows}, countedApart()...)...))
	wantKept(t, r, func(t *testing.T, r *replay, _ string) {
		adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
	})
}

// A level that serves no event log has no clock of its own, and what was set of one is lost on the way.
func TestIPMIClockMoved(t *testing.T) {
	t.Parallel()
	const l2 = "platforms/counted/controllers/bmc/L2.yaml"
	for name, less := range map[string][]machines.Change{
		"a level without logs":                {machines.Cut(l2, "  event-log:\n", "ipmi:\n"), machines.Replace(l2, selLine, "")},
		"one whose log is not that of IPMI's": {machines.Replace(l2, selLine, "")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := modelServed(t, levelRig(t, "counted", append(countedApart(), less...)...))
			l := lanOf(t, r)
			l.setsTime("forward", l.operates(), 0, epoch.Add(time.Hour))
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
			snap := snapshotOf(t, r.n)
			if strings.Contains(snap, "clockAhead") {
				t.Error("the level keeps how far a clock is ahead")
			}
			adminWant(t, r.n, 400, "POST", "/admin/v1/restore",
				strings.Replace(snap, `"lockdown":`, `"clockAhead":1,"lockdown":`, 1))
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b1"}`)
			if got := l.time(l.operates()); !got.Equal(epoch) {
				t.Errorf("back again, the time is %v, want the node's", got)
			}
		})
	}
}

// The clock goes by what the level has of NTP: one that names no place of it has it off, and the setting that a client made at
// one that does is there again on the way back, and takes the clock to the node's.
func TestIPMIClockMovedUnderNTP(t *testing.T) {
	t.Parallel()
	const l1 = "platforms/counted/controllers/bmc/L1.yaml"
	r := modelServed(t, levelRig(t, "counted", append(countedApart(), // the manager has no better boolean than that
		machines.Replace(countedMachine, "v1-00, ", "v1-00, AutoDSTEnabled: false, "),
		machines.Replace(countedMachine, "v2-00, ", "v2-00, AutoDSTEnabled: false, "),
		machines.Replace(l1, `#/DateTime"}`, `#/DateTime", ntpAt: "/redfish/v1/Managers/1#/AutoDSTEnabled"}`))...))
	l := lanOf(t, r)
	sets := func(what string, code uint8, at, want time.Time) {
		t.Helper()
		s := l.operates()
		l.setsTime(what, s, code, at)
		if got := l.time(s); !got.Equal(want) {
			t.Errorf("%s: the time is %v, want %v", what, got, want)
		}
	}
	one, two := epoch.Add(time.Hour), epoch.Add(2*time.Hour)
	sets("NTP off", 0, one, one)
	if got := r.fetch(t, "PATCH", theManager, `{"DateTime":"2031-01-01T00:00:00Z","AutoDSTEnabled":true}`); got.Status/100 != 2 {
		t.Fatalf("the clock set and NTP turned on at once = %d %s", got.Status, got.Body)
	}
	sets("NTP on", 0xcd, one, epoch)
	adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
	sets("at a level without NTP", 0, two, two)
	adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b1"}`)
	sets("back again", 0xcd, two, epoch)
}

// A stale Redfish service shows the clock as it stood.
func TestIPMIClockStale(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "counted", machines.Replace(countedSet, "\nipmi:\n",
		"\n  surface-life: {redfish: {restart: 30s}}\nipmi:\n")))
	l := lanOf(t, r)
	l.setsTime("forward", l.operates(), 0, epoch.Add(time.Hour))
	before := managerTime(t, r)
	adminWant(t, r.n, 204, "POST", "/admin/v1/surface/set", `{"controller":"bmc","surface":"redfish","state":"stale"}`)
	advanced(t, r.n, "10s")
	if got := managerTime(t, r); got != before {
		t.Errorf("stale, the manager shows %s, want %s", got, before)
	}
	if got := l.time(l.in(replayAccount)); !got.Equal(epoch.Add(time.Hour + 10*time.Second)) {
		t.Errorf("as Redfish is stale the time is %v", got)
	}
}

// countedLifed gives the IPMI of the counted machine's BMC a life of its own.
var countedLifed = machines.Replace(countedSet, "\nipmi:\n", "\n  surface-life: {ipmi: {restart: 30s}}\nipmi:\n")

// overflows leaves the log of the counted machine no room for what wantKept adds last.
var overflows = machines.Replace(countedSet, "capacity: 6", "capacity: 5")

// wantKept fills the log of r, with the clock set, and checks that meets changes nothing of either.
func wantKept(t *testing.T, r *replay, meets func(t *testing.T, r *replay, snap string)) {
	t.Helper()
	l := lanOf(t, r)
	s := l.operates()
	forward := epoch.Add(1000 * time.Hour)
	l.setsTime("forward", s, 0, forward)
	l.clears("a clear", s, 0, l.reserves(s))
	l.adds("an event", s, 0, "eeee02aaaaaaaa20000412406f01ffff")
	l.adds("another", s, 0, "eeee02ffffffffa5a6a7a8a9aaabacad")
	pulls(t, r)
	reseats(t, r)
	l.adds("an event", s, 0, "eeee02aaaaaaaa20000412406f02ffff")
	l.adds("one too many", s, 0xd0, "eeee02aaaaaaaa20000412406f02ffff")
	records, info := l.records(s), l.logInfo(s)
	if len(records) != 5 || info.support != 0x82 || int64(info.erased) != forward.Unix() {
		t.Fatalf("the log is %+v with %q", info, records)
	}
	ahead := l.time(s).Sub(r.n.clk.Now())
	held := l.reserves(s)
	meets(t, r, snapshotOf(t, r.n))
	s = l.operates()
	l.clears("a clear under the reservation of before", s, 0xc5, held)
	l.wantRecords("afterwards", s, records...)
	if got := l.logInfo(s); got != info {
		t.Errorf("afterwards the log is %+v, want %+v", got, info)
	}
	if got := l.time(s).Sub(r.n.clk.Now()); got != ahead {
		t.Errorf("afterwards the clock is %v ahead, want %v", got, ahead)
	}
}

// A snapshot taken before the log told IPMI anything has neither its history nor a clock set.
func TestIPMIEventLogRestored(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "counted"))
	l := lanOf(t, r)
	const captured = `"added":"2025-12-31T23:00:00Z"`
	first := snapshotOf(t, r.n)
	if strings.Count(first, captured) != 1 {
		t.Fatalf("the snapshot holds no date of the last entry captured: %s", first)
	}
	pulls(t, r)
	snap := snapshotOf(t, r.n)
	at := epoch.UTC().Format(time.RFC3339Nano)
	was := `"added":"` + at + `"`
	if strings.Contains(snap, "clockAhead") || strings.Count(snap, was) != 1 {
		t.Fatalf("the snapshot holds a clock, or no date of the last entry: %s", snap)
	}
	adminWant(t, r.n, 204, "POST", "/admin/v1/restore", strings.Replace(snap, ","+was, "", 1))
	s := l.operates()
	if got := l.logInfo(s); got.added != uint32(epoch.Unix()) || got.erased != 0xffffffff { //nolint:gosec // a test's time
		t.Errorf("restored from before, the log is %+v", got)
	}
	adminWant(t, r.n, 204, "POST", "/admin/v1/restore", strings.Replace(first, ","+captured, "", 1))
	if got := l.logInfo(l.operates()); got.added != 0x6955aaf0 {
		t.Errorf("restored from before any event, the log is %+v", got)
	}
	const entry = `"entry":"card-out"`
	for what, broken := range map[string]string{
		"a record and an entry":    strings.Replace(snap, entry, entry+`,"record":"`+capturedRecord+`"`, 1),
		"a record of another type": strings.Replace(snap, entry, `"entry":"","record":"`+strings.Repeat("03", 16)+`"`, 1),
		"a record cut short":       strings.Replace(snap, entry, `"entry":"","record":"020202"`, 1),
	} {
		if broken == snap {
			t.Fatalf("%s: the snapshot is as it was", what)
		}
		adminWant(t, r.n, 400, "POST", "/admin/v1/restore", broken)
	}
}

// A stale surface reads the log and the clock as they were, and writes the log as it is.
func TestIPMIEventLogStale(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "counted", countedLifed))
	l := lanOf(t, r)
	s := l.operates()
	before := l.logInfo(s)
	ipmiSet(t, r.n, "stale", 204)
	advanced(t, r.n, "10s")
	if got := l.adds("a record", s, 0, "eeee02aaaaaaaa20000412406f01ffff"); got != 5 {
		t.Errorf("stale, a record has the id %d, want 5", got)
	}
	l.setsTime("forward", s, 0, epoch.Add(time.Hour))
	l.wantRecords("stale", s, capturedRecord)
	if got := l.logInfo(s); got != before {
		t.Errorf("stale, the log is %+v, want %+v", got, before)
	}
	if got := l.time(s); !got.Equal(epoch) {
		t.Errorf("stale, the time is %v, want %v", got, epoch)
	}
	if got := len(shownEntries(t, r)); got != 3 {
		t.Errorf("Redfish shows %d entries, want 3", got)
	}
	ipmiSet(t, r.n, "up", 204)
	l.wantRecords("up again", s, capturedRecord, dated(5, epoch.Add(10*time.Second), "20000412406f01ffff"))
	if got := l.time(s); !got.Equal(epoch.Add(time.Hour)) {
		t.Errorf("up again, the time is %v, want what was set", got)
	}
}

// A set that names no event log serves none, claims none, and has its Redfish log and its DateTime as they were.
func TestIPMINoEventLog(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "counted", machines.Replace(countedSet, selLine, "")))
	l := lanOf(t, r)
	s := l.operates()
	for _, command := range []uint8{getLogInfo, reserveLog, getLogEntry, addLogEntry, clearLog, getLogTime, setLogTime} {
		l.answers("without a log", s, 0xd5, storageFn, command)
	}
	if got := l.runs("the device", s, 0, 0x01); got[5] != 0x8b {
		t.Errorf("the device supports %#x, want no event log", got[5])
	}
	advanced(t, r.n, "10s")
	if got := managerTime(t, r); got != "2026-01-01T02:00:00+02:00" {
		t.Errorf("the manager shows %s, want what was captured", got)
	}
	pulls(t, r)
	if got := len(shownEntries(t, r)); got != 3 {
		t.Errorf("Redfish shows %d entries, want 3", got)
	}
	if snap := snapshotOf(t, r.n); strings.Contains(snap, `"added"`) || strings.Contains(snap, "clockAhead") {
		t.Errorf("the snapshot tells of the event log of IPMI")
	}
	if !sourcedRow(r.n, operator.Sourced{Controller: "bmc", Name: "IPMI event log", Value: "none", From: "provisional"}) {
		t.Errorf("no row says that there is no event log: %+v", r.n.Validity().Source)
	}
}

func TestIPMIEventLogRows(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "counted"))
	for _, row := range []operator.Sourced{
		{Name: "IPMI event log", Value: "events", From: "manual"},
		{Name: "IPMI event log entries without a record", Value: "note", From: "manual"},
		{Name: "IPMI captured event log entries without a record", Value: "1", From: "manual"},
		{Name: "IPMI clock place", Value: "/redfish/v1/Managers/1#/DateTime", From: "manual"},
	} {
		row.Controller = "bmc"
		if !sourcedRow(r.n, row) {
			t.Errorf("no row %+v among %+v", row, r.n.Validity().Source)
		}
	}
	// Without a place IPMI alone has the clock.
	r = modelServed(t, levelRig(t, "counted", machines.Replace(countedSet, selLine, "  sel: {log: events}\n")))
	l := lanOf(t, r)
	l.setsTime("forward", l.operates(), 0, epoch.Add(time.Hour))
	if got := l.time(l.in(replayAccount)); !got.Equal(epoch.Add(time.Hour)) {
		t.Errorf("without a place the time is %v, want what was set", got)
	}
	if got := managerTime(t, r); got != "2026-01-01T02:00:00+02:00" {
		t.Errorf("without a place the manager shows %s, want what was captured", got)
	}
	if !sourcedRow(r.n, operator.Sourced{Controller: "bmc", Name: "IPMI clock place", From: "provisional",
		Value: "none, so that Redfish does not show the clock that IPMI sets"}) {
		t.Errorf("no row says that no place shows the clock: %+v", r.n.Validity().Source)
	}
	// Without a family's word the device claims the log that is served.
	for sel, want := range map[string]byte{selLine: 0x8f, "": 0x8b} {
		r := modelServed(t, levelRig(t, "counted", machines.Replace(countedSet, selLine, sel),
			machines.Replace(countedFamily, "support: [sensors, sdrs, sel, fru, chassis], ", "")))
		l := lanOf(t, r)
		if got := l.runs("the device", l.in(replayAccount), 0, 0x01); got[5] != want {
			t.Errorf("the device supports %#x, want %#x", got[5], want)
		}
	}
}

// A clock at a place that has no date and time, or that shows something else, is refused by a check and by a start alike.
func TestIPMIClockRefused(t *testing.T) {
	t.Parallel()
	const manager, date = "/redfish/v1/Managers/1#", `DateTime: "2026-01-01T02:00:00+02:00"`
	for name, changes := range map[string][]machines.Change{
		"no such member":    {machines.Replace(countedSet, manager+`/DateTime"`, manager+`/Date"`)},
		"no such resource":  {machines.Replace(countedSet, manager+`/DateTime"`, `/redfish/v1/Managers/2#/DateTime"`)},
		"a text":            {machines.Replace(countedSet, manager+`/DateTime"`, manager+`/ManagerType"`)},
		"a name":            {machines.Replace(countedSet, manager+`/DateTime"`, manager+`/Name"`)},
		"no date":           {machines.Replace(countedMachine, date, `DateTime: "0000-00-00T00:00:00Z"`)},
		"a date before all": {machines.Replace(countedMachine, date, `DateTime: "0001-01-01T00:00:00Z"`)},
		"a description": {machines.Replace(countedSet, manager+`/DateTime"`, manager+`/Description"`),
			machines.Replace(countedMachine, date, date+`, Description: "2026-01-01T02:00:00+02:00"`)},
		"a date in an array": {machines.Replace(countedSet, manager+`/DateTime"`, manager+`/Dates/0"`),
			machines.Replace(countedMachine, date, date+`, Dates: ["2026-01-01T02:00:00+02:00"]`)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg := levelRig(t, "counted", changes...)
			_, started := cfg.New(t, clock.NewDriven(epoch))
			for what, err := range map[string]error{"a check": cfg.Check(t), "a start": started} {
				var u *Unmodelled
				if !errors.Is(err, controller.ErrClockPlace) || !errors.As(err, &u) {
					t.Errorf("%s: %v, want %v", what, err, controller.ErrClockPlace)
				}
			}
		})
	}
}
