// SPDX-License-Identifier: BSD-3-Clause

package ipmi_test

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sineferro/tyto/controller/ipmitable"
	"github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/internal/rmcp"
	"github.com/sineferro/tyto/testing/ipmiclient"
	view "github.com/sineferro/tyto/view/ipmi"
)

// The user and channel commands.
const (
	setChannelAccess = 0x40
	getChannelAccess = 0x41
	getChannelInfo   = 0x42
	setUserAccess    = 0x43
	getUserAccess    = 0x44
	setUserName      = 0x45
	getUserName      = 0x46
	setUserPassword  = 0x47
)

// desk is a Table that holds what a test gives it, and tells what it was asked to write.
type desk struct {
	users        ipmitable.UserTable
	active, kept ipmitable.ChannelAccess
	asked        []string
	err          error // what each write is refused with
	// turn is what goes on as a write waits for its turn, after which may is asked; nil for no wait.
	turn func()
	may  func() error

	revision ipmi.Revision
	chassis  ipmitable.ChassisState
	boot     ipmitable.BootOptions
	booted   *ipmitable.BootChange // the last that it was asked for
	readings ipmitable.SensorReadings
	devices  map[uint8][]byte
	lan      ipmitable.LANParameters
	log      logDesk
	sol      ipmitable.SOLSettings
	oem      [][]byte // by the row
}

func (d *desk) ask(format string, args ...any) error {
	if d.turn != nil {
		d.turn()
		if err := d.may(); err != nil {
			return err
		}
	}
	d.asked = append(d.asked, fmt.Sprintf(format, args...))
	return d.err
}

func (d *desk) Users() ipmitable.UserTable                 { return d.users }
func (d *desk) SetName(id uint8, name string) error        { return d.ask("name %d %q", id, name) }
func (d *desk) Enable(id uint8, on bool) error             { return d.ask("enable %d %v", id, on) }
func (d *desk) Channel() (a, kept ipmitable.ChannelAccess) { return d.active, d.kept }

func (d *desk) SetPassword(id uint8, password string, wide bool) error {
	return d.ask("password %d %q %v", id, password, wide)
}

func (d *desk) TestPassword(id uint8, password string, wide bool) error {
	return d.ask("test %d %q %v", id, password, wide)
}

func (d *desk) SetAccess(id uint8, bits *uint8, limit ipmi.Privilege) error {
	given := "kept"
	if bits != nil {
		given = fmt.Sprintf("%02x", *bits)
	}
	return d.ask("access %d %s %d", id, given, limit)
}

func (d *desk) SetChannel(change func(active, kept *ipmitable.ChannelAccess) bool) (ipmitable.ChannelAccess, error) {
	keeps := d.err == nil && change(&d.active, &d.kept)
	word := "kept"
	if keeps {
		word = "keeping"
	}
	return d.active, d.ask("channel %02x %d, %s %02x %d", d.active.Mode, d.active.Limit, word, d.kept.Mode, d.kept.Limit)
}

// open is how a channel is used that nothing was set for: always available, without alerts.
var open = ipmitable.ChannelAccess{Mode: 0x22, Limit: administrator}

// deskOf is a desk of three users, the first of a fixed name and the second disabled.
func deskOf() *desk {
	return &desk{active: open, kept: open, boot: ipmitable.BootOptions{Served: bootServed},
		users: ipmitable.UserTable{Max: 17, Users: []ipmitable.UserEntry{
			{ID: 2, Name: "root", Enabled: true, Fixed: true, Access: 0x10, Limit: administrator},
			{ID: 3, Name: "oper", Access: 0x70, Limit: operator},
			{ID: 5, Name: "a-name-of-over-16-bytes", Enabled: true}}}}
}

func (d *desk) table(may func() error) view.Table {
	if may != nil {
		d.may = may
	}
	return d
}

// tabled is a rig of the config whose user and channel commands have d.
func tabled(t testing.TB, d *desk, cfg view.Config) *rig {
	t.Helper()
	cfg.Table = d.table
	return serving(t, cfg)
}

// padded is a request's first bytes with a text after them, filled with zeros to n bytes.
func padded(n int, text string, first ...byte) []byte {
	return append(append(first, text...), make([]byte, n-len(text))...)
}

