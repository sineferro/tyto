// SPDX-License-Identifier: BSD-3-Clause

package ipmi_test

import (
	"bytes"
	"cmp"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sineferro/tyto/controller/ipmitable"
	"github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/internal/ipmi/sel"
	view "github.com/sineferro/tyto/view/ipmi"
)

// The commands of the event log.
const (
	getLogInfo  = 0x40
	reserveLog  = 0x42
	getLogEntry = 0x43
	addLogEntry = 0x44
	clearLog    = 0x47
	getLogTime  = 0x48
	setLogTime  = 0x49
)

// logDesk is an event log of records, each the next one's neighbour.
type logDesk struct {
	info    ipmitable.EventLogInfo
	records []sel.Record
	clock   time.Time
}

func (l logDesk) Info() ipmitable.EventLogInfo { return l.info }

func (l logDesk) Entry(id uint16) (r sel.Record, next uint16, ok bool) {
	for n, r := range l.records {
		if r.ID() != id && (id != ipmitable.FirstEvent || n != 0) && (id != ipmitable.LastEvent || n != len(l.records)-1) {
			continue
		}
		if n+1 < len(l.records) {
			return r, l.records[n+1].ID(), true
		}
		return r, ipmitable.LastEvent, true
	}
	return r, 0, false
}

func (d *desk) EventLog() ipmitable.EventLog { return d.log }
func (d *desk) Clock() time.Time             { return d.log.clock }

func (d *desk) AddRecord(r sel.Record) (uint16, error) { return 0x1234, d.ask("add %x", r) }
func (d *desk) DropRecord() error                      { return d.ask("drop") }
func (d *desk) ClearLog() error                        { return d.ask("clear") }

func (d *desk) SetClock(t time.Time) error {
	if t.IsZero() {
		return cmp.Or(d.err, ipmitable.ErrField)
	}
	return d.ask("clock %d", t.Unix())
}

func logDeskOf() *desk {
	d := deskOf()
	d.log = logDesk{clock: time.Unix(0x01020304, 5), info: ipmitable.EventLogInfo{Entries: 0x102,
		Added: time.Unix(0x0a0b0c0d, 0), Erased: time.Unix(0x11223344, 0)},
		records: []sel.Record{{5, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}, {7, 0, 0xc0}}}
	return d
}

