// SPDX-License-Identifier: BSD-3-Clause

package ipmi_test

import (
	"bytes"
	"fmt"
	"testing"
	"time"

	"github.com/sineferro/tyto/controller/ipmitable"
	"github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/internal/rmcp"
	view "github.com/sineferro/tyto/view/ipmi"
)

// The chassis function, and the device and chassis commands.
const (
	chassis          = 0x00
	getDeviceID      = 0x01
	coldReset        = 0x02
	warmReset        = 0x03
	getWatchdog      = 0x25
	getChassisStatus = 0x01
	chassisControl   = 0x02
	chassisIdentify  = 0x04
)

func (d *desk) Revision() ipmi.Revision         { return d.revision }
func (d *desk) Chassis() ipmitable.ChassisState { return d.chassis }
func (d *desk) Reset() error                    { return d.ask("reset") }

func (d *desk) Control(c ipmitable.ChassisControl) error { return d.ask("control %d", c) }

func (d *desk) Identify(on bool, lasts time.Duration) error {
	return d.ask("identify %v %v", on, lasts)
}

// stocked is a device of which every field is.
var stocked = ipmitable.Device{ID: 0x21, Revision: 3, Support: 0xbf, Manufacturer: 0x0a0b0c, Product: 0x1234,
	Auxiliary: &[4]byte{4, 3, 2, 1}}

// chassisCases are requests of the device and chassis commands to a desk, with what is answered and what the desk is asked.
var chassisCases = []struct {
	name           string
	netFn, command uint8
	data           []byte
	code           uint8
	out            []byte
	asked          string
}{
	{"the device", app, getDeviceID, nil, 0,
		[]byte{0x21, 0x03, 0x16, 2, 2, 0xbf, 0x0c, 0x0b, 0x0a, 0x34, 0x12, 4, 3, 2, 1}, ""},
	{"the device, long", app, getDeviceID, []byte{0}, 0xc7, nil, ""},
	{"a cold reset", app, coldReset, nil, 0, nil, "reset"},
	{"a cold reset, long", app, coldReset, []byte{0}, 0xc7, nil, ""},
	{"a warm reset", app, warmReset, nil, 0, nil, "reset"},
	{"a warm reset, long", app, warmReset, []byte{0}, 0xc7, nil, ""},
	{"the watchdog", app, getWatchdog, nil, 0, make([]byte, 8), ""},
	{"the watchdog, long", app, getWatchdog, []byte{0}, 0xc7, nil, ""},

	{"the status", chassis, getChassisStatus, nil, 0, []byte{0x60, 0, 0x40, 0}, ""},
	{"the status, long", chassis, getChassisStatus, []byte{0}, 0xc7, nil, ""},

	{"down", chassis, chassisControl, []byte{0}, 0, nil, "control 0"},
	{"a soft shutdown", chassis, chassisControl, []byte{5}, 0, nil, "control 5"},
	{"a control there is not", chassis, chassisControl, []byte{6}, 0xcc, nil, ""},
	{"a control with a reserved bit", chassis, chassisControl, []byte{0x11}, 0xcc, nil, ""},
	{"a control, short", chassis, chassisControl, nil, 0xc7, nil, ""},
	{"a control, long", chassis, chassisControl, []byte{1, 0}, 0xc7, nil, ""},

	{"identify", chassis, chassisIdentify, nil, 0, nil, "identify true 15s"},
	{"identify for a time", chassis, chassisIdentify, []byte{200}, 0, nil, "identify true 3m20s"},
	{"identify no more", chassis, chassisIdentify, []byte{0}, 0, nil, "identify false 0s"},
	{"identify for a time, not forced", chassis, chassisIdentify, []byte{7, 0}, 0, nil, "identify true 7s"},
	{"identify no more, not forced", chassis, chassisIdentify, []byte{0, 0}, 0, nil, "identify false 0s"},
	{"identify forced", chassis, chassisIdentify, []byte{0, 1}, 0, nil, "identify true 0s"},
	{"identify forced over a time", chassis, chassisIdentify, []byte{7, 1}, 0, nil, "identify true 0s"},
	{"identify with a reserved bit", chassis, chassisIdentify, []byte{7, 2}, 0xcc, nil, ""},
	{"identify, long", chassis, chassisIdentify, []byte{7, 1, 0}, 0xc7, nil, ""},
}

// chassisDesk is a rig whose desk is of a stated device, and which serves Warm Reset.
func chassisDesk(t testing.TB, d *desk, cfg view.Config) *rig {
	t.Helper()
	d.revision = ipmi.Revision{Major: 0x16, Minor: 2}
	cfg.Device, cfg.WarmReset = stocked, true
	return tabled(t, d, cfg)
}