// tableCases are requests of the user and channel commands to a desk, with what is answered and what the desk is asked.
var tableCases = []struct {
	name    string
	command uint8
	data    []byte
	code    uint8
	out     []byte
	asked   string
}{
	{"the channel", getChannelInfo, []byte{1}, 0, []byte{1, 4, 1, 0x81, 0xf2, 0x1b, 0, 0, 0}, ""},
	{"the present channel", getChannelInfo, []byte{0x0e}, 0, []byte{1, 4, 1, 0x81, 0xf2, 0x1b, 0, 0, 0}, ""},
	{"another channel", getChannelInfo, []byte{2}, 0xcc, nil, ""},
	{"a channel with a reserved bit", getChannelInfo, []byte{0x11}, 0xcc, nil, ""},
	{"no channel", getChannelInfo, nil, 0xc7, nil, ""},
	{"a channel and more", getChannelInfo, []byte{1, 0}, 0xc7, nil, ""},

	{"the access in force", getChannelAccess, []byte{1, 0x80}, 0, []byte{0x22, 4}, ""},
	{"the access kept", getChannelAccess, []byte{0x0e, 0x40}, 0, []byte{0x22, 4}, ""},
	{"the access of neither", getChannelAccess, []byte{1, 0}, 0xcc, nil, ""},
	{"the access of both", getChannelAccess, []byte{1, 0xc0}, 0xcc, nil, ""},
	{"the access with a reserved bit", getChannelAccess, []byte{1, 0x81}, 0xcc, nil, ""},
	{"the access of another channel", getChannelAccess, []byte{3, 0x80}, 0xcc, nil, ""},
	{"the access of a channel with a reserved bit", getChannelAccess, []byte{0x21, 0x80}, 0xcc, nil, ""},
	{"the access, short", getChannelAccess, []byte{1}, 0xc7, nil, ""},
	{"the access, long", getChannelAccess, []byte{1, 0x80, 0}, 0xc7, nil, ""},

	{"nothing of the access set", setChannelAccess, []byte{1, 0, 0}, 0, nil, "channel 22 4, kept 22 4"},
	{"the mode set", setChannelAccess, []byte{1, 0x90, 0}, 0, nil, "channel 10 4, kept 22 4"},
	{"the mode kept", setChannelAccess, []byte{0x0e, 0x60, 0}, 0, nil, "channel 22 4, keeping 20 4"},
	{"the limit set", setChannelAccess, []byte{1, 0, 0x82}, 0, nil, "channel 22 2, kept 22 4"},
	{"the limit kept", setChannelAccess, []byte{1, 0, 0x45}, 0, nil, "channel 22 4, keeping 22 5"},
	{"one set and the other kept", setChannelAccess, []byte{1, 0x82, 0x43}, 0, nil, "channel 02 4, keeping 22 3"},
	{"what is kept, kept again", setChannelAccess, []byte{1, 0x62, 0x44}, 0, nil, "channel 22 4, keeping 22 4"},
	{"a mode of pre-boot only", setChannelAccess, []byte{1, 0x81, 0}, 0x83, nil, ""},
	{"a shared mode", setChannelAccess, []byte{1, 0x43, 0}, 0x83, nil, ""},
	{"a reserved mode", setChannelAccess, []byte{1, 0x84, 0}, 0x83, nil, ""},
	{"a mode that is not to change", setChannelAccess, []byte{1, 0x01, 0}, 0, nil, "channel 22 4, kept 22 4"},
	{"no authentication of users", setChannelAccess, []byte{1, 0x8a, 0}, 0xcc, nil, ""},
	{"a reserved choice of the mode", setChannelAccess, []byte{1, 0xc2, 0}, 0xcc, nil, ""},
	{"a reserved choice of the limit", setChannelAccess, []byte{1, 0, 0xc4}, 0xcc, nil, ""},
	{"a limit of zero", setChannelAccess, []byte{1, 0, 0x80}, 0xcc, nil, ""},
	{"a limit of callbacks", setChannelAccess, []byte{1, 0, 0x81}, 0, nil, "channel 22 1, kept 22 4"},
	{"a limit past the last level", setChannelAccess, []byte{1, 0, 0x86}, 0xcc, nil, ""},
	{"a limit with a reserved bit", setChannelAccess, []byte{1, 0, 0x94}, 0xcc, nil, ""},
	{"a limit that is not to change, with a reserved bit", setChannelAccess, []byte{1, 0, 0x20}, 0xcc, nil, ""},
	{"the access set of another channel", setChannelAccess, []byte{0, 0x82, 0x84}, 0xcc, nil, ""},
	{"the access set of a channel with a reserved bit", setChannelAccess, []byte{0x81, 0x82, 0x84}, 0xcc, nil, ""},
	{"the access set, short", setChannelAccess, []byte{1, 0x82}, 0xc7, nil, ""},
	{"the access set, long", setChannelAccess, []byte{1, 0x82, 0x84, 0}, 0xc7, nil, ""},

	{"the null user", getUserAccess, []byte{1, 1}, 0, []byte{17, 0x82, 2, 0x0f}, ""},
	{"an enabled user", getUserAccess, []byte{0x0e, 2}, 0, []byte{17, 0x42, 2, 0x14}, ""},
	{"a disabled user", getUserAccess, []byte{1, 3}, 0, []byte{17, 0x82, 2, 0x73}, ""},
	{"an id without a user", getUserAccess, []byte{1, 4}, 0, []byte{17, 0x82, 2, 0x0f}, ""},
	{"a user of no access", getUserAccess, []byte{1, 5}, 0, []byte{17, 0x42, 2, 0x0f}, ""},
	{"the last id", getUserAccess, []byte{1, 17}, 0, []byte{17, 0x82, 2, 0x0f}, ""},
	{"an id past the last", getUserAccess, []byte{1, 18}, 0xc9, nil, ""},
	{"the id zero", getUserAccess, []byte{1, 0}, 0xc9, nil, ""},
	{"an id with a reserved bit", getUserAccess, []byte{1, 0x42}, 0xcc, nil, ""},
	{"a user on another channel", getUserAccess, []byte{2, 2}, 0xcc, nil, ""},
	{"a user on a channel with a reserved bit", getUserAccess, []byte{0x41, 2}, 0xcc, nil, ""},
	{"a user, short", getUserAccess, []byte{1}, 0xc7, nil, ""},
	{"a user, long", getUserAccess, []byte{1, 2, 0}, 0xc7, nil, ""},

	{"the level of a user", setUserAccess, []byte{0x71, 3, 2}, 0, nil, "access 3 kept 2"},
	{"the level and the access of a user", setUserAccess, []byte{0xbe, 3, 4}, 0, nil, "access 3 30 4"},
	{"every access taken", setUserAccess, []byte{0x81, 3, 0x0f}, 0, nil, "access 3 00 0"},
	{"a limit of sessions of none", setUserAccess, []byte{0x81, 3, 5, 0}, 0, nil, "access 3 00 5"},
	{"a limit of sessions", setUserAccess, []byte{0x81, 3, 5, 1}, 0xcc, nil, ""},
	{"a level of zero", setUserAccess, []byte{0x81, 3, 0}, 0xcc, nil, ""},
	{"a level past the last", setUserAccess, []byte{0x81, 3, 6}, 0xcc, nil, ""},
	{"a level with a reserved bit", setUserAccess, []byte{0x81, 3, 0x14}, 0xcc, nil, ""},
	{"the level of an id with a reserved bit", setUserAccess, []byte{0x81, 0x83, 4}, 0xcc, nil, ""},
	{"the level of a user on another channel", setUserAccess, []byte{0x82, 3, 4}, 0xcc, nil, ""},
	{"the level of a user, short", setUserAccess, []byte{0x81, 3}, 0xc7, nil, ""},
	{"the level of a user, long", setUserAccess, []byte{0x81, 3, 4, 0, 0}, 0xc7, nil, ""},

	{"a name", getUserName, []byte{2}, 0, padded(16, "root"), ""},
	{"a name that IPMI cannot hold", getUserName, []byte{5}, 0, []byte("a-name-of-over-1"), ""},
	{"the null user's name", getUserName, []byte{1}, 0, make([]byte, 16), ""},
	{"the name of an id without a user", getUserName, []byte{4}, 0, make([]byte, 16), ""},
	{"the name of an id past the last", getUserName, []byte{18}, 0xc9, nil, ""},
	{"the name of the id zero", getUserName, []byte{0}, 0xc9, nil, ""},
	{"the name of an id with a reserved bit", getUserName, []byte{0x42}, 0xcc, nil, ""},
	{"a name, short", getUserName, nil, 0xc7, nil, ""},
	{"a name, long", getUserName, []byte{2, 0}, 0xc7, nil, ""},

	{"a name set", setUserName, padded(16, "new", 4), 0, nil, `name 4 "new"`},
	{"a name of 16 bytes set", setUserName, padded(16, "exactly-16-bytes", 4), 0, nil, `name 4 "exactly-16-bytes"`},
	{"a name cleared", setUserName, padded(16, "", 3), 0, nil, `name 3 ""`},
	{"a name with more after its end", setUserName, padded(16, "new\x00x", 4), 0xcc, nil, ""},
	{"a name for an id with a reserved bit", setUserName, padded(16, "new", 0x44), 0xcc, nil, ""},
	{"a name set, short", setUserName, padded(15, "new", 4), 0xc7, nil, ""},
	{"a name set, long", setUserName, padded(17, "new", 4), 0xc7, nil, ""},

	{"a password in 16 bytes", setUserPassword, padded(16, "pw", 3, 2), 0, nil, `password 3 "pw" false`},
	{"a password in 20 bytes", setUserPassword, padded(20, "pw", 0x83, 2), 0, nil, `password 3 "pw" true`},
	{"a password of 20 bytes", setUserPassword, padded(20, strings.Repeat("p", 20), 0x83, 2), 0, nil,
		`password 3 "pppppppppppppppppppp" true`},
	{"a password with a zero in it", setUserPassword, padded(16, "p\x00w", 3, 2), 0, nil, `password 3 "p\x00w" false`},
	{"no password", setUserPassword, padded(16, "", 3, 2), 0, nil, `password 3 "" false`},
	{"a test in 16 bytes", setUserPassword, padded(16, "pw", 3, 3), 0, nil, `test 3 "pw" false`},
	{"a test in 20 bytes", setUserPassword, padded(20, "pw", 0x83, 3), 0, nil, `test 3 "pw" true`},
	{"a user enabled", setUserPassword, []byte{3, 1}, 0, nil, "enable 3 true"},
	{"a user disabled", setUserPassword, []byte{3, 0}, 0, nil, "enable 3 false"},
	{"a user enabled, with a password", setUserPassword, padded(16, "pw", 3, 1), 0, nil, "enable 3 true"},
	{"a user disabled, with a password", setUserPassword, padded(20, "pw", 0x83, 0), 0, nil, "enable 3 false"},
	{"a password of 21 bytes", setUserPassword, padded(21, strings.Repeat("p", 21), 0x83, 2), 0xcc, nil, ""},
	{"a test of 21 bytes", setUserPassword, padded(21, "pw", 0x83, 3), 0xcc, nil, ""},
	{"a user enabled, with 21 bytes", setUserPassword, padded(21, "pw", 3, 1), 0xcc, nil, ""},
	{"20 bytes where 16 are said", setUserPassword, padded(20, "pw", 3, 2), 0xc7, nil, ""},
	{"16 bytes where 20 are said", setUserPassword, padded(16, "pw", 0x83, 2), 0xc7, nil, ""},
	{"a password left out", setUserPassword, []byte{3, 2}, 0xc7, nil, ""},
	{"a test left out", setUserPassword, []byte{3, 3}, 0xc7, nil, ""},
	{"a password's id alone", setUserPassword, []byte{3}, 0xc7, nil, ""},
	{"a password's id with a reserved bit", setUserPassword, padded(16, "pw", 0x43, 2), 0xcc, nil, ""},
	{"a reserved operation", setUserPassword, padded(16, "pw", 3, 4), 0xcc, nil, ""},
}

