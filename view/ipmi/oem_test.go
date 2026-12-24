// SPDX-License-Identifier: BSD-3-Clause

package ipmi_test

import (
	"bytes"
	"errors"
	"slices"
	"testing"

	"github.com/sineferro/tyto/controller/ipmitable"
	"github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/testing/ipmiclient"
	view "github.com/sineferro/tyto/view/ipmi"
)

const vendor = 0x32

var maker = []byte{0x0c, 0x0b, 0x0a}

// oemServed are rows of one command that differ by the request, one whose group tells it from another's, and two that the
// table runs.
var oemServed = []view.OEMCommand{
	{OEMMatch: ipmi.OEMMatch{NetFn: vendor, Command: 1, Length: 2, Data: []byte{7}}, Level: user},
	{OEMMatch: ipmi.OEMMatch{NetFn: vendor, Command: 1, Length: -1, Data: []byte{7}}, Level: administrator, Code: 0x80},
	{OEMMatch: ipmi.OEMMatch{NetFn: ipmi.NetFnOEMGroup, Command: 1, Length: -1, Group: maker}, Level: operator, Runs: true,
		Guard: 0x81},
	{OEMMatch: ipmi.OEMMatch{NetFn: ipmi.NetFnGroup, Command: 2, Length: 3, Group: []byte{0x51}, Data: []byte{9}},
		Level: callback, Runs: true},
}

func (d *desk) OEMAnswer(row int) []byte { return d.oem[row] }

func (d *desk) RunOEM(row int, value []byte) error { return d.ask("run %d % x", row, value) }

func TestOEM(t *testing.T) {
	d := deskOf()
	d.oem = [][]byte{{1, 2}, {3}, {4}, nil}
	r := tabled(t, d, view.Config{OEM: append(slices.Clone(oemServed),
		view.OEMCommand{OEMMatch: ipmi.OEMMatch{NetFn: vendor, Command: 3, Length: -1}, Runs: true}),
		Handlers: map[view.Command]view.Handler{{NetFn: vendor, Number: 3}: {
			Run: func(view.Request) (uint8, []byte) { return 0, []byte{0x77} }},
			{NetFn: ipmi.NetFnGroup, Number: 4}: {Run: func(view.Request) (uint8, []byte) { return 0, []byte{0x77} }},
			{NetFn: ipmi.NetFnGroup, Number: 5}: {Run: func(view.Request) (uint8, []byte) { return 0, make([]byte, 247) }}}})
	sessions := map[string]*ipmiclient.Session{}
	for n, u := range []struct {
		name  string
		level ipmi.Privilege
	}{{"root", administrator}, {"oper", operator}, {"viewer", user}} {
		s := r.login(r.console(uint16(n&3)+1), as(u.name))
		if _, err := s.SetPrivilege(r.ctx, u.level); err != nil {
			t.Fatal(err)
		}
		sessions[u.name] = s
	}
	for _, c := range []struct {
		name, by string
		netFn    uint8
		command  uint8
		data     []byte
		err      error // of the table
		code     uint8
		out      []byte
		asked    string
	}{
		{"the first row that takes it", "viewer", vendor, 1, []byte{7, 0}, nil, 0, []byte{1, 2}, ""},
		{"the next where the first does not", "root", vendor, 1, []byte{7}, nil, 0x80, []byte{3}, ""},
		{"a row of a higher level", "viewer", vendor, 1, []byte{7}, nil, 0xd4, nil, ""},
		{"a request that no row takes", "root", vendor, 1, []byte{8, 0}, nil, 0xc1, nil, ""},
		{"the same of a session of no level for any", "viewer", vendor, 1, []byte{8, 0}, nil, 0xc1, nil, ""},
		{"a row of a command served already", "root", vendor, 3, nil, nil, 0, []byte{0x77}, ""},
		{"a command of no row", "root", vendor, 2, []byte{7, 0}, nil, 0xc1, nil, ""},
		{"an act of a group", "oper", 0x2e, 1, append(slices.Clone(maker), 5), nil, 0, append(slices.Clone(maker), 4),
			"run 2 05"},
		{"one of another group", "oper", 0x2e, 1, []byte{0x0c, 0x0b, 0x0b, 5}, nil, 0xc1, []byte{0x0c, 0x0b, 0x0b}, ""},
		{"a command of no row, of a group", "oper", 0x2c, 9, []byte{0x51, 1}, nil, 0xc1, []byte{0x51}, ""},
		{"less than a group", "oper", 0x2e, 1, maker[:2], nil, 0xc7, nil, ""},
		{"no group, of a command of no row", "viewer", 0x2c, 9, nil, nil, 0xc7, nil, ""},
		{"a Handler's, of a group", "viewer", 0x2c, 4, []byte{0x51, 1}, nil, 0, []byte{0x51, 0x77}, ""},
		{"a Handler's of too many bytes with the group", "viewer", 0x2c, 5, []byte{0x51}, nil, 0xca, []byte{0x51}, ""},
		{"a level too low, with the group", "viewer", 0x2e, 1, maker, nil, 0xd4, maker, ""},
		{"a guard, with the group", "oper", 0x2e, 1, maker, ipmitable.ErrGuard, 0x81, maker, "run 2 "},
		{"a refusal, with the group", "oper", 0x2e, 1, maker, ipmitable.ErrState, 0xd5, maker, "run 2 "},
		{"a write, whose value is past the row's data", "viewer", 0x2c, 2, []byte{0x51, 9, 1, 2}, nil, 0, []byte{0x51},
			"run 3 01 02"},
		{"the bootstrap credentials", "root", 0x2c, 2, []byte{0x52, 9, 1, 2}, nil, 0xc1, []byte{0x52}, ""},
	} {
		d.asked, d.err = nil, c.err
		got, err := sessions[c.by].Command(r.ctx, c.netFn, c.command, c.data...)
		var want error
		if c.code != 0 {
			want = code(c.code)
		}
		if !errors.Is(err, want) || !bytes.Equal(got.Data, c.out) {
			t.Errorf("%s: % x, %v, want % x, %v", c.name, got.Data, err, c.out, want)
		}
		var asked []string
		if c.asked != "" {
			asked = []string{c.asked}
		}
		if !slices.Equal(d.asked, asked) {
			t.Errorf("%s: the table was asked %q, want %q", c.name, d.asked, asked)
		}
	}
	if _, err := r.console(9).Command(r.ctx, vendor, 1, 7, 0); !errors.Is(err, code(0xd4)) {
		t.Errorf("a row outside a session: %v, want it refused for its level", err)
	}
}

// A session that was lowered while its act waited for its turn no longer has the level of the row.
func TestOEMLevelInTurn(t *testing.T) {
	d := deskOf()
	d.oem = make([][]byte, 4)
	r := tabled(t, d, view.Config{OEM: oemServed})
	s := r.login(r.console(1), as("oper"))
	if _, err := s.SetPrivilege(r.ctx, operator); err != nil {
		t.Fatal(err)
	}
	d.turn = func() { r.users.limit("oper", user) }
	if _, err := s.Command(r.ctx, 0x2e, 1, maker...); !errors.Is(err, code(0xd4)) || d.asked != nil {
		t.Errorf("an act whose session was lowered: %v, asked %q", err, d.asked)
	}
}
