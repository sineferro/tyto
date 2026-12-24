// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"errors"
	"testing"
	"time"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/internal/nodeclock"
	"github.com/sineferro/tyto/operator"
)

// threeControllers is a node of three controllers: one that takes updates, states the refusal a and flashes gpu1, one that takes
// them and states b and flashes nothing, and one that takes none, which would flash nic1. board1 nothing flashes.
func threeControllers() *Node {
	takes := func(form string) *platform.Set {
		set := &platform.Set{}
		set.Capabilities.FirmwareUpdate = &platform.FirmwareUpdate{Refusals: map[string]platform.UpdateRefusal{form: {}}}
		return set
	}
	pl := &platform.Platform{Sets: map[string]*platform.Set{"one": takes("a"), "two": takes("b"), "none": {}}}
	fwOf := platform.Component{Firmware: []string{"fw"}}
	pl.Hardware.Components = map[string]platform.Component{"gpu1": fwOf, "nic1": fwOf, "board1": fwOf}
	pl.Hardware.Wiring = map[string]platform.Wiring{"one": {Flash: []string{"gpu*"}}, "none": {Flash: []string{"nic1"}}}
	return &Node{model: &model{blueprint: &blueprint{pl: pl}}, ledger: controller.NewLedger(),
		clk: nodeclock.NewScaled(clock.NewDriven(time.Unix(0, 0)))}
}

func TestRefuseArming(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		arm  controller.Arming
		want error
	}{
		{"a form one controller states", controller.Arming{Form: "b"}, nil},
		{"a form the controller named states", controller.Arming{Form: "a", Controller: "one"}, nil},
		{"a component a controller that takes updates flashes", controller.Arming{Form: "a", Component: "gpu1"}, nil},
		{"a form no controller states", controller.Arming{Form: "c"}, errNoRefusal},
		{"a form another controller than the one named states", controller.Arming{Form: "b", Controller: "one"}, errNoRefusal},
		{"a controller the node lacks", controller.Arming{Form: "a", Controller: "nowhere"}, errController},
		{"a controller that takes no update", controller.Arming{Form: "a", Controller: "none"}, operator.ErrConflict},
		{"a component the hardware lacks", controller.Arming{Form: "a", Component: "nowhere"}, errComponent},
		{"a component nothing flashes", controller.Arming{Form: "a", Component: "board1"}, errComponent},
		{"a component only a controller that takes no update flashes", controller.Arming{Form: "a", Component: "nic1"},
			errComponent},
		{"a component another controller than the one named flashes", controller.Arming{Form: "b", Controller: "two",
			Component: "gpu1"}, errComponent},
		{"a component the controller named flashes", controller.Arming{Form: "a", Controller: "one", Component: "gpu1"}, nil},
		{"a count below none", controller.Arming{Form: "a", Count: -1}, controller.ErrArming},
	} {
		t.Run(c.name, func(t *testing.T) {
			n := threeControllers()
			if _, err := n.updates().Refusals.Arm(c.arm); !errors.Is(err, c.want) {
				t.Errorf("Refuse(%+v) = %v, want %v", c.arm, err, c.want)
			}
			if got := n.updates().Report().Armed; (len(got) == 1) != (c.want == nil) {
				t.Errorf("Refuse(%+v) left %+v armed", c.arm, got)
			}
		})
	}
	t.Run("a node whose controllers take no update arms nothing and clears nothing", func(t *testing.T) {
		n := threeControllers()
		n.model.pl.Sets = map[string]*platform.Set{"none": {}}
		if _, err := n.updates().Refusals.Arm(controller.Arming{Form: "a"}); !errors.Is(err, operator.ErrConflict) {
			t.Errorf("Refuse = %v, want a conflict", err)
		}
		if err := n.updates().Refusals.Clear(1); !errors.Is(err, operator.ErrConflict) {
			t.Errorf("ClearRefuse = %v, want a conflict", err)
		}
		if err := n.updates().Refusals.ClearAll(); !errors.Is(err, operator.ErrConflict) {
			t.Errorf("ClearRefuses = %v, want a conflict", err)
		}
	})
	t.Run("a controller named that does not do it is told from a node none of whose controllers does", func(t *testing.T) {
		n := threeControllers()
		n.model.pl.Sets["one"].Capabilities.FirmwareUpdate.Phases = &platform.PhaseSet{}
		h := operator.Handler("tok", operator.Backend{Updates: n.updates(), ReadGuard: time.Minute})
		for _, c := range []struct{ act, body, want string }{
			{"update-refuse", `{"form":"a","controller":"none"}`, "no-capability"},
			{"update-stall", `{"phase":"verify","controller":"none"}`, "no-phases"},
		} {
			if code, got, err := operator.Do(h, "tok", c.act, []byte(c.body)); code != 409 || got != c.want || err != nil {
				t.Errorf("%s %s = %d %s %v, want 409 %s", c.act, c.body, code, got, err, c.want)
			}
		}
	})
}
