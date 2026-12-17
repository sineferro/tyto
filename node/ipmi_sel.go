// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"fmt"
	"strings"

	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/ingest/answerer"
	"github.com/sineferro/tyto/operator"
	"github.com/sineferro/tyto/platform/profile"
)

// ipmiSEL is the system event log of the BMC's IPMI at the model's level, zero for none.
func (mo *model) ipmiSEL() controller.SEL {
	set := mo.ipmi()
	if set == nil || set.SEL == nil {
		return controller.SEL{}
	}
	return controller.SEL{Log: set.SEL.Log, ClockAt: placeOf(set.SEL.ClockAt)}
}

// selRows say which log IPMI serves and what of it no record could hold, and where the controller's clock shows.
func (mo *model) selRows(ctl *controller.Sim) []operator.Sourced {
	row := func(name, value string, from profile.From) operator.Sourced {
		return operator.Sourced{Controller: string(answerer.BMC), Name: "IPMI " + name, Value: value, From: string(from)}
	}
	set := mo.ipmi()
	if set.SEL == nil {
		return []operator.Sourced{row("event log", "none", profile.Provisional)}
	}
	out := []operator.Sourced{row("event log", set.SEL.Log, profile.Manual)}
	names, captured := ctl.Unrecorded()
	if len(names) > 0 {
		out = append(out, row("event log entries without a record", strings.Join(names, ", "), profile.Manual))
	}
	if captured > 0 {
		out = append(out, row("captured event log entries without a record", fmt.Sprint(captured), profile.Manual))
	}
	if at := set.SEL.ClockAt; at != nil {
		return append(out, row("clock place", *at, profile.Manual))
	}
	return append(out, row("clock place", "none, so that Redfish does not show the clock that IPMI sets", profile.Provisional))
}
