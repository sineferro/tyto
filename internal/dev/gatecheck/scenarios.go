// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/operator"
	"github.com/sineferro/tyto/roost"
	"github.com/sineferro/tyto/testing/roostrun"
)

// ScenarioStatus is how one scenario ended on one machine, as the runner's -json lines say.
type ScenarioStatus string

const (
	ScenarioPass    ScenarioStatus = "pass"
	ScenarioFail    ScenarioStatus = "fail"
	ScenarioNA      ScenarioStatus = "n/a"
	ScenarioPending ScenarioStatus = "pending"
	ScenarioAbsent  ScenarioStatus = "absent" // the roost holds no such scenario; the line has no machine

	// scenarioUnrun is a scenario the results hold no line of, which no line can say.
	scenarioUnrun ScenarioStatus = "no result"
)

// ScenarioResult is one line of the runner's -json output.
type ScenarioResult struct {
	Scenario string         `json:"scenario"`
	Machine  string         `json:"machine"`
	Status   ScenarioStatus `json:"status"`
	Why      string         `json:"why"`
	Own      bool           `json:"own"` // the roost's file of the scenario is not tyto's own
}

// ScenarioRun is the results of a run, by scenario. An absent scenario has its one line.
type ScenarioRun map[string][]ScenarioResult

// countKey is the field of the line that ends a run's results, the number of result lines before it: a run cut short has
// none, or one that does not match. The line may also name the roost, by roostKey, its revision, by revisionKey, and
// the roost's sanitized captures the run served, by capturesKey.
const countKey, roostKey, revisionKey, capturesKey = "results", "roost", "revision", "captures"

// Roost is the roost a run was made on, as its count line names it: its content digest, its revision label where it
// has one, and the sanitized captures of it the run served. A run whose count line names no roost has none of them.
type Roost struct {
	Digest, Revision string
	Captures         []operator.Captured
}

// String is the lines a report names the roost by: its own, then one for each capture served.
func (r Roost) String() string {
	s := roost.Provenance(r.Digest, r.Revision)
	for _, c := range r.Captures {
		s += "\nserved " + c.Name + " " + c.Digest
	}
	return s
}

// digestForm is a roost's content digest.
var digestForm = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// The bounds on a results file, each refused beyond: a line, the whole input, its lines, and a result's why.
const (
	maxResultLine  = 1 << 20
	maxResultBytes = 64 << 20
	maxResultLines = 65536
	maxWhy         = 1024
)

var errTooMuch = errors.New("results file too large")

// capped fails a read that goes past the bytes it allows.
type capped struct {
	r    io.Reader
	left int64
}

func (c *capped) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if c.left -= int64(n); c.left < 0 {
		return 0, errTooMuch
	}
	return n, err
}

// resultKeys are the fields a line may hold, matched by exact name: encoding/json would also take other cases.
var resultKeys = []string{"scenario", "machine", "status", "why", "own"}

// ReadScenarioRun reads the runner's -json lines, refusing anything outside the format: an unknown field or status, a
// name that is not a name, a scenario held and absent, a pair twice, a bound passed, or results that do not end in a
// count line that counts them. Input with no line at all is a run of no results. Errors never quote the input.
func ReadScenarioRun(r io.Reader) (ScenarioRun, Roost, error) {
	var at Roost
	sc := bufio.NewScanner(&capped{r, maxResultBytes})
	sc.Buffer(nil, maxResultLine+1)
	run := ScenarioRun{}
	seen := map[[2]string]bool{}
	rows, counted, held := 0, false, false
	for lines := 1; sc.Scan(); lines++ {
		if lines > maxResultLines {
			return nil, Roost{}, errors.New("too many lines")
		}
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		held = true
		if counted {
			return nil, Roost{}, fmt.Errorf("line %d: a line after the count", lines)
		}
		var keys map[string]json.RawMessage
		if err := json.Unmarshal(line, &keys); err != nil {
			return nil, Roost{}, fmt.Errorf("line %d: not a JSON object", lines)
		}
		if _, ok := keys[countKey]; ok {
			if n, err := strconv.Atoi(string(keys[countKey])); err != nil || n != rows {
				return nil, Roost{}, fmt.Errorf("line %d: a count that is not the results'", lines)
			}
			var err error
			if at, err = roostOf(keys); err != nil {
				return nil, Roost{}, fmt.Errorf("line %d: %w", lines, err)
			}
			counted = true
			continue
		}
		row, err := decodeResult(line, keys)
		if err != nil {
			return nil, Roost{}, fmt.Errorf("line %d: %w", lines, err)
		}
		p := [2]string{row.Scenario, row.Machine}
		if seen[p] {
			return nil, Roost{}, fmt.Errorf("line %d: a result twice", lines)
		}
		seen[p] = true
		rows++
		run[row.Scenario] = append(run[row.Scenario], row)
	}
	if err := sc.Err(); err != nil {
		return nil, Roost{}, err
	}
	if held && !counted {
		return nil, Roost{}, errors.New("no count line: the run was cut short")
	}
	for name, rows := range run {
		if len(rows) > 1 && slices.ContainsFunc(rows, func(r ScenarioResult) bool { return r.Status == ScenarioAbsent }) {
			return nil, Roost{}, fmt.Errorf("scenario %s is absent and has results", name)
		}
	}
	return run, at, nil
}

