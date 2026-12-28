// SPDX-License-Identifier: BSD-3-Clause

// Package graph answers questions in GraphQL about the machine of a node: what it is made of, its state, and how it is shown.
// It holds the schema alone. Each question is given the machine as it is at one instant, and drops it with the answer.
package graph

import (
	"context"
	"encoding/json"
	"errors"
	"iter"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"unicode"

	"github.com/graph-gophers/graphql-go"
	wrong "github.com/graph-gophers/graphql-go/errors"
	"github.com/graph-gophers/graphql-go/trace/noop"

	"github.com/sineferro/tyto/operator"
)

// The limits of a question.
const (
	// maxDepth lets the question pass by which clients read a schema, which has 15.
	maxDepth = 16
	// maxVisits is of parts, keys, places and texts of lists, each as often as the question comes by it.
	maxVisits = 30_000
	// maxAnswer is about the bytes of an answer: the machine's own texts in it, and fieldSize for each field. The free names of
	// a visit could otherwise have each long path of a large machine many times over.
	maxAnswer = 2 << 20
	fieldSize = 16
	// maxFields is what a question names, with its fragments written out wherever they are used.
	maxFields = 1000
	// maxDefinitions is of operations and fragments. The library looks at what a fragment has again for each operation that comes
	// to it, and only then counts anything.
	maxDefinitions = 16
	// maxName is of bytes, and longer than any name of the schema or of a client's making.
	maxName = 255
	// freeNames is how many colons a question has for nothing. Each may give a field another name, by which it is answered once
	// more, at every part that has it. So with each so many of them a visit counts for one more.
	freeNames = 16
	// freeLetters is how many letters names have for nothing beyond the usualName first ones of each. They are in the answer at
	// every part, so with each so many of them too a visit counts for one more.
	freeLetters = 64
	usualName   = 20
	// maxTold is how many mistakes of a question are told.
	maxTold = 10
)

// Machine is a node's machine as a question finds it, all of one life and one instant.
type Machine struct {
	operator.Moment
	Structure operator.Structure
	State     []operator.MachineValue
	// Owner is what a key is of, by the name of a computer or a part, "node" for the whole of it and "" where that is not known.
	Owner func(key string) string
	// Digests and Presentation are of the same life. They are made for a question that asks for them.
	Digests      func() (structure, presentation string)
	Presentation func() operator.MachinePresentation
	// Baseline and Numbers are of the same instant, and made for a question in the same way.
	Baseline func() operator.MachineBaseline
	Numbers  func() []operator.MachineNumber
}

// parsed is the schema. The first question of the process makes it, and it knows nothing of any node.
var parsed = sync.OnceValue(func() *graphql.Schema {
	return graphql.MustParseSchema(Schema(), &root{}, graphql.UseStringDescriptions(), graphql.MaxDepth(maxDepth),
		graphql.MaxSelections(maxFields), graphql.DisableFieldSelections(), graphql.Tracer(counting{}),
		graphql.MaxParallelism(1), // the walk waits for nothing, and shares the processors with what keeps the node's time
		graphql.Logger(quiet{}), graphql.PanicHandler(quiet{}))
})

type asked struct{}

// Ask answers a question about m. operation is the one to answer of several, "" for the only one. Its errors are
// operator.Mistakes, operator.ErrDeep, operator.ErrMuch and that of ctx.
func Ask(ctx context.Context, m Machine, text, operation string, variables map[string]any) (json.RawMessage, error) {
	if definitions(text) > maxDefinitions || dear(text, variables) {
		return nil, operator.ErrMuch
	}
	ctx, refuse := context.WithCancelCause(ctx)
	defer refuse(nil)
	answer := exec(context.WithValue(ctx, asked{}, about(m, text, refuse)), text, operation, variables)
	if err := context.Cause(ctx); err != nil {
		return nil, err
	}
	if err := why(answer.Errors); err != nil {
		return nil, err
	}
	return answer.Data, nil
}

