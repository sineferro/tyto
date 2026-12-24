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
	setBootOptions = 0x08
	getBootOptions = 0x09

	bootServed = 1<<ipmi.BootProgress | 1<<ipmi.BootClearing | 1<<ipmi.BootAcknowledge | 1<<ipmi.BootFlagsOption
)

func (d *desk) BootOptions() ipmitable.BootOptions { return d.boot }

func (d *desk) SetBootOption(c ipmitable.BootChange) error {
	d.booted = &c
	return d.ask("%s", changeText(c))
}

func changeText(c ipmitable.BootChange) string {
	return fmt.Sprintf("boot %d, invalid %v, mask %02x, %+v", c.Parameter, c.Invalid, c.Mask, c.Value)
}

// bootSets are requests of Set System Boot Options to a desk, with the code and what the desk is asked.
var bootSets = []struct {
	name  string
	data  []byte
	code  uint8
	asked *ipmitable.BootChange
}{
	{"begun", []byte{0, 1}, 0, &ipmitable.BootChange{Parameter: 0, Value: &ipmitable.BootOptions{InProgress: true}}},
	{"complete", []byte{0, 0}, 0, &ipmitable.BootChange{Parameter: 0, Value: &ipmitable.BootOptions{}}},
	{"a commit", []byte{0, 2}, 0x81, nil},
	{"a commit, long", []byte{0, 2, 0}, 0xc7, nil},
	{"a state there is not", []byte{0, 3}, 0xcc, nil},
	{"a state with a reserved bit", []byte{0, 5}, 0xcc, nil},
	{"a state, long", []byte{0, 1, 0}, 0xc7, nil},
	{"clearing", []byte{3, 0x1f}, 0, &ipmitable.BootChange{Parameter: 3, Value: &ipmitable.BootOptions{Clearing: 0x1f}}},
	{"clearing with a reserved bit", []byte{3, 0x20}, 0xcc, nil},
	{"clearing, long", []byte{3, 0, 0}, 0xc7, nil},
	{"an acknowledgement", []byte{4, 0xe1, 0xff}, 0,
		&ipmitable.BootChange{Parameter: 4, Mask: 0xe1, Value: &ipmitable.BootOptions{Acknowledged: 0xff}}},
	{"an acknowledgement, short", []byte{4, 1}, 0xc7, nil},
	{"an acknowledgement, long", []byte{4, 1, 1, 1}, 0xc7, nil},
	{"flags", []byte{5, 0xe0, 0x18, 0, 0, 0}, 0, &ipmitable.BootChange{Parameter: 5, Value: &ipmitable.BootOptions{
		Flags: ipmitable.BootFlags{Valid: true, Persistent: true, EFI: true, Device: 6}}}},
	{"flags for one legacy boot", []byte{5, 0x80, 0x3c, 0, 0, 0}, 0, &ipmitable.BootChange{Parameter: 5,
		Value: &ipmitable.BootOptions{Flags: ipmitable.BootFlags{Valid: true, Device: 15}}}},
	{"no flags", []byte{5, 0, 0, 0, 0, 0}, 0, &ipmitable.BootChange{Parameter: 5, Value: &ipmitable.BootOptions{}}},
	{"flags marked invalid", []byte{0x85, 0x80, 4, 0, 0, 0}, 0, &ipmitable.BootChange{Parameter: 5, Invalid: true,
		Value: &ipmitable.BootOptions{Flags: ipmitable.BootFlags{Valid: true, Device: 1}}}},
	{"flags that ask for all that they may", []byte{5, 0x80, 0xc7, 0xdd, 0x0a, 0x1f}, 0, &ipmitable.BootChange{Parameter: 5,
		Value: &ipmitable.BootOptions{Flags: ipmitable.BootFlags{Valid: true, Device: 1,
			More: ipmitable.BootMore{ClearCMOS: true, Verbosity: 2}}}}},
	{"flags that ask for all but a CMOS clear and a verbosity", []byte{5, 0x80, 0x47, 0x9d, 0x0a, 0x1f}, 0,
		&ipmitable.BootChange{Parameter: 5, Value: &ipmitable.BootOptions{Flags: ipmitable.BootFlags{Valid: true, Device: 1}}}},
	{"flags with a reserved bit of the first byte", []byte{5, 0x90, 4, 0, 0, 0}, 0xcc, nil},
	{"flags of the reserved verbosity", []byte{5, 0x80, 4, 0x60, 0, 0}, 0xcc, nil},
	{"flags of the reserved redirection", []byte{5, 0x80, 4, 3, 0, 0}, 0xcc, nil},
	{"flags with a reserved bit of the fourth byte", []byte{5, 0x80, 4, 0, 0x10, 0}, 0xcc, nil},
	{"flags of a mux setting there is not", []byte{5, 0x80, 4, 0, 3, 0}, 0xcc, nil},
	{"flags with a reserved bit of the fifth byte", []byte{5, 0x80, 4, 0, 0, 0x20}, 0xcc, nil},
	{"flags, short", []byte{5, 0x80, 4, 0, 0}, 0xc7, nil},
	{"flags, long", []byte{5, 0x80, 4, 0, 0, 0, 0}, 0xc7, nil},
	{"one case of clearing, in the byte that a commit is of", []byte{3, 2}, 0, &ipmitable.BootChange{Parameter: 3,
		Value: &ipmitable.BootOptions{Clearing: 2}}},
	{"a mark alone", []byte{0x83}, 0, &ipmitable.BootChange{Parameter: 3, Invalid: true}},
	{"a mark taken away", []byte{4}, 0, &ipmitable.BootChange{Parameter: 4}},
	{"nothing", nil, 0xc7, nil},
	{"a parameter there is not", []byte{1, 1}, 0x80, nil},
	{"one past those that are", []byte{6}, 0x80, nil},
	{"one past a byte's bits", []byte{8, 1}, 0x80, nil},
	{"the last", []byte{0xff, 1}, 0x80, nil},
}

