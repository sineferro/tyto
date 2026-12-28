// SPDX-License-Identifier: BSD-3-Clause

package fw_test

import (
	"reflect"
	"testing"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/machine/fw"
)

// parts is a BMC that flashes the host's parts and its own image, a relayed controller that flashes the GPU and the bridges,
// one bridge class with its own rule and one without, and a controller that flashes nothing.
func parts() *platform.Hardware {
	return &platform.Hardware{
		Components: map[string]platform.Component{
			"bios":    {Kind: "bios", Firmware: []string{"fw"}},
			"bmc":     {Kind: "bmc", Firmware: []string{"image"}},
			"cpu1":    {Kind: "cpu"},
			"gpu1":    {Kind: "gpu", Firmware: []string{"oprom", "fw"}},
			"psu1":    {Kind: "psu", Firmware: []string{"fw"}},
			"bridge1": {Kind: "bridge", Firmware: []string{"fw"}},
			"bridge3": {Kind: "bridge", Class: "x3", Firmware: []string{"fw"}},
			"bridge4": {Kind: "bridge", Class: "x4", Firmware: []string{"fw"}},
		},
		Wiring: map[string]platform.Wiring{
			"bmc":       {Power: "host", Flash: []string{"bios", "bmc", "cpu1", "psu*"}},
			"satellite": {Flash: []string{"gpu*", "bridge*"}},
			"idle":      {Sensors: []string{"cpu1.*"}},
		},
		FirmwareRules: map[string]platform.FirmwareRule{
			"bios.fw":      {RealisedBy: fw.HostReset},
			"bmc.image":    {RealisedBy: fw.ControllerReset},
			"gpu.fw":       {RealisedBy: fw.ACCycle},
			"gpu.oprom":    {RealisedBy: fw.None},
			"psu.fw":       {RealisedBy: fw.HostReset},
			"bridge.fw":    {RealisedBy: fw.ACCycle},
			"bridge/x3.fw": {RealisedBy: fw.DCCycle},
			"psu/.fw":      {RealisedBy: fw.None},
		},
	}
}

func TestClass(t *testing.T) {
	hw := parts()
	for _, c := range []struct{ component, firmware, want string }{
		{"bridge3", "fw", fw.DCCycle},
		{"bridge1", "fw", fw.ACCycle},
		{"bridge4", "fw", fw.ACCycle},
		{"gpu1", "oprom", fw.None},
		{"bmc", "image", fw.ControllerReset},
		{"psu1", "fw", fw.HostReset},
		{"gpu1", "image", ""},
		{"cpu1", "fw", ""},
		{"nic1", "fw", ""},
	} {
		if got := fw.Class(hw, c.component, c.firmware); got != c.want {
			t.Errorf("Class(%s, %s) = %q, want %q", c.component, c.firmware, got, c.want)
		}
	}
}

func TestOwn(t *testing.T) {
	hw := parts()
	for controller, want := range map[string][]string{"bmc": {"bmc"}, "satellite": nil, "idle": nil, "nowhere": nil} {
		if got := fw.Own(hw, controller); !reflect.DeepEqual(got, want) {
			t.Errorf("Own(%s) = %v, want %v", controller, got, want)
		}
	}
}

func TestRealises(t *testing.T) {
	resets := []string{fw.HostReset, fw.DCCycle, fw.ACCycle, fw.ControllerReset}
	for class, want := range map[string][]bool{
		fw.HostReset:       {true, true, true, false},
		fw.DCCycle:         {false, true, true, false},
		fw.ACCycle:         {false, false, true, false},
		fw.ControllerReset: {false, false, true, true},
		fw.None:            {true, true, true, true},
		"":                 {false, false, false, false},
		"perst":            {false, false, false, false},
	} {
		for i, ev := range resets {
			if got := fw.Realises(class, ev); got != want[i] {
				t.Errorf("Realises(%q, %s) = %v, want %v", class, ev, got, want[i])
			}
		}
		for _, ev := range []string{"power-on", "perst", "", fw.None} {
			if fw.Realises(class, ev) {
				t.Errorf("Realises(%q, %q): an event that is no reset realises an image", class, ev)
			}
		}
	}
}