// exec has the library answer. It panics for some texts that are no GraphQL, as one with an escape that Go does not know. A panic
// of a resolver does not come this way: quiet takes it.
func exec(ctx context.Context, text, operation string, variables map[string]any) (answer *graphql.Response) {
	s := parsed()
	defer func() {
		if recover() != nil {
			answer = &graphql.Response{Errors: []*wrong.QueryError{wrong.Errorf("the question cannot be read")}}
		}
	}()
	return s.Exec(ctx, text, operation, variables)
}

// aside is what of a question is not its structure: texts and comments. For the library a text that a quote follows at once opens
// a block, whatever is in it.
var aside = regexp.MustCompile(`"(?:[^"\\\n]|\\.)*"(?:"(?s:\\"""|.)*?(?:"""|\z))?|#[^\r\n]*`)

// definitions is how many operations and fragments a question has: the braces that nothing is around.
func definitions(text string) int {
	n, depth := 0, 0
	for _, r := range aside.ReplaceAllString(text, " ") {
		switch r {
		case '{', '(', '[':
			if r == '{' && depth == 0 {
				n++
			}
			depth++
		case '}', ')', ']':
			depth--
		}
	}
	return n
}

// dear is whether the library would take long to check a question, which nothing stops once it has begun, not even that the
// client leaves. For each operation it looks at each use of a variable or a fragment and at each list, of a type too, and for
// each of those at what is in the variables. It writes long names into the mistakes that it finds, again for each.
func dear(text string, variables map[string]any) bool {
	bare := aside.ReplaceAllString(text, " ")
	for name := range names(bare) {
		if len(name) > maxName {
			return true
		}
	}
	uses := strings.Count(bare, "$") + strings.Count(bare, "...")
	looks := uses + strings.Count(bare, "[")
	return looks*definitions(text) > maxFields ||
		looks*values(variables)+uses*strings.Count(text, `"`)/2 > maxVisits
}

// values is how many values v is, with those within it.
func values(v any) int {
	n := 1
	switch v := v.(type) {
	case []any:
		for _, in := range v {
			n += values(in)
		}
	case map[string]any:
		for _, in := range v {
			n += values(in)
		}
	}
	return n
}

