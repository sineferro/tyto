// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Status of one case in a go test -json run.
type Status string

const (
	Pass      Status = "pass"
	Fail      Status = "fail"
	Skip      Status = "skip"
	Pending   Status = "pending"   // a skip whose message, after t.Skip's "file:line: " prefix, starts "PENDING"
	Missing   Status = "missing"   // no subtest, or a case or subtest of it that never ran
	Duplicate Status = "duplicate" // the ID ran more than once: "ID#01" in one test, or in two tests or packages

	Elsewhere Status = "ran in a package its suite does not name" // the ID ran once, in none of its suite's packages
	Absent    Status = "not in this run"                          // a package a suite names that the run has no result for

	// Leftover is a Go subtest of an ID that scenarios carry.
	Leftover Status = "carried by scenarios and run as a Go subtest"
)

// Problem is one reason a gate fails.
type Problem struct {
	ID     string
	Status Status
}

var (
	idPattern    = regexp.MustCompile(`^([A-Z0-9]+(?:-[A-Z0-9]+)*)-([0-9]+)(?:\.\.([0-9]+))?$`)
	casePattern  = regexp.MustCompile(`^[A-Z0-9]+(?:-[A-Z0-9]+)*-[0-9]+(?:#[0-9]+)?$`)
	skipLineExpr = regexp.MustCompile(`^\s+\S+\.go:[0-9]+: (.*)$`)
)

const maxRange = 10000

// The errors a failed case lists are bounded, in lines and in the bytes of each, so that a test that reports in a loop
// cannot bury the gate's report.
const (
	maxErrLines = 20
	maxErrLine  = 300
)

// Expand expands one gates-file entry: an ID, or PREFIX-a..b with both ends the same width.
func Expand(entry string) ([]string, error) {
	m := idPattern.FindStringSubmatch(entry)
	if m == nil {
		return nil, fmt.Errorf("malformed gate entry %q", entry)
	}
	prefix, from, to := m[1], m[2], m[3]
	if to == "" {
		return []string{prefix + "-" + from}, nil
	}
	if len(from) != len(to) {
		return nil, fmt.Errorf("gate range %q: bounds differ in width", entry)
	}
	lo, err1 := strconv.Atoi(from)
	hi, err2 := strconv.Atoi(to)
	if err1 != nil || err2 != nil || hi < lo || hi-lo >= maxRange {
		return nil, fmt.Errorf("gate range %q is empty, reversed or too large", entry)
	}
	ids := make([]string, 0, hi-lo+1)
	for n := lo; n <= hi; n++ {
		ids = append(ids, fmt.Sprintf("%s-%0*d", prefix, len(from), n))
	}
	return ids, nil
}

// Suite is the lines of a gates file that share a name: its cases in file order, the package directories the Go-pinned
// ones run in, and for each case carried by scenarios, the scenarios that carry it.
type Suite struct {
	IDs   []string
	Dirs  []string
	Cases map[string][]string
}

// importPath is the import path of the package at dir, a ./ path, in module.
func importPath(module, dir string) string { return module + "/" + strings.TrimPrefix(dir, "./") }

// has says whether the package of the import path pkg is one of s's.
func (s Suite) has(module, pkg string) bool {
	return slices.ContainsFunc(s.Dirs, func(d string) bool { return importPath(module, d) == pkg })
}

// cleanDir says whether d is a package directory a gates file may name: ./ and a relative path inside the module that
// is as short as it can be written, and no pattern go test would expand.
func cleanDir(d string) bool {
	rest, ok := strings.CutPrefix(d, "./")
	return ok && rest != "." && fs.ValidPath(rest) && !strings.Contains(rest, "...") && !strings.ContainsAny(rest, "*?[")
}

// maxScenarios is the most scenarios one case line names.
const maxScenarios = 32

var (
	scenarioName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	oneID        = regexp.MustCompile(`^[A-Z0-9]+(?:-[A-Z0-9]+)*-[0-9]+$`)
)