func TestReported(t *testing.T) {
	hw := parts()
	t.Run("each controller reports the slots of the parts it flashes, by component and the part's firmware order",
		func(t *testing.T) {
			for ctl, want := range map[string][]fw.Slot{
				"bmc":       {{"bios", "fw"}, {"bmc", "image"}, {"psu1", "fw"}},
				"satellite": {{"bridge1", "fw"}, {"bridge3", "fw"}, {"bridge4", "fw"}, {"gpu1", "oprom"}, {"gpu1", "fw"}},
			} {
				if got := fw.Reported(hw, ctl); !reflect.DeepEqual(got, want) {
					t.Errorf("Reported(%s) = %v, want %v", ctl, got, want)
				}
			}
		})
	t.Run("a controller that flashes nothing, or one the wiring lacks, reports nothing", func(t *testing.T) {
		for _, ctl := range []string{"idle", "dpu", ""} {
			if got := fw.Reported(hw, ctl); len(got) != 0 {
				t.Errorf("Reported(%q) = %v, want none", ctl, got)
			}
		}
	})
}

func TestVersions(t *testing.T) {
	hw := parts()
	t.Run("a bundle versions each slot by its part's class before its kind", func(t *testing.T) {
		got := fw.Versions(hw, map[string]string{"bios.fw": "1.0", "gpu.oprom": "g1", "psu.fw": "p1", "bridge.fw": "r",
			"bridge/x3.fw": "x3", "nic.fw": "n1", "psu/.fw": "p0"})
		want := map[fw.Slot]string{{"bios", "fw"}: "1.0", {"gpu1", "oprom"}: "g1", {"psu1", "fw"}: "p1",
			{"bridge1", "fw"}: "r", {"bridge3", "fw"}: "x3", {"bridge4", "fw"}: "r"}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("Versions = %v\nwant %v", got, want)
		}
	})
	t.Run("a class version reaches no part of another class, and a bundle with none versions nothing", func(t *testing.T) {
		got := fw.Versions(hw, map[string]string{"bridge/x3.fw": "x3"})
		if want := map[fw.Slot]string{{"bridge3", "fw"}: "x3"}; !reflect.DeepEqual(got, want) {
			t.Errorf("Versions = %v, want %v", got, want)
		}
		if got := fw.Versions(hw, nil); len(got) != 0 {
			t.Errorf("Versions(nil) = %v, want none", got)
		}
	})
}

func TestMatching(t *testing.T) {
	hw := parts()
	bundles := map[string]platform.Bundle{
		"b1":    {Components: map[string]string{"bmc.image": "1", "bios.fw": "a"}},
		"b2":    {Components: map[string]string{"bmc.image": "2"}},
		"b3":    {Components: map[string]string{"bmc.image": "2", "bios.fw": "b"}},
		"bare":  {},
		"other": {Components: map[string]string{"nic.fw": "n"}},
	}
	active := func(bmc, bios string) map[fw.Slot]string {
		return map[fw.Slot]string{{"bmc", "image"}: bmc, {"bios", "fw"}: bios}
	}
	for _, c := range []struct {
		name   string
		active map[fw.Slot]string
		want   []string
	}{
		{"one bundle states every version", active("1", "a"), []string{"b1"}},
		{"a bundle that states fewer versions matches on those", active("2", "z"), []string{"b2"}},
		{"two bundles match in name order", active("2", "b"), []string{"b2", "b3"}},
		{"none matches", active("3", "a"), nil},
		{"a slot the bundle does not state need not be held", map[fw.Slot]string{{"bmc", "image"}: "2"}, []string{"b2"}},
		{"a stated slot the machine lacks is no match", map[fw.Slot]string{{"bios", "fw"}: "a"}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := fw.Matching(hw, bundles, c.active); !reflect.DeepEqual(got, c.want) {
				t.Errorf("Matching = %v, want %v", got, c.want)
			}
		})
	}
	t.Run("a bundle that states no version, or one of no part, matches nothing", func(t *testing.T) {
		got := fw.Matching(hw, map[string]platform.Bundle{"bare": {}, "other": bundles["other"]}, active("1", "a"))
		if len(got) != 0 {
			t.Errorf("Matching = %v, want none", got)
		}
	})
}

