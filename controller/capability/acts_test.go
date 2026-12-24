// SPDX-License-Identifier: BSD-3-Clause

package capability_test

import (
	"testing"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine"
)

// allowless is a capture whose resources hold no Allow.
type allowless struct{ neutral }

func (a allowless) Captured(p string) (controller.Resource, bool) {
	res, ok := a.neutral.Captured(p)
	res.Header = nil
	return res, ok
}

// A form whose stated method the captured Allow of its resource excludes is refused as the set is built: the capture and
// the form contradict each other. One the Allow lists, on a path not captured, or on one captured with no Allow, is built.
func TestMachineActsAllow(t *testing.T) {
	stated := func(path, method string) platform.Capabilities {
		c := full()
		c.MachineActs = &platform.MachineActs{Acts: []platform.MachineAct{{Path: path, Pointer: "/PowerCycle", Value: "Now",
			Act: platform.ActACCycle, Method: method}}}
		return c
	}
	refused(t, "a POST stated on a resource whose Allow lacks it", capture(), stated("{system}", "POST"))
	built(t, over(capture()), stated("{system}", "PATCH"))
	built(t, over(capture()), stated("{system}/Oem/Uncaptured", "POST"))
	built(t, over(capture()), stated("{system}/Actions/Oem/Vendor.Cycle", "PATCH"))
	bare := over(capture())
	bare.Source = allowless{capture()}
	built(t, bare, stated("{system}", "POST"))
}

// A form outside every system acts on the computer it names; one that names none, or another than its path's system stands
// for, is refused.
func TestMachineActsComputer(t *testing.T) {
	const reset = partAt + "/Actions/Chassis.Reset"
	stated := func(path, computer string) platform.Capabilities {
		return platform.Capabilities{MachineActs: &platform.MachineActs{Acts: []platform.MachineAct{{Path: path,
			Pointer: "/ResetType", Value: "ForceOff", Act: platform.ActOff, Computer: computer}}}}
	}
	got := built(t, over(capture()), stated(reset, "host")).Action(reset, []controller.Property{prop("/ResetType", `"ForceOff"`)},
		nil)
	if want := (machine.Power{Computer: "host", Op: machine.Off}); got.Verdict != controller.Passed || got.Act != want {
		t.Errorf("the chassis' reset does %+v, want %+v", got, want)
	}
	built(t, over(capture()), stated(resetAt, "host"))
	refused(t, "a chassis' reset that names no computer", capture(), stated(reset, ""))
	refused(t, "a system's reset that names another computer", capture(), stated(resetAt, "elsewhere"))
}
