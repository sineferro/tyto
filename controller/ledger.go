// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"errors"
	"maps"
	"regexp"
	"slices"
	"sync"
	"time"

	"github.com/sineferro/tyto/internal/arm"
)

// The states and phases of an update run, as the operator reads them.
const (
	RunRunning   = "running"
	RunCompleted = "completed"
	RunRefused   = "refused"
	RunAbandoned = "abandoned"
	// RunInterrupted is an update whose apply a cut or a reset ended, as the firmware's rule says.
	RunInterrupted = "interrupted"

	// The rules that refuse a run the roost's own way: an armed refusal, what an image's digest names, and the firmware
	// steps of the platform.
	ByAct   = "act"
	ByImage = "image"
	ByStep  = "steps"

	PhaseTransfer = "transfer"
	PhaseVerify   = "verify"
	PhaseApply    = "apply"
	PhaseActivate = "activate"
	PhaseDone     = "done"
)

// The bounds on what a ledger holds.
const (
	maxExpectations = 64
	maxArmed        = 64
	maxName         = 128
	maxKept         = 64
	maxSets         = 64
	maxVersion      = 256
)

var (
	// ErrExpectation is an expectation that is not well formed: a digest that is not 64 lower-case hex digits, or one
	// of no versions and no refusal, or of both, or of bounds past what an image sets.
	ErrExpectation = errors.New("controller: an expectation not well formed")
	// ErrExpectFull is an expectation past the most a ledger holds.
	ErrExpectFull = errors.New("controller: the expectations held are the most there may be")
	// ErrExpectRepeat is an expectation of a digest already stated.
	ErrExpectRepeat = errors.New("controller: a digest already expected")
	// ErrNoExpect is a clear of an expectation nobody holds.
	ErrNoExpect = errors.New("controller: no such expectation")
	// ErrArming is an armed refusal that is not well formed: a form that is not a name, a name too long, or a count or a
	// window that is negative.
	ErrArming = errors.New("controller: an armed refusal not well formed")
	// ErrArmFull is an armed refusal past the most a ledger holds.
	ErrArmFull = errors.New("controller: the refusals armed are the most there may be")
	// errNoArm is a clear of an armed refusal nobody holds.
	errNoArm = errors.New("controller: no such armed refusal")
	// errStalling is an armed stall that is not well formed: a phase not one of an update's, a name too long, or a count
	// or a window that is negative.
	errStalling = errors.New("controller: an armed stall not well formed")
	// errNoStall is a clear of an armed stall nobody holds.
	errNoStall = errors.New("controller: no such armed stall")
)

// stallPhases are the phases a stall may hold an update in.
var stallPhases = []string{PhaseTransfer, PhaseVerify, PhaseApply, PhaseActivate}

var (
	digestText  = regexp.MustCompile(`^[0-9a-f]{64}$`)
	refusalName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)
)

// Expectation is what the operator says an image is, by the SHA-256 of its bytes: the versions it sets, by firmware
// key, or the refusal it is refused with. It wins over what the tree's catalogue says of the digest.
type Expectation struct {
	ID     int               `json:"id"`
	SHA256 string            `json:"sha256"`
	Sets   map[string]string `json:"sets,omitempty"`
	Refuse string            `json:"refuse,omitempty"`
}

// Arming is a refusal an operator arms: the update's controller and any component it sets, where given, are the ones it
// applies to, and it refuses in the form Form names. Count is how many updates it applies to, 0 for no limit, from After
// and for For on the node clock, 0 leaving the window open.
type Arming struct {
	Form, Controller, Component string
	Count                       int
	After, For                  time.Duration
}

// ArmedRefusal is an armed refusal as the operator reads it.
type ArmedRefusal struct {
	ID         int         `json:"id"`
	Form       string      `json:"form"`
	Controller string      `json:"controller,omitempty"`
	Component  string      `json:"component,omitempty"`
	Count      int         `json:"count,omitempty"`
	Window     *arm.Window `json:"window,omitempty"`
	Applied    int         `json:"applied"`
}

// Stalling is a stall an operator arms: it holds an update that runs in phases in Phase, as its Task shows it, until it
// is cleared. What it applies to, and how many updates, is as an Arming says.
type Stalling struct {
	Phase, Controller, Component string
	Count                        int
	After, For                   time.Duration
}

