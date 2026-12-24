// SPDX-License-Identifier: BSD-3-Clause

package operator

import (
	"errors"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/belief"
	"github.com/sineferro/tyto/controller/pins"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/view/fault"
)

// ErrUnknownAct is a name that is no act of the API.
var ErrUnknownAct = errors.New("operator: no such act")

// Act is one act of the operator API: a write a scenario may make, named by its operation id.
type Act struct {
	Name, Method, Path string
	Success            int   // the status it answers when it is carried out
	Statuses           []int // every status the API documents for it, Success among them, ascending
}

// vocabulary is the acts of the API, and what Check serves them through, built once from the registration list a node
// serves: the API over a backend that holds every part an act needs.
type vocabulary struct {
	acts    []Act
	handler http.Handler
	bodies  map[string][]variant
}

// variant is one shape a request body may take: the members it may hold, and those it must.
type variant struct{ props, required []string }

// checkToken is what Check bears: any one, as the empty one is refused.
const checkToken = "check"

// built holds the vocabulary once vocab has built it. The registration list reaches vocab, so a variable that its
// builder initialised would be an initialisation cycle.
var built struct {
	once sync.Once
	v    *vocabulary
}

func vocab() *vocabulary {
	built.once.Do(buildVocabulary)
	return built.v
}

func buildVocabulary() {
	bl := newBuilder(accepting())
	for _, r := range bl.steps() {
		r()
	}
	v := &vocabulary{handler: bl.handler(checkToken), bodies: map[string][]variant{}}
	reg := bl.api.OpenAPI().Components.Schemas
	for path, item := range bl.api.OpenAPI().Paths {
		for _, op := range []*huma.Operation{item.Post, item.Put} {
			if op == nil {
				continue
			}
			a := Act{Name: op.OperationID, Method: op.Method, Path: path}
			for code := range op.Responses {
				if n, err := strconv.Atoi(code); err == nil {
					a.Statuses = append(a.Statuses, n)
					if n/100 == 2 {
						a.Success = n
					}
				}
			}
			slices.Sort(a.Statuses)
			v.acts = append(v.acts, a)
			if op.RequestBody != nil {
				v.bodies[a.Name] = variants(reg, op.RequestBody.Content["application/json"].Schema)
			}
		}
	}
	sort.Slice(v.acts, func(i, j int) bool { return v.acts[i].Name < v.acts[j].Name })
	built.v = v
}

// variants are the shapes of a schema, the one-ofs and the references followed.
func variants(reg huma.Registry, s *huma.Schema) []variant {
	for s.Ref != "" {
		s = reg.SchemaFromRef(s.Ref)
	}
	if len(s.OneOf) == 0 {
		props := make([]string, 0, len(s.Properties))
		for p := range s.Properties {
			props = append(props, p)
		}
		return []variant{{props, s.Required}}
	}
	var out []variant
	for _, of := range s.OneOf {
		out = append(out, variants(reg, of)...)
	}
	return out
}

// Acts is the acts of the API, in the order of their names: every write it holds but the restore.
func Acts() []Act {
	out := slices.Clone(vocab().acts)
	for i := range out {
		out[i].Statuses = slices.Clone(out[i].Statuses)
	}
	return out
}

// find is the act of a name.
func (v *vocabulary) find(name string) (Act, bool) {
	i := sort.Search(len(v.acts), func(i int) bool { return v.acts[i].Name >= name })
	if i < len(v.acts) && v.acts[i].Name == name {
		return v.acts[i], true
	}
	return Act{}, false
}

// accepting is a backend that takes every call and changes nothing, for the API Check serves through. It holds no Restore,
// so that API has no restore, which is no act.
func accepting() Backend {
	return Backend{
		Clock:          idle{},
		SessionTimeout: func(time.Duration) error { return nil },
		Faults:         listless{},
		Pin:            func(pins.Pin) error { return nil },
		Unpin:          func(pins.Target) error { return nil },
		Act:            func(machine.Act) machine.Result { return machine.Result{Outcome: machine.Applied} },
		Console:        func(string) ([]byte, error) { return nil, nil },
		Controller:     func(string, Call) error { return nil },
		Log:            func(string, string, string) error { return nil },
		ApplyFails:     func(string, string) error { return nil },
		Desync:         unarmed{},
		Updates:        unexpecting{},
		Surfaces:       unsurfaced{},
		Level:          func(string) error { return nil },
		Schedule:       unscheduled{},
		Attestation:    unattested{},
		ReadGuard:      time.Minute,
	}
}

// unarmed is a node's desync that takes every call and holds nothing.
type unarmed struct{}

