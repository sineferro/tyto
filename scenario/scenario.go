// SPDX-License-Identifier: BSD-3-Clause

package scenario

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sineferro/tyto/roost"
)

// Outcome is the class of answer a request must get.
type Outcome int

const (
	// OK is a request the node answers with a 2xx: a read from the capture, the binding or live state, or a write it
	// carries out, staged or stored.
	OK Outcome = iota
	// Refused is a write refused in the family's form, unmodelled writes among them: a 4xx other than 404.
	Refused
	// NotFound is a request to a path the node holds nothing at.
	NotFound
)

// Login is the credentials a command logs in with.
type Login struct{ User, Password string }

// Met says whether status is of the outcome want.
func Met(want Outcome, status int) bool {
	switch want {
	case OK:
		return status/100 == 2
	case Refused:
		return status/100 == 4 && status != http.StatusNotFound
	case NotFound:
		return status == http.StatusNotFound
	}
	return false
}

// Status is how a scenario ended on a machine.
type Status int

const (
	Passed Status = iota + 1 // never the zero value, which a report returned beside an error holds
	Failed
	// NotApplicable is a machine the scenario does not apply to: it lacks a need or a role, or fails a check made
	// before the steps. It is decided before any step runs, and is never a pass.
	NotApplicable
)

func (s Status) String() string {
	switch s {
	case Passed:
		return "pass"
	case Failed:
		return "fail"
	case NotApplicable:
		return "n/a"
	}
	return "none"
}

// Failure is where a scenario failed and why, in fixed words, numbers and indexes. Of an answer it holds only what the operator
// API gave to the act of a step: its status, and its reason, which is a word of the API's own form. It never holds another byte
// of an answer, nor any of a scenario or a roost: Step is the index of the step, Request that of the request in its session (or
// of the element, for a step with none; -1 where it has none), Check that of the check in its expect (-1 where none).
// Why is one of: outcome, status, exit, code, length, headers, equals, not, oneOf, has, same, captured, contains, golden
// and the name of the golden, excludes, wait bound, bundle refused, bound exceeded, login, transport, timeout,
// substitution, match, save, act, unavailable, unoffered. After outcome, an operator's step says the status that its act
// was answered with, and the reason where it gave one.
type Failure struct {
	Step, Request, Check int
	Why                  string
}

func (f Failure) String() string {
	s := "step " + strconv.Itoa(f.Step)
	if f.Request >= 0 {
		s += " request " + strconv.Itoa(f.Request)
	}
	if f.Check >= 0 {
		s += " check " + strconv.Itoa(f.Check)
	}
	return s + ": " + f.Why
}

// Report is a scenario's result on one machine; Failure is meaningful unless it Passed.
type Report struct {
	Status  Status
	Failure Failure
}

func (r Report) String() string {
	if r.Status == Passed {
		return r.Status.String()
	}
	return r.Status.String() + ": " + r.Failure.String()
}

// Bench is what a scenario needs of the machine beyond its Redfish service: the operator's acts, status and clock,
// what the capture holds, and a move to another level. A real BMC has none of it, and a scenario that needs any is
// not applicable there. The clock is the node's; the engine itself never reads or waits on the wall clock, and moves the
// node's clock only by the acts ClockAdvance and WaitAdvance.
type Bench interface {
	// Operate makes one act of the operator API, by name, with body, and gives the status it answered, and the reason of a
	// refusal that gives one in the API's own form, never any other byte of the answer. An error is a failure of the call
	// itself.
	Operate(ctx context.Context, act string, body []byte) (status int, reason string, err error)
	// Status is the operator's status document, at most maxStatus bytes of it.
	Status(ctx context.Context) ([]byte, error)
	// Captured is the body the capture holds at path, which may end in a query: the answer the capture holds to exactly
	// that query. CapturedHead is the status and headers it holds there, as an answer to the same path has them. Bound
	// the pointers of the resource at a path, which never carries a query, that the node's own binding writes.
	Captured(path string) ([]byte, bool)
	CapturedHead(path string) (status int, head http.Header, ok bool)
	BoundTo(path string) []string
	// Level moves the machine to another bundle, which the target then serves. It changes nothing when it refuses.
	Level(ctx context.Context, bundle string) error
}

// ClockAdvance is the operator's act that advances the node's clock, with the body {"by": duration}.
const ClockAdvance = "clock-advance"