// logCases are requests of the commands of the event log to a desk, under no reservation, with what is answered and what the
// desk is asked.
var logCases = []struct {
	name    string
	command uint8
	data    []byte
	code    uint8
	out     []byte
	asked   string
}{
	{"the log", getLogInfo, nil, 0, []byte{0x51, 2, 1, 0xff, 0xff, 0x0d, 0x0c, 0x0b, 0x0a, 0x44, 0x33, 0x22, 0x11, 0x02}, ""},
	{"the log, long", getLogInfo, []byte{0}, 0xc7, nil, ""},
	{"a reservation", reserveLog, nil, 0, []byte{1, 0}, ""},
	{"a reservation, long", reserveLog, []byte{0}, 0xc7, nil, ""},

	{"the first record", getLogEntry, []byte{0, 0, 0, 0, 0, 0xff}, 0,
		[]byte{7, 0, 5, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}, ""},
	{"the last record", getLogEntry, []byte{0, 0, 0xff, 0xff, 0, 3}, 0, []byte{0xff, 0xff, 7, 0, 0xc0}, ""},
	{"a record by its id", getLogEntry, []byte{0, 0, 5, 1, 0, 2}, 0, []byte{7, 0, 5, 1}, ""},
	{"all its bytes by their count", getLogEntry, []byte{0, 0, 7, 0, 0, 16}, 0,
		append([]byte{0xff, 0xff, 7, 0, 0xc0}, make([]byte, 13)...), ""},
	{"a part without a reservation", getLogEntry, []byte{0, 0, 5, 1, 1, 1}, 0, []byte{7, 0, 1}, ""},
	{"a part past its end", getLogEntry, []byte{0, 0, 5, 1, 15, 16}, 0, []byte{7, 0, 15}, ""},
	{"a whole one from past its end", getLogEntry, []byte{0, 0, 5, 1, 16, 0xff}, 0,
		[]byte{7, 0, 5, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}, ""},
	{"a part from past its end", getLogEntry, []byte{0, 0, 5, 1, 16, 1}, 0xcc, nil, ""},
	{"more than a record has", getLogEntry, []byte{0, 0, 5, 1, 0, 17}, 0xcc, nil, ""},
	{"a record there is not, and more than it has", getLogEntry, []byte{0, 0, 6, 0, 16, 17}, 0xcb, nil, ""},
	{"one under no reservation that holds", getLogEntry, []byte{1, 0, 6, 0, 0, 0xff}, 0xc5, nil, ""},
	{"a record, short", getLogEntry, []byte{0, 0, 5, 1, 0}, 0xc7, nil, ""},
	{"a record, long", getLogEntry, []byte{0, 0, 5, 1, 0, 1, 0}, 0xc7, nil, ""},

	{"an event", addLogEntry, record(0x02), 0, []byte{0x34, 0x12}, "add eeee02aaaaaaaaaaaaaaaaaaaaaaaaaa"},
	{"an OEM's", addLogEntry, record(0xc0), 0, []byte{0xee, 0xee}, "drop"},
	{"one of no type", addLogEntry, record(0x03), 0, []byte{0xee, 0xee}, "drop"},
	{"an event, short", addLogEntry, record(0x02)[:15], 0xc7, nil, ""},
	{"an event, long", addLogEntry, append(record(0x02), 0), 0xc7, nil, ""},

	{"a clear without a reservation", clearLog, []byte{0, 0, 'C', 'L', 'R', 0xaa}, 0xc5, nil, ""},
	{"the status of one without", clearLog, []byte{0, 0, 'C', 'L', 'R', 0}, 0xc5, nil, ""},
	{"a clear by another word", clearLog, []byte{0, 0, 'C', 'L', 'S', 0xaa}, 0xcc, nil, ""},
	{"a clear of another kind", clearLog, []byte{0, 0, 'C', 'L', 'R', 1}, 0xcc, nil, ""},
	{"a clear, short", clearLog, []byte{0, 0, 'C', 'L', 'R'}, 0xc7, nil, ""},
	{"a clear, long", clearLog, []byte{0, 0, 'C', 'L', 'R', 0xaa, 0}, 0xc7, nil, ""},

	{"the time", getLogTime, nil, 0, []byte{4, 3, 2, 1}, ""},
	{"the time, long", getLogTime, []byte{0}, 0xc7, nil, ""},
	{"a time set", setLogTime, []byte{0xfe, 0xff, 0xff, 0xff}, 0, nil, "clock 4294967294"},
	{"no time set", setLogTime, []byte{0xff, 0xff, 0xff, 0xff}, 0xcc, nil, ""},
	{"a time set, short", setLogTime, []byte{0, 0, 0}, 0xc7, nil, ""},
	{"a time set, long", setLogTime, []byte{0, 0, 0, 0, 0}, 0xc7, nil, ""},
}

// record is an Add SEL Entry's of a type, which says an id of its own.
func record(kind byte) []byte {
	return append([]byte{0xee, 0xee, kind}, bytes.Repeat([]byte{0xaa}, 13)...)
}

func TestLogCommands(t *testing.T) {
	t.Parallel()
	for _, c := range logCases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			d := logDeskOf()
			r := tabled(t, d, view.Config{SEL: true})
			m, err := r.raised(r.console(1), as("root"), ipmi.PrivilegeOperator).Command(r.ctx, storage, c.command, c.data...)
			var want error
			if c.code != 0 {
				want = code(c.code)
			}
			wantErr(t, "the answer", err, want)
			if !bytes.Equal(m.Data, c.out) {
				t.Errorf("answered % x, want % x", m.Data, c.out)
			}
			if got := fmt.Sprint(d.asked); got != "["+c.asked+"]" {
				t.Errorf("it asks the desk %s, want %q", got, c.asked)
			}
		})
	}
}