func (unarmed) Arm(string, belief.Arm) (int, error) { return 1, nil }
func (unarmed) Clear(int) error                     { return nil }
func (unarmed) ClearAll()                           {}
func (unarmed) Report() []belief.Report             { return nil }

// unexpecting is a node's updates that take every call and hold nothing.
type unexpecting struct{}

func (unexpecting) Expect(controller.Expectation) (int, error) { return 1, nil }
func (unexpecting) ClearExpect(int) error                      { return nil }
func (unexpecting) ClearExpects() error                        { return nil }
func (unexpecting) Refuse(controller.Arming) (int, error)      { return 1, nil }
func (unexpecting) ClearRefuse(int) error                      { return nil }
func (unexpecting) ClearRefuses() error                        { return nil }
func (unexpecting) Stall(controller.Stalling) (int, error)     { return 0, nil }
func (unexpecting) ClearStall(int) error                       { return nil }
func (unexpecting) ClearStalls() error                         { return nil }
func (unexpecting) Report() controller.UpdateReport            { return controller.UpdateReport{} }
func (unexpecting) Counts() controller.UpdateCounts            { return controller.UpdateCounts{} }

// unattested is a node's attestation that takes every arm and clear, and runs no test CA.
type unattested struct{}

func (unattested) Arm(string, string) error   { return nil }
func (unattested) Clear(string, string) error { return nil }
func (unattested) Root() []byte               { return nil }

// unscheduled is a schedule that takes every entry and holds nothing.
type unscheduled struct{}

func (unscheduled) Add(time.Duration, string, []byte) (int, time.Time, error) {
	return 1, time.Time{}, nil
}
func (unscheduled) AddAt(time.Time, string, []byte) (int, time.Time, error) {
	return 1, time.Time{}, nil
}
func (unscheduled) Cancel(int) error { return nil }
func (unscheduled) CancelAll()       {}
func (unscheduled) List() Scheduled  { return Scheduled{} }

// idle is a clock that reads one instant and takes every step.
type idle struct{}

func (idle) Now() time.Time              { return time.Time{} }
func (idle) Scale() float64              { return 1 }
func (idle) Advance(time.Duration) error { return nil }
func (idle) SetScale(float64) error      { return nil }

// listless is a fault table that holds nothing and takes every fault.
type listless struct{}

func (listless) Add(f fault.Fault) (fault.Listed, error) { return fault.Listed{Fault: f}, nil }
func (listless) List() []fault.Listed                    { return nil }
func (listless) Clear(int) error                         { return nil }
func (listless) ClearAll()                               {}

// answered is the status an API wrote, and the reason of a refusal that gave one: nothing else of its answer.
type answered struct {
	head   http.Header
	code   int
	reason string
}

func (a *answered) Header() http.Header { return a.head }

func (a *answered) WriteHeader(code int) {
	if a.code == 0 {
		a.code = code
	}
}

func (a *answered) Write(b []byte) (int, error) {
	a.WriteHeader(http.StatusOK)
	a.reason = Reason(a.code, b)
	return len(b), nil
}

// Check runs body through act's operation as a node would serve it, on a backend that accepts every call and changes
// nothing: nil when it would be carried out, ErrUnknownAct for a name that is no act, and ErrBody for any other answer.
func Check(act string, body []byte) error {
	v := vocab()
	a, ok := v.find(act)
	if !ok {
		return ErrUnknownAct
	}
	return served(v.handler, a, body)
}

// served is nil when h answers body at a's method and path with a success, and ErrBody for any other answer, none
// included.
func served(h http.Handler, a Act, body []byte) error {
	if code, _, err := do(h, checkToken, a, body); err != nil || code/100 != 2 {
		return ErrBody
	}
	return nil
}

// CheckNames says whether a body whose top-level member names are names could be one act takes, its values unknown:
// nil when some variant of the act's request schema has every name and needs none missing, ErrUnknownAct for a name
// that is no act, ErrBody otherwise.
func CheckNames(act string, names []string) error {
	v := vocab()
	if _, ok := v.find(act); !ok {
		return ErrUnknownAct
	}
	sorted := slices.Sorted(slices.Values(names))
	if len(slices.Compact(slices.Clone(sorted))) != len(sorted) {
		return ErrBody
	}
	for _, s := range v.bodies[act] {
		if !slices.ContainsFunc(names, func(n string) bool { return !slices.Contains(s.props, n) }) &&
			!slices.ContainsFunc(s.required, func(n string) bool { return !slices.Contains(names, n) }) {
			return nil
		}
	}
	return ErrBody
}
