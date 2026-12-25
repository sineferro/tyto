// SPDX-License-Identifier: BSD-3-Clause

// Command gatecheck fails unless every case in a gate list passed.
//
//	go test -json ./... | gatecheck [-suite NAME]... [-scenarios RESULTS] GATES-FILE
//	gatecheck -external -scenarios RESULTS [-suite NAME]... GATES-FILE
//	gatecheck -survey -roost DIR -scenarios RESULTS GATES-FILE...
//	gatecheck -packages [-suite NAME]... GATES-FILE...
//	gatecheck -names GATES-FILE...
//	go test -json ./... | gatecheck -failed
//
// A gates file has two kinds of line. A package line names, for a suite, the packages its cases run in as Go subtests:
// NAME ./dir [./dir...]: ENTRY, ENTRY.... A case line names one case and the scenarios of a roost that carry it:
// NAME ID: SCENARIO [SCENARIO...]. The directories are of the module of the first go.mod at or above the file, which a
// file of case lines alone does not need. A Go-pinned case that ran once, in none of its suite's packages, is a problem,
// and so is a package a suite names that the run has no result for; neither counts as a case.
//
// A case carried by scenarios is judged from RESULTS, the -json lines of the scenario runner, alone: it passes when
// every scenario passed on a machine and failed on none. A scenario that is n/a on every machine fails. RESULTS ends in
// a line that counts the results before it, {"results":N}; a file without one, or whose count is not theirs, was cut
// short and is refused. The count line may name the roost the run was made on, "roost" its content digest and
// "revision" its label beside it, and "captures" the roost's sanitized captures the run served; a run that names one is
// reported first by a line "roost DIGEST [revision LABEL]", then a line "served NAME DIGEST" for each capture.
// A case with a scenario RESULTS holds no line of is missing, in every run. A case with a scenario the roost lacks,
// which RESULTS says in an absent line, is missing too, and one with a pending scenario is pending; both fail the run.
// A Go subtest of such a case's ID is a problem of its own (a leftover) and never changes the case's status.
//
// With -external it judges a real roost's results alone, reading no go test run: the case lines only, a case with a
// scenario the roost lacks is pending, and pending does not fail the run. Package lines are counted as not run on a
// roost. A passing case is listed with the machines it passed on. A result of a scenario that is not tyto's own is
// marked.
//
// Each problem is listed on standard output with a line for each scenario or machine that held it back, then, whatever
// the outcome, a summary line that names gatecheck's version.
//
// With -survey it says what an external run found of the roost at DIR, over every gates file named: a line "passed\tSCENARIO"
// for each scenario of the roost that passed, a line "lacks\tCASE\tSCENARIO..." for each case that names scenarios the
// roost lacks, and a line "unnamed\tSCENARIO" for each scenario of the roost that no gates file names, so that no case
// judges it. A roost without a scenarios directory holds none. It judges nothing: the exit is 0, or 2 for usage and 1
// for results that are not a scenario run.
//
// With -suite, given once for each, only the suites it names are checked, or their packages printed.
//
// With -packages it prints the sorted union of the package directories of the files, on one line, for go test. With
// -names it prints the sorted union of the scenario names of their case lines.
//
// With -failed it lists every test and package the run failed, gate case or not. A run that holds no package, as an empty
// one, is refused, and a package whose stream stops before its result is listed.
//
// Exit codes: 0 every gate case passed; 1 any problem, or input that is not go test -json or not scenario results;
// 2 usage, including an unreadable or invalid gates file or results file, a package line with no go.mod above it, an
// unknown suite, or case lines with no results.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/sineferro/roost/program/version"
)

// stamped is the version that make gives with -ldflags -X.
var stamped string

func main() {
	version.Set(stamped)
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

// run is main without the process, so its exit codes are testable. Every run ends with its summary line.
func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	code, summary := gate(args, stdin, stdout, stderr)
	if summary == "" {
		return code
	}
	fmt.Fprintf(stdout, "gatecheck %s: %s\n", version.String(), summary)
	return code
}