func TestSetBootOptions(t *testing.T) {
	t.Parallel()
	for _, c := range bootSets {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			d := deskOf()
			r := tabled(t, d, view.Config{})
			s := r.raised(r.console(1), as("root"), administrator)
			var want error
			if c.code != 0 {
				want = code(c.code)
			}
			_, err := s.Command(r.ctx, chassis, setBootOptions, c.data...)
			wantErr(t, "the answer", err, want)
			var asked []string
			if c.asked != nil {
				asked = []string{changeText(*c.asked)}
			}
			if !slices.Equal(d.asked, asked) {
				t.Errorf("asked %q, want %q", d.asked, asked)
			}
		})
	}
}

func TestGetBootOptions(t *testing.T) {
	t.Parallel()
	d := deskOf()
	d.boot = ipmitable.BootOptions{Served: bootServed, Invalid: 1 << 4, InProgress: true, Clearing: 0x15, Acknowledged: 0x0a,
		Flags: ipmitable.BootFlags{Valid: true, EFI: true, Device: 15, More: ipmitable.BootMore{ClearCMOS: true, Verbosity: 2}}}
	r := tabled(t, d, view.Config{})
	s := r.raised(r.console(1), as("root"), operator)
	for _, c := range []struct {
		name string
		data []byte
		code uint8
		out  []byte
	}{
		{"progress", []byte{0, 0, 0}, 0, []byte{1, 0, 1}},
		{"clearing", []byte{3, 0, 0}, 0, []byte{1, 3, 0x15}},
		{"the acknowledgement, marked invalid", []byte{4, 0, 0}, 0, []byte{1, 0x84, 0, 0x0a}},
		{"flags", []byte{5, 0, 0}, 0, []byte{1, 5, 0xa0, 0xbc, 0x40, 0, 0}},
		{"a reserved bit", []byte{0x85, 0, 0}, 0xcc, nil},
		{"a set", []byte{5, 1, 0}, 0xcc, nil},
		{"a block", []byte{5, 0, 1}, 0xcc, nil},
		{"short", []byte{5, 0}, 0xc7, nil},
		{"long", []byte{5, 0, 0, 0}, 0xc7, nil},
		{"a parameter there is not", []byte{7, 0, 0}, 0x80, nil},
		{"one past a byte's bits", []byte{13, 0, 0}, 0x80, nil},
	} {
		m, err := s.Command(r.ctx, chassis, getBootOptions, c.data...)
		var want error
		if c.code != 0 {
			want = code(c.code)
		}
		wantErr(t, c.name, err, want)
		if !bytes.Equal(m.Data, c.out) {
			t.Errorf("%s: answered % x, want % x", c.name, m.Data, c.out)
		}
	}
	d.boot.Flags = ipmitable.BootFlags{Valid: true, Persistent: true, Device: 1}
	if m, err := s.Command(r.ctx, chassis, getBootOptions, 5, 0, 0); err != nil ||
		!bytes.Equal(m.Data, []byte{1, 5, 0xc0, 4, 0, 0, 0}) {
		t.Errorf("flags that persist: % x, %v", m.Data, err)
	}
	// One that the desk does not serve is refused before anything of the request is read.
	d.boot.Served = 1 << ipmi.BootFlagsOption
	for _, data := range [][]byte{{0, 1}, {3}, {4, 0}} {
		_, err := s.Command(r.ctx, chassis, setBootOptions, data...)
		wantErr(t, fmt.Sprintf("% x where only flags are served", data), err, code(0x80))
	}
}