// WaitAdvance is the one act the engine makes of its own, and no step may name: a wait's advance of the node's clock by
// its every, after a poll that was not met, with the body of ClockAdvance. A bench whose node's clock is driven makes it as
// ClockAdvance. One whose clock is real waits instead for the machine to come to rest, for no longer than the every: a
// node that is at rest when the wait begins is waited on until it next changes.
const WaitAdvance = "wait-advance"

// Target is where a scenario runs: the Redfish service, the login `admin` stands for, the paths of the family's
// roles, the machine's name (for the scenario's per-machine overrides), the clients and tools by name and the address they use
// (HTTPS), and the node. Client should carry a timeout. Clients and Bench may be absent for a scenario that does not use
// them.
type Target struct {
	Client     *http.Client
	Redfish    string
	Admin      Login
	Roles      map[string]string
	Machine    string
	Clients    map[string]Client
	Tools      map[string]Client // the roost's tools, which a step names by tool where a built-in client's step names by name
	ClientAddr string
	IPMI       Console // nil for a machine that serves none
	Bench      Bench
	// Golden is the bytes of the roost's golden of a name, which a client or tool step's output may be held to.
	Golden func(name string) ([]byte, error)
}

// The run-time bounds of a scenario.
const (
	maxRunRequests = 4096     // requests of a run over Redfish and IPMI, each element of an each and each poll counted
	maxEach        = 256      // elements of an each
	maxSaved       = 64 << 10 // bytes of one saved value
	maxSavedAll    = 1 << 20  // bytes saved in all
	maxPathBytes   = 2 << 10  // a path after substitution
	maxText        = 256      // a login, an argument or a bundle after substitution
	maxStatus      = 1 << 20  // the operator status read
)

// maxRunTime is the longest a run may take, of the wall clock the service and the client answer on.
var maxRunTime = 15 * time.Minute

// Call is how one run of the client reaches the service: its address, and either a login and the authentication
// it uses ("Basic" or "Session"), or a session's token; and the step's data as encoded JSON, empty where it has none.
// The data travels beside the arguments, never among them, so that no argument is ever taken for it.
type Call struct {
	Addr  string
	Login Login
	Auth  string
	Token string
	Data  string
}

// Ran is one run of the client: its exit status, the status it reports, and what it wrote to its outputs, each cut at
// maxRan, and whether either was cut.
type Ran struct {
	Exit     int
	Status   int // the Redfish status the client reports, or 0 where it reports none
	Out, Err []byte
	Cut      bool
}

// maxRan bounds what the engine keeps of each output of a run.
const maxRan = roost.MaxGolden

// Client is a client the scenario runs.
type Client interface {
	Run(ctx context.Context, c Call, args ...string) (Ran, error)
}

var errTarget = errors.New("scenario: a scenario run with no scenario, no client or no service")

// Require judges the checks the scenario makes before its steps against what the machine's capture holds, as the node
// gives it with Captured: no request is sent, so a machine is not made n/a by how a served node answers. Each is a read of
// a path, judged as a read that was answered 200 with the capture's body, or 404 where it holds none. A check that is not
// met makes the machine NotApplicable, with the word of the check; one that cannot be judged fails the run.
func Require(ctx context.Context, s *roost.Scenario, t Target) (Report, error) {
	if s == nil || t.Bench == nil {
		return Report{}, errTarget
	}
	r := &play{s: s, t: t, with: map[string]roost.Param{}, saved: map[string]saved{}}
	for k, p := range s.With {
		r.with[k] = p
	}
	for k, p := range s.Machines[t.Machine].With {
		r.with[k] = p
	}
	for i, st := range s.Require {
		if st.Wait == nil || st.Wait.Request == nil {
			return Report{Status: Failed, Failure: Failure{Step: i, Request: -1, Check: -1, Why: "unavailable"}}, nil
		}
		path, ok := r.pathText(st.Wait.Request.Path)
		if !ok {
			return Report{Status: Failed, Failure: Failure{Step: i, Request: -1, Check: -1, Why: "substitution"}}, nil
		}
		body, held := t.Bench.Captured(path)
		a := reply{status: http.StatusOK, body: body}
		if !held {
			a.status = http.StatusNotFound
		}
		if why, idx := r.judge(ctx, st.Wait.Expect, a, path); why != "" {
			if why == "bound exceeded" {
				return Report{Status: Failed, Failure: Failure{Step: i, Request: -1, Check: idx, Why: why}}, nil
			}
			return Report{Status: NotApplicable, Failure: Failure{Step: i, Request: -1, Check: idx, Why: why}}, nil
		}
	}
	return Report{Status: Passed}, nil
}

