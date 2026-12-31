// SPDX-License-Identifier: BSD-3-Clause

package ipmi

import (
	"encoding/binary"
	"time"

	"github.com/sineferro/libhootl/ipmi"
	"github.com/sineferro/tyto/controller/ipmitable"
)

// Chassis is the device and the chassis, as their commands read and write them.
type Chassis interface {
	// Revision is that of the firmware the device runs.
	Revision() ipmi.Revision
	// Reset resets the controller, which ends the session that asks for it too.
	Reset() error
	Chassis() ipmitable.ChassisState
	Control(c ipmitable.ChassisControl) error
	// Identify has the chassis show itself or not: for lasts, or until it is told otherwise where that is zero.
	Identify(on bool, lasts time.Duration) error
}

const cmdWarmReset = 0x03

var deviceCommands = map[ipmi.Command]entry{
	{NetFn: netFnApp, Number: 0x01}:         {ipmi.PrivilegeUser, (*call).deviceID},
	{NetFn: netFnApp, Number: 0x02}:         {ipmi.PrivilegeAdministrator, (*call).reset},
	{NetFn: netFnApp, Number: cmdWarmReset}: {ipmi.PrivilegeAdministrator, (*call).reset},
	{NetFn: netFnApp, Number: 0x25}:         {ipmi.PrivilegeUser, (*call).watchdog},
}

var chassisCommands = map[ipmi.Command]entry{
	{NetFn: ipmi.NetFnChassis, Number: 0x01}: {ipmi.PrivilegeUser, (*call).chassisStatus},
	{NetFn: ipmi.NetFnChassis, Number: 0x02}: {ipmi.PrivilegeOperator, (*call).chassisControl},
	{NetFn: ipmi.NetFnChassis, Number: 0x04}: {ipmi.PrivilegeOperator, (*call).chassisIdentify},
}

// deviceID is Get Device ID.
func (c *call) deviceID(s *session, data []byte) (uint8, []byte) {
	if len(data) != 0 {
		return c.e.cfg.codes.Length, nil
	}
	var r ipmi.Revision
	if code := c.ask(s, func(t Table) error { r = t.Revision(); return nil }); code != 0 {
		return code, nil
	}
	const version = 0x02 // of IPMI, 2.0 in BCD with its digits swapped
	d := &c.e.cfg.device
	out := []byte{d.ID, d.Revision, r.Major, r.Minor, version, d.Support}
	out = binary.LittleEndian.AppendUint32(out, d.Manufacturer)[:len(out)+3]
	out = binary.LittleEndian.AppendUint16(out, d.Product)
	if d.Auxiliary != nil {
		out = append(out, d.Auxiliary[:]...)
	}
	return 0, out
}

// reset is Cold Reset, and Warm Reset where that is served.
func (c *call) reset(s *session, data []byte) (uint8, []byte) {
	if len(data) != 0 {
		return c.e.cfg.codes.Length, nil
	}
	return c.ask(s, Table.Reset), nil
}

// watchdog is Get Watchdog Timer, of one that is stopped: nothing sets it.
func (c *call) watchdog(_ *session, data []byte) (uint8, []byte) {
	if len(data) != 0 {
		return c.e.cfg.codes.Length, nil
	}
	return 0, make([]byte, 8)
}

// restoreBits are the restore policies as Get Chassis Status writes them.
var restoreBits = map[ipmitable.RestorePolicy]byte{ipmitable.RestoreOff: 0, ipmitable.RestoreLast: 1 << 5,
	ipmitable.RestoreOn: 2 << 5, ipmitable.RestoreUnknown: 3 << 5}

// chassisStatus is Get Chassis Status. It tells of no fault, no intrusion and no button of the front panel turned off.
func (c *call) chassisStatus(s *session, data []byte) (uint8, []byte) {
	if len(data) != 0 {
		return c.e.cfg.codes.Length, nil
	}
	var st ipmitable.ChassisState
	if code := c.ask(s, func(t Table) error { st = t.Chassis(); return nil }); code != 0 {
		return code, nil
	}
	const tellsIdentify = 1 << 6
	bit := func(on bool, n int) byte {
		if on {
			return 1 << n
		}
		return 0
	}
	return 0, []byte{restoreBits[st.Restore] | bit(st.On, 0), bit(st.ACFailed, 0) | bit(st.ByIPMI, 4),
		tellsIdentify | byte(st.Identify)<<4, 0}
}

// chassisControl is Chassis Control.
func (c *call) chassisControl(s *session, data []byte) (uint8, []byte) {
	if len(data) != 1 {
		return c.e.cfg.codes.Length, nil
	}
	control := ipmitable.ChassisControl(data[0])
	if control > ipmitable.SoftShutdown {
		return c.e.cfg.codes.Field, nil
	}
	return c.ask(s, func(t Table) error { return t.Control(control) }), nil
}

// identifyFor is how long Chassis Identify lasts where the request does not say.
const identifyFor = 15 * time.Second

// chassisIdentify is Chassis Identify.
func (c *call) chassisIdentify(s *session, data []byte) (uint8, []byte) {
	lasts, forced := identifyFor, false
	switch len(data) {
	case 2:
		if data[1]&^1 != 0 {
			return c.e.cfg.codes.Field, nil
		}
		forced = data[1] == 1
		fallthrough
	case 1:
		lasts = time.Duration(data[0]) * time.Second
	case 0:
	default:
		return c.e.cfg.codes.Length, nil
	}
	on := forced || lasts > 0
	if forced {
		lasts = 0
	}
	return c.ask(s, func(t Table) error { return t.Identify(on, lasts) }), nil
}