// ArmedStall is an armed stall as the operator reads it: the phase it holds an update in, and what it applies to, as an
// armed refusal says.
type ArmedStall struct {
	ID         int         `json:"id"`
	Phase      string      `json:"phase" enum:"transfer,verify,apply,activate"`
	Controller string      `json:"controller,omitempty"`
	Component  string      `json:"component,omitempty"`
	Count      int         `json:"count,omitempty"`
	Window     *arm.Window `json:"window,omitempty"`
	Applied    int         `json:"applied"`
}

// armed is an armed refusal, or a stall in the phase form names, with what counts it.
type armed struct {
	id                          int
	form, controller, component string
	arm.Entry
}

// applies says whether a applies to an update of controller that sets components.
func (a *armed) applies(controller string, components []string) bool {
	return (a.controller == "" || a.controller == controller) && (a.component == "" || slices.Contains(components, a.component))
}

// Run is one update a controller was asked for, whether it took it or not. It quotes nothing of the client but the
// digest of what it sent.
type Run struct {
	ID         int               `json:"id"`
	Controller string            `json:"controller"`
	Target     string            `json:"target" enum:"push,multipart,simple-update"`
	Task       string            `json:"task,omitempty"`
	SHA256     string            `json:"sha256,omitempty"`
	Sets       map[string]string `json:"sets,omitempty"`
	// Unmapped marks an update taken whose image nothing named: it set no version.
	Unmapped bool `json:"unmapped,omitempty"`
	// By is the rule that refused the update once its image was judged: act (an operator's armed refusal), image (what
	// the digest names) or steps (the platform's firmware steps). A refusal of the protocol (busy, too large, malformed, a
	// fetch that failed) or of the machine gives none.
	By string `json:"by,omitempty" enum:"act,image,steps"`
	// Outcome is what an interrupted apply left, of the first firmware it left so.
	Outcome *RunOutcome `json:"outcome,omitempty"`
	Phase   string      `json:"phase" enum:"transfer,verify,apply,activate,done"`
	State   string      `json:"state" enum:"running,completed,refused,abandoned,interrupted"`
	// Stalled marks a run an armed stall holds in its phase.
	Stalled bool       `json:"stalled,omitempty"`
	Started time.Time  `json:"started"`
	Ended   *time.Time `json:"ended,omitempty"`
}

// RunOutcome is what an interrupted apply left of a firmware of a component: Result is fallback (the other image
// kept), recovery (the part answering as its recovery does) or dark.
type RunOutcome struct {
	Component string `json:"component"`
	Firmware  string `json:"firmware"`
	Result    string `json:"result" enum:"fallback,recovery,dark"`
}

// UpdateReport is what a ledger holds, for the operator to read.
type UpdateReport struct {
	Expected []Expectation  `json:"expected"`
	Armed    []ArmedRefusal `json:"armed" nullable:"false"`
	Stalls   []ArmedStall   `json:"stalls" nullable:"false"`
	Runs     []Run          `json:"runs"`
	// Dropped counts the finished runs older than the last maxKept.
	Dropped int `json:"dropped"`
}

// UpdateCounts are the runs status counts: those under way, and of every run the ledger has held, those refused, those
// an apply was interrupted of, and those taken whose image set no version.
type UpdateCounts struct {
	Running     int `json:"running,omitempty"`
	Refused     int `json:"refused,omitempty"`
	Interrupted int `json:"interrupted,omitempty"`
	Unmapped    int `json:"unmapped,omitempty"`
}

// Ledger is what a node's controllers hold of firmware updates in common: the digests the operator expects, the refusals
// it has armed, and the runs. It outlives the controllers' lives.
type Ledger struct {
	mu      sync.Mutex
	expects []Expectation
	arms    []*armed
	nextArm int
	stalls  []*armed
	// waking is what a clear of a stall wakes, by controller: each looks again at the updates it holds stalled.
	waking  map[string]func()
	runs    []Run
	dropped int
	nextExp int
	nextRun int
	// refused, interrupted and unmapped count every run that ended so, those dropped included.
	refused, interrupted, unmapped int
	// tasks is the last Task id each controller gave, by controller, so that no Location is given twice.
	tasks map[string]int
}

// NewLedger is a ledger holding nothing.
func NewLedger() *Ledger { return &Ledger{tasks: map[string]int{}} }

// task is the id of the next Task of controller.
func (l *Ledger) task(controller string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.tasks[controller]++
	return l.tasks[controller]
}