// names is the names and the numbers of a text.
func names(text string) iter.Seq[string] {
	return strings.FieldsFuncSeq(text, func(r rune) bool {
		return r != '_' && !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
}

// weight is what a visit counts in a question.
func weight(text string) int64 {
	text = aside.ReplaceAllString(text, " ") // the keys of a machine have colons
	long := 0
	for name := range names(text) {
		long += max(0, len(name)-usualName)
	}
	return 1 + int64(strings.Count(text, ":")/freeNames+long/freeLetters)
}

// why is the error for those of an answer. A fault of this package goes on as the panic that it was.
func why(errs []*wrong.QueryError) error {
	var all operator.Mistakes
	for _, e := range errs {
		if f, is := errors.AsType[fault](e.Err); is {
			panic(f.of)
		}
		switch {
		case e.Rule == "MaxDepthExceeded":
			return operator.ErrDeep
		case e.Rule == "OverlapValidationLimitExceeded", errors.Is(e.Err, graphql.ErrTooManySelections):
			return operator.ErrMuch
		}
		if e.Message == "graphql-ws protocol header is missing" { // which is of another way to ask
			e.Message = "no subscriptions are offered by the schema"
		}
		m := operator.Mistake{Message: e.Message}
		for _, at := range e.Locations {
			m.Locations = append(m.Locations, operator.Location(at))
		}
		if all = append(all, m); len(all) == maxTold {
			break
		}
	}
	if all == nil {
		return nil
	}
	return all
}

// question is one that is being answered.
type question struct {
	Machine
	each   int64 // what a visit counts
	left   atomic.Int64
	room   atomic.Int64 // in the answer
	refuse context.CancelCauseFunc

	computers, controllers, components, sources, signals func() map[string][]int // each by its own name
	wired, relayed, bodied                               func() map[string][]int // by computer, the one before and part
	children, carried, links, fed                        func() map[string][]int // by parent, by board and by part twice
	given                                                func() map[string][]int // signals, by owner
	keys                                                 func() map[string][]int // where in the state a key is
	owned                                                func() map[string][]int // by owner, where in the state its keys are
	signalOf                                             func() map[string]int   // by key
	shown                                                func() *shown
	baseline                                             func() operator.MachineBaseline
	numbers                                              func() *numbers
}

// numbers are those of the hardware, by what has each and by the keys of the state.
type numbers struct {
	all            []operator.MachineNumber
	byOwner, byKey map[string][]int // the first by the kind of the owner before its name, as a controller and a part may have one
}

func waysTo(all []operator.MachineNumber) *numbers {
	n := &numbers{all: all, byKey: map[string][]int{}}
	n.byOwner = by(all, func(x *operator.MachineNumber) string { return x.OwnerKind + " " + x.Owner })
	for i := range all {
		for _, key := range all[i].Keys {
			n.byKey[key] = append(n.byKey[key], i)
		}
	}
	return n
}

// shown is the presentation, and the ways through it.
type shown struct {
	functions                                []function
	at                                       map[at]int
	ofComputer, ofComponent                  map[string][]int
	places                                   []operator.RedfishPlace
	placeByController, placeByOwner, placeBy map[string][]int // the last by key
	sensors                                  []operator.IPMISensor
	sensorByController, sensorByOwner        map[string][]int
	sensorBy                                 map[string][]int // by key
}

// at is where a PCI function is.
type at struct{ computer, address string }

// by is where in rows those of each name are.
func by[A any](rows []A, name func(*A) string) map[string][]int {
	all := map[string][]int{}
	for i := range rows {
		n := name(&rows[i])
		all[n] = append(all[n], i)
	}
	return all
}

func lazily[A any](rows []A, name func(*A) string) func() map[string][]int {
	return sync.OnceValue(func() map[string][]int { return by(rows, name) })
}

func about(m Machine, text string, refuse context.CancelCauseFunc) *question {
	s := &m.Structure
	q := &question{Machine: m, refuse: refuse, each: weight(text),
		computers:   lazily(s.Computers, func(c *operator.StructureComputer) string { return c.Computer }),
		controllers: lazily(s.Controllers, func(c *operator.StructureController) string { return c.Controller }),
		components:  lazily(s.Components, func(c *operator.StructureComponent) string { return c.Component }),
		sources:     lazily(s.Power, func(c *operator.StructureSource) string { return c.Source }),
		signals:     lazily(s.Signals, func(c *operator.StructureSignal) string { return c.Signal }),
		wired:       lazily(s.Controllers, func(c *operator.StructureController) string { return c.Computer }),
		relayed:     lazily(s.Controllers, func(c *operator.StructureController) string { return c.From }),
		children:    lazily(s.Components, func(c *operator.StructureComponent) string { return c.Parent }),
		carried:     lazily(s.Components, func(c *operator.StructureComponent) string { return c.Board }),
		given:       lazily(s.Signals, func(c *operator.StructureSignal) string { return c.Owner }),
		fed: sync.OnceValue(func() map[string][]int {
			all := map[string][]int{}
			for i := range s.Power {
				for _, part := range s.Power[i].Feeds {
					all[part] = append(all[part], i)
				}
			}
			return all
		}),
		links: lazily(s.Links, func(l *operator.StructureLink) string { return l.Component }),
		keys:  lazily(m.State, func(v *operator.MachineValue) string { return v.Key }),
		owned: lazily(m.State, func(v *operator.MachineValue) string { return m.Owner(v.Key) }),
		signalOf: sync.OnceValue(func() map[string]int {
			all := make(map[string]int, 2*len(s.Signals))
			for i := range s.Signals {
				for _, key := range keysOf(s.Signals[i].Signal) {
					all[key] = i
				}
			}
			return all
		}),
		shown:    sync.OnceValue(func() *shown { return ways(m.Presentation()) }),
		baseline: sync.OnceValue(m.Baseline),
		numbers:  sync.OnceValue(func() *numbers { return waysTo(m.Numbers()) }),
		bodied:   lazily(s.Controllers, func(c *operator.StructureController) string { return c.Component }),
	}
	q.left.Store(maxVisits)
	q.room.Store(maxAnswer)
	return q
}

func ways(p operator.MachinePresentation) *shown {
	s := &shown{at: map[at]int{}, places: p.Redfish, sensors: p.IPMI}
	for _, l := range p.PCI {
		for i := range l.Functions {
			s.at[at{l.Computer, l.Functions[i].Address}] = len(s.functions)
			s.functions = append(s.functions, function{computer: l.Computer, is: &l.Functions[i]})
		}
	}
	s.ofComputer = by(s.functions, func(f *function) string { return f.computer })
	s.ofComponent = by(s.functions, func(f *function) string { return f.is.Component })
	s.placeByController = by(s.places, func(p *operator.RedfishPlace) string { return p.Controller })
	s.placeByOwner = by(s.places, func(p *operator.RedfishPlace) string { return p.Owner })
	s.placeBy = by(s.places, func(p *operator.RedfishPlace) string { return p.Key })
	s.sensorByController = by(s.sensors, func(p *operator.IPMISensor) string { return p.Controller })
	s.sensorByOwner = by(s.sensors, func(p *operator.IPMISensor) string { return p.Owner })
	s.sensorBy = by(s.sensors, func(p *operator.IPMISensor) string { return p.Key })
	return s
}

// visit counts n parts, and says whether the question may have them. Once it may not, nothing more is answered.
func (q *question) visit(n int) bool {
	if q.left.Add(-q.each*int64(n)) >= 0 {
		return true
	}
	q.refuse(operator.ErrMuch)
	return false
}

// text is s, counted into the answer.
func (q *question) text(s string) string {
	q.fill(len(s))
	return s
}

func (q *question) fill(n int) {
	if q.room.Add(-int64(n)) < 0 {
		q.refuse(operator.ErrMuch)
	}
}

// maybe is text of what may not be known.
func (q *question) maybe(s string) *string {
	if s == "" {
		return nil
	}
	return new(q.text(s))
}

// one is the row of a name, nil where there is none.
func one[A any](q *question, all map[string][]int, name string, as func(int) *A) *A {
	is := all[name]
	if len(is) == 0 || !q.visit(1) {
		return nil
	}
	return as(is[0])
}

// list is the rows at those places. It is counted before any of it is made.
func list[A any](q *question, all []int, as func(int) *A) []*A {
	if !q.visit(len(all)) {
		return nil
	}
	are := make([]*A, len(all))
	for i, a := range all {
		are[i] = as(a)
	}
	return are
}

// some is the rows from 0 to n that keep takes, or all without one. Those that it leaves out were looked at, and count.
func some[A any](q *question, n int, keep func(int) bool, as func(int) *A) []*A {
	if !q.visit(n) {
		return nil
	}
	are := []*A{}
	for i := range n {
		if keep == nil || keep(i) {
			are = append(are, as(i))
		}
	}
	return are
}

func (q *question) texts(all []string) []string {
	if !q.visit(len(all)) {
		return nil
	}
	for _, s := range all {
		q.text(s)
	}
	return slices.Concat([]string{}, all)
}

// counting counts every field into the answer, and as visits those that are asked of the schema itself, which no type here gives.
type counting struct{ noop.Tracer }

func (c counting) TraceField(ctx context.Context, _, of, _ string, _ bool, _ map[string]any) (context.Context,
	func(*wrong.QueryError)) {
	q := ctx.Value(asked{}).(*question)
	q.fill(fieldSize)
	if strings.HasPrefix(of, "__") {
		q.visit(1)
	}
	return ctx, func(*wrong.QueryError) {}
}

// fault is a panic of a resolver.
type fault struct{ of any }

func (fault) Error() string { return "graph: a fault" }

// quiet leaves it to Ask to tell of a panic.
type quiet struct{}

func (quiet) LogPanic(context.Context, any) {}
func (quiet) MakePanicError(_ context.Context, of any) *wrong.QueryError {
	return &wrong.QueryError{Err: fault{of}}
}
