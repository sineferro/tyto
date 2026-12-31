// SPDX-License-Identifier: BSD-3-Clause

package blueprint

import (
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/start/quantity"
	"github.com/sineferro/tyto/controller"
)

// alarms are what logs, of the controller id, need of the platform. Their models name the resources that the capture has.
func (mo *Model) alarms(id answerer.ID, logs []controller.EventLog) controller.Alarms {
	if len(logs) == 0 {
		return controller.Alarms{}
	}
	hw, set := &mo.pl.Hardware, mo.pl.Sets[string(id)].ControllerSet
	log := *set.Capabilities.EventLog
	log.Logs = map[string]platform.LogModel{}
	for _, l := range logs {
		log.Logs[l.Name] = l.Model
	}
	set.Capabilities.EventLog = &log
	out := controller.Alarms{Own: hw.Alarms, Told: hw.Teller(&set).Told}
	for _, signal := range slices.Sorted(maps.Keys(hw.Limited())) {
		rule, _ := hw.LimitsOf(signal)
		for _, l := range rule.Stated() {
			out.Limits = append(out.Limits, statekey.Limit(signal, l.Limit))
		}
	}
	return out
}

// RefusesAlarm says where in a, and why, the machine and its controllers cannot have it as the alarm of a name.
func (mo *Model) RefusesAlarm(name string, a platform.Alarm) (at, why string, refused bool) {
	hw := &mo.pl.Hardware
	a = mo.Machine.Placed(a)
	var sets []*platform.ControllerSet
	for _, s := range mo.pl.Sets {
		sets = append(sets, &s.ControllerSet)
	}
	err := hw.CheckAlarm(name, a)
	if err == nil {
		err = hw.CheckAlarmLogs(a, sets...)
	}
	if err != nil {
		at, why = platform.AlarmRefusal(err)
		return at, why, true
	}
	nowhere, err := quantity.CheckAlarmSets(hw, a, mo.bodyAt, func(path, pointer string) bool {
		return slices.ContainsFunc(mo.writing.At(mo.tree.Kept(path)), func(b controller.BoundProperty) bool {
			return b.Pointer == pointer
		})
	})
	if err != nil {
		at, why, _ = strings.Cut(err.Error(), ": ")
		return at, why, true
	}
	if len(nowhere) > 0 {
		return "/set/" + strconv.Itoa(nowhere[0]) + "/at", "a place that the capture does not have", true
	}
	return "", "", false
}

// bodyAt is the body that the capture has at path.
func (mo *Model) bodyAt(path string) ([]byte, bool) {
	r, held := mo.tree.Source(mo.tree.Owner(path)).Captured(path)
	return r.Body, held && r.Status == http.StatusOK && !r.Defect && r.Coding == ""
}