// gate is run but for the summary line, which it returns with the exit code.
func gate(args []string, stdin io.Reader, stdout, stderr io.Writer) (int, string) {
	fs := flag.NewFlagSet("gatecheck", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var only []string
	fs.Func("suite", "check only this suite, and each other that another -suite names", func(name string) error {
		only = append(only, name)
		return nil
	})
	results := fs.String("scenarios", "", "the scenario runner's -json results, which judge the cases scenarios carry")
	external := fs.Bool("external", false, "judge a real roost's results alone: pending does not fail")
	surveyMode := fs.Bool("survey", false, "list what a run found of a roost: passed, lacked and unnamed scenarios")
	roost := fs.String("roost", "", "the roost a survey lists the scenarios of")
	names := fs.Bool("names", false, "print the scenario names of the case lines, for the runner")
	packages := fs.Bool("packages", false, "print the package directories of the gates files, for go test")
	failedMode := fs.Bool("failed", false, "list every test and package the run failed, gate case or not")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: go test -json ./... | gatecheck [-suite NAME]... [-scenarios RESULTS] GATES-FILE")
		fmt.Fprintln(stderr, "       gatecheck -external -scenarios RESULTS [-suite NAME]... GATES-FILE")
		fmt.Fprintln(stderr, "       gatecheck -survey -roost DIR -scenarios RESULTS GATES-FILE...")
		fmt.Fprintln(stderr, "       gatecheck -packages [-suite NAME]... GATES-FILE...")
		fmt.Fprintln(stderr, "       gatecheck -names GATES-FILE...")
		fmt.Fprintln(stderr, "       go test -json ./... | gatecheck -failed")
	}
	misuse := func() (int, string) {
		fs.Usage()
		return 2, usageSummary
	}
	refuse := func(why any) (int, string) {
		fmt.Fprintln(stderr, "gatecheck:", why)
		return 2, usageSummary
	}
	if err := fs.Parse(args); err != nil {
		return 2, usageSummary
	}
	switch {
	case *failedMode:
		if *packages || *names || *surveyMode || *external || len(only) > 0 || *results != "" || *roost != "" ||
			fs.NArg() != 0 {
			return misuse()
		}
		return listFailed(stdin, stdout, stderr)
	case *packages || *names:
		if *names && (*packages || len(only) > 0) || *results != "" || *external || fs.NArg() == 0 {
			return misuse()
		}
		return list(*names, only, fs.Args(), stdout, stderr)
	case *surveyMode:
		if *external || len(only) > 0 || *packages || *names || *roost == "" || *results == "" || fs.NArg() == 0 {
			return misuse()
		}
		f, err := os.Open(*results)
		if err != nil {
			return refuse(err)
		}
		defer f.Close()
		run, _, err := ReadScenarioRun(f)
		if err != nil {
			fmt.Fprintf(stderr, "gatecheck: %s: %v\n", *results, err)
			return 1, refusedScenarios
		}
		code, summary, err := survey(*roost, run, fs.Args(), stdout)
		if err != nil {
			fmt.Fprintf(stderr, "gatecheck: %v\n", err)
		}
		return code, summary
	case *roost != "" || fs.NArg() != 1 || *external && *results == "":
		return misuse()
	}
	g, err := loadGates(fs.Arg(0), only)
	if err != nil {
		return refuse(err)
	}
	suites := g.suites
	order := slices.Sorted(maps.Keys(suites))
	carried := func(name string) bool { return len(suites[name].Cases) > 0 }
	if *results == "" && slices.ContainsFunc(order, carried) {
		return refuse("the gates file has case lines and no -scenarios results")
	}
	var scenarios ScenarioRun
	if *results != "" {
		f, err := os.Open(*results)
		if err != nil {
			return refuse(err)
		}
		defer f.Close()
		var at Roost
		if scenarios, at, err = ReadScenarioRun(f); err != nil {
			fmt.Fprintf(stderr, "gatecheck: %s: %v\n", *results, err)
			return 1, refusedScenarios
		}
		if at.Digest != "" {
			fmt.Fprintln(stdout, at)
		}
	}
	var verdicts []Verdict
	total, notRun := 0, 0
	if *external {
		for _, name := range order {
			for _, id := range suites[name].IDs {
				if names, ok := suites[name].Cases[id]; ok {
					total++
					verdicts = append(verdicts, JudgeCase(id, names, scenarios, true))
				} else {
					notRun++
				}
			}
		}
	} else {
		run, err := ReadRun(stdin)
		if err != nil {
			fmt.Fprintf(stderr, "gatecheck: %v\n", err)
			return 1, refused
		}
		for _, name := range order {
			s := suites[name]
			var goIDs []string
			for _, id := range s.IDs {
				if _, ok := s.Cases[id]; !ok {
					goIDs = append(goIDs, id)
				}
			}
			total += len(s.IDs)
			for _, p := range Check(goIDs, run.Results(func(pkg string) bool { return s.has(g.module, pkg) })) {
				v := Verdict{Problem: p}
				if p.Status == Fail {
					v.Details = run.Errors(p.ID)
				}
				verdicts = append(verdicts, v)
			}
			ran := run.Results(func(string) bool { return true })
			for _, id := range s.IDs {
				if names, ok := s.Cases[id]; ok {
					if _, left := ran[id]; left {
						verdicts = append(verdicts, Verdict{Problem: Problem{ID: id, Status: Leftover}})
					}
					verdicts = append(verdicts, JudgeCase(id, names, scenarios, false))
				}
			}
		}
		for _, p := range absent(g.module, suites, run.Ended) {
			verdicts = append(verdicts, Verdict{Problem: p})
		}
	}
	return report(verdicts, total, notRun, *external, stdout)
}