func TestChassisCommands(t *testing.T) {
	t.Parallel()
	for _, c := range chassisCases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			d := deskOf()
			r := chassisDesk(t, d, view.Config{})
			s := r.raised(r.console(1), as("root"), administrator)
			m, err := s.Command(r.ctx, c.netFn, c.command, c.data...)
			if c.code != 0 {
				wantErr(t, "the answer", err, code(c.code))
			} else if err != nil {
				t.Errorf("it is refused: %v", err)
			}
			if !bytes.Equal(m.Data, c.out) {
				t.Errorf("answered % x, want % x", m.Data, c.out)
			}
			if got := fmt.Sprint(d.asked); got != "["+c.asked+"]" {
				t.Errorf("asked %s, want [%s]", got, c.asked)
			}
		})
	}
}

// A device that states nothing is of no number, maker or product, and gives no auxiliary bytes.
func TestDeviceUnstated(t *testing.T) {
	t.Parallel()
	r := tabled(t, deskOf(), view.Config{})
	s := r.raised(r.console(1), as("root"), administrator)
	m, err := s.Command(r.ctx, app, getDeviceID)
	wantErr(t, "Get Device ID", err, nil)
	if want := []byte{0, 0, 0, 0, 2, 0, 0, 0, 0, 0, 0}; !bytes.Equal(m.Data, want) {
		t.Errorf("answered % x, want % x", m.Data, want)
	}
	_, err = s.Command(r.ctx, app, warmReset)
	wantErr(t, "a warm reset of a family that states none", err, code(0xc1))
}

func TestChassisStatus(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		ipmitable.ChassisState
		want []byte
	}{
		{"off", ipmitable.ChassisState{}, []byte{0x60, 0, 0x40, 0}},
		{"on", ipmitable.ChassisState{On: true}, []byte{0x61, 0, 0x40, 0}},
		{"to stay off", ipmitable.ChassisState{Restore: ipmitable.RestoreOff}, []byte{0, 0, 0x40, 0}},
		{"to be as it was", ipmitable.ChassisState{Restore: ipmitable.RestoreLast}, []byte{0x20, 0, 0x40, 0}},
		{"to go on", ipmitable.ChassisState{On: true, Restore: ipmitable.RestoreOn}, []byte{0x41, 0, 0x40, 0}},
		{"after a loss of AC", ipmitable.ChassisState{ACFailed: true}, []byte{0x60, 1, 0x40, 0}},
		{"put on over IPMI", ipmitable.ChassisState{On: true, ByIPMI: true}, []byte{0x61, 0x10, 0x40, 0}},
		{"lit for a time", ipmitable.ChassisState{Identify: ipmitable.IdentifyTimed}, []byte{0x60, 0, 0x50, 0}},
		{"lit", ipmitable.ChassisState{Identify: ipmitable.IdentifyForced}, []byte{0x60, 0, 0x60, 0}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			d := deskOf()
			d.chassis = c.ChassisState
			r := tabled(t, d, view.Config{})
			s := r.raised(r.console(1), as("root"), user)
			m, err := s.Command(r.ctx, chassis, getChassisStatus)
			wantErr(t, "Get Chassis Status", err, nil)
			if !bytes.Equal(m.Data, c.want) {
				t.Errorf("answered % x, want % x", m.Data, c.want)
			}
		})
	}
}

// Each command needs the level that IPMI gives it, and is not served to one below it, nor asked of the desk.
func TestChassisLevels(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		netFn, command uint8
		data           []byte
		level          ipmi.Privilege
	}{
		{app, getDeviceID, nil, user},
		{app, coldReset, nil, administrator},
		{app, warmReset, nil, administrator},
		{app, getWatchdog, nil, user},
		{chassis, getChassisStatus, nil, user},
		{chassis, chassisControl, []byte{1}, operator},
		{chassis, chassisIdentify, nil, operator},
	} {
		t.Run(fmt.Sprintf("%02x %02x", c.netFn, c.command), func(t *testing.T) {
			t.Parallel()
			d := deskOf()
			r := chassisDesk(t, d, view.Config{Levels: map[view.Command]ipmi.Privilege{{NetFn: app, Number: setLevel}: callback}})
			for _, level := range []ipmi.Privilege{c.level - 1, c.level} {
				s := r.raised(r.console(uint16(level)), asking(rmcp.Role(0x10|level), as("root")), level)
				d.asked = nil
				_, err := s.Command(r.ctx, c.netFn, c.command, c.data...)
				if level == c.level {
					wantErr(t, "at its level", err, nil)
					continue
				}
				wantErr(t, "a level below", err, code(0xd4))
				if len(d.asked) != 0 {
					t.Errorf("refused, it asks the desk %q", d.asked)
				}
			}
			_, err := r.console(9).Command(r.ctx, c.netFn, c.command, c.data...)
			wantErr(t, "outside a session", err, code(0xd4))
		})
	}
}

