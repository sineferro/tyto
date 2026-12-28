// SPDX-License-Identifier: BSD-3-Clause

package operator

import (
	"context"
	"math"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sineferro/tyto/controller/update"
	"github.com/sineferro/tyto/view/fault"
)

// maxAdvance is the longest one advance may step: a modelled node works through the step a second at a time.
const maxAdvance = 24 * time.Hour

type (
	statusBody struct {
		Validity Validity      `json:"runValidity"`
		Seed     string        `json:"seed,omitempty"`
		Desync   *desyncStatus `json:"desync,omitempty"`
		// Updates counts the firmware updates that run, were refused or were taken with no version set.
		Updates *update.Counts `json:"updates,omitempty"`
		// Surfaces are the surfaces of the controllers that have a life of their own, each in the state it is in.
		Surfaces []Surface `json:"surfaces,omitempty"`

		// RoostDigest is the content digest of the roost the node was started from, and RoostRevision its label.
		RoostDigest   string `json:"roostDigest,omitempty"`
		RoostRevision string `json:"roostRevision,omitempty"`
		// Captures are the roost's sanitized captures the node has served, each by name and digest, in the order served.
		Captures []Captured `json:"captures,omitempty"`
	}
	clockBody struct {
		Now   time.Time `json:"now"`
		Scale float64   `json:"scale"`
	}
	advanceBody struct {
		By string `json:"by" minLength:"1"`
	}
	scaleBody struct {
		Scale float64 `json:"scale"`
	}
	timeoutBody struct {
		Seconds int64 `json:"seconds"`
	}
)

func get(path string) huma.Operation { return huma.Operation{Method: http.MethodGet, Path: path} }

func (bl *builder) reads() {
	b := bl.b
	if b.Validity != nil {
		add(bl, get("status"), 0, func(context.Context, *struct{}) (*reply[statusBody], error) {
			return &reply[statusBody]{statusBody{Validity: Present(b.Validity()), Seed: b.Seed, RoostDigest: b.RoostDigest,
				RoostRevision: b.RoostRevision, Captures: capturesOf(b.Captures), Desync: desyncOf(b.Desync),
				Updates: updatesOf(b.Updates), Surfaces: surfacesOf(b.Surfaces)}}, nil
		})
	}
	if b.Power != nil {
		add(bl, get("machine/power"), 0, func(context.Context, *struct{}) (*reply[[]ComputerPower], error) {
			return &reply[[]ComputerPower]{some(b.Power())}, nil
		})
	}
	bl.machineReads()
	bl.graphql()
	lists(bl, "requests", b.Requests)
	lists(bl, "redfish-requests", b.RedfishLog)
	lists(bl, "ipmi-requests", b.IPMILog)
	if b.Clock == nil {
		return
	}
	now := func() *reply[clockBody] { return &reply[clockBody]{clockBody{b.Clock.Now(), b.Clock.Scale()}} }
	add(bl, get("clock"), 0, func(context.Context, *struct{}) (*reply[clockBody], error) { return now(), nil })
	add(bl, huma.Operation{Method: http.MethodPost, Path: "clock/advance", Metadata: map[string]any{unschedulable: true}},
		maxActBytes,
		func(_ context.Context, in *named[advanceBody]) (*reply[clockBody], error) {
			d, err := time.ParseDuration(in.Body.By)
			if err != nil || d <= 0 || d > maxAdvance {
				return nil, ErrBody
			}
			if err := b.Clock.Advance(d); err != nil {
				return nil, err
			}
			return now(), nil
		})
	add(bl, huma.Operation{Method: http.MethodPost, Path: "clock/scale"}, maxActBytes,
		func(_ context.Context, in *named[scaleBody]) (*reply[clockBody], error) {
			f := in.Body.Scale
			if !(f >= 0) || math.IsInf(f, 0) {
				return nil, ErrBody
			}
			if err := b.Clock.SetScale(f); err != nil {
				return nil, err
			}
			return now(), nil
		})
}

