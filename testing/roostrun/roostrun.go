// SPDX-License-Identifier: BSD-3-Clause

package roostrun

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"syscall"

	"github.com/sineferro/roost/characterize/admission"
	"github.com/sineferro/roost/format/roostdir"
	"github.com/sineferro/roost/format/scenariofile"
	"github.com/sineferro/tyto/node"
	"github.com/sineferro/tyto/operator"
)

// Status is how a scenario ended on a machine, or that the roost holds none of that name.
type Status int

const (
	Pass          Status = iota + 1 // every step held
	Fail                            // a step failed, or the run could not be made
	NotApplicable                   // the machine lacks a need or a role, or a require is not met
	Pending                         // a built-in client could not be fetched
	Absent                          // the roost holds no scenario of the name
)

func (s Status) String() string {
	switch s {
	case Pass:
		return "pass"
	case Fail:
		return "fail"
	case NotApplicable:
		return "n/a"
	case Pending:
		return "pending"
	case Absent:
		return "absent"
	}
	return "none"
}

// Result is one scenario on one machine. Why is in fixed words and never holds a byte a node answered. An Absent result
// has no machine, and Own is true when the roost's file of the scenario is not tyto's own test roost's.
type Result struct {
	Scenario, Machine string
	Status            Status
	Why               string
	Own               bool
	// Captures are the roost's sanitized captures the machine's node served in the run, by name and digest.
	Captures []operator.Captured
}

// The words of a Why that the run itself gives; the engine's own come from scenario.Failure.
const (
	whyNeeds      = "needs or roles"
	whyNoStart    = "no start bundle"
	whyNoCapture  = "start does not resolve"
	whyRun        = "run could not be made"
	whyNoSteps    = "no steps"
	whySchedule   = "schedule refused"
	whyNoHost     = "no host"
	whyNoDrive    = "no drive"
	whyConsole    = "console port"
	whyUnfetched  = "client unfetched"
	whyUnknown    = "unavailable"
	whyInstalling = "client install failed"
)

// unmade is the Why of a run that could not be made at stage, for err, in fixed words: the error's own text may carry
// what the roost holds.
func unmade(stage string, err error) string {
	var ref *admission.Refusal
	cause := "other"
	switch {
	case errors.Is(err, node.ErrListen):
		cause = "cannot listen"
	case errors.Is(err, node.ErrConfig) || errors.Is(err, node.ErrAddr) || errors.Is(err, node.ErrTestCA):
		cause = "config refused"
	case errors.As(err, &ref):
		cause = "refused " + ref.Kind.String()
	case errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT):
		cause = "no space"
	case errors.Is(err, syscall.EMFILE) || errors.Is(err, syscall.ENFILE):
		cause = "no descriptors"
	}
	return whyRun + " (" + stage + ": " + cause + ")"
}

// Options say what to run: the roost's directory, the scenarios of it by name or all of them, and the clients to run
// them with, or none to have Run make its own and remove them when it returns.
type Options struct {
	Roost     string
	Scenarios []string
	Tools     *Registry
	Jobs      int // the pairs of a scenario and a machine run at once: one for each processor where it is not above zero
	// VM, where it is not nil, has each node run its computer's host as a virtual machine, and the pairs run one at a time.
	VM *VMHost
	// Emulated, where it is not nil, has each node run its BMC in an emulator, and the pairs run one at a time. It is not
	// given with VM.
	Emulated *Emulated
}

// newRegistry is the registry a run makes for itself, which a test replaces.
var newRegistry = NewRegistry

// ErrRoost is the error Run wraps for a roost that cannot be run on: it does not open, or holds no machine.
var ErrRoost = errors.New("roostrun: the roost cannot be run")

var errBoth = errors.New("roostrun: a host in a VM and an emulated controller are not run together")

