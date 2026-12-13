// SPDX-License-Identifier: BSD-3-Clause

package capability

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/platform"
)

const (
	resetAction = "/Actions/ComputerSystem.Reset"
	resetTypes  = "/Actions/#ComputerSystem.Reset/ResetType@Redfish.AllowableValues"
)

// reset is a system's reset: the act each ResetType does to the computer the system stands for.
type reset struct {
	src     controller.Recorded
	systems map[string]string
	acts    map[string]platform.ResetAct
}

// dmtfResets are the act each DMTF ResetType does where the set gives none.
var dmtfResets = map[string]platform.ResetAct{"On": platform.ActOn, "ForceOn": platform.ActOn,
	"ForceOff": platform.ActOff, "GracefulShutdown": platform.ActShutdown, "GracefulRestart": platform.ActRestart,
	"ForceRestart": platform.ActHostReset, "PowerCycle": platform.ActDCCycle, "Nmi": platform.ActNMI,
	"PushPowerButton": platform.ActButton}

func buildReset(s *Set, b *building, caps platform.Capabilities) error {
	s.reset = &reset{src: b.ctx.Source, systems: b.ctx.Systems, acts: caps.Reset.Acts}
	s.parts = append(s.parts, s.reset)
	return nil
}

// machineAct is what a reset act does to computer c.
func machineAct(a platform.ResetAct, c string) machine.Act {
	switch a {
	case platform.ActOn:
		return machine.Power{Computer: c, Op: machine.On}
	case platform.ActOff:
		return machine.Power{Computer: c, Op: machine.Off}
	case platform.ActShutdown:
		return machine.Power{Computer: c, Op: machine.Shutdown}
	case platform.ActRestart:
		return machine.Power{Computer: c, Op: machine.Restart}
	case platform.ActNMI:
		return machine.Power{Computer: c, Op: machine.NMI}
	case platform.ActButton:
		return machine.Power{Computer: c, Op: machine.Button}
	case platform.ActHostReset:
		return machine.Reset{Target: c, Class: machine.HostReset}
	case platform.ActDCCycle:
		return machine.Reset{Target: c, Class: machine.DCCycle}
	}
	return nil
}

func (*reset) claims() []controller.Place                           { return nil }
func (*reset) properties(map[controller.Place]controller.WriteRule) {}
func (*reset) shown(string, machine.Instant) []controller.Property  { return nil }

// action takes a POST of a system's reset: its body names one ResetType, a string the system advertises.
func (r *reset) action(path string, props []controller.Property) controller.Acted {
	system, ok := strings.CutSuffix(path, resetAction)
	computer, known := r.systems[system]
	if !ok || !known {
		return controller.Acted{}
	}
	if len(props) != 1 || props[0].Pointer != "/ResetType" {
		return controller.Acted{Verdict: controller.Malformed}
	}
	var rt string
	if props[0].Value[0] != '"' || json.Unmarshal(props[0].Value, &rt) != nil {
		return controller.Acted{Verdict: controller.TypeError, Property: "ResetType"}
	}
	var allowed []string
	if res, ok := r.src.Captured(system); ok {
		if at, err := redfish.Locate(res.Body, resetTypes); err == nil {
			_ = json.Unmarshal(res.Body[at.Start:at.End], &allowed)
		}
	}
	if !slices.Contains(allowed, rt) {
		return controller.Acted{Verdict: controller.NotInList, Property: "ResetType"}
	}
	act, given := r.acts[rt]
	if !given {
		act = dmtfResets[rt]
	}
	if do := machineAct(act, computer); do != nil {
		return controller.Acted{Verdict: controller.Passed, Act: do}
	}
	return controller.Acted{}
}