// ParseGates maps each suite to its cases, in file order, and its package directories as written. A line is the
// suite's name and its directories, a colon, and its entries: NAME ./dir [./dir...]: ENTRY, ENTRY...; or a case
// carried by scenarios: NAME ID: SCENARIO [SCENARIO...]. A suite has at most one of the first and any number of the second.
func ParseGates(r io.Reader) (map[string]Suite, error) {
	suites := map[string]Suite{}
	owner := map[string]string{}
	packaged := map[string]bool{}
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	n := 0
	for line := range strings.Lines(string(data)) {
		n++
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		head, list, ok := strings.Cut(line, ":")
		fields := strings.Fields(head)
		if !ok || len(fields) < 2 {
			return nil, fmt.Errorf("line %d: want a suite name, its package directories, a colon and a list of entries", n)
		}
		name, s := fields[0], suites[fields[0]]
		var ids []string
		if oneID.MatchString(fields[1]) {
			scenarios, err := caseLine(fields, list)
			if err != nil {
				return nil, fmt.Errorf("line %d: %w", n, err)
			}
			if s.Cases == nil {
				s.Cases = map[string][]string{}
			}
			s.Cases[fields[1]] = scenarios
			ids = []string{fields[1]}
		} else {
			dirs := fields[1:]
			for i, d := range dirs {
				if !cleanDir(d) || slices.Contains(dirs[:i], d) {
					return nil, fmt.Errorf("line %d: %q is not a package directory, or is named twice: want ./ and a clean path",
						n, d)
				}
			}
			if packaged[name] {
				return nil, fmt.Errorf("line %d: suite %s repeated", n, name)
			}
			packaged[name], s.Dirs = true, dirs
			for _, entry := range strings.Split(list, ",") {
				expanded, err := Expand(strings.TrimSpace(entry))
				if err != nil {
					return nil, fmt.Errorf("line %d: %w", n, err)
				}
				ids = append(ids, expanded...)
			}
		}
		for _, id := range ids {
			if prev, dup := owner[id]; dup {
				return nil, fmt.Errorf("line %d: %s is already in suite %s", n, id, prev)
			}
			owner[id] = name
		}
		s.IDs = append(s.IDs, ids...)
		suites[name] = s
	}
	if len(suites) == 0 {
		return nil, errors.New("no suites")
	}
	return suites, nil
}

// caseLine is the scenarios of a case line whose head is fields and whose text after the colon is list.
func caseLine(fields []string, list string) ([]string, error) {
	if len(fields) != 2 {
		return nil, errors.New("a case line is a suite name, one case ID, a colon and its scenarios")
	}
	scenarios := strings.Fields(list)
	if len(scenarios) == 0 || len(scenarios) > maxScenarios {
		return nil, fmt.Errorf("a case line names 1 to %d scenarios", maxScenarios)
	}
	for i, s := range scenarios {
		if !scenarioName.MatchString(s) || slices.Contains(scenarios[:i], s) {
			return nil, fmt.Errorf("%q is not a scenario name, or is named twice", s)
		}
	}
	return scenarios, nil
}

// event is the part of a go test -json event that gatecheck reads.
type event struct {
	Action  string
	Package string
	Test    string
	Output  string
	// OutputType is "frame" for go test's own === RUN and --- lines, empty for a test's log.
	OutputType string
	// ImportPath names the package a build-output event is of, and FailedBuild the one whose build failed a package.
	ImportPath, FailedBuild string
}

// outcome is how one execution of a test ended.
type outcome int

const (
	unfinished outcome = iota // started, no result: cut off by a panic, timeout or kill
	passed
	failed
	skipped
)

// execution is one run of a test; -count=n gives a test n of them.
type execution struct {
	outcome outcome
	lastLog string   // t.Skip's message is the last "file:line: " line before the result
	errs    []string // what the test reported as errors, bounded
	indent  string   // go test's indent of the last error, which its continuation lines carry too
}