// Expect holds e, whatever its ID, and gives the id it is cleared by.
func (l *Ledger) Expect(e Expectation) (int, error) {
	if !digestText.MatchString(e.SHA256) || (len(e.Sets) == 0) == (e.Refuse == "") || len(e.Sets) > maxSets ||
		e.Refuse != "" && !refusalName.MatchString(e.Refuse) {
		return 0, ErrExpectation
	}
	for k, v := range e.Sets {
		if k == "" || len(k) > maxVersion || v == "" || len(v) > maxVersion {
			return 0, ErrExpectation
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	switch {
	case slices.ContainsFunc(l.expects, func(x Expectation) bool { return x.SHA256 == e.SHA256 }):
		return 0, ErrExpectRepeat
	case len(l.expects) >= maxExpectations:
		return 0, ErrExpectFull
	}
	l.nextExp++
	e.ID, e.Sets = l.nextExp, maps.Clone(e.Sets)
	l.expects = append(l.expects, e)
	return e.ID, nil
}

// ClearExpect drops the expectation id.
func (l *Ledger) ClearExpect(id int) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	i := slices.IndexFunc(l.expects, func(x Expectation) bool { return x.ID == id })
	if i < 0 {
		return ErrNoExpect
	}
	l.expects = slices.Delete(l.expects, i, i+1)
	return nil
}

// ClearExpects drops every expectation.
func (l *Ledger) ClearExpects() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.expects = nil
}

// expectation is what the operator says of the image whose digest is sum, and whether any digest is stated at all.
func (l *Ledger) expectation(sum string) (e Expectation, found, held bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	i := slices.IndexFunc(l.expects, func(x Expectation) bool { return x.SHA256 == sum })
	if i < 0 {
		return Expectation{}, false, len(l.expects) > 0
	}
	return l.expects[i], true, true
}

// Refuse arms a, at now, and gives the id it is cleared by.
func (l *Ledger) Refuse(a Arming, now time.Time) (int, error) {
	e := arm.Entry{Count: a.Count, After: a.After, For: a.For, Added: now}
	if !refusalName.MatchString(a.Form) || len(a.Controller) > maxName || len(a.Component) > maxName || !e.Valid() {
		return 0, ErrArming
	}
	return l.arm(&l.arms, armed{form: a.Form, controller: a.Controller, component: a.Component, Entry: e})
}

// arm adds a to list, the ledger's refusals or its stalls, and gives the id it is cleared by.
func (l *Ledger) arm(list *[]*armed, a armed) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(*list) >= maxArmed {
		return 0, ErrArmFull
	}
	l.nextArm++
	a.id = l.nextArm
	*list = append(*list, &a)
	return a.id, nil
}

// ClearRefuse drops the armed refusal id.
func (l *Ledger) ClearRefuse(id int) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := len(l.arms)
	l.arms = slices.DeleteFunc(l.arms, func(a *armed) bool { return a.id == id })
	if len(l.arms) == n {
		return errNoArm
	}
	return nil
}

// ClearRefuses drops every armed refusal.
func (l *Ledger) ClearRefuses() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.arms = nil
}

// armedForm is the form of the first armed refusal, in the order they were armed, that applies to an update of controller
// that sets components, which states it, and is live at now; the refusal's count falls. It is none where none does.
func (l *Ledger) armedForm(controller string, components []string, states func(form string) bool, now time.Time) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, a := range l.arms {
		if a.applies(controller, components) && states(a.form) && a.Live(now) {
			a.Applied++
			return a.form
		}
	}
	return ""
}

// Stall arms s, at now, and gives the id it is cleared by.
func (l *Ledger) Stall(s Stalling, now time.Time) (int, error) {
	e := arm.Entry{Count: s.Count, After: s.After, For: s.For, Added: now}
	if !slices.Contains(stallPhases, s.Phase) || len(s.Controller) > maxName || len(s.Component) > maxName || !e.Valid() {
		return 0, errStalling
	}
	return l.arm(&l.stalls, armed{form: s.Phase, controller: s.Controller, component: s.Component, Entry: e})
}

// ClearStall drops the armed stall id, and lets go of the updates it holds.
func (l *Ledger) ClearStall(id int) error {
	return l.clearStalls(func(a *armed) bool { return a.id == id })
}

// ClearStalls drops every armed stall, and lets go of every update one holds.
func (l *Ledger) ClearStalls() {
	_ = l.clearStalls(func(*armed) bool { return true })
}

// clearStalls drops the stalls drop says, then wakes each controller that holds an update stalled, outside the ledger's
// lock: a woken update moves on, and reads the ledger as it does.
func (l *Ledger) clearStalls(drop func(*armed) bool) error {
	l.mu.Lock()
	n := len(l.stalls)
	l.stalls = slices.DeleteFunc(l.stalls, drop)
	cleared := len(l.stalls) < n
	wake := slices.Collect(maps.Values(l.waking))
	l.mu.Unlock()
	if !cleared {
		return errNoStall
	}
	for _, w := range wake {
		w()
	}
	return nil
}