// report lists the verdicts that are problems, or in an external run also those that passed, and gives the exit code and
// the summary of cases total, of which notRun more were Go-pinned.
func report(verdicts []Verdict, total, notRun int, external bool, stdout io.Writer) (int, string) {
	cases, pending, failed, code := 0, 0, 0, 0
	for _, v := range verdicts {
		if v.Status == Pass && !external {
			continue
		}
		for _, l := range v.Lines() {
			fmt.Fprintln(stdout, l)
		}
		switch v.Status {
		case Pass, Absent, Leftover:
		case Pending:
			pending++
			cases++
		case Fail:
			failed++
			cases++
		default:
			cases++
		}
		if v.Status != Pass && (!external || v.Status != Pending) {
			code = 1
		}
	}
	summary := fmt.Sprintf("%d of %d gate cases passed", total-cases, total)
	if pending > 0 {
		summary += fmt.Sprintf(", %d pending", pending)
	}
	if failed > 0 {
		summary += fmt.Sprintf(", %d failed", failed)
	}
	if external {
		summary += fmt.Sprintf(", %d not run on a roost", notRun)
	}
	return code, summary
}

// list prints what the gates files name, sorted, once each, on one line: the package directories of their suites, or of
// those only names, or with names the scenarios of their case lines.
func list(names bool, only, files []string, stdout, stderr io.Writer) (int, string) {
	var words []string
	for _, f := range files {
		g, err := loadGates(f, only)
		if err != nil {
			fmt.Fprintf(stderr, "gatecheck: %v\n", err)
			return 2, usageSummary
		}
		for _, s := range g.suites {
			if !names {
				words = append(words, s.Dirs...)
			}
			for _, scenarios := range s.Cases {
				if names {
					words = append(words, scenarios...)
				}
			}
		}
	}
	slices.Sort(words)
	fmt.Fprintln(stdout, strings.Join(slices.Compact(words), " "))
	return 0, ""
}

// The summaries of the runs that check nothing: input that is not go test -json, and a usage error.
const (
	refused          = "the input is not go test -json, no gate case checked"
	refusedScenarios = "the input is not a scenario run, no gate case checked"
	usageSummary     = "a usage error, no gate case checked"
)

// gates is a gates file read: its suites, and the module their package directories are of, whose root is root.
type gates struct {
	suites       map[string]Suite
	root, module string
}

// loadGates reads the gates file at path, narrowed to the suites only names, where it names any.
func loadGates(path string, only []string) (gates, error) {
	f, err := os.Open(path)
	if err != nil {
		return gates{}, err
	}
	defer f.Close()
	suites, err := ParseGates(f)
	if err != nil {
		return gates{}, fmt.Errorf("%s: %w", path, err)
	}
	for _, name := range only {
		if _, ok := suites[name]; !ok {
			return gates{}, fmt.Errorf("%s: unknown suite %q", path, name)
		}
	}
	maps.DeleteFunc(suites, func(name string, _ Suite) bool { return len(only) > 0 && !slices.Contains(only, name) })
	if !slices.ContainsFunc(slices.Collect(maps.Values(suites)), func(s Suite) bool { return len(s.Dirs) > 0 }) {
		return gates{suites: suites}, nil
	}
	root, module, err := findModule(path)
	if err != nil {
		return gates{}, fmt.Errorf("%s: %w", path, err)
	}
	return gates{suites, root, module}, nil
}

var errNoModule = errors.New("no go.mod holds the module its package directories are of")

// findModule is the module of the first go.mod at or above the file at path, and the directory that holds it.
func findModule(path string) (root, module string, err error) {
	dir, err := filepath.Abs(filepath.Dir(path))
	if err != nil {
		return "", "", err
	}
	for {
		data, err := os.ReadFile(filepath.Join(dir, "go.mod"))
		switch {
		case err == nil:
			if m := modulePath(data); m != "" {
				return dir, m, nil
			}
			return "", "", errNoModule
		case !errors.Is(err, fs.ErrNotExist):
			return "", "", err
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", "", errNoModule
		}
		dir = parent
	}
}

// modulePath is the path a go.mod's module line gives, or "" when it has none.
func modulePath(gomod []byte) string {
	for line := range strings.Lines(string(gomod)) {
		line, _, _ = strings.Cut(line, "//")
		if f := strings.Fields(line); len(f) == 2 && f[0] == "module" {
			if p, err := strconv.Unquote(f[1]); err == nil {
				return p
			}
			return f[1]
		}
	}
	return ""
}

var errNoPackage = errors.New("the run holds no package, so it was cut short or never started")

// listFailed lists what the run on stdin failed, and says how much: exit 1 where it failed anything, or holds no package.
func listFailed(stdin io.Reader, stdout, stderr io.Writer) (int, string) {
	run, err := ReadRun(stdin)
	if err == nil && len(run.pkgs) == 0 {
		err = errNoPackage
	}
	if err != nil {
		fmt.Fprintf(stderr, "gatecheck: %v\n", err)
		return 1, refused
	}
	lines, tests, pkgs := run.Failed()
	if pkgs == 0 {
		return 0, "the run failed nothing"
	}
	for _, l := range lines {
		fmt.Fprintln(stdout, l)
	}
	return 1, fmt.Sprintf("the run failed %d %s in %d %s", tests, plural(tests, "test"), pkgs, plural(pkgs, "package"))
}

func plural(n int, word string) string {
	if n == 1 {
		return word
	}
	return word + "s"
}