// roostOf is the roost a count line's fields name: none, or a digest, with a revision label and the captures served
// beside it.
func roostOf(keys map[string]json.RawMessage) (Roost, error) {
	var at Roost
	for k, v := range keys {
		var to *string
		switch k {
		case countKey:
			continue
		case roostKey:
			to = &at.Digest
		case revisionKey:
			to = &at.Revision
		case capturesKey:
			var err error
			if at.Captures, err = capturesOf(v); err != nil {
				return Roost{}, err
			}
			continue
		default:
			return Roost{}, errors.New("a count with an unknown field")
		}
		if json.Unmarshal(v, to) != nil {
			return Roost{}, errors.New("a count whose roost is not text")
		}
	}
	_, named := keys[revisionKey]
	switch {
	case at.Digest == "" && len(keys) > 1, at.Digest != "" && !digestForm.MatchString(at.Digest):
		return Roost{}, errors.New("a count whose roost is no digest")
	case named && (at.Revision == "" || !roost.ValidRevision(at.Revision)):
		return Roost{}, errors.New("a count whose revision is not a label")
	}
	return at, nil
}

// capturesOf is the captures a count line names: a list, not empty, of objects of a name and a digest alone, in order
// of name and then digest, each once.
func capturesOf(v json.RawMessage) ([]operator.Captured, error) {
	errCaptures := errors.New("a count whose captures are not a list of names and digests, in order")
	var raw []map[string]json.RawMessage
	if json.Unmarshal(v, &raw) != nil || len(raw) == 0 || len(raw) > roostrun.MaxCaptures {
		return nil, errCaptures
	}
	out := make([]operator.Captured, len(raw))
	for i, keys := range raw {
		c := &out[i]
		// A field it lacks is nil, which does not unmarshal.
		if len(keys) != 2 || json.Unmarshal(keys["name"], &c.Name) != nil ||
			json.Unmarshal(keys["digest"], &c.Digest) != nil || !capdir.ValidFamily(c.Name) || !digestForm.MatchString(c.Digest) {
			return nil, errCaptures
		}
		if i > 0 && cmp.Or(strings.Compare(out[i-1].Name, c.Name), strings.Compare(out[i-1].Digest, c.Digest)) >= 0 {
			return nil, errCaptures
		}
	}
	return out, nil
}

// decodeResult is the result a line holds, whose fields are keys.
func decodeResult(line []byte, keys map[string]json.RawMessage) (ScenarioResult, error) {
	for k := range keys {
		if !slices.Contains(resultKeys, k) {
			return ScenarioResult{}, errors.New("an unknown field")
		}
	}
	var row ScenarioResult
	if err := json.Unmarshal(line, &row); err != nil {
		return ScenarioResult{}, errors.New("a field of the wrong type")
	}
	switch row.Status {
	case ScenarioAbsent:
		if row.Machine != "" {
			return ScenarioResult{}, errors.New("an absent scenario names a machine")
		}
	case ScenarioPass, ScenarioFail, ScenarioNA, ScenarioPending:
		if !scenarioName.MatchString(row.Machine) {
			return ScenarioResult{}, errors.New("not a machine name")
		}
	default:
		return ScenarioResult{}, errors.New("an unknown status")
	}
	if !scenarioName.MatchString(row.Scenario) {
		return ScenarioResult{}, errors.New("not a scenario name")
	}
	if len(row.Why) > maxWhy || strings.ContainsFunc(row.Why, func(c rune) bool { return c < ' ' || c > '~' }) {
		return ScenarioResult{}, errors.New("a why that is not short plain text")
	}
	return row, nil
}