func TestTableCommands(t *testing.T) {
	for _, c := range tableCases {
		t.Run(c.name, func(t *testing.T) {
			d := deskOf()
			r := tabled(t, d, view.Config{})
			s := r.raised(r.console(1), as("root"), administrator)
			m, err := s.Command(r.ctx, app, c.command, c.data...)
			if c.code != 0 {
				wantErr(t, "the answer", err, code(c.code))
			} else if err != nil {
				t.Errorf("it is refused: %v", err)
			}
			if !bytes.Equal(m.Data, c.out) {
				t.Errorf("the answer holds %x, want %x", m.Data, c.out)
			}
			if got := strings.Join(d.asked, "; "); got != c.asked {
				t.Errorf("the table was asked %q, want %q", got, c.asked)
			}
		})
	}
}

// A user disabled counts among none of the enabled, and where none is, the count says so.
func TestUserCounts(t *testing.T) {
	d := deskOf()
	d.users.Users = d.users.Users[1:2]
	r := tabled(t, d, view.Config{})
	s := r.raised(r.console(1), as("root"), operator)
	m, err := s.Command(r.ctx, app, getUserAccess, 1, 3)
	if want := []byte{17, 0x80, 1, 0x73}; err != nil || !bytes.Equal(m.Data, want) {
		t.Errorf("%x, %v, want %x", m.Data, err, want)
	}
}

