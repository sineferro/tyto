// SPDX-License-Identifier: BSD-3-Clause

package capability_test

import (
	"testing"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/controller"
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
