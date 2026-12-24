// SPDX-License-Identifier: BSD-3-Clause

package operator

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sineferro/tyto/controller"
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
		Updates *controller.UpdateCounts `json:"updates,omitempty"`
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
			rows := b.Power()
			if rows == nil {
				rows = []ComputerPower{}
			}
			return &reply[[]ComputerPower]{rows}, nil
		})
	}
	bl.machineReads()
	lists(bl, "requests", b.Requests)
	lists(bl, "redfish-requests", b.RedfishLog)
	lists(bl, "ipmi-requests", b.IPMILog)
	if b.Clock == nil {
		return
	}
	now := func() *reply[clockBody] { return &reply[clockBody]{clockBody{b.Clock.Now(), b.Clock.Scale()}} }
	add(bl, get("clock"), 0, func(context.Context, *struct{}) (*reply[clockBody], error) { return now(), nil })
	add(bl, huma.Operation{Method: http.MethodPost, Path: "clock/advance"}, maxActBytes,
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
			if s.State == nil {
				s.State = []MachineValue{}
			}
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
			if c.Changes == nil {
				c.Changes = []MachineChange{}
			}
			return &reply[MachineChanges]{c}, nil
		})
	}
	if b.Clocks != nil {
		add(bl, get("controller/clocks"), 0, func(context.Context, *struct{}) (*reply[[]ControllerClock], error) {
			rows := b.Clocks()
			if rows == nil {
				rows = []ControllerClock{}
			}
			return &reply[[]ControllerClock]{rows}, nil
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
		if rows == nil {
			rows = []T{}
		}
		return &reply[[]T]{rows}, nil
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
	add(bl, huma.Operation{Method: http.MethodPost, Path: "protocol/faults/clear", DefaultStatus: 204}, maxActBytes,
		func(_ context.Context, in *named[clearBody]) (*ack, error) {
			switch {
			case in.Body.All != nil:
				f.ClearAll()
				return nil, nil
			case in.Body.ID != nil:
				return nil, f.Clear(*in.Body.ID)
			}
			return nil, ErrBody
		})
}

// Handler serves /admin/v1 to requests bearing token. A route whose part of the node b lacks is not found.
func Handler(token string, b Backend) http.Handler {
	bl := newBuilder(b)
	for _, r := range bl.steps() {
		r()
	}
	return bl.handler(token)
}

// steps register the API's operations, each group of them once.
func (bl *builder) steps() []func() {
	return []func(){bl.reads, bl.timeout, bl.faults, bl.pinned, bl.acts, bl.desync, bl.updates, bl.attestation, bl.surfaces,
		bl.schedule}
}

// handler serves what the steps registered, and the document that describes it.
func (bl *builder) handler(token string) http.Handler {
	doc := bl.document()
	path := apiPrefix + "openapi.json"
	bl.mux.HandleFunc(http.MethodGet+" "+path, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(doc)
	})
	bl.table[path] = route{method: http.MethodGet}
	return bearer(token, statusOnly(gate(bl.table, bl.mux)))
}

// documents holds the document of each set of routes described so far, by the routes: it is made of them alone, and
// describing them costs more than building the rest of the API.
var documents sync.Map

// document is the document that describes what the steps registered.
func (bl *builder) document() []byte {
	key := make([]string, 0, len(bl.table))
	for path, r := range bl.table {
		key = append(key, fmt.Sprintf("%s %s %d", r.method, path, r.max))
	}
	slices.Sort(key)
	k := strings.Join(key, "\n")
	if doc, ok := documents.Load(k); ok {
		return doc.([]byte)
	}
	doc, err := bl.api.OpenAPI().MarshalJSON()
	if err != nil {
		panic("operator: the API cannot be described")
	}
	doc = append(doc, '\n')
	documents.Store(k, doc)
	return doc
}

// capturesOf is the captures served, none where the node names none.
func capturesOf(f func() []Captured) []Captured {
	if f == nil {
		return nil
	}
	return f()
}
