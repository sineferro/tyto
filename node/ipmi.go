// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"strconv"

	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/ingest/answerer"
	proto "github.com/sineferro/tyto/internal/ipmi"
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
		{Name: "IPMI channel limit", Value: limit.String(), From: from(c.Limit != 0)}}
}

// ipmiConfig is what the engine of a controller's IPMI is told by its family's profile p and its set s, both of which
// loaded. Two of the profile's values are none of the engine's: Roles and Lockout are for the accounts it asks.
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
		Codes: ipmi.Codes{Unserved: co.Unserved.V, Privilege: co.Level.V, Length: co.Length.V, Field: co.Field.V},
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
	roles   map[string]profile.Value[profile.Level]
	lockout bool // a failed login counts toward the account's lockout
}

// ipmiAccounts are the accounts of n, as its family's profile p has IPMI use them.
func (n *Node) ipmiAccounts(p profile.IPMI) ipmiAccounts {
	return ipmiAccounts{n: n, roles: p.Roles, lockout: p.Lockout.V}
}

// User is the account of the name. A role that the family does not name has no access.
func (a ipmiAccounts) User(name string) (ipmi.User, ipmi.Access) {
	u, _ := a.n.current().IPMIUser(name)
	crashPoint(a.n.index, "ipmi-lookup")
	switch {
	case u.Key.IsZero(): // no such account, or one that IPMI may not use, locked or not
		return ipmi.User{}, ipmi.AccessUnknown
	case u.Shut:
		return ipmi.User{}, ipmi.AccessDisabled
	}
	return ipmi.User{ID: u.ID, Key: u.Key, Limit: a.roles[u.Role].V.Privilege(), Login: func(right bool) bool {
		return (right || a.lockout) && a.n.current().IPMILogin(u, right)
	}, Standing: func() proto.Privilege {
		role, ok := a.n.current().IPMIStanding(u)
		if !ok {
			return 0
		}
		return a.roles[role].V.Privilege()
	}}, ipmi.AccessGranted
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