// Run runs the scenario's steps against t, in order, stopping at the first that fails. It returns an error only
// for a run it cannot make or one the context ended; every other failure is in the report, in fixed words.
func Run(ctx context.Context, s *roost.Scenario, t Target) (Report, error) {
	if s == nil {
		return Report{}, errTarget
	}
	return execute(ctx, s, t, s.Steps)
}

func execute(ctx context.Context, s *roost.Scenario, t Target, steps []roost.Step) (Report, error) {
	if s == nil || t.Client == nil || t.Redfish == "" {
		return Report{}, errTarget
	}
	r := &play{s: s, t: held(t), with: map[string]roost.Param{}, saved: map[string]saved{}}
	for k, p := range s.With {
		r.with[k] = p
	}
	for k, p := range s.Machines[t.Machine].With {
		r.with[k] = p
	}
	run, cancel := context.WithTimeout(ctx, maxRunTime)
	defer cancel()
	defer r.hangUp(run)
	for i, st := range steps {
		f, at := r.step(run, st), i
		// A step that retries follows one that is no wait, which the roost holds to.
		for k := 0; st.Wait != nil && f.Why == "wait bound" && k < st.Wait.Retry; k++ {
			if f, at = r.step(run, steps[i-1]), i-1; f.Why == "" {
				f, at = r.step(run, st), i
			}
		}
		if f.Why != "" {
			if err := ctx.Err(); err != nil {
				return Report{}, err
			}
			if run.Err() != nil {
				f = bad("bound exceeded")
			}
			f.Step = at
			return Report{Status: Failed, Failure: f}, nil
		}
	}
	return Report{Status: Passed}, nil
}

// Unoffered judges, before a run, a scenario on a node that does not offer the operator's acts that acts names: one that
// takes such an act, in an entry of its schedule or in a step, is not applicable, its failure at the first (the schedule's
// entries before the steps) with why "unoffered" and the act's name. ok is false where it takes none.
func Unoffered(s *roost.Scenario, acts []string) (rep Report, ok bool) {
	refused := func(i int, act string) (Report, bool) {
		if slices.Contains(acts, act) {
			return Report{Status: NotApplicable, Failure: Failure{Step: i, Request: -1, Check: -1, Why: "unoffered " + act}}, true
		}
		return Report{}, false
	}
	for i, e := range s.Schedule {
		if rep, ok := refused(i, e.Act); ok {
			return rep, true
		}
	}
	for i, st := range s.Steps {
		if st.Operator != nil {
			if rep, ok := refused(i, st.Operator.Act); ok {
				return rep, true
			}
		}
	}
	return Report{}, false
}

// held is t with a client that follows no redirect: an answer that redirects is the answer, so a login and a token
// never go to a service the scenario did not name.
func held(t Target) Target {
	if t.Client != nil {
		c := *t.Client
		c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		t.Client = &c
	}
	return t
}

// play is the state of one run of a scenario.
type play struct {
	s        *roost.Scenario
	t        Target
	with     map[string]roost.Param
	saved    map[string]saved
	kept     int // bytes saved so far
	requests int
	work     int64             // bytes judged so far, against maxWork
	over     bool              // the judging went past it
	rows     map[string][]byte // the operator's source rows, read once for a judge
	rowsRead bool
	item     *string // the {item} of the request being sent
	consoles []kept  // the sessions of IPMI open now
}

// saved is what a step kept: a JSON value, or an answer whole.
type saved struct {
	raw    []byte
	answer *reply
}

// bad is a failure that has no request and no check.
func bad(why string) Failure { return Failure{Request: -1, Check: -1, Why: why} }

