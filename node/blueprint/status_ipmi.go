// SPDX-License-Identifier: BSD-3-Clause

package blueprint

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/sineferro/libhootl/ipmi"
	"github.com/sineferro/libhootl/ipmi/records"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/operator"
)

// channelLimit names the row of the highest level that a session on the channel may have.
const channelLimit = "IPMI channel limit"

// LimitInForce puts the channel's limit in force now in its row, with a client as its source where one set another than the
// set's. It is none where the node moved to a level without IPMI meanwhile.
func LimitInForce(rows []operator.Sourced, c platform.IPMIChannel, now ipmi.Privilege) {
	_, stated := c.InEffect()
	i := slices.IndexFunc(rows, func(r operator.Sourced) bool { return r.Name == channelLimit })
	if i >= 0 && now != 0 && now != stated.Privilege() {
		rows[i].Value, rows[i].From = (profile.NoAccess + profile.Level(now)).String(), "client"
	}
}

// channelRows say what channel a set's IPMI is served on, and whether the set states it.
func channelRows(c platform.IPMIChannel) []profile.Sourced {
	from := func(stated bool) profile.From {
		if stated {
			return profile.Manual
		}
		return profile.Provisional
	}
	number, limit := c.InEffect()
	return []profile.Sourced{
		{Name: "IPMI channel number", Value: strconv.Itoa(int(number)), From: from(c.Number != nil)},
		{Name: channelLimit, Value: limit.String(), From: from(c.Limit != 0)}}
}

// chassisRows say whose version the firmware revision is, of hardware hw, what each control of Chassis Control does, and at
// which places the state of the chassis is.
func chassisRows(i *platform.IPMI, hw *platform.Hardware) []profile.Sourced {
	version := profile.Sourced{Name: "IPMI firmware revision", Value: "the manager's FirmwareVersion", From: profile.Provisional}
	if i.Firmware != nil {
		version.Value, version.From = *i.Firmware, profile.Manual
	} else if slots := ownFirmware(hw); len(slots) == 1 {
		version.Value = firmwareKey(hw, slots[0])
	}
	out := []profile.Sourced{version}
	for _, c := range i.Control.Rows() {
		from := profile.Provisional
		if c.Stated {
			from = profile.Manual
		}
		out = append(out, profile.Sourced{Name: "IPMI chassis control " + c.Name, Value: string(c.Act), From: from})
	}
	if i.RestorePolicyAt != nil {
		out = append(out, profile.Sourced{Name: "IPMI restore policy place", Value: *i.RestorePolicyAt, From: profile.Manual})
	}
	if i.Identify != nil {
		out = append(out, profile.Sourced{Name: "IPMI identify place", Value: fmt.Sprintf("%s, lit %s and off %s",
			i.Identify.At, i.Identify.Lit, i.Identify.Off), From: profile.Manual})
	}
	return out
}

// bootRow says whose the boot flags of a set's IPMI are, and which store a boot takes, where the controller has any.
func bootRow(b *platform.IPMIBoot, flags bool) operator.Sourced {
	row := operator.Sourced{Controller: string(answerer.BMC), Name: "IPMI boot store", Value: platform.BootJoined,
		From: string(profile.Provisional)}
	if b != nil {
		row.From = string(profile.Manual)
	}
	switch {
	case !flags:
		row.Value = "none, as the controller writes no boot override"
	case b != nil && b.Consumes == platform.BootIPMI:
		row.Value = "split, a boot takes IPMI's"
	case b != nil && b.Consumes == platform.BootRedfish:
		row.Value = "split, a boot takes Redfish's"
	}
	return row
}

// lanRows say at which place each parameter of the LAN configuration is, and which never change. They tell no value, as a
// community string is one.
func lanRows(placed []controller.LANParameter) []operator.Sourced {
	var out []operator.Sourced
	constants := map[bool][]string{}
	row := func(name, value string, stated bool) {
		from := profile.Provisional
		if stated {
			from = profile.Manual
		}
		out = append(out, operator.Sourced{Controller: string(answerer.BMC), Name: "IPMI LAN " + name, Value: value,
			From: string(from)})
	}
	for _, p := range placed {
		if len(p.At) == 0 {
			constants[p.Stated] = append(constants[p.Stated], p.Key)
			continue
		}
		value := p.At[0].Path + "#" + p.At[0].Pointer
		for _, pl := range p.At[1:] {
			value += " and " + pl.Path + "#" + pl.Pointer
		}
		if p.Settable {
			value += ", settable"
		}
		row(p.Key, value, p.Stated)
	}
	for _, stated := range []bool{true, false} {
		if keys := constants[stated]; keys != nil {
			row("constants", strings.Join(keys, ", "), stated)
		}
	}
	return out
}

