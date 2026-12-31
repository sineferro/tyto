// SPDX-License-Identifier: BSD-3-Clause

package ipmi_test

import (
	"fmt"
	"testing"

	"github.com/sineferro/libhootl/ipmi"
	"github.com/sineferro/libhootl/net/rmcp"
	view "github.com/sineferro/tyto/view/ipmi"
)

// leveled are the commands that have a desk, each by the level that IPMI gives it and a request that is answered at that
// level with the code, zero but where noted.
var leveled = []struct {
	netFn, command uint8
	data           []byte
	level          ipmi.Privilege
	code           uint8
}{
	{app, getDeviceID, nil, user, 0},
	{app, coldReset, nil, administrator, 0},
	{app, warmReset, nil, administrator, 0},
	{app, getWatchdog, nil, user, 0},
	{chassis, getChassisStatus, nil, user, 0},
	{chassis, chassisControl, []byte{1}, operator, 0},
	{chassis, chassisIdentify, nil, operator, 0},
	{chassis, getBootOptions, []byte{5, 0, 0}, operator, 0},
	{chassis, setBootOptions, []byte{5, 0xc0, 4, 0, 0, 0}, operator, 0},

	{app, setChannelAccess, []byte{1, 0, 0}, administrator, 0},
	{app, getChannelAccess, []byte{1, 0x80}, user, 0},
	{app, getChannelInfo, []byte{1}, user, 0},
	{app, setUserAccess, []byte{1, 3, 2}, administrator, 0},
	{app, getUserAccess, []byte{1, 2}, operator, 0},
	{app, setUserName, padded(16, "new", 4), administrator, 0},
	{app, getUserName, []byte{2}, operator, 0},
	{app, setUserPassword, []byte{3, 1}, administrator, 0},
	{transport, getLAN, []byte{0x0e, 3, 0, 0}, operator, 0},
	{transport, setLAN, []byte{0x0e, 3, 0, 0, 0, 0}, administrator, 0},

	{storage, getInventory, []byte{0}, user, 0},
	{storage, readInventory, []byte{0, 0, 0, 1}, user, 0},
	{storage, getRepository, nil, user, 0},
	{storage, reserveRepository, nil, user, 0},
	{storage, getRecord, []byte{0, 0, 0, 0, 0, 5}, user, 0},
	{sensors, getReading, []byte{1}, user, 0},
	{sensors, getThresholds, []byte{1}, user, 0},
	{sensors, getHysteresis, []byte{1, 0xff}, user, 0},
	{sensors, getFactors, []byte{1, 0}, user, 0},
	{sensors, setThresholds, []byte{1, 0, 0, 0, 0, 0, 0, 0}, operator, 0xcd}, // of a sensor whose record lets nobody
	{sensors, setHysteresis, []byte{1, 0xff, 0, 0}, operator, 0xcd},

	{storage, getLogInfo, nil, user, 0},
	{storage, reserveLog, nil, user, 0},
	{storage, getLogEntry, []byte{0, 0, 0, 0, 0, 0xff}, user, 0},
	{storage, addLogEntry, record(2), operator, 0},
	{storage, clearLog, []byte{0, 0, 'C', 'L', 'R', 0xaa}, operator, 0xc5}, // under no reservation
	{storage, getLogTime, nil, user, 0},
	{storage, setLogTime, []byte{0, 0, 0, 0}, operator, 0},
}

// Each command needs the level that IPMI gives it, and is not served to one below it, nor asked of the desk.
func TestLevels(t *testing.T) {
	t.Parallel()
	for _, c := range leveled {
		t.Run(fmt.Sprintf("%02x %02x", c.netFn, c.command), func(t *testing.T) {
			t.Parallel()
			d := logDeskOf()
			d.lan = laid().lan
			d.devices = map[uint8][]byte{0: counting(10)}
			r := chassisDesk(t, d, view.Config{SEL: true, Records: repositoryOf(t),
				Levels: map[ipmi.Command]ipmi.Privilege{{NetFn: app, Number: setLevel}: callback}})
			for _, level := range []ipmi.Privilege{c.level - 1, c.level} {
				s := r.raised(r.console(uint16(level)), asking(rmcp.Role(0x10|level), as("root")), level)
				d.asked = nil
				_, err := s.Command(r.ctx, c.netFn, c.command, c.data...)
				if level == c.level {
					wantErr(t, "at its level", err, code(c.code))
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

// Inventory, sensors and the log are served only where there are any, and of the log not what no common client needs.
func TestUnserved(t *testing.T) {
	t.Parallel()
	bare, logless := serving(t, view.Config{}), tabled(t, logDeskOf(), view.Config{})
	logged := tabled(t, logDeskOf(), view.Config{SEL: true})
	none := bare.raised(bare.console(1), as("root"), administrator)
	without := logless.raised(logless.console(1), as("root"), administrator)
	for _, c := range leveled {
		if c.netFn != storage && c.netFn != sensors {
			continue
		}
		_, err := none.Command(bare.ctx, c.netFn, c.command, c.data...)
		wantErr(t, fmt.Sprintf("%02x %02x without a table", c.netFn, c.command), err, code(0xc1))
		if c.netFn == storage && c.command >= getLogInfo {
			_, err = without.Command(logless.ctx, c.netFn, c.command, c.data...)
			wantErr(t, fmt.Sprintf("%02x without a log", c.command), err, code(0xc1))
		}
	}
	s := logged.raised(logged.console(1), as("root"), administrator)
	for _, command := range []uint8{0x41, 0x45, 0x46, 0x5c, 0x5d} {
		_, err := s.Command(logged.ctx, storage, command)
		wantErr(t, fmt.Sprintf("%02x", command), err, code(0xc1))
	}
}

// The level that a write needs is asked for as its turn comes.
func TestLevelLoweredInTurn(t *testing.T) {
	t.Parallel()
	d := deskOf()
	r := tabled(t, d, view.Config{})
	s := r.raised(r.console(9), as("root"), administrator)
	d.asked, d.turn = nil, func() { d.active.Limit = user }
	_, err := s.Command(r.ctx, chassis, setBootOptions, 5, 0xc0, 4, 0, 0, 0)
	wantErr(t, "the channel's limit lowered as it waits", err, code(0xd4))
	if len(d.asked) != 0 {
		t.Errorf("it asks the desk %q", d.asked)
	}
}
