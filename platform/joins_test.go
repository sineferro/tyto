// SPDX-License-Identifier: BSD-3-Clause

package platform_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/sineferro/tyto/platform"
)

const (
	oneJoin = "joins:\n  - {from: bmc, to: rly, mode: redirect, readiness: host-boot-complete}\n"
	farSet  = "controllers/far/REL-1.0.yaml"
	twoJoin = "  - {from: bmc, to: rly, mode: redirect, readiness: always}\n" +
		"  - {from: bmc, to: far, mode: redirect, readiness: always}\n"
)

// moreJoined is the base tree with a third controller, far, wired and captured as rly is, and the joins given in place
// of the base's one. exposed gives far an exposure of its own.
func moreJoined(joins string, exposed bool) map[string]string {
	ctl := "  far:\n    exposed: []\n    levels: [REL-1.0]\njoins:\n"
	if exposed {
		ctl = strings.Replace(ctl, "exposed: []", "family: alpha\n    exposed: [oob]", 1)
	}
	e := edit("topology.yaml", oneJoin, ctl+joins)
	e["bundles/b1.yaml"] = with("bundles/b1.yaml", "rly: REL-1.0", "rly: REL-1.0, far: REL-1.0")
	e["hardware.yaml"] = with("hardware.yaml", "firmwareRules:", "  far: {}\nfirmwareRules:")
	e[farSet] = base[rlySet]
	return e
}

func TestJoinShapes(t *testing.T) {
	to := func(from, to string) string {
		return "  - {from: " + from + ", to: " + to + ", mode: redirect, readiness: always}\n"
	}
	t.Run("two joins from one exposed controller to two unexposed ones load", func(t *testing.T) {
		p := load(t, tree(moreJoined(to("bmc", "rly")+to("bmc", "far"), false)), b1)
		if len(p.Topology.Joins) != 2 {
			t.Errorf("joins %+v, want both", p.Topology.Joins)
		}
	})
	for _, c := range []struct {
		name, joins string
		exposed     bool
		said        string
	}{
		{"a controller joined twice", to("bmc", "rly") + to("bmc", "rly") + to("bmc", "far"), false,
			"a controller joined more than once"},
		{"a controller joined from two exposed controllers", to("bmc", "rly") + to("far", "rly"), true,
			"a controller joined more than once"},
		{"a join from an unexposed controller", to("bmc", "rly") + to("rly", "far"), false,
			"a join that is not from an exposed controller to an unexposed one"},
		{"a join to an exposed controller", to("bmc", "rly") + to("bmc", "far"), true,
			"a join that is not from an exposed controller to an unexposed one"},
	} {
		t.Run("refused: "+c.name, func(t *testing.T) {
			p, err := platform.Load(tree(moreJoined(c.joins, c.exposed)), b1)
			if !errors.Is(err, platform.ErrReference) || p != nil || !strings.Contains(err.Error(), "topology.yaml") ||
				!strings.Contains(err.Error(), c.said) {
				t.Errorf("Load = %v, %v; want %q as a reference refusal naming topology.yaml", p, err, c.said)
			}
		})
	}
}

func TestWiringNamesEveryController(t *testing.T) {
	t.Run("a tree that wires every controller loads", func(t *testing.T) {
		load(t, tree(moreJoined(twoJoin, false)), b1)
	})
	t.Run("refused: a controller the wiring does not name", func(t *testing.T) {
		e := moreJoined(twoJoin, false)
		e["hardware.yaml"] = strings.Replace(e["hardware.yaml"], "  far: {}\n", "", 1)
		p, err := platform.Load(tree(e), b1)
		if !errors.Is(err, platform.ErrReference) || p != nil || !strings.Contains(err.Error(), "hardware.yaml") ||
			!strings.Contains(err.Error(), "a controller the wiring does not name") {
			t.Errorf("Load = %v, %v; want a reference refusal naming hardware.yaml", p, err)
		}
	})
}