// selRows say which log IPMI serves and what of it no record could hold, where the controller's clock shows, and what says
// whether NTP is on.
func (mo *Model) selRows(ctl *controller.Sim) []operator.Sourced {
	row := func(name, value string, from profile.From) operator.Sourced {
		return operator.Sourced{Controller: string(answerer.BMC), Name: "IPMI " + name, Value: value, From: string(from)}
	}
	set := mo.ipmi()
	if set.SEL == nil {
		return []operator.Sourced{row("event log", "none", profile.Provisional)}
	}
	out := []operator.Sourced{row("event log", set.SEL.Log, profile.Manual)}
	names, captured := ctl.Unrecorded()
	names = append(names, mo.unrecordedAlarms(set.SEL.Log)...)
	if len(names) > 0 {
		out = append(out, row("event log entries without a record", strings.Join(names, ", "), profile.Manual))
	}
	if captured > 0 {
		out = append(out, row("captured event log entries without a record", fmt.Sprint(captured), profile.Manual))
	}
	place := func(name string, at *string, without string) {
		if at != nil {
			out = append(out, row(name, *at, profile.Manual))
		} else {
			out = append(out, row(name, "none, so that "+without, profile.Provisional))
		}
	}
	place("clock place", set.SEL.ClockAt, "no client sets the clock over Redfish")
	place("NTP place", set.SEL.NTPAt, "NTP is off")
	return out
}

// sensorRows say which records answer the same whatever the machine does, by their ids: those whose sensors have a value that
// never changes, those whose sensors have no reading, and those that are only bytes.
func sensorRows(sdr []platform.StoredRecord) []profile.Sourced {
	var constant, without, raw []string
	for _, r := range sdr {
		id := fmt.Sprintf("%#04x", r.ID)
		switch {
		case r.Record == nil:
			raw = append(raw, id)
		case r.Reading != nil && r.Reading.Value != nil:
			constant = append(constant, id)
		case r.Reading == nil && records.SensorOf(r.Record) != nil:
			without = append(without, id)
		}
	}
	var out []profile.Sourced
	for _, l := range []struct {
		name string
		ids  []string
	}{{"constant readings", constant}, {"sensors without a reading", without}, {"records of bytes alone", raw}} {
		if l.ids != nil {
			out = append(out, profile.Sourced{Name: "IPMI " + l.name, Value: "of records " + strings.Join(l.ids, ", "),
				From: profile.Manual})
		}
	}
	return out
}

// deviceRows say what of the devices never changes, and where they and the locators of set's records do not agree. The first
// device is the controller's own, which no locator need name.
func deviceRows(devices []platform.Device, set *platform.IPMI) []profile.Sourced {
	var constant, stated, raw, unlocated, astray []string
	located := map[uint8]bool{}
	sdr, _ := set.Records() // which loaded
	for _, r := range sdr {
		l, ok := r.Record.(*records.FRULocator)
		if !ok || !locatesOwn(l) {
			continue
		}
		located[l.Device] = true
		if !slices.ContainsFunc(devices, func(d platform.Device) bool { return d.ID == l.Device }) {
			astray = append(astray, fmt.Sprintf("%#04x", r.ID))
		}
	}
	for _, d := range devices {
		id := strconv.Itoa(int(d.ID))
		switch {
		case d.Raw():
			raw = append(raw, id)
		case d.Bound == nil:
			constant = append(constant, id)
		case d.Constant != nil:
			stated = append(stated, "of device "+id+" "+strings.Join(d.Constant, ", "))
		}
		if d.ID != 0 && !located[d.ID] {
			unlocated = append(unlocated, id)
		}
	}
	var out []profile.Sourced
	if stated != nil {
		out = append(out, profile.Sourced{Name: "IPMI constant FRU texts", Value: strings.Join(stated, "; "),
			From: profile.Manual})
	}
	for _, l := range []struct {
		name, of string
		ids      []string
	}{{"constant FRU devices", "devices", constant},
		{"FRU devices of bytes alone", "devices", raw}, {"FRU devices without a locator", "devices", unlocated},
		{"FRU locators of no device", "records", astray}} {
		if l.ids != nil {
			out = append(out, profile.Sourced{Name: "IPMI " + l.name, Value: "of " + l.of + " " + strings.Join(l.ids, ", "),
				From: profile.Manual})
		}
	}
	return out
}

// unrecordedAlarms are the alarms that a message of DMTF tells of in the log of a name and that no record of IPMI holds, as the
// platform gives no sensor that they are of. One that has a record for some of its keys says for how many it has none.
func (mo *Model) unrecordedAlarms(log string) []string {
	var out []string
	hw := &mo.pl.Hardware
	logs := hw.Teller(&mo.pl.Sets[string(answerer.BMC)].ControllerSet)
	for _, name := range slices.Sorted(maps.Keys(hw.Alarms)) {
		a := hw.Alarms[name]
		if !slices.ContainsFunc(a.Log, func(l platform.AlarmLog) bool { return l.In == log && l.StandsIn() }) {
			continue
		}
		causes := hw.Causes(a)
		without := len(slices.DeleteFunc(slices.Clone(causes), func(k statekey.Key) bool {
			c := platform.LogChange{Key: k}
			if a.OfLimit() {
				v, _ := mo.Machine.View().Value(statekey.LimitNumber(k.Owner(), k.Name()))
				c.Text, c.Limit = v.Text, v.Text
			}
			e, told := logs.Told(a, platform.AlarmLog{In: log}, c)
			return !told || e.Event != nil
		}))
		switch {
		case without == len(causes) && without > 0:
			out = append(out, "alarm "+name)
		case without > 0:
			out = append(out, fmt.Sprintf("alarm %s for %d of its %d keys", name, without, len(causes)))
		}
	}
	return out
}
