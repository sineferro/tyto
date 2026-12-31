// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	proto "github.com/sineferro/libhootl/ipmi"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/tyto/view/ipmi"
)

// ipmi is what the BMC's set at the model's level says of the IPMI it serves, nil for none or a node that replays.
func (mo *model) ipmi() *platform.IPMI {
	if mo == nil || mo.pl.Sets[string(answerer.BMC)] == nil {
		return nil
	}
	return mo.pl.Sets[string(answerer.BMC)].IPMI
}

// solStarts are the rows of serial over LAN as the BMC's set at the model's level starts it.
func (mo *model) solStarts() []profile.Sourced {
	set := mo.ipmi()
	if set == nil || set.SOL == nil {
		return nil
	}
	return solRows(set.SOL, consoleOf(mo.pl, string(answerer.BMC), set), solSettings(set.SOL))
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
