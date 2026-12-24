// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	proto "github.com/sineferro/roost/ipmi"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/ipmitable"
	"github.com/sineferro/tyto/internal/rmcp"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/fw"
	"github.com/sineferro/tyto/operator"
	"github.com/sineferro/tyto/view/ipmi"
)

// ipmi is what the BMC's set at the model's level says of the IPMI it serves, nil for none or a node that replays.
func (mo *model) ipmi() *platform.IPMI {
	if mo == nil || mo.pl.Sets[string(answerer.BMC)] == nil {
		return nil
	}
	return mo.pl.Sets[string(answerer.BMC)].IPMI
}

// channelLimit names the row of the highest level that a session on the channel may have.
const channelLimit = "IPMI channel limit"

// limitNow puts the channel's limit in force now in its row, with a client as its source where one set another than the set's.
// It is none where the node moved to a level without IPMI meanwhile.
func limitNow(rows []operator.Sourced, c platform.IPMIChannel, now proto.Privilege) {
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

// suiteIDs are the cipher suites that a family offers, in their order.
func suiteIDs(p profile.IPMI) []uint8 {
	var out []uint8
	for _, c := range p.CipherSuites.V {
		out = append(out, *c.ID)
	}
	return out
}

// ipmiDevice is d as IPMI tells of it.
func ipmiDevice(d profile.IPMIDevice) ipmitable.Device {
	out := ipmitable.Device{ID: d.ID, Revision: d.Revision, Manufacturer: d.Manufacturer, Product: d.Product}
	for _, s := range d.Support {
		out.Support |= 1 << s
	}
	if len(d.Auxiliary) > 0 {
		out.Auxiliary = (*[4]byte)(d.Auxiliary)
	}
	return out
}

// revisionsOf is i.Versions with 0.00 for a version that the form finds no numbers in.
func revisionsOf(i profile.IPMI) func(version string) proto.Revision {
	revision := i.Versions()
	return func(version string) proto.Revision {
		r, _ := revision(version)
		return r
	}
}

// ipmiConfig is what the engine of a controller's IPMI is told by its family's profile p and its set s, both of which
// loaded. Users and Roles of the profile are for the accounts that the engine asks, and Lockout, BootFlagsExpire and
// BadPasswords for the controller.
func ipmiConfig(p profile.IPMI, s platform.IPMI) ipmi.Config {
	st, co := p.Statuses, p.Codes
	number, limit := s.Channel.InEffect()
	cfg := ipmi.Config{
		Channel:   number,
		Limit:     limit.Privilege(),
		Sessions:  p.Sessions.Cap.V,
		Timeout:   p.Sessions.Timeout.V,
		HideUsers: p.HideUsers.V, SuiteLimits: p.SuiteLimits.V,
		Device: ipmiDevice(p.Device.V),
		InvalidSensor: &ipmi.InvalidSensor{Code: p.InvalidSensor.V.Code, Raw: p.InvalidSensor.V.Raw,
			Unavailable: p.InvalidSensor.V.Unavailable, Scanning: p.InvalidSensor.V.Scanning},
		WarmReset: p.WarmReset.V == profile.ResetsController,
		Statuses: ipmi.Statuses{NoSuite: rmcp.Status(st.NoSuite.V), NoResources: rmcp.Status(st.NoResources.V),
			Level: rmcp.Status(st.NoSuchLevel.V), UnknownUser: rmcp.Status(st.UnknownUser.V),
			Disabled: rmcp.Status(st.Disabled.V), NameLength: rmcp.Status(st.NameLength.V),
			Privilege: rmcp.Status(st.LevelRefused.V), Integrity: rmcp.Status(st.Integrity.V)},
		Codes: ipmi.Codes{Unserved: co.Unserved.V, Privilege: co.Level.V, Length: co.Length.V, Field: co.Field.V,
			Busy: co.Busy.V, State: co.State.V, Range: co.Range.V, Absent: co.Absent.V, SamePassword: co.SamePassword.V,
			NoDevice: co.NoDevice.V, Full: co.Full.V},
		MostRead:       p.FRURead.V,
		SEL:            s.SEL != nil,
		LogAddsDropped: p.SELAddsDropped.V,
		LogReadsWhole:  p.SELReadsWhole.V,
		SOLNotices:     p.SOLNotices.V,
	}
	for _, c := range p.CipherSuites.V {
		cfg.Suites = append(cfg.Suites, ipmi.Suite{ID: *c.ID, Limit: c.Limit.Privilege()})
	}
	if c := p.Authentication; c.From != "" {
		cfg.Capabilities = &ipmi.Capabilities{}
		for _, a := range c.V.AuthTypes {
			cfg.Capabilities.Types |= 1 << a
		}
		for _, l := range c.V.Login {
			cfg.Capabilities.Login |= 1 << l
		}
	}
	if len(p.CommandLevels.V) > 0 {
		cfg.Levels = map[ipmi.Command]proto.Privilege{}
	}
	for _, c := range p.CommandLevels.V {
		cfg.Levels[ipmi.Command{NetFn: *c.NetFn, Number: *c.Command}] = c.Level.Privilege()
	}
	for _, c := range p.OEM.V {
		row := ipmi.OEMCommand{OEMMatch: c.Match(), Level: c.Level.Privilege(), Code: c.Code, Runs: c.Act != "" || c.Write != nil}
		if c.Guard != nil {
			row.Guard = c.Guard.Code
		}
		cfg.OEM = append(cfg.OEM, row)
	}
	return cfg
}

// ipmiAccounts are the accounts of the BMC a node serves as the engine of its IPMI asks for them. It asks for the controller
// each time, since a crash or a level move puts another in its place.
type ipmiAccounts struct{ n *Node }

// User is the account of the name.
func (a ipmiAccounts) User(name string) (ipmi.User, ipmi.Access) {
	u, _ := a.n.current().IPMI().User(name)
	crashPoint(a.n.index, "ipmi-lookup")
	switch {
	case u.Key.IsZero(): // no such account, or one that IPMI may not use, locked or not
		return ipmi.User{}, ipmi.AccessUnknown
	case u.Shut:
		return ipmi.User{}, ipmi.AccessDisabled
	}
	return ipmi.User{ID: u.ID, Key: u.Key, Limit: u.Limit, Login: func(right bool) bool {
		return a.n.current().IPMI().Login(u, right)
	}, Standing: func() proto.Privilege { return a.n.current().IPMI().Standing(u) }}, ipmi.AccessGranted
}

// ipmiLevels are the levels of the roles of the family's profile p. A role that it does not name has no access.
func ipmiLevels(p profile.IPMI) map[string]proto.Privilege {
	out := map[string]proto.Privilege{}
	for role, l := range p.Roles {
		out[role] = l.V.Privilege()
	}
	return out
}

// ipmiChannel is how the IPMI channel may be used until it is set, at the model's level: always, without alerts, which tyto
// does not send, and as the family's profile p says of its logins. It is none where the level serves no IPMI.
func (mo *model) ipmiChannel(p profile.IPMI) ipmitable.ChannelAccess {
	set := mo.ipmi()
	if set == nil {
		return ipmitable.ChannelAccess{}
	}
	mode := ipmitable.ModeNoAlerts | ipmitable.ModeAlwaysAvailable
	for _, l := range p.Authentication.V.Login {
		mode |= 1 << l & (ipmitable.ModeNoUserAuth | ipmitable.ModeNoMessageAuth)
	}
	_, limit := set.Channel.InEffect()
	return ipmitable.ChannelAccess{Mode: mode, Limit: limit.Privilege()}
}

// lanSwitch is the place that turns the BMC's IPMI over LAN on and off at the model's level, none where nothing does.
func (mo *model) lanSwitch() controller.Place {
	set := mo.ipmi()
	if set == nil {
		return controller.Place{}
	}
	return placeOf(set.EnabledAt)
}

func placeOf(at *string) controller.Place {
	path, pointer := platform.PlaceOf(at)
	return controller.Place{Path: path, Pointer: pointer}
}

// FirmwareError is a set of the BMC that does not name the one firmware whose version IPMI gives. Where it states no key Among
// are the keys it could, and else the parts whose firmware its key names, of those that the BMC flashes.
type FirmwareError struct {
	Stated string
	Among  []string
}

func (e *FirmwareError) Error() string {
	among := strings.Join(e.Among, ", ")
	switch {
	case e.Stated == "":
		return "/ipmi/firmware: left out, where it could be any of " + among
	case among == "":
		return "/ipmi/firmware: " + e.Stated + " names no firmware that the controller flashes"
	}
	return "/ipmi/firmware: " + e.Stated + " names the firmware of several parts: " + among
}

// ownFirmware is the firmware that the BMC flashes and its own reset realises.
func ownFirmware(hw *platform.Hardware) []fw.Slot {
	return slices.DeleteFunc(fw.Reported(hw, string(answerer.BMC)), func(s fw.Slot) bool {
		return fw.Class(hw, s.Component, s.Firmware) != fw.ControllerReset
	})
}

// firmwareKey is the narrowest key that names the firmware of s.
func firmwareKey(hw *platform.Hardware, s fw.Slot) string {
	c := hw.Components[s.Component]
	if c.Class != "" {
		return c.Kind + "/" + c.Class + "." + s.Firmware
	}
	return c.Kind + "." + s.Firmware
}

// ipmiVersion is the key of the version of the firmware that the set's IPMI tells of, empty where the controller has none of
// its own and the set names none.
func (mo *model) ipmiVersion(stated *string) (machine.Key, error) {
	hw := &mo.pl.Hardware
	slots, refusal := ownFirmware(hw), &FirmwareError{}
	if stated != nil {
		refusal.Stated = *stated
		named := fw.Versions(hw, map[string]string{*stated: ""})
		slots = slices.DeleteFunc(fw.Reported(hw, string(answerer.BMC)), func(s fw.Slot) bool {
			_, ok := named[s]
			return !ok
		})
	}
	switch {
	case len(slots) == 1:
		return machine.Slot(slots[0].Component, slots[0].Firmware, machine.Active), nil
	case len(slots) == 0 && stated == nil:
		return "", nil
	}
	for _, s := range slots {
		name := s.Component
		if stated == nil {
			name = firmwareKey(hw, s)
		}
		refusal.Among = append(refusal.Among, name)
	}
	return "", modelRefused(stepIPMI, refusal)
}

// ipmiChassis is what the BMC's device and chassis commands are of at the model's level, as the family's profile p says too,
// none where it serves no IPMI.
func (mo *model) ipmiChassis(p profile.IPMI) (controller.Chassis, error) {
	set := mo.ipmi()
	if set == nil {
		return controller.Chassis{}, nil
	}
	version, err := mo.ipmiVersion(set.Firmware)
	if err != nil {
		return controller.Chassis{}, err
	}
	c := controller.Chassis{Computer: mo.computer, Acts: map[ipmitable.ChassisControl]platform.ResetAct{},
		Version: version, Restore: placeOf(set.RestorePolicyAt), Boot: controller.BootStore{Lasting: !p.BootFlagsExpire.V}}
	if b := set.Boot; b != nil {
		c.Boot.Split, c.Boot.Redfish = b.Store == platform.BootSplit, b.Consumes == platform.BootRedfish
	}
	for _, o := range p.UnservedBootOptions.V {
		c.Boot.Unserved |= 1 << o
	}
	for n, r := range set.Control.Rows() {
		c.Acts[ipmitable.ChassisControl(n)] = r.Act //nolint:gosec // there are six
	}
	if d := set.Identify; d != nil {
		c.Identify, c.Lit, c.Off = placeOf(&d.At), string(d.Lit), string(d.Off)
	}
	return c, nil
}
