// SPDX-License-Identifier: BSD-3-Clause

package ipmi_test

import (
	"bytes"
	"fmt"
	"slices"
	"testing"

	"github.com/sineferro/tyto/controller/ipmitable"
	"github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/internal/rmcp"
	view "github.com/sineferro/tyto/view/ipmi"
)

const (
	transport = 0x0c
	setLAN    = 0x01
	getLAN    = 0x02
)

func (d *desk) LANParameters() ipmitable.LANParameters { return d.lan }

func (d *desk) SetLANParameter(number uint8, data []byte) error {
	return d.ask("lan %d % x", number, data)
}

// laid is a desk with some parameters, one of them settable beside the progress.
func laid() *desk {
	d := deskOf()
	d.lan = ipmitable.LANParameters{ipmi.LANProgress: {Data: []byte{1}, Settable: true},
		ipmi.LANAddress: {Data: []byte{192, 0, 2, 1}, Settable: true}, ipmi.LANMask: {Data: []byte{255, 255, 255, 0}}}
	return d
}

// lanConfig is an engine on channel 6 that offers suites of its own, with authentication of IPMI 1.5 by MD5 and a password.
var lanConfig = view.Config{Channel: 6, Capabilities: &view.Capabilities{Types: 0x14},
	Suites: []view.Suite{{ID: 17}, {ID: 3, Limit: administrator}, {ID: 8, Limit: user}}}

func TestGetLANParameters(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		data []byte
		code uint8
		out  []byte
	}{
		{"one that the table has", []byte{6, 3, 0, 0}, 0, []byte{0x11, 192, 0, 2, 1}},
		{"one of this channel", []byte{0x0e, 6, 0, 0}, 0, []byte{0x11, 255, 255, 255, 0}},
		{"the progress", []byte{6, 0, 0, 0}, 0, []byte{0x11, 1}},
		{"the authentication types", []byte{6, 1, 0, 0}, 0, []byte{0x11, 0x14}},
		{"those of each level", []byte{6, 2, 0, 0}, 0, []byte{0x11, 0x14, 0x14, 0x14, 0x14, 0x14}},
		{"the number of suites", []byte{6, 22, 0, 0}, 0, []byte{0x11, 3}},
		{"the suites", []byte{6, 23, 0, 0}, 0, []byte{0x11, 0, 17, 3, 8}},
		{"their levels", []byte{6, 24, 0, 0}, 0, []byte{0x11, 0, 0x44, 2, 0, 0, 0, 0, 0, 0}},
		{"the revision alone", []byte{0x86, 3, 0, 0}, 0, []byte{0x11}},
		{"short", []byte{6, 3, 0}, 0xc7, nil},
		{"long", []byte{6, 3, 0, 0, 0}, 0xc7, nil},
		{"another channel", []byte{1, 3, 0, 0}, 0xcc, nil},
		{"a reserved bit", []byte{0x16, 3, 0, 0}, 0xcc, nil},
		{"another channel, of one there is not", []byte{1, 9, 0, 0}, 0xcc, nil},
		{"one there is not", []byte{6, 9, 0, 0}, 0x80, nil},
		{"one there is not, in a set", []byte{6, 25, 1, 0}, 0x80, nil},
		{"the revision of one there is not", []byte{0x86, 9, 0, 0}, 0x80, nil},
		{"one of the OEM", []byte{6, 192, 0, 0}, 0x80, nil},
		{"a set", []byte{6, 3, 1, 0}, 0xcc, nil},
		{"a block", []byte{6, 23, 0, 1}, 0xcc, nil},
		{"the revision with a set", []byte{0x86, 3, 1, 0}, 0xcc, nil},
		{"the revision with a block", []byte{0x86, 3, 0, 1}, 0xcc, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := tabled(t, laid(), lanConfig)
			m, err := r.raised(r.console(1), as("root"), operator).Command(r.ctx, transport, getLAN, c.data...)
			var want error
			if c.code != 0 {
				want = code(c.code)
			}
			wantErr(t, "the answer", err, want)
			if !bytes.Equal(m.Data, c.out) {
				t.Errorf("answered % x, want % x", m.Data, c.out)
			}
		})
	}
}

func TestSetLANParameters(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		data  []byte
		said  error // what the desk says
		code  uint8
		asked string
	}{
		{"one that may be set", []byte{6, 3, 192, 0, 2, 9}, nil, 0, "lan 3 c0 00 02 09"},
		{"one of this channel", []byte{0x0e, 0, 2}, nil, 0, "lan 0 02"},
		{"one set already", []byte{6, 0, 1}, ipmitable.ErrInProgress, 0x81, "lan 0 01"},
		{"a value that is not taken", []byte{6, 3, 0, 0, 0, 0}, ipmitable.ErrField, 0xcc, "lan 3 00 00 00 00"},
		{"one whose object is gone", []byte{6, 3, 0, 0, 0, 0}, ipmitable.ErrGone, 0xff, "lan 3 00 00 00 00"},
		{"one in lockdown", []byte{6, 3, 0, 0, 0, 0}, ipmitable.ErrState, 0xd5, "lan 3 00 00 00 00"},
		{"nothing", nil, nil, 0xc7, ""},
		{"a channel alone", []byte{6}, nil, 0xc7, ""},
		{"no data", []byte{6, 3}, ipmitable.ErrLength, 0xc7, "lan 3 "},
		{"another channel", []byte{1, 3, 192, 0, 2, 9}, nil, 0xcc, ""},
		{"a reserved bit", []byte{0x86, 3, 192, 0, 2, 9}, nil, 0xcc, ""},
		{"one that is only read", []byte{6, 6, 255, 0, 0, 0}, nil, 0x82, ""},
		{"one that is only read, short", []byte{6, 6}, nil, 0x82, ""},
		{"the authentication types", []byte{6, 2, 0, 0, 0, 0, 0}, nil, 0x82, ""},
		{"the levels of the suites", []byte{6, 24, 0, 0x43, 2, 0, 0, 0, 0, 0, 0}, nil, 0, "lan 24 00 43 02 00 00 00 00 00 00"},
		{"the ids of the suites", []byte{6, 23, 0, 17}, nil, 0x82, ""},
		{"one there is not", []byte{6, 9, 0}, nil, 0x80, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			d := laid()
			d.err = c.said
			r := tabled(t, d, lanConfig)
			_, err := r.raised(r.console(1), as("root"), administrator).Command(r.ctx, transport, setLAN, c.data...)
			var want error
			if c.code != 0 {
				want = code(c.code)
			}
			wantErr(t, "the answer", err, want)
			var asked []string
			if c.asked != "" {
				asked = []string{c.asked}
			}
			if !slices.Equal(d.asked, asked) {
				t.Errorf("asked %q, want %q", d.asked, asked)
			}
		})
	}
}

// An operator reads the parameters, and an administrator alone sets them.
func TestLANLevels(t *testing.T) {
	t.Parallel()
	r := tabled(t, laid(), view.Config{})
	for level, want := range map[ipmi.Privilege][2]error{
		user: {code(0xd4), code(0xd4)}, operator: {nil, code(0xd4)}, administrator: {nil, nil},
	} {
		s := r.raised(r.console(uint16(level)), asking(rmcp.Role(0x10|level), as("root")), level)
		_, err := s.Command(r.ctx, transport, getLAN, 0x0e, 3, 0, 0)
		wantErr(t, fmt.Sprintf("a read at level %d", level), err, want[0])
		_, err = s.Command(r.ctx, transport, setLAN, 0x0e, 3, 0, 0, 0, 0)
		wantErr(t, fmt.Sprintf("a set at level %d", level), err, want[1])
	}
}