// Get Channel Info counts the sessions that are open.
func TestChannelSessions(t *testing.T) {
	r := tabled(t, deskOf(), view.Config{})
	r.raised(r.console(1), as("root"), user)
	s := r.raised(r.console(2), as("root"), user)
	if m, err := s.Command(r.ctx, app, getChannelInfo, 1); err != nil || len(m.Data) != 9 || m.Data[3] != 0x82 {
		t.Errorf("%x, %v, want two sessions", m.Data, err)
	}
}

// Each command needs its level, and the same request is served at it.
func TestTableLevels(t *testing.T) {
	for command, c := range map[uint8]struct {
		level ipmi.Privilege
		data  []byte
	}{
		setChannelAccess: {administrator, []byte{1, 0, 0}}, getChannelAccess: {user, []byte{1, 0x80}},
		getChannelInfo: {user, []byte{1}}, setUserAccess: {administrator, []byte{1, 3, 2}},
		getUserAccess: {operator, []byte{1, 2}}, setUserName: {administrator, padded(16, "new", 4)},
		getUserName: {operator, []byte{2}}, setUserPassword: {administrator, []byte{3, 1}},
	} {
		t.Run(fmt.Sprintf("command %02x", command), func(t *testing.T) {
			d := deskOf()
			r := tabled(t, d, view.Config{Levels: map[view.Command]ipmi.Privilege{{NetFn: app, Number: setLevel}: callback}})
			for _, level := range []ipmi.Privilege{c.level - 1, c.level} {
				role := rmcp.Role(0x10 | level)
				s := r.raised(r.console(uint16(level)), asking(role, as("root")), level)
				d.asked = nil
				_, err := s.Command(r.ctx, app, command, c.data...)
				if level < c.level {
					wantErr(t, "a level below", err, code(0xd4))
					if len(d.asked) != 0 {
						t.Errorf("refused, it asks the table %q", d.asked)
					}
				} else if err != nil {
					t.Errorf("at its level: %v", err)
				}
			}
			_, err := tabled(t, d, view.Config{}).console(9).Command(r.ctx, app, command, c.data...)
			wantErr(t, "outside a session", err, code(0xd4))
		})
	}
}

