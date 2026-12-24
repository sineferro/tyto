// SPDX-License-Identifier: BSD-3-Clause

package operator

import (
	"context"
	"slices"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/view/life"
)

// Surface is the life of one surface of a controller as status lists it. Until is when the state ends of itself, absent
// where only an act or a reset of the controller will; By and Trigger say what began a state that is not up, Trigger the
// index of the trigger in the controller's set where a trigger did. Times are on the node clock.
type Surface struct {
	Controller string     `json:"controller"`
	Surface    string     `json:"surface"`
	State      string     `json:"state"`
	Since      time.Time  `json:"since"`
	Until      *time.Time `json:"until,omitempty"`
	By         string     `json:"by,omitempty"`
	Trigger    *int       `json:"trigger,omitempty"`
}

// Surfaces is the node's surfaces as the operator reads and sets them. Set answers ErrConflict for a controller that has no
// such surface at the node's level, and any other error for a request it refuses.
type Surfaces interface {
	// Set puts the surface in state at once, replacing any state; end, where not zero, is when the state ends of itself.
	Set(controller, surface, state string, end time.Duration) error
	// List is the surface of each controller that has one.
	List() []Surface
}

// states are those an act sets, and shown those status lists: the steps of a load ladder too.
var (
	states = []life.State{life.Up, life.Stuck, life.Crashed, life.Restarting, life.Stale}
	shown  = append(slices.Clip(states), life.Slow, life.Refusing, life.Silent)
)

// surfaceBody is the state an act puts a surface in, and for how long.
type surfaceBody struct {
	Controller string  `json:"controller" minLength:"1"`
	Surface    string  `json:"surface" minLength:"1"`
	State      string  `json:"state" minLength:"1"`
	For        *string `json:"for,omitempty" minLength:"1"`
}

func (surfaceBody) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema {
	s.Properties["state"].Enum = words2any(states)
	return s
}

func (Surface) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema {
	s.Properties["state"].Enum = words2any(shown)
	s.Properties["by"].Enum = []any{life.ByAct, life.ByTrigger, life.ByLoad}
	return s
}

// end is how long b's state lasts, none where it is not given: over zero and within the bound, and for a state that has
// an end to give.
func (b surfaceBody) end() (time.Duration, error) {
	if b.For == nil {
		return 0, nil
	}
	d, err := time.ParseDuration(*b.For)
	if err != nil || d <= 0 || d > platform.MaxSurfaceFor || b.State == string(life.Up) || b.State == string(life.Restarting) {
		return 0, ErrBody
	}
	return d, nil
}

// surfacesOf is the status member of s, none where no controller has a surface.
func surfacesOf(s Surfaces) []Surface {
	if s == nil {
		return nil
	}
	return s.List()
}

func (bl *builder) surfaces() {
	s := bl.b.Surfaces
	if s == nil {
		return
	}
	add(bl, post("surface/set"), maxActBytes, func(_ context.Context, in *named[surfaceBody]) (*ack, error) {
		b := in.Body
		end, err := b.end()
		if err != nil || !slices.Contains(states, life.State(b.State)) {
			return nil, ErrBody
		}
		return nil, s.Set(b.Controller, b.Surface, b.State, end)
	})
}

// unsurfaced is a node's surfaces that take every call and hold none.
type unsurfaced struct{}

func (unsurfaced) Set(string, string, string, time.Duration) error { return nil }
func (unsurfaced) List() []Surface                                 { return nil }
