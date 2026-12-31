// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	proto "github.com/sineferro/libhootl/ipmi"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/ipmitable"
)

// staleIPMI is what a stale IPMI surface answers from: what a stale Redfish one does, and the console.
type staleIPMI struct {
	*controller.Frozen
	console staleConsole
}

// ipmiTable is the table of a surface.
type ipmiTable struct {
	controller.IPMITable
	revision func(version string) proto.Revision
	stale    bool
}

func (t ipmiTable) Revision() proto.Revision { return t.revision(t.Version()) }

// SetChannel gives the access that a stale surface shows, as Channel does.
func (t ipmiTable) SetChannel(change func(active, kept *ipmitable.ChannelAccess) bool) (active ipmitable.ChannelAccess,
	err error) {
	err = t.IPMITable.SetChannel(func(a, kept *ipmitable.ChannelAccess) bool {
		keeps := change(a, kept)
		active = *a
		return keeps
	})
	if t.stale {
		active, _ = t.Channel()
	}
	return active, err
}