// What the table refuses has the code that is stated for it, or IPMI's.
func TestTableRefusals(t *testing.T) {
	stated := view.Codes{Field: 0xe1, Busy: 0xe2, State: 0xe3, Range: 0xe4, Absent: 0xe5, SamePassword: 0xe6}
	requests := map[uint8][]byte{setUserName: padded(16, "new", 4), setUserPassword: padded(16, "pw", 3, 2),
		setUserAccess: {1, 3, 4}, setChannelAccess: {1, 0x80, 0}}
	for _, c := range []struct {
		err             error
		default_, given uint8
	}{
		{ipmitable.ErrBusy, 0xc0, 0xe2}, {ipmitable.ErrState, 0xd5, 0xe3}, {ipmitable.ErrRange, 0xc9, 0xe4},
		{ipmitable.ErrNoUser, 0xcb, 0xe5}, {ipmitable.ErrField, 0xcc, 0xe1}, {ipmitable.ErrSamePassword, 0, 0xe6},
		{ipmitable.ErrPassword, 0x80, 0x80}, {ipmitable.ErrPasswordSize, 0x81, 0x81}, {errors.New("another"), 0xff, 0xff},
	} {
		t.Run(c.err.Error(), func(t *testing.T) {
			for _, codes := range []view.Codes{{}, stated} {
				want := c.default_
				if codes == stated {
					want = c.given
				}
				d := deskOf()
				r := tabled(t, d, view.Config{Codes: codes})
				s := r.raised(r.console(1), as("root"), administrator)
				d.err = c.err
				for command, data := range requests {
					m, err := s.Command(r.ctx, app, command, data...)
					if want != 0 && !errors.Is(err, code(want)) || want == 0 && err != nil || len(m.Data) != 0 {
						t.Errorf("command %02x: %x, %v, want %02x", command, m.Data, err, want)
					}
				}
			}
		})
	}
}

