// SPDX-License-Identifier: BSD-3-Clause

package capability

import (
	"encoding/json"
	"strings"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine"
)

const resetAction = "/Actions/ComputerSystem.Reset"

// reset is a system's reset: the act each ResetType does to the computer the system stands for.
type reset struct {
	systems map[string]string
	acts    map[string]platform.ResetAct
}

// dmtfResets are the act each DMTF ResetType does where the set gives none.
var dmtfResets = map[string]platform.ResetAct{"On": platform.ActOn, "ForceOn": platform.ActOn,
	"ForceOff": platform.ActOff, "GracefulShutdown": platform.ActShutdown, "GracefulRestart": platform.ActRestart,
	"ForceRestart": platform.ActHostReset, "PowerCycle": platform.ActDCCycle, "Nmi": platform.ActNMI,
	"PushPowerButton": platform.ActButton}

func buildReset(s *Set, b *building, caps platform.Capabilities) error {
	s.reset = &reset{systems: b.ctx.Systems, acts: caps.Reset.Acts}
	s.parts = append(s.parts, s.reset)
	return nil
}

func (*reset) claims() []controller.Place                           { return nil }
func (*reset) properties(map[controller.Place]controller.WriteRule) {}
func (*reset) shown(string, machine.Instant) []controller.Property  { return nil }

// action takes a POST of a system's reset, whose body the controller has judged: it names one ResetType that the system
// advertises. One that has no act is left to the controller's unsupported answer.
func (r *reset) action(path string, props []controller.Property) controller.ActionOutcome {
	system, ok := strings.CutSuffix(path, resetAction)
	computer, known := r.systems[system]
	if !ok || !known {
		return controller.ActionOutcome{}
	}
	var rt string
	for _, p := range props {
		if p.Pointer == "/ResetType" {
			_ = json.Unmarshal(p.Value, &rt)
		}
	}
	act, given := r.acts[rt]
	if !given {
		act = dmtfResets[rt]
	}
	if do := controller.ActOf(act, computer); do != nil {
		return controller.ActionOutcome{Verdict: controller.Passed, Act: do}
	}
	return controller.ActionOutcome{}
}