// What the desk refuses a write with is answered as the configuration states it.
func TestChassisRefusals(t *testing.T) {
	t.Parallel()
	cfg := view.Config{Codes: view.Codes{Busy: 0xcf, State: 0xcd, Privilege: 0xd6, Length: 0xc8, Field: 0xc9, Unserved: 0xc2}}
	d := deskOf()
	r := tabled(t, d, cfg)
	s := r.raised(r.console(1), as("root"), administrator)
	for _, c := range []struct {
		err  error
		code uint8
	}{{ipmitable.ErrBusy, 0xcf}, {ipmitable.ErrState, 0xcd}, {ipmitable.ErrLevel, 0xd6}} {
		d.err = c.err
		for _, w := range []struct {
			netFn, command uint8
			data           []byte
		}{{app, coldReset, nil}, {chassis, chassisControl, []byte{2}}, {chassis, chassisIdentify, nil}} {
			_, err := s.Command(r.ctx, w.netFn, w.command, w.data...)
			wantErr(t, fmt.Sprintf("%02x %02x refused with %v", w.netFn, w.command, c.err), err, code(c.code))
		}
	}
	for _, w := range []struct {
		netFn, command uint8
		data           []byte
		code           uint8
	}{{app, getDeviceID, []byte{0}, 0xc8}, {app, getWatchdog, []byte{0}, 0xc8}, {app, coldReset, []byte{0}, 0xc8},
		{app, warmReset, nil, 0xc2}, {chassis, getChassisStatus, []byte{0}, 0xc8}, {chassis, chassisControl, nil, 0xc8},
		{chassis, chassisControl, []byte{9}, 0xc9}, {chassis, chassisIdentify, []byte{1, 1, 1}, 0xc8},
		{chassis, chassisIdentify, []byte{1, 4}, 0xc9}} {
		_, err := s.Command(r.ctx, w.netFn, w.command, w.data...)
		wantErr(t, fmt.Sprintf("%02x %02x % x", w.netFn, w.command, w.data), err, code(w.code))
	}
}

// Without a table there is neither a device nor a chassis.
func TestNoChassis(t *testing.T) {
	t.Parallel()
	r := serving(t, view.Config{WarmReset: true})
	s := r.raised(r.console(1), as("root"), administrator)
	for _, c := range [][2]uint8{{app, getDeviceID}, {app, coldReset}, {app, warmReset}, {app, getWatchdog},
		{chassis, getChassisStatus}, {chassis, chassisControl}, {chassis, chassisIdentify}} {
		_, err := s.Command(r.ctx, c[0], c[1])
		wantErr(t, fmt.Sprintf("%02x", c), err, code(0xc1))
	}
}

// FuzzChassisCommands has a session of the top level send any data with the device and chassis commands. What is asked of the
// desk is what the bytes say, and no answer is of another length than its command's.
func FuzzChassisCommands(f *testing.F) {
	for _, c := range chassisCases {
		f.Add(c.netFn, c.command, c.data)
	}
	lengths := map[[2]uint8]int{{app, getDeviceID}: 15, {app, coldReset}: 0, {app, warmReset}: 0, {app, getWatchdog}: 8,
		{chassis, getChassisStatus}: 4, {chassis, chassisControl}: 0, {chassis, chassisIdentify}: 0}
	f.Fuzz(func(t *testing.T, netFn, command uint8, data []byte) {
		want, ours := lengths[[2]uint8{netFn, command}]
		if !ours || len(data) > 64 {
			t.Skip()
		}
		d := deskOf()
		r := chassisDesk(t, d, view.Config{})
		s := r.raised(r.console(1), as("root"), administrator)
		m, err := s.Command(r.ctx, netFn, command, data...)
		if err != nil {
			if len(m.Data) != 0 || len(d.asked) != 0 {
				t.Fatalf("refused with %v, answered % x and asked %q", err, m.Data, d.asked)
			}
			return
		}
		if len(m.Data) != want {
			t.Fatalf("answered % x, want %d bytes", m.Data, want)
		}
		asked := "[]"
		switch {
		case netFn == app && (command == coldReset || command == warmReset):
			asked = "[reset]"
		case netFn == chassis && command == chassisControl:
			asked = fmt.Sprintf("[control %d]", data[0])
		case netFn == chassis && command == chassisIdentify:
			lasts, on := 15*time.Second, true
			if len(data) > 0 {
				lasts = time.Duration(data[0]) * time.Second
				on = lasts > 0
			}
			if len(data) > 1 && data[1] == 1 {
				lasts, on = 0, true
			}
			asked = fmt.Sprintf("[identify %v %v]", on, lasts)
		}
		if got := fmt.Sprint(d.asked); got != asked {
			t.Fatalf("asked %s, want %s", got, asked)
		}
	})
}