// What a log cannot say in the bytes there are is the most, or that it is not told.
func TestLogInfoLimits(t *testing.T) {
	t.Parallel()
	d := logDeskOf()
	d.log.info = ipmitable.EventLogInfo{Entries: 1 << 16, Overflow: true}
	r := tabled(t, d, view.Config{SEL: true})
	s := r.login(r.console(1), as("root"))
	m, err := s.Command(r.ctx, storage, getLogInfo)
	want := append(append([]byte{0x51}, bytes.Repeat([]byte{0xff}, 12)...), 0x82)
	if err != nil || !bytes.Equal(m.Data, want) {
		t.Errorf("answered % x, %v, want % x", m.Data, err, want)
	}
}

// A log that stores nothing a client adds, and one that gives whole records alone.
func TestLogSettings(t *testing.T) {
	t.Parallel()
	d := logDeskOf()
	r := tabled(t, d, view.Config{SEL: true, LogAddsDropped: true, LogReadsWhole: true, Codes: view.Codes{Field: 0xc9}})
	s := r.raised(r.console(1), as("root"), ipmi.PrivilegeOperator)
	for _, kind := range []byte{2, 0xc0} {
		m, err := s.Command(r.ctx, storage, addLogEntry, record(kind)...)
		if err != nil || !bytes.Equal(m.Data, []byte{0xff, 0xff}) || !slices.Equal(d.asked, []string{"drop"}) {
			t.Errorf("an add of type %#x answers % x, %v, and asks the desk %q", kind, m.Data, err, d.asked)
		}
		d.asked = nil
	}
	m, err := s.Command(r.ctx, storage, getLogEntry, 0, 0, 7, 0, 0, 0xff)
	if want := append([]byte{0xff, 0xff, 7, 0, 0xc0}, make([]byte, 13)...); err != nil || !bytes.Equal(m.Data, want) {
		t.Errorf("a whole record is % x, %v, want % x", m.Data, err, want)
	}
	for _, part := range [][]byte{{0, 0, 7, 0, 1, 0xff}, {0, 0, 7, 0, 0, 16}, {1, 0, 6, 0, 0, 1}} {
		_, err := s.Command(r.ctx, storage, getLogEntry, part...)
		wantErr(t, fmt.Sprintf("a part, % x", part), err, code(0xca))
	}
}

// A reservation holds for parts and for a clear until another is given, a client asks to add a record or clears the log, or
// every session ends.
func TestLogReservation(t *testing.T) {
	t.Parallel()
	d := logDeskOf()
	ended := uint64(0)
	r := tabled(t, d, view.Config{SEL: true, Records: repositoryOf(t), Ended: func() uint64 { return ended }})
	s := r.raised(r.console(1), as("root"), ipmi.PrivilegeOperator)
	run := func(what string, want uint8, command uint8, data ...byte) []byte {
		t.Helper()
		m, err := s.Command(r.ctx, storage, command, data...)
		if want != 0 {
			wantErr(t, what, err, code(want))
		} else {
			wantErr(t, what, err, nil)
		}
		return m.Data
	}
	uses := func(what string, want uint8, id []byte) {
		t.Helper()
		got := run(what+", a part", want, getLogEntry, id[0], id[1], 5, 1, 14, 2)
		if want == 0 && !bytes.Equal(got, []byte{7, 0, 14, 15}) {
			t.Errorf("%s, a part is % x", what, got)
		}
		got = run(what+", the status", want, clearLog, id[0], id[1], 'C', 'L', 'R', 0)
		if want == 0 && !bytes.Equal(got, []byte{1}) {
			t.Errorf("%s, the status of a clear is % x", what, got)
		}
	}
	first := run("a reservation", 0, reserveLog)
	uses("held", 0, first)
	sensors := run("one of the sensor records", 0, reserveRepository)
	uses("held beside one of the sensor records", 0, first)
	second := run("another reservation", 0, reserveLog)
	run("a part of a sensor record under its own", 0, getRecord, sensors[0], sensors[1], 0, 0, 1, 4)
	uses("the one before", 0xc5, first)
	uses("the one after", 0, second)
	d.err = ipmitable.ErrState
	run("a clear that is refused", 0xd5, clearLog, second[0], second[1], 'C', 'L', 'R', 0xaa)
	d.asked, d.err = nil, nil
	uses("a clear having been refused", 0, second)
	if got := run("a clear", 0, clearLog, second[0], second[1], 'C', 'L', 'R', 0xaa); !bytes.Equal(got, []byte{1}) {
		t.Errorf("a clear answers % x, want that it is done", got)
	}
	if got := fmt.Sprint(d.asked); got != "[clear]" {
		t.Errorf("the desk is asked %s, want a clear", got)
	}
	uses("the log having been cleared", 0xc5, second)
	for _, add := range []struct {
		what string
		kind byte
		err  error
		code uint8
	}{{"stored", 2, nil, 0}, {"dropped", 3, nil, 0}, {"refused", 2, ipmitable.ErrState, 0xd5}} {
		held := run("one before an add", 0, reserveLog)
		run("an add, short", 0xc7, addLogEntry, record(2)[:15]...)
		uses("an add having been no request of one", 0, held)
		d.err = add.err
		run("an add that is "+add.what, add.code, addLogEntry, record(add.kind)...)
		d.err = nil
		uses("an add having been "+add.what, 0xc5, held)
	}

	third := run("a third", 0, reserveLog)
	ended++
	s = r.raised(r.console(2), as("root"), ipmi.PrivilegeOperator)
	uses("every session having ended", 0xc5, third)
	fourth := run("a fourth", 0, reserveLog)
	uses("held again", 0, fourth)
	r.engine.End()
	s = r.raised(r.console(3), as("root"), ipmi.PrivilegeOperator)
	uses("the engine having ended", 0xc5, fourth)
}