func (r *play) step(ctx context.Context, st roost.Step) Failure {
	if st.IPMI == nil { // which may end a session on the node: by its clock, its accounts or what serves it
		r.hangUp(ctx)
	}
	switch {
	case st.IPMI != nil:
		return r.ipmi(ctx, st.IPMI)
	case st.Session != nil:
		return r.session(ctx, st.Session)
	case st.Client != nil:
		return r.tool(ctx, st.Client)
	case st.Operator != nil:
		return r.operate(ctx, st.Operator)
	case st.Wait != nil:
		return r.wait(ctx, st.Wait)
	case st.Bundle != nil:
		return r.level(ctx, st.Bundle)
	}
	return bad("substitution")
}

func (r *play) operate(ctx context.Context, o *roost.Operator) Failure {
	n := r.t.Bench
	switch {
	case n == nil:
		return bad("unavailable")
	case o.Act == WaitAdvance:
		return bad("act")
	}
	body, settled, err := roost.EncodeBody(o.Body.V, r.lookup)
	switch {
	case errors.Is(err, roost.ErrBodyBound):
		return bad("bound exceeded")
	case !settled:
		return bad("substitution")
	}
	status, reason, err := n.Operate(ctx, o.Act, body)
	if err != nil {
		return bad("act")
	}
	if o.Expect != nil && status != o.Expect.Status || o.Expect == nil && status/100 != 2 {
		return bad(strings.TrimSpace("outcome " + strconv.Itoa(status) + " " + reason))
	}
	return Failure{}
}

func (r *play) level(ctx context.Context, b *roost.BundleStep) Failure {
	if r.t.Bench == nil {
		return bad("unavailable")
	}
	bundle, ok := r.text(b.Bundle)
	if !ok || len(bundle) > maxText {
		return bad("substitution")
	}
	if r.t.Bench.Level(ctx, bundle) != nil {
		return bad("bundle refused")
	}
	return Failure{}
}

// wait polls until its expect holds, and advances the node's clock by every (WaitAdvance) only after a poll that did not
// meet it; none after the last. Each poll logs in and out of its own session, since the node's sessions time out on its
// clock, which the advances move. The wall clock is never read.
func (r *play) wait(ctx context.Context, w *roost.Wait) Failure {
	for k := 1; ; k++ {
		why, idx, f := r.polled(ctx, w)
		if f.Why != "" {
			return f
		}
		if why == "" {
			return Failure{}
		}
		if r.over {
			return Failure{Request: -1, Check: idx, Why: "bound exceeded"}
		}
		if k >= w.Polls {
			return Failure{Request: -1, Check: idx, Why: "wait bound"}
		}
		if r.t.Bench == nil {
			return bad("unavailable")
		}
		by, _ := json.Marshal(map[string]string{"by": time.Duration(w.Every).String()})
		if status, _, err := r.t.Bench.Operate(ctx, WaitAdvance, by); err != nil || status/100 != 2 {
			return bad("unavailable")
		}
	}
}

// polled is one poll of a wait: the check that what it reads fails first.
func (r *play) polled(ctx context.Context, w *roost.Wait) (why string, idx int, f Failure) {
	if w.IPMI != nil {
		defer r.hangUp(ctx)
		a, f := r.commanded(ctx, w.IPMI)
		if f.Why != "" {
			return "", 0, f
		}
		why, idx = r.judgeIPMI(w.Expect, a)
		return why, idx, Failure{}
	}
	a, own, f := r.poll(ctx, w)
	if f.Why != "" {
		return "", 0, f
	}
	why, idx = r.judge(ctx, w.Expect, a, own)
	return why, idx, Failure{}
}

// poll reads what a wait judges: the operator's status, or its request answered in a session of its own.
func (r *play) poll(ctx context.Context, w *roost.Wait) (reply, string, Failure) {
	if w.Request == nil {
		b, err := r.status(ctx)
		if err != nil {
			return reply{}, "", bad("unavailable")
		}
		return reply{status: http.StatusOK, body: b}, "", Failure{}
	}
	s, f := r.open(ctx, r.t.Admin)
	if f.Why != "" {
		return reply{}, "", f
	}
	defer s.close(ctx)
	return r.exchange(ctx, s, w.Request)
}

// status is the operator's status, within its cap.
func (r *play) status(ctx context.Context) ([]byte, error) {
	if r.t.Bench == nil {
		return nil, errors.New("no node")
	}
	b, err := r.t.Bench.Status(ctx)
	if err == nil && len(b) > maxStatus {
		err = errors.New("status over cap")
	}
	return b, err
}