// stalled is the first armed stall, in the order they were armed, that applies to an update of controller that sets
// components and is live at now, by its id and phase. It is none where none does. Its count falls only once it holds
// the update, which may end before it reaches the phase.
func (l *Ledger) stalled(controller string, components []string, now time.Time) (id int, phase string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, a := range l.stalls {
		if a.applies(controller, components) && a.Live(now) {
			return a.id, a.form
		}
	}
	return 0, ""
}

// holding says whether the stall id is still armed with its count not spent, which an update it now holds spends, and
// has a clear of any stall call wake, for controller, where it is. Its window chose the update; it does not end the hold.
func (l *Ledger) holding(id int, controller string, wake func()) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	i := slices.IndexFunc(l.stalls, func(a *armed) bool { return a.id == id })
	if i < 0 || l.stalls[i].Count != 0 && l.stalls[i].Applied >= l.stalls[i].Count {
		return false
	}
	l.stalls[i].Applied++
	if l.waking == nil {
		l.waking = map[string]func(){}
	}
	l.waking[controller] = wake
	return true
}

// armedStall says whether the stall id is still armed.
func (l *Ledger) armedStall(id int) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.ContainsFunc(l.stalls, func(a *armed) bool { return a.id == id })
}

// begin opens a run of a controller in its transfer.
func (l *Ledger) begin(controller, target string, now time.Time) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.nextRun++
	l.runs = append(l.runs, Run{ID: l.nextRun, Controller: controller, Target: target, Phase: PhaseTransfer,
		State: RunRunning, Started: now})
	return l.nextRun
}

// end closes run id as set says, and drops the finished runs past the last maxKept.
func (l *Ledger) end(id int, now time.Time, set func(*Run)) {
	found := false
	defer func() {
		if found {
			runEnded()
		}
	}()
	l.mu.Lock()
	defer l.mu.Unlock()
	if i := slices.IndexFunc(l.runs, func(r Run) bool { return r.ID == id }); i >= 0 {
		found = true
		r := &l.runs[i]
		set(r)
		r.Ended = &now
		switch {
		case r.State == RunRefused:
			l.refused++
		case r.State == RunInterrupted:
			l.interrupted++
		case r.Unmapped:
			l.unmapped++
		}
	}
	for finished := len(l.runs) - l.running(); finished > maxKept; finished-- {
		i := slices.IndexFunc(l.runs, func(r Run) bool { return r.State != RunRunning })
		l.runs = slices.Delete(l.runs, i, i+1)
		l.dropped++
	}
}

// move changes the run id, which is not over, as set says.
func (l *Ledger) move(id int, set func(*Run)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if i := slices.IndexFunc(l.runs, func(r Run) bool { return r.ID == id }); i >= 0 {
		set(&l.runs[i])
	}
}

// running is how many runs are under way; the ledger is held.
func (l *Ledger) running() int {
	return len(slices.DeleteFunc(slices.Clone(l.runs), func(r Run) bool { return r.State != RunRunning }))
}

// Report is what the ledger holds, copied.
func (l *Ledger) Report() UpdateReport {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := UpdateReport{Expected: slices.Clone(l.expects), Armed: []ArmedRefusal{}, Stalls: []ArmedStall{},
		Runs: slices.Clone(l.runs), Dropped: l.dropped}
	for _, a := range l.stalls {
		out.Stalls = append(out.Stalls, ArmedStall{ID: a.id, Phase: a.form, Controller: a.controller, Component: a.component,
			Count: a.Count, Window: a.Window(), Applied: a.Applied})
	}
	for _, a := range l.arms {
		out.Armed = append(out.Armed, ArmedRefusal{ID: a.id, Form: a.form, Controller: a.controller, Component: a.component,
			Count: a.Count, Window: a.Window(), Applied: a.Applied})
	}
	if out.Expected == nil {
		out.Expected = []Expectation{}
	}
	if out.Runs == nil {
		out.Runs = []Run{}
	}
	return out
}

// Counts are what status says of the runs held.
func (l *Ledger) Counts() UpdateCounts {
	l.mu.Lock()
	defer l.mu.Unlock()
	return UpdateCounts{Running: l.running(), Refused: l.refused, Interrupted: l.interrupted, Unmapped: l.unmapped}
}