func TestLogRefusals(t *testing.T) {
	t.Parallel()
	d := logDeskOf()
	r := tabled(t, d, view.Config{SEL: true, Codes: view.Codes{Full: 0xd0, Length: 0xc8, Field: 0xc9}})
	s := r.raised(r.console(1), as("root"), ipmi.PrivilegeOperator)
	for _, c := range []struct {
		err  error
		code uint8
	}{{ipmitable.ErrFull, 0xd0}, {ipmitable.ErrState, 0xd5}, {ipmitable.ErrBusy, 0xc0}} {
		d.err = c.err
		m, err := s.Command(r.ctx, storage, reserveLog)
		wantErr(t, "a reservation", err, nil)
		for _, request := range []struct {
			what    string
			command uint8
			data    []byte
		}{
			{"a clear", clearLog, append(bytes.Clone(m.Data), 'C', 'L', 'R', 0xaa)}, // before an add, which ends the reservation
			{"an event", addLogEntry, record(2)}, {"another record", addLogEntry, record(3)},
			{"a time", setLogTime, []byte{0, 0, 0, 0}}, {"no time", setLogTime, []byte{0xff, 0xff, 0xff, 0xff}},
		} {
			m, err := s.Command(r.ctx, storage, request.command, request.data...)
			wantErr(t, fmt.Sprintf("%s refused with %v", request.what, c.err), err, code(c.code))
			if len(m.Data) != 0 {
				t.Errorf("%s refused with %v tells % x", request.what, c.err, m.Data)
			}
		}
	}
	d.err = nil
	for command, want := range map[uint8]uint8{getLogInfo: 0xc8, reserveLog: 0xc8, getLogEntry: 0xc8, addLogEntry: 0xc8,
		clearLog: 0xc8, getLogTime: 0xc8, setLogTime: 0xc8} {
		_, err := s.Command(r.ctx, storage, command, 0)
		wantErr(t, fmt.Sprintf("%02x, of one byte", command), err, code(want))
	}
	_, err := s.Command(r.ctx, storage, setLogTime, 0xff, 0xff, 0xff, 0xff)
	wantErr(t, "no time", err, code(0xc9))
	_, err = s.Command(r.ctx, storage, clearLog, 0, 0, 'C', 'L', 'R', 7)
	wantErr(t, "a clear of another kind", err, code(0xc9))
}