// The table asks, once it is a write's turn, whether the session that asks for it still may. One that has ended meanwhile is
// given no answer, and one under the command's level, as the family may state it, is refused.
func TestTableTurn(t *testing.T) {
	own := view.Config{Levels: map[view.Command]ipmi.Privilege{{NetFn: app, Number: setUserName}: operator}}
	for _, c := range []struct {
		what string
		cfg  view.Config
		turn func(r *rig, d *desk)
		want error
	}{
		{"nothing", view.Config{}, func(*rig, *desk) {}, nil},
		{"its user shut out", view.Config{}, func(r *rig, _ *desk) { r.users.limit("root", 0) }, ipmiclient.ErrSilent},
		{"its user lowered", view.Config{}, func(r *rig, _ *desk) { r.users.limit("root", operator) }, code(0xd4)},
		{"its user lowered, to the level that is stated", own, func(r *rig, _ *desk) { r.users.limit("root", operator) }, nil},
		{"its user lowered, below the stated level", own, func(r *rig, _ *desk) { r.users.limit("root", user) }, code(0xd4)},
		{"the channel lowered", view.Config{}, func(_ *rig, d *desk) { d.active.Limit = operator }, code(0xd4)},
	} {
		t.Run(c.what, func(t *testing.T) {
			d := deskOf()
			var ran int
			c.cfg.Ran = func(view.Ran) { ran++ }
			r := tabled(t, d, c.cfg)
			s := r.raised(r.console(1), as("root"), administrator)
			ran = 0
			d.turn = func() { c.turn(r, d) }
			m, err := s.Command(r.ctx, app, setUserName, padded(16, "new", 4)...)
			if !errors.Is(err, c.want) || len(m.Data) != 0 {
				t.Errorf("%x, %v, want %v", m.Data, err, c.want)
			}
			if done := len(d.asked) == 1; done != (c.want == nil) {
				t.Errorf("the table did %q", d.asked)
			}
			silent := errors.Is(c.want, ipmiclient.ErrSilent)
			if told := ran == 1; told == silent {
				t.Errorf("the command is told of %d times", ran)
			}
			if dropped := r.engine.Counts().Dropped.Session == 1; dropped != silent {
				t.Errorf("dropped %+v", r.engine.Counts().Dropped)
			}
		})
	}
	t.Run("its sessions ended", func(t *testing.T) {
		var ended atomic.Uint64
		d := deskOf()
		r := tabled(t, d, view.Config{Ended: ended.Load})
		s := r.raised(r.console(1), as("root"), administrator)
		d.turn = func() { ended.Add(1) }
		_, err := s.Command(r.ctx, app, setUserName, padded(16, "new", 4)...)
		wantErr(t, "the write", err, ipmiclient.ErrSilent)
	})
}

func TestNoTable(t *testing.T) {
	r := serving(t, view.Config{})
	s := r.raised(r.console(1), as("root"), administrator)
	for command := uint8(setChannelAccess); command <= setUserPassword; command++ {
		_, err := s.Command(r.ctx, app, command, 1)
		wantErr(t, fmt.Sprintf("command %02x", command), err, code(0xc1))
	}
	taken := map[view.Command]view.Handler{{NetFn: app, Number: getUserName}: {Level: user, Run: r.probe(user)}}
	if _, err := view.New(view.Config{Handlers: taken}, r.users, r.clk); err != nil {
		t.Errorf("a handler of a command that nothing else serves: %v", err)
	}
	_, err := view.New(view.Config{Handlers: taken, Table: deskOf().table}, r.users, r.clk)
	wantErr(t, "a handler of a command that the table serves", err, view.ErrConfig)
}