// machineReads serves what the node's machine holds and what its controllers show for the time.
func (bl *builder) machineReads() {
	b := bl.b
	if b.Machine != nil {
		add(bl, get("machine"), 0, func(context.Context, *struct{}) (*reply[MachineState], error) {
			s := b.Machine()
			s.State = some(s.State)
			return &reply[MachineState]{s}, nil
		})
	}
	if b.Changes != nil {
		op := get("machine/changes")
		op.Metadata = map[string]any{"refusals": []int{http.StatusBadRequest}}
		add(bl, op, 0, func(_ context.Context, in *struct {
			After uint64 `query:"after"`
		}) (*reply[MachineChanges], error) {
			c := b.Changes(in.After)
			c.Changes = some(c.Changes)
			c.Seed = b.Seed
			return &reply[MachineChanges]{c}, nil
		})
	}
	if b.Structure != nil {
		add(bl, get("machine/structure"), 0, func(context.Context, *struct{}) (*reply[MachineStructure], error) {
			s := b.Structure()
			s.State, s.Structure, s.Seed = some(s.State), s.Structure.present(), b.Seed
			return &reply[MachineStructure]{s}, nil
		})
	}
	if b.Presentation != nil {
		add(bl, get("machine/presentation"), 0, func(context.Context, *struct{}) (*reply[MachinePresentation], error) {
			p := b.Presentation()
			p.PCI, p.Redfish, p.IPMI = some(p.PCI), some(p.Redfish), some(p.IPMI)
			p.Baseline.Replaced, p.Numbers = some(p.Baseline.Replaced), some(p.Numbers)
			return &reply[MachinePresentation]{p}, nil
		})
	}
	if b.Clocks != nil {
		add(bl, get("controller/clocks"), 0, func(context.Context, *struct{}) (*reply[[]ControllerClock], error) {
			return &reply[[]ControllerClock]{some(b.Clocks())}, nil
		})
	}
}

// lists serves the rows that read gives at path, where the node has them.
func lists[T any](bl *builder, path string, read func() ([]T, error)) {
	if read == nil {
		return
	}
	op := get(path)
	op.Metadata = map[string]any{"refusals": []int{http.StatusConflict}}
	add(bl, op, 0, func(context.Context, *struct{}) (*reply[[]T], error) {
		rows, err := read()
		if err != nil {
			return nil, err
		}
		return &reply[[]T]{some(rows)}, nil
	})
}

func (bl *builder) timeout() {
	if bl.b.SessionTimeout == nil {
		return
	}
	add(bl, huma.Operation{Method: http.MethodPut, Path: "controller/session-timeout", DefaultStatus: 204}, maxActBytes,
		func(_ context.Context, in *named[timeoutBody]) (*ack, error) {
			s := in.Body.Seconds
			if s <= 0 || s > math.MaxInt64/int64(time.Second) {
				return nil, ErrBody
			}
			return nil, bl.b.SessionTimeout(time.Duration(s) * time.Second)
		})
}

func (bl *builder) faults() {
	f := bl.b.Faults
	if f == nil {
		return
	}
	add(bl, get("protocol/faults"), 0, func(context.Context, *struct{}) (*reply[[]Fault], error) {
		return &reply[[]Fault]{listed(f.List())}, nil
	})
	add(bl, huma.Operation{Method: http.MethodPost, Path: "protocol/faults/add"}, maxActBytes,
		func(_ context.Context, in *named[faultBody]) (*reply[Fault], error) {
			asked, err := in.Body.fault()
			if err != nil {
				return nil, err
			}
			l, err := f.Add(asked)
			if err != nil {
				return nil, err
			}
			return &reply[Fault]{listed([]fault.Listed{l})[0]}, nil
		})
	clears(bl, post("protocol/faults/clear"), cannotFail(f.ClearAll), f.Clear)
}

// Handler serves /admin/v1 to requests bearing the token that token gives as each comes. A route whose part of the node b
// lacks is not found.
func Handler(token func() string, b Backend) http.Handler {
	bl := newBuilder(b)
	for _, r := range bl.steps() {
		r()
	}
	h, _ := bl.handler(token)
	if b.Schedule != nil {
		vocab() // so that no entry waits for it, at an instant that may be near
	}
	return h
}

// steps register the API's operations, each group of them once.
func (bl *builder) steps() []func() {
	return []func(){bl.reads, bl.timeout, bl.faults, bl.pinned, bl.acts, bl.numbers, bl.snapshots, bl.desync, bl.updates,
		bl.attestation,
		bl.surfaces, bl.schedule}
}

// handler serves what the steps registered, and the document that describes it, through the api it gives.
func (bl *builder) handler(token func() string) (http.Handler, *api) {
	a := bl.api()
	bl.register = nil // the node's handlers hold bl for as long as it runs
	bl.table.put(documentPath, route{method: http.MethodGet})
	h := bearer(token, statusOnly(gate(bl.table, a.mux)))
	if _, held := bl.table[apiPrefix+graphqlPath]; held {
		h = inGraphQL(h)
	}
	return h, a
}

// capturesOf is the captures served, none where the node names none.
func capturesOf(f func() []Captured) []Captured {
	if f == nil {
		return nil
	}
	return f()
}