// A command that reads the log needs the level of a user and one that writes it that of an operator. None is served without
// a log, nor are those that no common client needs with one.
func TestLogLevels(t *testing.T) {
	t.Parallel()
	served := tabled(t, logDeskOf(), view.Config{SEL: true})
	user := served.login(served.console(1), as("root"))
	operator := served.raised(served.console(2), as("root"), ipmi.PrivilegeOperator)
	low := as("root")
	low.Role = 0x11
	callback := served.login(served.console(3), low)
	without := tabled(t, logDeskOf(), view.Config{})
	none := without.raised(without.console(1), as("root"), administrator)
	for _, c := range logCases {
		if c.code != 0 {
			continue
		}
		writes := c.command == addLogEntry || c.command == setLogTime
		_, err := user.Command(served.ctx, storage, c.command, c.data...)
		if writes {
			wantErr(t, c.name+" as a user", err, code(0xd4))
		} else {
			wantErr(t, c.name+" as a user", err, nil)
		}
		_, err = operator.Command(served.ctx, storage, c.command, c.data...)
		wantErr(t, c.name+" as an operator", err, nil)
		_, err = callback.Command(served.ctx, storage, c.command, c.data...)
		wantErr(t, c.name+" at the callback level", err, code(0xd4))
		_, err = none.Command(without.ctx, storage, c.command, c.data...)
		wantErr(t, c.name+" without a log", err, code(0xc1))
	}
	_, err := user.Command(served.ctx, storage, clearLog, 0, 0, 'C', 'L', 'R', 0xaa)
	wantErr(t, "a clear as a user", err, code(0xd4))
	for _, command := range []uint8{0x41, 0x45, 0x46, 0x5c, 0x5d} {
		_, err := operator.Command(served.ctx, storage, command)
		wantErr(t, fmt.Sprintf("%02x", command), err, code(0xc1))
	}
}

// FuzzLogCommands holds the commands of the event log to their forms: what a refused one asks of the desk is nothing, and an
// answer is of its command's length.
func FuzzLogCommands(f *testing.F) {
	for _, c := range logCases {
		f.Add(c.command, c.data)
	}
	f.Add(uint8(clearLog), []byte{1, 0, 'C', 'L', 'R', 0xaa})
	f.Add(uint8(getLogEntry), []byte{1, 0, 5, 1, 15, 0xff})
	lengths := map[uint8]int{getLogInfo: 14, reserveLog: 2, addLogEntry: 2, clearLog: 1, getLogTime: 4, setLogTime: 0}
	f.Fuzz(func(t *testing.T, command uint8, data []byte) {
		want, ours := lengths[command]
		if !ours && command != getLogEntry || len(data) > 64 {
			t.Skip()
		}
		d := logDeskOf()
		r := tabled(t, d, view.Config{SEL: true})
		s := r.raised(r.console(1), as("root"), ipmi.PrivilegeOperator)
		_, err := s.Command(r.ctx, storage, reserveLog)
		wantErr(t, "a reservation", err, nil)
		m, err := s.Command(r.ctx, storage, command, data...)
		if err != nil {
			if len(m.Data) != 0 || len(d.asked) != 0 {
				t.Fatalf("refused with %v, answered % x and asked %q", err, m.Data, d.asked)
			}
			return
		}
		if command == getLogEntry {
			want = 2 + 16
			if data[5] != 0xff {
				want = 2 + min(int(data[5]), 16-int(data[4]))
			}
		}
		if len(m.Data) != want {
			t.Fatalf("answered % x, want %d bytes", m.Data, want)
		}
		asked := "[]"
		switch command {
		case addLogEntry:
			if asked = "[drop]"; data[2] == 2 {
				asked = fmt.Sprintf("[add %x]", data)
			}
		case setLogTime:
			asked = fmt.Sprintf("[clock %d]", uint32(data[0])|uint32(data[1])<<8|uint32(data[2])<<16|uint32(data[3])<<24)
		case clearLog:
			if data[5] == 0xaa {
				asked = "[clear]"
			}
		}
		if got := fmt.Sprint(d.asked); got != asked {
			t.Fatalf("asked %s, want %s", got, asked)
		}
	})
}
