// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"slices"
	"strconv"

	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/ingest/answerer"
	proto "github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/operator"
	"github.com/sineferro/tyto/platform"
	"github.com/sineferro/tyto/platform/profile"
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

// ipmiConfig is what the engine of a controller's IPMI is told by its family's profile p and its set s, both of which
// loaded. Three of the profile's values are none of the engine's: Users, Roles and Lockout are for the accounts it asks.
func ipmiConfig(p profile.IPMI, s platform.IPMI) ipmi.Config {
	st, co := p.Statuses, p.Codes
	number, limit := s.Channel.InEffect()
	cfg := ipmi.Config{
		Channel:   number,
		Limit:     limit.Privilege(),
		Sessions:  p.Sessions.Cap.V,
		Timeout:   p.Sessions.Timeout.V,
		HideUsers: p.HideUsers.V,
		Statuses: ipmi.Statuses{NoSuite: proto.Status(st.NoSuite.V), NoResources: proto.Status(st.NoResources.V),
			Level: proto.Status(st.NoSuchLevel.V), UnknownUser: proto.Status(st.UnknownUser.V),
			Disabled: proto.Status(st.Disabled.V), NameLength: proto.Status(st.NameLength.V),
			Privilege: proto.Status(st.LevelRefused.V), Integrity: proto.Status(st.Integrity.V)},
		Codes: ipmi.Codes{Unserved: co.Unserved.V, Privilege: co.Level.V, Length: co.Length.V, Field: co.Field.V,
			Busy: co.Busy.V, State: co.State.V, Range: co.Range.V, Absent: co.Absent.V, SamePassword: co.SamePassword.V},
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
	return cfg
}

// ipmiAccounts are the accounts of the BMC a node serves as the engine of its IPMI asks for them. It asks for the controller
// each time, since a crash or a level move puts another in its place.
type ipmiAccounts struct {
	n       *Node
	lockout bool // a failed login counts toward the account's lockout
}

// ipmiAccounts are the accounts of n, as its family's profile p has IPMI use them.
func (n *Node) ipmiAccounts(p profile.IPMI) ipmiAccounts {
	return ipmiAccounts{n: n, lockout: p.Lockout.V}
}

// User is the account of the name.
func (a ipmiAccounts) User(name string) (ipmi.User, ipmi.Access) {
	u, _ := a.n.current().IPMIUser(name)
	crashPoint(a.n.index, "ipmi-lookup")
	switch {
	case u.Key.IsZero(): // no such account, or one that IPMI may not use, locked or not
		return ipmi.User{}, ipmi.AccessUnknown
	case u.Shut:
		return ipmi.User{}, ipmi.AccessDisabled
	}
	return ipmi.User{ID: u.ID, Key: u.Key, Limit: u.Limit, Login: func(right bool) bool {
		return (right || a.lockout) && a.n.current().IPMILogin(u, right)
	}, Standing: func() proto.Privilege { return a.n.current().IPMIStanding(u) }}, ipmi.AccessGranted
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
func (mo *model) ipmiChannel(p profile.IPMI) proto.ChannelAccess {
	set := mo.ipmi()
	if set == nil {
		return proto.ChannelAccess{}
	}
	mode := proto.ModeNoAlerts | proto.ModeAlwaysAvailable
	for _, l := range p.Authentication.V.Login {
		mode |= 1 << l & (proto.ModeNoUserAuth | proto.ModeNoMessageAuth)
	}
	_, limit := set.Channel.InEffect()
	return proto.ChannelAccess{Mode: mode, Limit: limit.Privilege()}
}

// lanSwitch is the place that turns the BMC's IPMI over LAN on and off at the model's level, none where nothing does.
func (mo *model) lanSwitch() controller.Place {
	set := mo.ipmi()
	if set == nil {
		return controller.Place{}
	}
	path, pointer := set.Switch()
	return controller.Place{Path: path, Pointer: pointer}
}