// reported keeps line among the run's errors, within their bounds.
func (r *execution) reported(line string) {
	if len(r.errs) < maxErrLines {
		r.errs = append(r.errs, cut(line))
	}
}

// cut is line within the bound of a line listed.
func cut(line string) string { return line[:min(len(line), maxErrLine)] }

func (r *execution) status() Status {
	switch r.outcome {
	case passed:
		return Pass
	case skipped:
		if strings.HasPrefix(r.lastLog, "PENDING") {
			return Pending
		}
		return Skip
	}
	return Fail
}

// node is one test or subtest of a package, keyed by its path element.
type node struct {
	name     string
	runs     []*execution
	children map[string]*node
	kids     []*node // the children in the order they first ran, so a case's errors list as they came
	failed   bool    // a package root whose own result is fail
	ended    bool    // a package root with a result of its own
	// Of a package root: the first lines of its first panic, the last of its own output, and the build that failed it.
	panic, tail []string
	failedBuild string
}

func (n *node) child(name string) *node {
	c := n.children[name]
	if c == nil {
		c = &node{name: name, children: map[string]*node{}}
		n.children[name] = c
		n.kids = append(n.kids, c)
	}
	return c
}

func (n *node) own() Status {
	w := Pass
	for _, r := range n.runs {
		w = worse(w, r.status())
	}
	return w
}

// worst is the worst status of this test and everything beneath it.
func (n *node) worst() Status {
	w := n.own()
	for _, c := range n.children {
		w = worse(w, c.worst())
	}
	return w
}

var rank = map[Status]int{Pass: 0, Skip: 1, Pending: 2, Fail: 3}

func worse(a, b Status) Status {
	if rank[b] > rank[a] {
		return b
	}
	return a
}

// gated is the status that counts for the case at n: the worst of its runs and its subtests', missing when it or
// any subtest of it never ran.
func (n *node) gated() Status {
	if len(n.runs) == 0 || n.unrun() {
		return Missing
	}
	return n.worst()
}

// unrun says whether a subtest under n never ran. A step with no run of its own but subtests beneath it is part of a
// name that holds a "/", which Go keeps in one subtest's name.
func (n *node) unrun() bool {
	for _, c := range n.children {
		if len(c.runs) == 0 && len(c.children) == 0 || c.unrun() {
			return true
		}
	}
	return false
}

// Run is a go test -json run read for its cases and its failures.
type Run struct {
	pkgs   map[string]*node
	builds map[string][]string // the first lines each build that failed wrote, by import path
}

// ReadRun reads a go test -json stream.
func ReadRun(r io.Reader) (*Run, error) { return readRun(r) }

// ran is one occurrence of a case: its status in the package it ran in.
type ran struct {
	pkg    string
	status Status
}

// Results gives each case's status: its own when it ran once, Duplicate when it ran more than once anywhere, and
// Elsewhere when it ran once in a package named does not accept.
func (u *Run) Results(named func(pkg string) bool) map[string]Status {
	// An occurrence is one path in one package, however often it ran.
	found := map[string][]ran{}
	for name, pkg := range u.pkgs {
		collect(name, pkg, pkg.unexplained(), found)
	}
	results := make(map[string]Status, len(found))
	for id, inst := range found {
		switch {
		case len(inst) > 1:
			results[id] = Duplicate
		case inst[0].status != Missing && !named(inst[0].pkg):
			results[id] = Elsewhere
		default:
			results[id] = inst[0].status
		}
	}
	return results
}

// Ended says whether the run has a result for the package pkg.
func (u *Run) Ended(pkg string) bool {
	n := u.pkgs[pkg]
	return n != nil && n.ended
}

// absent is a Problem for each package, in directory order, that one of suites names and ended says the run has no result
// for.
func absent(module string, suites map[string]Suite, ended func(pkg string) bool) []Problem {
	var dirs []string
	for _, s := range suites {
		dirs = append(dirs, s.Dirs...)
	}
	slices.Sort(dirs)
	var problems []Problem
	for _, d := range slices.Compact(dirs) {
		if !ended(importPath(module, d)) {
			problems = append(problems, Problem{ID: d, Status: Absent})
		}
	}
	return problems
}