// A disabled channel takes no login and no request outside a session, and goes on with the sessions that are open, one of
// which may enable it again.
func TestChannelDisabled(t *testing.T) {
	d := deskOf()
	r := tabled(t, d, view.Config{})
	con := r.console(1)
	s := r.raised(con, as("root"), administrator)
	half := r.begun(r.console(2), as("root"), 2)
	if _, err := s.Command(r.ctx, app, setChannelAccess, 1, 0x80, 0); err != nil {
		t.Fatal(err)
	}
	r.works(s)
	if _, err := half.RAKP3(r.ctx); !errors.Is(err, ipmiclient.ErrSilent) {
		t.Errorf("the last step of a login under way: %v, want silence", err)
	}
	if _, err := con.Login(r.ctx, as("root")); !errors.Is(err, ipmiclient.ErrSilent) {
		t.Errorf("a login: %v, want silence", err)
	}
	for what, b := range map[string][]byte{
		"a request of IPMI 1.5": sealed(rmcp.Encode(rmcp.Legacy{Payload: message(app, 0x38, 1, 4)})),
		"a request of RMCP+":    sealed(rmcp.Encode(rmcp.Packet{Payload: message(app, 0x38, 1, 4)})),
	} {
		before := r.engine.Counts().Dropped.Unserved
		if answer := r.engine.Handle(address(3), b); answer != nil || r.engine.Counts().Dropped.Unserved != before+1 {
			t.Errorf("%s is answered with %x, or not counted as dropped", what, answer)
		}
	}
	if r.engine.Handle(address(3), sealed(rmcp.Encode(rmcp.Ping{Tag: 1}))) == nil {
		t.Error("a ping is not answered")
	}
	if m, err := s.Command(r.ctx, app, getChannelAccess, 1, 0x80); err != nil || !bytes.Equal(m.Data, []byte{0, 4}) {
		t.Errorf("the access in force is %x, %v", m.Data, err)
	}
	if _, err := s.Command(r.ctx, app, setChannelAccess, 1, 0xa2, 0); err != nil {
		t.Fatal(err)
	}
	r.works(r.login(con, as("root")))
}

// The channel's limit in force is the limit of new sessions, and of those that are open, which keep the lower one.
func TestChannelLimitSet(t *testing.T) {
	d := deskOf()
	r := tabled(t, d, view.Config{Limit: callback})
	s := r.raised(r.console(1), as("root"), administrator)
	d.active.Limit = operator
	if got, err := s.SetPrivilege(r.ctx, 0); err != nil || got != operator {
		t.Errorf("an open session is at level %d, %v, want the channel's %d", got, err, operator)
	}
	late := r.raised(r.console(2), as("root"), operator)
	d.active.Limit = administrator
	for what, s := range map[string]*ipmiclient.Session{"that was lowered": s, "opened under a limit": late} {
		_, err := s.SetPrivilege(r.ctx, administrator)
		wantErr(t, "the limit raised, for a session "+what, err, code(0x81))
	}
	r.raised(r.console(3), as("root"), administrator)
}

// A limit that a session sets lowers every session at once, though it is put back before any asks again.
func TestChannelLimitPutBack(t *testing.T) {
	d := deskOf()
	r := tabled(t, d, view.Config{})
	con := r.console(1)
	s, other := r.raised(con, as("root"), administrator), r.raised(r.console(2), as("root"), administrator)
	con.Fence = false // whose ping would be a datagram before the limit is put back
	for _, c := range []struct {
		what string
		data []byte
		err  error
		want ipmi.Privilege
	}{
		{"kept alone", []byte{1, 0, 0x42}, nil, administrator},
		{"refused", []byte{1, 0, 0x82}, ipmitable.ErrState, administrator},
		{"set", []byte{1, 0, 0x83}, nil, operator},
	} {
		d.err = c.err
		if _, err := s.Command(r.ctx, app, setChannelAccess, c.data...); (err == nil) != (c.err == nil) {
			t.Errorf("%s: %v", c.what, err)
		}
		d.active = open
		for who, s := range map[string]*ipmiclient.Session{"its own": s, "another": other} {
			if got, err := s.SetPrivilege(r.ctx, 0); err != nil || got != c.want {
				t.Errorf("%s: %s session is at level %d, %v, want %d", c.what, who, got, err, c.want)
			}
		}
	}
}