func TestAllowed(t *testing.T) {
	hw := parts()
	// slots gives the BMC image, the BIOS and, where given, the GPU firmware.
	slots := func(bmc, bios string, gpu ...string) map[fw.Slot]string {
		out := map[fw.Slot]string{{"bmc", "image"}: bmc, {"bios", "fw"}: bios}
		for _, g := range gpu {
			out[fw.Slot{Component: "gpu1", Firmware: "fw"}] = g
		}
		return out
	}
	type tree struct {
		bundles map[string]platform.Bundle
		steps   *platform.Steps
	}
	of := func(next map[string][]string, bundles map[string]map[string]string) tree {
		out := tree{bundles: map[string]platform.Bundle{}, steps: &platform.Steps{Next: next}}
		for name, c := range bundles {
			out.bundles[name] = platform.Bundle{Components: c}
		}
		return out
	}
	both := func(bmc, bios string) map[string]string { return map[string]string{"bmc.image": bmc, "bios.fw": bios} }
	all := func(bmc, bios, gpu string) map[string]string {
		return map[string]string{"bmc.image": bmc, "bios.fw": bios, "gpu.fw": gpu}
	}
	// line runs b1 to b2 to b3, and bmc, which states the image alone, to b1.
	line := of(map[string][]string{"b1": {"b2"}, "b2": {"b3"}, "b3": {}, "bmc": {"b1"}},
		map[string]map[string]string{"b1": both("1", "a"), "b2": both("2", "b"), "b3": both("3", "c"), "bmc": {"bmc.image": "4"}})
	// twin runs b1 to b2 and back, and adds a2, which states b2's combination too, sorts first and follows nothing.
	twin := of(map[string][]string{"b1": {"b2"}, "b2": {"b1"}, "a2": {}},
		map[string]map[string]string{"b1": both("1", "a"), "b2": both("2", "b"), "a2": both("2", "b")})
	// gpus states the GPU firmware as well, which the BMC does not flash.
	gpus := of(map[string][]string{"g1": {"g2"}, "g2": {}},
		map[string]map[string]string{"g1": all("1", "a", "g1"), "g2": all("2", "b", "g2")})
	// part runs from a bundle that states the image and the BIOS to one that states the image and the GPU.
	part := of(map[string][]string{"lo": {"hi"}, "hi": {}},
		map[string]map[string]string{"lo": both("1", "a"), "hi": {"bmc.image": "2", "gpu.fw": "g2"}})
	// third adds z, b2's image with b1's BIOS, which follows nothing.
	third := of(map[string][]string{"b1": {"b2"}, "b2": {}, "z": {}},
		map[string]map[string]string{"b1": both("1", "a"), "b2": both("2", "b"), "z": both("2", "a")})
	for _, c := range []struct {
		name          string
		tree          tree
		at            string
		active, after map[fw.Slot]string
		want          bool
	}{
		{"nothing changes", line, "b1", slots("1", "a"), slots("1", "a"), true},
		{"the combination of a bundle that follows", line, "b1", slots("1", "a"), slots("2", "b"), true},
		{"the combination of a bundle that does not follow", line, "b1", slots("1", "a"), slots("3", "c"), false},
		{"the combination of an earlier bundle", line, "b2", slots("2", "b"), slots("1", "a"), false},
		{"a mix on the way to a bundle that follows", line, "b1", slots("1", "a"), slots("2", "a"), true},
		{"the other half of that mix", line, "b1", slots("1", "a"), slots("1", "b"), true},
		{"a mix on the way to a bundle that does not follow", line, "b1", slots("1", "a"), slots("3", "a"), false},
		{"a mix that skips a bundle", line, "b1", slots("1", "a"), slots("1", "c"), false},
		{"a mix with a version of an earlier bundle", line, "b2", slots("2", "b"), slots("1", "b"), false},
		{"a mix that turns one part back", line, "b3", slots("3", "c"), slots("3", "b"), false},
		{"a combination two bundles state is judged as a mix, not as either of them", twin, "b1", slots("1", "a"),
			slots("2", "b"), true},
		{"a machine on a combination two bundles state is judged from the node's bundle", twin, "b2", slots("2", "b"),
			slots("1", "a"), true},
		{"a part no bundle states is no constraint", line, "b1", slots("1", "a", "g0"), slots("2", "a", "g9"), true},
		{"a part the node's bundle leaves unstated is free while the rest stays", line, "bmc", slots("4", "x"),
			slots("4", "z"), true},
		{"the bundle the machine holds is where it is judged from, not the one the node still serves: back", line, "b1",
			slots("2", "b"), slots("1", "a"), false},
		{"and forward", line, "b1", slots("2", "b"), slots("3", "c"), true},
		{"a re-flash of the running image, with another controller's part off every bundle", gpus, "g1",
			slots("1", "a", "gX"), slots("1", "a", "gX"), true},
		{"a re-flash of a version off every bundle", gpus, "g1", slots("1", "z", "g1"), slots("1", "z", "g1"), true},
		{"the next bundle's image, with a part it does not change off every bundle", gpus, "g1", slots("1", "a", "gX"),
			slots("2", "a", "gX"), true},
		{"the next bundle's whole combination of what it changes", gpus, "g1", slots("1", "a", "gX"), slots("2", "b", "gX"),
			true},
		{"a part off every bundle moved to another version off them", gpus, "g1", slots("1", "z", "g1"),
			slots("1", "y", "g1"), false},
		{"a part off every bundle does not let one go back", gpus, "g2", slots("2", "b", "gX"), slots("1", "a", "gX"),
			false},
		{"the image first, the part the node's bundle leaves unstated still old", part, "lo", slots("1", "a", "g1"),
			slots("2", "a", "g1"), true},
		{"that part first", part, "lo", slots("1", "a", "g1"), slots("1", "a", "g2"), true},
		{"a part only the node's bundle states, changed off its version", part, "lo", slots("1", "a", "g1"),
			slots("1", "z", "g1"), false},
		{"a part only the next bundle states, changed off its version, beside a step toward it", part, "lo",
			slots("1", "a", "g1"), slots("2", "a", "g9"), false},
		{"a part only the next bundle states may change where nothing leaves the node's bundle", part, "lo",
			slots("1", "a", "g1"), slots("1", "a", "g9"), true},
		{"what the update makes is a bundle that does not follow, though on the way to one that does", third, "b1",
			slots("1", "a"), slots("2", "a"), false},
		{"no steps allows every combination", tree{bundles: line.bundles}, "b1", slots("1", "a"), slots("9", "z"), true},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := fw.Allowed(hw, c.tree.steps, c.tree.bundles, c.at, c.active, c.after); got != c.want {
				t.Errorf("Allowed at %s from %v to %v = %v, want %v", c.at, c.active, c.after, got, c.want)
			}
		})
	}
	t.Run("a tree whose bundles state no firmware lets every update through", func(t *testing.T) {
		bare := map[string]platform.Bundle{"b1": {}, "b2": {}}
		s := &platform.Steps{Next: map[string][]string{"b1": {}, "b2": {}}}
		if !fw.Allowed(hw, s, bare, "b1", slots("1", "a"), slots("9", "z")) {
			t.Error("Allowed = false, want true: nothing is stated to hold an update to")
		}
	})
}