// Verdict is a Problem, or a pass when external runs list them, with the lines that explain it.
type Verdict struct {
	Problem
	Details  []string // one per scenario or machine that held the case back
	Machines []string // the machines a passing case passed on
	Own      bool     // the case ran on a scenario that is the roost's own
}

const ownMark = " (roost's own)"

// Lines are the verdict's output lines: the case's, then a line for each detail.
func (v Verdict) Lines() []string {
	head := v.ID + "\t" + string(v.Status)
	if len(v.Machines) > 0 {
		head += "\tmachines=" + strings.Join(v.Machines, ",")
	}
	if v.Own {
		head += ownMark
	}
	out := []string{head}
	for _, d := range v.Details {
		out = append(out, v.ID+"\t"+string(v.Status)+"\t"+d)
	}
	return out
}

// foldScenario is a scenario's status over its machines: fail, else absent, else pending, else pass. A scenario that
// held and passed on no machine fails, and one the results hold no line of is unrun.
func foldScenario(rows []ScenarioResult) ScenarioStatus {
	var fail, pending, pass bool
	for _, r := range rows {
		switch r.Status {
		case ScenarioAbsent:
			return ScenarioAbsent
		case ScenarioFail:
			fail = true
		case ScenarioPending:
			pending = true
		case ScenarioPass:
			pass = true
		}
	}
	switch {
	case len(rows) == 0:
		return scenarioUnrun
	case fail:
		return ScenarioFail
	case pending:
		return ScenarioPending
	case pass:
		return ScenarioPass
	}
	return ScenarioFail
}

// JudgeCase folds the scenarios that carry the case id: fail over unrun over absent over pending over pass. A case with
// a scenario the results do not hold is missing, since the run did not judge it. One with an absent scenario is missing
// too, or with external pending, since a roost need not hold every scenario.
func JudgeCase(id string, scenarios []string, run ScenarioRun, external bool) Verdict {
	v := Verdict{Problem: Problem{ID: id, Status: Pass}}
	var unrun, absent, pending bool
	for _, name := range scenarios {
		rows := run[name]
		st := foldScenario(rows)
		for _, r := range rows {
			v.Own = v.Own || r.Own
			if r.Status == ScenarioPass {
				v.Machines = append(v.Machines, r.Machine)
			}
		}
		switch st {
		case ScenarioFail:
			v.Status = Fail
		case scenarioUnrun:
			unrun = true
		case ScenarioAbsent:
			absent = true
		case ScenarioPending:
			pending = true
		}
		v.Details = append(v.Details, details(name, st, rows)...)
	}
	switch {
	case v.Status == Fail:
	case unrun:
		v.Status = Missing
	case absent && external:
		v.Status = Pending
	case absent:
		v.Status = Missing
	case pending:
		v.Status = Pending
	}
	if v.Status != Pass {
		v.Machines = nil
	}
	slices.Sort(v.Machines)
	v.Machines = slices.Compact(v.Machines)
	return v
}

// details are the lines for one scenario that did not pass: each machine that held it back, by name.
func details(name string, st ScenarioStatus, rows []ScenarioResult) []string {
	switch st {
	case ScenarioAbsent:
		return []string{"scenario=" + name + ": absent"}
	case scenarioUnrun:
		return []string{"scenario=" + name + ": no result"}
	case ScenarioPass:
		return nil
	}
	var out []string
	byMachine := func(a, b ScenarioResult) int { return strings.Compare(a.Machine, b.Machine) }
	for _, r := range slices.SortedFunc(slices.Values(rows), byMachine) {
		if r.Status != st {
			continue
		}
		d := "scenario=" + name + " machine=" + r.Machine
		if r.Why != "" {
			d += ": " + r.Why
		}
		if r.Own {
			d += ownMark
		}
		out = append(out, d)
	}
	if len(out) == 0 {
		out = []string{"scenario=" + name + ": passed on no machine"}
	}
	return out
}