// Both commands are an operator's, of flags that persist too, as the turn of the write finds it.
func TestBootLevels(t *testing.T) {
	t.Parallel()
	always := []byte{5, 0xc0, 4, 0, 0, 0}
	d := deskOf()
	r := tabled(t, d, view.Config{})
	for level, want := range map[ipmi.Privilege]error{user: code(0xd4), operator: nil} {
		s := r.raised(r.console(uint16(level)), asking(rmcp.Role(0x10|level), as("root")), level)
		_, err := s.Command(r.ctx, chassis, getBootOptions, 5, 0, 0)
		wantErr(t, fmt.Sprintf("a read at level %d", level), err, want)
		d.asked = nil
		_, err = s.Command(r.ctx, chassis, setBootOptions, always...)
		wantErr(t, fmt.Sprintf("a write at level %d", level), err, want)
		if (len(d.asked) == 0) != (want != nil) {
			t.Errorf("a write at level %d asks the desk %q", level, d.asked)
		}
	}
	s := r.raised(r.console(9), as("root"), administrator)
	d.asked, d.turn = nil, func() { d.active.Limit = user }
	_, err := s.Command(r.ctx, chassis, setBootOptions, always...)
	wantErr(t, "the channel's limit lowered as it waits", err, code(0xd4))
	if len(d.asked) != 0 {
		t.Errorf("it asks the desk %q", d.asked)
	}
}

func TestBootRefusals(t *testing.T) {
	t.Parallel()
	d := deskOf()
	r := tabled(t, d, view.Config{})
	s := r.raised(r.console(1), as("root"), administrator)
	for err, want := range map[error]uint8{ipmitable.ErrInProgress: 0x81, ipmitable.ErrField: 0xcc, ipmitable.ErrState: 0xd5,
		ipmitable.ErrBusy: 0xc0} {
		d.err = err
		_, got := s.Command(r.ctx, chassis, setBootOptions, 0, 1)
		wantErr(t, err.Error(), got, code(want))
	}
}

// FuzzBootOptions holds the two commands to their forms: the desk is asked only for a change that every field of is in
// bounds, and a read answers with the parameter it is of.
func FuzzBootOptions(f *testing.F) {
	for _, c := range bootSets {
		f.Add(true, c.data)
		f.Add(false, c.data)
	}
	f.Add(false, []byte{5, 0, 0})
	f.Fuzz(func(t *testing.T, sets bool, data []byte) {
		if len(data) > 200 {
			return
		}
		d := deskOf()
		r := tabled(t, d, view.Config{})
		s := r.raised(r.console(1), as("root"), administrator)
		command := uint8(getBootOptions)
		if sets {
			command = setBootOptions
		}
		m, err := s.Command(r.ctx, chassis, command, data...)
		got := d.booted
		switch {
		case !sets && err == nil:
			if len(m.Data) < 3 || m.Data[0] != 1 || m.Data[1] != data[0] {
				t.Errorf("% x answers % x", data, m.Data)
			}
		case !sets, err != nil:
			if got != nil {
				t.Errorf("% x asks the desk for %+v, with %v", data, got, err)
			}
		case got == nil || got.Parameter != data[0]&0x7f || got.Invalid != (data[0]&0x80 != 0) ||
			(got.Value == nil) != (len(data) == 1) || 1<<got.Parameter&bootServed == 0:
			t.Errorf("% x asks the desk for %+v", data, got)
		case got.Value != nil && got.Value.Clearing > 0x1f:
			t.Errorf("% x asks the desk for %+v", data, got.Value)
		case got.Value != nil && got.Parameter == ipmi.BootFlagsOption:
			d.boot.Flags = got.Value.Flags
			m, err := s.Command(r.ctx, chassis, getBootOptions, got.Parameter, 0, 0)
			want := []byte{data[1], data[2] & 0xbc, data[3] & 0x60, 0, 0}
			if err != nil || !bytes.Equal(m.Data[2:], want) {
				t.Errorf("% x reads back as % x, %v", data, m.Data, err)
			}
		}
	})
}
