// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"time"

	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/ipmitable"
	proto "github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/view/ipmi"
)

// tableCopy is what a stale IPMI surface answers from: all that the engine reads of the controller and its machine, taken at
// one instant. What a later command reads of them goes in it too. Who may log in, and whether a session holds, is no part of
// it, as Redfish judges them as they are too.
type tableCopy struct {
	users        ipmitable.UserTable
	active, kept ipmitable.ChannelAccess
	revision     proto.Revision
	chassis      ipmitable.ChassisState
	boot         ipmitable.BootOptions
	readings     ipmitable.SensorReadings
	devices      map[uint8][]byte
	lan          ipmitable.LANParameters
	log          ipmitable.EventLog // nil for none
	clock        time.Time
	serial       ipmitable.SOLSettings
	console      staleConsole
	oem          [][]byte // by the command
}

// frozenTable is the copy of t and of the console shows as they are now, with the event log where sel says that it has one.
func frozenTable(t liveTable, sel bool, shows console) *tableCopy {
	c := &tableCopy{users: t.Users(), revision: t.Revision(), chassis: t.Chassis(), boot: t.BootOptions(),
		readings: t.Readings(), devices: t.Devices(), lan: t.LANParameters(), serial: t.SOL(), console: shows.frozen(),
		oem: t.OEMAnswers()}
	c.active, c.kept = t.Channel()
	if sel {
		c.log = t.EventLog()
		c.clock = t.Clock()
	}
	return c
}

// liveTable is the table of a surface that is up.
type liveTable struct {
	controller.IPMITable
	revision func(version string) proto.Revision
}

func (t liveTable) Revision() proto.Revision { return t.revision(t.Version()) }

func (t liveTable) SetChannel(change func(active, kept *ipmitable.ChannelAccess) bool) (active ipmitable.ChannelAccess,
	err error) {
	err = t.IPMITable.SetChannel(func(a, kept *ipmitable.ChannelAccess) bool {
		keeps := change(a, kept)
		active = *a
		return keeps
	})
	return active, err
}

// staleTable is the table of a stale surface: it reads the copy, and writes the controller, which goes on.
type staleTable struct {
	ipmi.Table
	copied *tableCopy
}

func (t staleTable) Users() ipmitable.UserTable         { return t.copied.users }
func (t staleTable) Revision() proto.Revision           { return t.copied.revision }
func (t staleTable) Chassis() ipmitable.ChassisState    { return t.copied.chassis }
func (t staleTable) BootOptions() ipmitable.BootOptions { return t.copied.boot }
func (t staleTable) Readings() ipmitable.SensorReadings { return t.copied.readings }
func (t staleTable) Device(id uint8) []byte             { return t.copied.devices[id] }
func (t staleTable) LANParameters() ipmitable.LANParameters {
	return t.copied.lan
}
func (t staleTable) EventLog() ipmitable.EventLog { return t.copied.log }
func (t staleTable) OEMAnswer(row int) []byte     { return t.copied.oem[row] }
func (t staleTable) Clock() time.Time             { return t.copied.clock }
func (t staleTable) SOL() ipmitable.SOLSettings   { return t.copied.serial }
func (t staleTable) Channel() (active, kept ipmitable.ChannelAccess) {
	return t.copied.active, t.copied.kept
}

func (t staleTable) SetChannel(change func(active, kept *ipmitable.ChannelAccess) bool) (ipmitable.ChannelAccess, error) {
	_, err := t.Table.SetChannel(change)
	return t.copied.active, err
}