// unexplained says whether a package failed with no failing test (TestMain exiting, a late panic), or its stream
// stops before its result: it proves nothing.
func (n *node) unexplained() bool { return !n.ended || n.failed && n.worst() != Fail }

// readRun reads a go test -json stream into each package's tree of tests.
func readRun(r io.Reader) (*Run, error) {
	u := &Run{pkgs: map[string]*node{}, builds: map[string][]string{}}
	br := bufio.NewReader(r)
	for {
		line, err := br.ReadBytes('\n')
		if len(strings.TrimSpace(string(line))) > 0 {
			var ev event
			if jerr := json.Unmarshal(line, &ev); jerr != nil {
				return nil, fmt.Errorf("not go test -json output: %w", jerr)
			}
			if ev.Action == "" {
				return nil, errors.New("not go test -json output: line has no Action")
			}
			u.apply(ev)
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	return u, nil
}

func (u *Run) apply(ev event) {
	switch ev.Action {
	case "build-output":
		if b := u.builds[ev.ImportPath]; len(b) < maxErrLines {
			u.builds[ev.ImportPath] = append(b, cut(strings.TrimSuffix(ev.Output, "\n")))
		}
		return
	case "build-fail":
		return
	}
	n := u.pkgs[ev.Package]
	if n == nil {
		n = &node{children: map[string]*node{}}
		u.pkgs[ev.Package] = n
	}
	if ev.Action == "output" && ev.OutputType == "" {
		n.saw(strings.TrimSuffix(ev.Output, "\n"), ev.Test == "")
	}
	if ev.Test == "" {
		switch ev.Action {
		case "fail":
			n.failed, n.ended, n.failedBuild = true, true, ev.FailedBuild
		case "pass", "skip":
			n.ended = true
		}
		return
	}
	for _, elem := range strings.Split(ev.Test, "/") {
		n = n.child(elem)
	}
	switch ev.Action {
	case "run":
		n.runs = append(n.runs, &execution{})
	case "output":
		cur := n.current()
		if cur == nil {
			return
		}
		line := strings.TrimSuffix(ev.Output, "\n")
		switch ev.OutputType {
		case "":
			if m := skipLineExpr.FindStringSubmatch(line); m != nil {
				cur.lastLog = m[1]
			}
		case "error":
			body := strings.TrimLeft(line, " ")
			cur.indent = line[:len(line)-len(body)]
			cur.reported(body)
		case "error-continue":
			cur.reported(strings.TrimPrefix(line, cur.indent))
		}
	case "pass", "fail", "skip":
		cur := n.current()
		if cur == nil {
			return // a result with no run event: go test never writes one
		}
		switch ev.Action {
		case "pass":
			cur.outcome = passed
		case "fail":
			cur.outcome = failed
		case "skip":
			cur.outcome = skipped
		}
	}
}

// saw keeps line, a package root's or one of its tests' output, where it is of the package's first panic, and as the
// last of the package's own output when own says it is.
func (n *node) saw(line string, own bool) {
	if n.panic == nil && strings.HasPrefix(line, "panic: ") || n.panic != nil && len(n.panic) < maxErrLines {
		n.panic = append(n.panic, cut(line))
	}
	if own {
		if len(n.tail) == maxErrLines {
			n.tail = n.tail[1:]
		}
		n.tail = append(n.tail, cut(line))
	}
}

// current is the latest run that has no result yet.
func (n *node) current() *execution {
	if len(n.runs) == 0 {
		return nil
	}
	if r := n.runs[len(n.runs)-1]; r.outcome == unfinished {
		return r
	}
	return nil
}

// collect records each case node under n, a package of the import path name. Go names a repeated subtest ID#nn, so
// each is its own node, and the ID is its name without the suffix.
func collect(name string, n *node, pkgFailed bool, found map[string][]ran) {
	for _, c := range n.children {
		if casePattern.MatchString(c.name) {
			id, _, _ := strings.Cut(c.name, "#")
			st := c.gated()
			if pkgFailed {
				st = Fail
			}
			found[id] = append(found[id], ran{name, st})
		}
		collect(name, c, pkgFailed, found)
	}
}

// Errors are what the tests of case id reported as errors, in the order they ran, up to their bound.
func (u *Run) Errors(id string) []string {
	var errs []string
	var walk func(n *node, in bool)
	walk = func(n *node, in bool) {
		if c, _, _ := strings.Cut(n.name, "#"); c == id && casePattern.MatchString(n.name) {
			in = true
		}
		if in {
			for _, r := range n.runs {
				errs = append(errs, r.errs...)
			}
		}
		for _, k := range n.kids {
			walk(k, in)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(u.pkgs)) {
		walk(u.pkgs[name], false)
	}
	return errs[:min(len(errs), maxErrLines)]
}

// Check returns a Problem, in gate order, for every gate ID that did not pass.
func Check(gate []string, results map[string]Status) []Problem {
	var problems []Problem
	for _, id := range gate {
		s, ok := results[id]
		if !ok {
			s = Missing
		}
		if s != Pass {
			problems = append(problems, Problem{ID: id, Status: s})
		}
	}
	return problems
}

// Failed lists every test of the run that failed or was cut off of itself, with the errors it reported, up to their
// bound; and each
// package that failed: by the build that failed it, its first panic, its stream stopping before its result, or else the
// last of its own output where no test of it failed. It counts the failed tests, and the packages.
func (u *Run) Failed() (lines []string, tests, pkgs int) {
	var after []string
	for _, pkg := range slices.Sorted(maps.Keys(u.pkgs)) {
		root := u.pkgs[pkg]
		if pkg == "" || root.ended && !root.failed {
			continue
		}
		pkgs++
		found := 0
		var walk func(n *node, path string)
		walk = func(n *node, path string) {
			for _, k := range n.kids {
				p := strings.TrimPrefix(path+"/"+k.name, "/")
				if st := k.endedAlone(); st != "" {
					found++
					if tests+found <= maxErrLines {
						lines = append(lines, pkg+"\t"+p+"\t"+st)
						var errs []string
						for _, r := range k.runs {
							errs = append(errs, r.errs...)
						}
						for _, e := range errs[:min(len(errs), maxErrLines)] {
							lines = append(lines, pkg+"\t"+p+"\t"+st+"\t"+e)
						}
					}
				}
				walk(k, p)
			}
		}
		walk(root, "")
		tests += found
		listed := func(what string, of []string) {
			after = append(after, pkg+"\t"+what)
			for _, l := range of {
				after = append(after, pkg+"\t"+what+"\t"+l)
			}
		}
		if root.failedBuild != "" {
			listed("build failed", u.builds[root.failedBuild])
		}
		if root.panic != nil {
			listed("panic", root.panic)
		}
		if !root.ended {
			listed("no result", nil)
		}
		if found == 0 && root.failedBuild == "" && root.panic == nil && root.ended {
			listed("failed", root.tail)
		}
		lines = append(lines, after...)
		after = nil
	}
	if tests > maxErrLines {
		lines = append(lines, fmt.Sprintf("and %d more failed tests", tests-maxErrLines))
	}
	return lines, tests, pkgs
}

// endedAlone says how a run of n failed where none of its subtests' did: "fail", or "no result" where it was cut off, as
// a test that times out is; empty where none did.
func (n *node) endedAlone() string {
	for _, st := range []struct {
		o    outcome
		name string
	}{{failed, "fail"}, {unfinished, "no result"}} {
		has := func(m *node) bool {
			return slices.ContainsFunc(m.runs, func(r *execution) bool { return r.outcome == st.o })
		}
		if has(n) && !slices.ContainsFunc(n.kids, has) {
			return st.name
		}
	}
	return ""
}
