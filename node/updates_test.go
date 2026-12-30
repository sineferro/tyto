// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"errors"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/controller/update"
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
	return &Node{model: &model{pl: pl}, ledger: update.NewLedger(),
		clk: clock.NewScaled(clock.NewDriven(time.Unix(0, 0)))}
}

func TestRefuseArming(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		arm  update.Arming
		want error
	}{
		{"a form one controller states", update.Arming{Form: "b"}, nil},
		{"a form the controller named states", update.Arming{Form: "a", Controller: "one"}, nil},
		{"a component a controller that takes updates flashes", update.Arming{Form: "a", Component: "gpu1"}, nil},
		{"a form no controller states", update.Arming{Form: "c"}, errNoRefusal},
		{"a form another controller than the one named states", update.Arming{Form: "b", Controller: "one"}, errNoRefusal},
		{"a controller the node lacks", update.Arming{Form: "a", Controller: "nowhere"}, errController},
		{"a controller that takes no update", update.Arming{Form: "a", Controller: "none"}, operator.ErrConflict},
		{"a component the hardware lacks", update.Arming{Form: "a", Component: "nowhere"}, errComponent},
		{"a component nothing flashes", update.Arming{Form: "a", Component: "board1"}, errComponent},
		{"a component only a controller that takes no update flashes", update.Arming{Form: "a", Component: "nic1"},
			errComponent},
		{"a component another controller than the one named flashes", update.Arming{Form: "b", Controller: "two",
			Component: "gpu1"}, errComponent},
		{"a component the controller named flashes", update.Arming{Form: "a", Controller: "one", Component: "gpu1"}, nil},
		{"a count below none", update.Arming{Form: "a", Count: -1}, update.ErrArming},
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
	t.Run("what an emulated controller alone could use is not armed", func(t *testing.T) {
		n := threeControllers()
		n.behind = &emulatedBMC{n: n, id: "two"}
		if _, err := n.updates().Refusals.Arm(update.Arming{Form: "b"}); !errors.Is(err, errNoRefusal) {
			t.Errorf("a form only the emulated one states = %v, want %v", err, errNoRefusal)
		}
		if _, err := n.updates().Refusals.Arm(update.Arming{Form: "a"}); err != nil {
			t.Errorf("a form a simulated one states = %v, want it armed", err)
		}
		delete(n.model.pl.Sets, "one")
		if _, err := n.updates().Refusals.Arm(update.Arming{Form: "b"}); !errors.Is(err, operator.ErrConflict) {
			t.Errorf("a node whose emulated controller alone takes updates = %v, want a conflict", err)
		}
	})
	t.Run("a node whose controllers take no update arms nothing and clears nothing", func(t *testing.T) {
		n := threeControllers()
		n.model.pl.Sets = map[string]*platform.Set{"none": {}}
		if _, err := n.updates().Refusals.Arm(update.Arming{Form: "a"}); !errors.Is(err, operator.ErrConflict) {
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
		h := operator.Handler(func() operator.Tokens { return operator.Tokens{Admin: "tok"} },
			operator.Backend{Updates: n.updates(), ReadGuard: time.Minute})
		for _, c := range []struct{ act, body, want string }{
			{"update-refuse", `{"form":"a","controller":"none"}`, "no-capability"},
			{"update-stall", `{"phase":"verify","controller":"none"}`, "no-phases"},
		} {
			if code, got, err := operator.Do(h, c.act, []byte(c.body)); code != 409 || got != c.want || err != nil {
				t.Errorf("%s %s = %d %s %v, want 409 %s", c.act, c.body, code, got, err, c.want)
			}
		}
	})
}