// The bits of the mode in force are those that the channel's capabilities tell, beside what is configured.
func TestChannelModeShown(t *testing.T) {
	d := deskOf()
	r := tabled(t, d, view.Config{Capabilities: &view.Capabilities{Login: 0x14}})
	login := func() byte {
		caps := payloadOf(t, rmcp.PayloadIPMI, r.engine.Handle(address(1),
			sealed(rmcp.Encode(rmcp.Packet{Payload: message(app, 0x38, 1, 4)}))))
		m, err := rmcp.ParseMessage(caps)
		if err != nil || len(m.Data) < 3 {
			t.Fatalf("%x, %v", m.Data, err)
		}
		return m.Data[2]
	}
	if got := login(); got != 0x04 {
		t.Errorf("the login status is %02x, want 04", got)
	}
	d.active.Mode |= 0x18
	if got := login(); got != 0x1c {
		t.Errorf("the login status is %02x, want 1c", got)
	}
	s := r.raised(r.console(2), as("root"), administrator)
	if _, err := s.Command(r.ctx, app, setChannelAccess, 1, 0x8a, 0); err != nil {
		t.Errorf("a mode that the channel has already, set again: %v", err)
	}
	_, err := s.Command(r.ctx, app, setChannelAccess, 1, 0x4a, 0)
	wantErr(t, "one that the channel is not to have after a reset", err, code(0xcc))
}

// FuzzTableCommands has a session of the top level send any data with the user and channel commands. What reaches the table is
// within what its fields can hold, and each answer is of the size of its command's.
func FuzzTableCommands(f *testing.F) {
	for _, c := range tableCases {
		f.Add(c.command, c.data)
	}
	sizes := map[uint8]int{getChannelAccess: 2, getChannelInfo: 9, getUserAccess: 4, getUserName: 16}
	f.Fuzz(func(t *testing.T, command uint8, data []byte) {
		command = setChannelAccess + command%8
		data = data[:min(len(data), 200)]
		d := &strict{desk: deskOf(), t: t}
		r := serving(t, view.Config{Table: func(func() error) view.Table { return d }})
		s := r.raised(r.console(1), as("root"), administrator)
		m, err := s.Command(r.ctx, app, command, data...)
		var refused ipmiclient.CompletionError
		switch {
		case errors.As(err, &refused):
			if !slices.Contains([]uint8{0xc7, 0xc9, 0xcc, 0x83}, uint8(refused)) || len(m.Data) != 0 || len(d.asked) != 0 {
				t.Errorf("refused with %02x and %d bytes, the table asked %d times", uint8(refused), len(m.Data), len(d.asked))
			}
		case err != nil || len(m.Data) != sizes[command] || len(d.asked) != min(1, 1-min(1, sizes[command])):
			t.Errorf("answered with %d bytes, %v, the table asked %d times", len(m.Data), err, len(d.asked))
		}
		if !d.active.Valid() || !d.kept.Valid() {
			t.Errorf("the channel is left at %+v and %+v", d.active, d.kept)
		}
	})
}

// strict is a desk that takes nothing past what the fields of a request hold.
type strict struct {
	*desk
	t *testing.T
}

func (s *strict) SetName(id uint8, name string) error {
	if id > 63 || len(name) > 16 || strings.Contains(name, "\x00") {
		s.t.Errorf("a name of %d bytes for the id %d", len(name), id)
	}
	return s.desk.SetName(id, name)
}

func (s *strict) SetPassword(id uint8, password string, wide bool) error {
	if id > 63 || len(password) > 20 || !wide && len(password) > 16 {
		s.t.Errorf("a password of %d bytes for the id %d", len(password), id)
	}
	return s.desk.SetPassword(id, password, wide)
}

func (s *strict) SetAccess(id uint8, bits *uint8, limit ipmi.Privilege) error {
	if id > 63 || limit > oem || bits != nil && *bits&^ipmitable.AccessBits != 0 {
		s.t.Errorf("a level of %d for the id %d", limit, id)
	}
	return s.desk.SetAccess(id, bits, limit)
}