// Run runs each scenario on each machine of the roost, scenarios and machines in name order, giving emit each result as
// it is made. A scenario named that the roost lacks is Absent. An error is a run that could not go on, never a scenario
// that failed.
func Run(ctx context.Context, o Options, emit func(Result)) error {
	if o.VM != nil && o.Emulated != nil {
		return errBoth
	}
	r, err := roostdir.Open(o.Roost)
	if err != nil {
		return fmt.Errorf("%w: it does not open", ErrRoost)
	}
	defer r.Close()
	tools := o.Tools
	if tools == nil {
		tools = newRegistry()
		defer tools.Close()
	}
	box, err := open(r)
	if err != nil {
		return err
	}
	scenarios, err := scenariosOf(r, o.Scenarios)
	if err != nil {
		return err
	}
	switch {
	case o.VM != nil:
		box.bench, o.Jobs = o.VM, 1
	case o.Emulated != nil:
		box.bench, o.Jobs = o.Emulated, 1
	}
	defer box.close()
	own := tytoOwn()
	var work []pair
	for _, name := range names(scenarios, o.Scenarios) {
		s, held := scenarios[name]
		if !held {
			work = append(work, pair{name: name})
			continue
		}
		isOwn := own.differs(r, name)
		for _, m := range box.machines {
			m.pairs++
			work = append(work, pair{name: name, s: s, m: m, own: isOwn})
		}
	}
	do := func(ctx context.Context, p pair) (Result, error) {
		defer p.m.ended()
		return box.run(ctx, tools, p.name, p.s, p.m)
	}
	return runPairs(ctx, work, o.Jobs, do, emit)
}

// pair is one scenario on one machine, or a scenario the roost lacks, which has neither.
type pair struct {
	name string
	s    *scenariofile.Scenario
	m    *machine
	own  bool
}

// outcome is how a pair ended: its result, or the error that stopped the run, or what its client panicked with.
type outcome struct {
	res      Result
	err      error
	panicked *workerPanic
}

// workerPanic is a panic of a pair's client, raised again in the run's own goroutine with the worker's stack, which the
// raise would otherwise lose.
type workerPanic struct {
	val   any
	stack []byte
}

func (p *workerPanic) Error() string {
	return fmt.Sprintf("roostrun: a client panicked: %v\n\n%s", p.val, p.stack)
}

func (p *workerPanic) Unwrap() error {
	err, _ := p.val.(error)
	return err
}

// runPairs runs the pairs with do on up to jobs workers, or one for each processor where jobs is not above zero, and
// gives emit each result in the order of work, whatever the order they were made in. The pairs of a machine are run
// together, in the order its machine first comes in work, so that the machines in use at once are few. A pair that
// fails does not stop the others. The first error or panic of any pair cuts the rest short, and is what the run ends
// with, once every worker has returned.
func runPairs(ctx context.Context, work []pair, jobs int, do func(context.Context, pair) (Result, error),
	emit func(Result)) error {
	if jobs <= 0 {
		jobs = runtime.GOMAXPROCS(0)
	}
	ctx, cancel := context.WithCancel(ctx)
	slots := make([]chan outcome, len(work))
	queue := make(chan int, len(work))
	var byMachine []*machine
	held := map[*machine][]int{}
	for i, p := range work {
		slots[i] = make(chan outcome, 1)
		if p.s == nil {
			slots[i] <- outcome{res: Result{Scenario: p.name, Status: Absent}}
			continue
		}
		if _, ok := held[p.m]; !ok {
			byMachine = append(byMachine, p.m)
		}
		held[p.m] = append(held[p.m], i)
	}
	for _, m := range byMachine {
		for _, i := range held[m] {
			queue <- i
		}
	}
	close(queue)
	var wg sync.WaitGroup
	defer func() {
		cancel()
		wg.Wait()
	}()
	var once sync.Once
	var first outcome
	for range min(jobs, len(queue)) {
		wg.Go(func() {
			for i := range queue {
				out := attempt(ctx, do, work[i])
				if out.err != nil || out.panicked != nil {
					once.Do(func() { first = out })
					cancel()
				}
				slots[i] <- out
			}
		})
	}
	for _, slot := range slots {
		out := <-slot
		if out.err != nil || out.panicked != nil {
			cancel()
			wg.Wait() // so that the first cause is the one recorded, never the cancel it made
			if first.panicked != nil {
				panic(first.panicked)
			}
			return first.err
		}
		emit(out.res)
	}
	return nil
}

