// SPDX-License-Identifier: BSD-3-Clause

package operator

import (
	"cmp"
	"context"
	"math"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/sineferro/libhootl/api/eventlog"
	"github.com/sineferro/libhootl/clock"
	htime "github.com/sineferro/libhootl/clock/duration"
	"github.com/sineferro/libhootl/net/httpserver"

	"github.com/sineferro/tyto/controller/update"
	"github.com/sineferro/tyto/nodeapi"
	"github.com/sineferro/tyto/nodeapi/bodies"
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
		// Emulated are the controllers that run their own firmware.
		Emulated []bodies.Emulated `json:"emulated,omitempty"`
		bodies.Origin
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

// get is a read that is the admin's alone.
func get(path string) huma.Operation { return huma.Operation{Method: http.MethodGet, Path: path} }

// openRead is a read that a token which may only read is enough for. refusals are those that its part of the node may give.
func openRead(path string, refusals ...int) huma.Operation {
	op := get(path)
	op.Metadata = map[string]any{forReaders: true, "refusals": refusals}
	return op
}

func (bl *builder) reads() {
	b := bl.b
	if b.Validity != nil {
		add(bl, openRead("status"), 0, func(ctx context.Context, _ *struct{}) (*reply[statusBody], error) {
			v := Present(b.Validity())
			v.Pins = pinsFor(ctx, v.Pins)
			return &reply[statusBody]{statusBody{Validity: v, Seed: bl.seedFor(ctx), Desync: desyncFor(ctx, desyncOf(b.Desync)),
				Updates: updatesOf(b.Updates), Surfaces: surfacesOf(b.Surfaces), Emulated: emulatedOf(b.Emulated),
				Origin: bodies.Origin{RoostDigest: b.RoostDigest, RoostRevision: b.RoostRevision,
					Captures: capturesOf(b.Captures)}}}, nil
		})
	}
	if b.Power != nil {
		add(bl, openRead("machine/power"), 0, func(context.Context, *struct{}) (*reply[[]ComputerPower], error) {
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
	now := func() *reply[nodeapi.Clock] {
		return &reply[nodeapi.Clock]{nodeapi.Clock{Now: b.Clock.Now(), Scale: b.Clock.Scale()}}
	}
	add(bl, openRead("clock"), 0, func(context.Context, *struct{}) (*reply[nodeapi.Clock], error) { return now(), nil })
	add(bl, huma.Operation{Method: http.MethodPost, Path: "clock/advance", Metadata: map[string]any{unschedulable: true}},
		maxActBytes,
		func(_ context.Context, in *named[advanceBody]) (*reply[nodeapi.Clock], error) {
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
		func(_ context.Context, in *named[scaleBody]) (*reply[nodeapi.Clock], error) {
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
		add(bl, openRead("machine"), 0, func(ctx context.Context, _ *struct{}) (*reply[bodies.MachineState], error) {
			s := b.Machine()
			s.State = some(ValuesFor(ctx, s.State))
			return &reply[bodies.MachineState]{s}, nil
		})
	}
	if b.Changes != nil {
		add(bl, openRead("machine/changes", http.StatusBadRequest, http.StatusServiceUnavailable), 0, func(ctx context.Context,
			in *struct {
				After uint64         `query:"after"`
				Wait  htime.Duration `query:"wait"`
				Mark  string         `query:"mark"`
			}) (*reply[bodies.MachineChanges], error) {
			c, err := bl.awaited(ctx, in.After, in.Mark, in.Wait.Duration)
			if err != nil {
				return nil, err
			}
			c.Changes = some(changesFor(ctx, c.Changes))
			c.Seed = bl.seedFor(ctx)
			return &reply[bodies.MachineChanges]{c}, nil
		})
	}
	if b.Structure != nil {
		add(bl, openRead("machine/structure"), 0, func(ctx context.Context, _ *struct{}) (*reply[MachineStructure], error) {
			s := b.Structure()
			s.State, s.Structure, s.Seed = some(ValuesFor(ctx, s.State)), s.Structure.present(), bl.seedFor(ctx)
			return &reply[MachineStructure]{s}, nil
		})
	}
	if b.Presentation != nil {
		add(bl, openRead("machine/presentation"), 0, func(context.Context, *struct{}) (*reply[MachinePresentation], error) {
			p := b.Presentation()
			p.PCI, p.Redfish, p.IPMI = some(p.PCI), some(p.Redfish), some(p.IPMI)
			p.Baseline.Replaced, p.Numbers = some(p.Baseline.Replaced), some(p.Numbers)
			return &reply[MachinePresentation]{p}, nil
		})
	}
	if b.Clocks != nil {
		add(bl, openRead("controller/clocks"), 0, func(context.Context, *struct{}) (*reply[[]nodeapi.ControllerClock], error) {
			return &reply[[]nodeapi.ControllerClock]{some(b.Clocks())}, nil
		})
	}
}

// awaited is the changes after after, held while there are none until there is one, or something else to tell, or the wait is
// over, or ctx ends. It is not held where mark is given and is not that of the changes.
func (bl *builder) awaited(ctx context.Context, after uint64, mark string, wait time.Duration) (
	bodies.MachineChanges, error) {
	b := bl.b
	if wait < 0 || wait > nodeapi.MaxWait {
		return bodies.MachineChanges{}, ErrBody
	}
	if wait == 0 {
		return b.Changes(after), nil
	}
	stirs := b.Stirs
	if stirs == nil {
		stirs = func() (<-chan struct{}, <-chan struct{}) { return nil, nil }
	}
	changed, otherwise := stirs()
	c := b.Changes(after)
	if tells(c) || mark != "" && mark != c.Mark {
		return c, nil
	}
	done, ok := httpserver.MayWait(ctx)
	if !ok {
		return c, eventlog.ErrBusy
	}
	defer done()
	ctx, cancel := clock.WithTimeout(ctx, cmp.Or(b.Real, clock.Real()), wait)
	defer cancel()
	for {
		select {
		case <-otherwise:
		case <-ctx.Done():
		case <-changed:
			// A change of nothing that the operator is told of is none to answer with.
			changed, _ = stirs()
			if c = b.Changes(after); !tells(c) {
				continue
			}
			return c, nil
		}
		return b.Changes(after), nil
	}
}

// tells says whether c has more for a caller than that nothing changed.
func tells(c bodies.MachineChanges) bool { return len(c.Changes) > 0 || !c.Whole || c.More }

// lists serves the rows that read gives at path, where the node has them.
func lists[T any](bl *builder, path string, read func() ([]T, error)) {
	if read == nil {
		return
	}
	add(bl, openRead(path, http.StatusConflict), 0, func(context.Context, *struct{}) (*reply[[]T], error) {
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
	add(bl, openRead("protocol/faults"), 0, func(context.Context, *struct{}) (*reply[[]Fault], error) {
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

// Handler serves /admin/v1 to requests bearing one of the tokens that tokens gives as each comes, as far as that one may go. A
// route whose part of the node b lacks is not found.
func Handler(tokens func() Tokens, b Backend) http.Handler {
	bl := newBuilder(b)
	for _, r := range bl.steps() {
		r()
	}
	h, _ := bl.handler(tokens)
	if b.Schedule != nil {
		vocab() // so that no entry waits for it, at an instant that may be near
	}
	return h
}

// steps register the API's operations, each group of them once.
func (bl *builder) steps() []func() {
	return []func(){bl.reads, bl.timeout, bl.faults, bl.pinned, bl.acts, bl.alarms, bl.numbers, bl.snapshots, bl.desync,
		bl.updates, bl.attestation, bl.surfaces, bl.schedule}
}

// handler serves what the steps registered, and the document that describes it, through the api it gives.
func (bl *builder) handler(tokens func() Tokens) (http.Handler, *api) {
	a := bl.api()
	bl.register = nil // the node's handlers hold bl for as long as it runs
	bl.table.put(documentPath, route{method: http.MethodGet, forReaders: true})
	h := bearer(tokens, statusOnly(gate(bl.table, a.mux)))
	if _, held := bl.table[apiPrefix+graphqlPath]; held {
		h = inGraphQL(h)
	}
	return h, a
}

// emulatedOf is the controllers that run their own firmware, none where the node names none.
func emulatedOf(f func() []bodies.Emulated) []bodies.Emulated {
	if f == nil {
		return nil
	}
	return f()
}

// capturesOf is the captures served, none where the node names none.
func capturesOf(f func() []bodies.Captured) []bodies.Captured {
	if f == nil {
		return nil
	}
	return f()
}
