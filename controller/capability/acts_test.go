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

// A form that states neither a pointer nor a value takes a POST that holds nothing, of an action or not, and leaves one that
// names a property to others, beside a form of the same path that takes it.
func TestMachineActsBare(t *testing.T) {
	const force = sysAt + "/Oem/Example/Force"
	acts := []platform.MachineAct{{Path: "{system}/Oem/Example/Force", Method: "POST", Act: platform.ActDCCycleForced},
		{Path: resetAt, Act: platform.ActHostReset}, {Path: resetAt, Pointer: "/ResetType", Value: "Off", Act: platform.ActOff}}
	s := built(t, over(capture()), platform.Capabilities{MachineActs: &platform.MachineActs{Acts: acts}})
	forced := machine.Reset{Target: "host", Class: "dc-cycle", Forced: true}
	off := machine.Power{Computer: "host", Op: "off"}
	form := func(method, path string, props ...controller.Property) controller.ActionOutcome {
		return s.Form(method, path, props, nil)
	}
	action := func(props ...controller.Property) controller.ActionOutcome { return s.Action(resetAt, props, nil) }
	for name, c := range map[string]struct {
		got  controller.ActionOutcome
		want machine.Act
	}{
		"a POST that holds nothing":              {form("POST", force), forced},
		"one that names a property":              {form("POST", force, prop("/Force", `true`)), nil},
		"one that names a property of two":       {action(prop("/ResetType", `"Off"`), prop("/Force", `true`)), nil},
		"a PATCH that holds nothing":             {form("PATCH", force), nil},
		"a POST of another path":                 {form("POST", sysAt), nil},
		"a POST of an action that holds nothing": {action(), machine.Reset{Target: "host", Class: "host-reset"}},
		"one that names the act of another form": {action(prop("/ResetType", `"Off"`)), off},
	} {
		want := controller.ActionOutcome{Verdict: controller.Passed, Act: c.want}
		if c.want == nil {
			want = controller.ActionOutcome{}
		}
		if c.got.Verdict != want.Verdict || c.got.Act != want.Act {
			t.Errorf("%s = %+v, want %+v", name, c.got, want)
		}
	}
}

// A PATCH of two properties that each do an act is no one act, so none is done.
func TestTwoMachineActs(t *testing.T) {
	act := func(pointer string, act platform.ResetAct) platform.MachineAct {
		return platform.MachineAct{Path: sysAt, Pointer: pointer, Value: "x", Act: act}
	}
	s := built(t, over(capture()), platform.Capabilities{MachineActs: &platform.MachineActs{
		Acts: []platform.MachineAct{act("/A", platform.ActOff), act("/B", platform.ActOn)}}})
	a, b := prop("/A", `"x"`), prop("/B", `"x"`)
	if got := s.Act(sysAt, []controller.Property{a}, nil); got == nil {
		t.Fatal("a PATCH of one does nothing")
	}
	if got := s.Act(sysAt, []controller.Property{a, b}, nil); got != nil {
		t.Errorf("a PATCH of both does %+v, want nothing", got)
	}
}