// A controller is the component of its id, else the only one whose kind is its id, else the only one that holds its image.
func TestPart(t *testing.T) {
	is := func(kind string) platform.Component {
		return platform.Component{Kind: kind, Firmware: []string{"image"}}
	}
	for name, c := range map[string]struct {
		components map[string]platform.Component
		want       string
	}{
		"by its id":    {map[string]platform.Component{"ctl": is("board"), "x": is("ctl")}, "ctl"},
		"by its kind":  {map[string]platform.Component{"x": is("ctl"), "holder": is("board")}, "x"},
		"by its image": {map[string]platform.Component{"holder": is("board"), "gpu1": is("gpu")}, "holder"},
		"by its image, two of a kind": {map[string]platform.Component{"x": is("ctl"), "y": is("ctl"), "holder": is("board")},
			"holder"},
		"none": {map[string]platform.Component{"gpu1": is("gpu")}, ""},
	} {
		hw := &platform.Hardware{Components: c.components, Wiring: map[string]platform.Wiring{"ctl": {Flash: []string{"holder"}}},
			FirmwareRules: map[string]platform.FirmwareRule{"board.image": {RealisedBy: fw.ControllerReset}}}
		if got := fw.Part(hw, "ctl"); got != c.want {
			t.Errorf("%s: the part is %q, want %q", name, got, c.want)
		}
	}
}