// attempt is one pair run, unless the run is already cut short; a panic of its client is caught to be raised in the run's
// own goroutine.
func attempt(ctx context.Context, do func(context.Context, pair) (Result, error), p pair) (out outcome) {
	defer func() {
		if v := recover(); v != nil {
			out = outcome{panicked: &workerPanic{val: v, stack: debug.Stack()}}
		}
	}()
	if err := ctx.Err(); err != nil {
		return outcome{err: err}
	}
	res, err := do(ctx, p)
	res.Own = p.own
	return outcome{res: res, err: err}
}

// scenariosOf are the roost's scenarios by name: all of them, or only those named.
func scenariosOf(r *roostdir.Roost, named []string) (map[string]*scenariofile.Scenario, error) {
	out := map[string]*scenariofile.Scenario{}
	err := r.EachScenario(func(name string, s *scenariofile.Scenario) error {
		if named == nil || slices.Contains(named, name) {
			out[name] = s
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("%w: its scenarios do not load", ErrRoost)
	}
	return out, nil
}

// names are the scenarios to run in name order, each once: those named, or all the roost holds.
func names(held map[string]*scenariofile.Scenario, named []string) []string {
	var out []string
	if named == nil {
		for n := range held {
			out = append(out, n)
		}
	} else {
		out = slices.Clone(named)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// clientsOf are the names of the built-in clients a scenario runs, in the order its steps first name them.
func clientsOf(s *scenariofile.Scenario) []string {
	var out []string
	for _, st := range slices.Concat(s.Require, s.Steps) {
		if st.Client != nil && st.Client.Tool == "" && !slices.Contains(out, st.Client.Name) {
			out = append(out, st.Client.Name)
		}
	}
	return out
}

// toolsOf are the names of the roost's tools a scenario runs, in the order its steps first name them.
func toolsOf(s *scenariofile.Scenario) []string {
	var out []string
	for _, st := range slices.Concat(s.Require, s.Steps) {
		if st.Client != nil && st.Client.Tool != "" && !slices.Contains(out, st.Client.Tool) {
			out = append(out, st.Client.Tool)
		}
	}
	return out
}

// wire is a result as one line of JSON holds it.
type wire struct {
	Scenario string `json:"scenario"`
	Machine  string `json:"machine,omitempty"`
	Status   string `json:"status"`
	Why      string `json:"why,omitempty"`
	Own      *bool  `json:"own,omitempty"`
}

// maxWhy is the longest why a line holds.
const maxWhy = 1024

// printable is why cut to maxWhy bytes, with each byte that is not printable ASCII made a question mark.
func printable(why string) string {
	b := []byte(why[:min(len(why), maxWhy)])
	for i, c := range b {
		if c < 0x20 || c > 0x7e {
			b[i] = '?'
		}
	}
	return string(b)
}

// Line is the result as one line of JSON, newline ended: the scenario, the machine unless it is absent, the status, the
// why where there is one, and own unless it is absent.
func Line(r Result) []byte {
	w := wire{Scenario: r.Scenario, Machine: r.Machine, Status: r.Status.String(), Why: printable(r.Why)}
	if r.Status != Absent {
		w.Own = &r.Own
	}
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	_ = e.Encode(w) // a struct of strings and a bool always encodes
	return b.Bytes()
}

// count is the line that ends a run's results.
type count struct {
	Results  int                 `json:"results"`
	Roost    string              `json:"roost,omitempty"`
	Revision string              `json:"revision,omitempty"`
	Captures []operator.Captured `json:"captures,omitempty"`
}

// MaxCaptures is the most captures a run's count line names, past which a reader refuses it.
var MaxCaptures = 4096

// Count is the line that ends a run's results, newline ended: the number of result lines before it, which a run cut
// short lacks, then the digest of the roost the run was made on and its revision label, each where there is one, and
// the sanitized captures of the roost its nodes served, each once, by name and then digest.
func Count(n int, digest, revision string, captures []operator.Captured) []byte {
	// A struct of an int, strings and a list of structs of strings always encodes.
	b, _ := json.Marshal(count{n, digest, revision, Served(captures)})
	return append(b, '\n')
}

// Served is each capture of captures once, by name and then digest.
func Served(captures []operator.Captured) []operator.Captured {
	captures = slices.Clone(captures)
	slices.SortFunc(captures, func(a, b operator.Captured) int {
		return cmp.Or(strings.Compare(a.Name, b.Name), strings.Compare(a.Digest, b.Digest))
	})
	return slices.Compact(captures)
}
