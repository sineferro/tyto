// SPDX-License-Identifier: BSD-3-Clause

// Command shard runs go test with the slow packages split across processes.
//
//	shard [-go PROGRAM] [-untagged-only TAG] [-race-needs-go] [-also PKG[=TEST,...]]... [-skip PKG]... [-json]
//	      [-times FILE [-record | -record-from FILE]] [-part K/N] [-shard PKG=K]... [-short PKG]... [PATTERN...]
//	      [-- GOTESTFLAGS...]
//
// Each -shard package is listed, its top-level tests are split into K sets balanced by the times recorded in the -times
// file, and the sets run as K go test processes. Every other package of the patterns (./... by default) runs in one more
// process, and each -short package that is not sharded in one of its own, with -short. The processes run at most as
// many at once as the machine has CPUs, the heaviest by the times file first, and a package runs in no more processes
// at once than that either. The merged run is go test -json with
// -json, or go test's own text without it, and a package's listed tests that did not run exactly once fail the run, so
// gatecheck reads it as it reads one run.
//
// With -untagged-only TAG only the tests that the build without the tag declares and the build with it does not are run,
// each package's by name, and a package with none is left out: the tests of the release build, which a run with the tag
// cannot reach. With -race-needs-go only the packages whose test binary holds a go statement of the module's own non-test
// code are run, and each whose path ends in /e2e must be named by -also or -skip: an end-to-end test builds most of the
// module whatever it is about, so its go statements say nothing. -also keeps a package whole in either narrowed run, and
// with -untagged-only PKG=TEST,... adds those tests of it, each checked to have run once. -skip leaves a package out.
// These narrow the run before any part is cut, so the parts still cover what is left exactly once.
//
// With -part K/N the run is only part K of N balanced parts: each sharded set of tests and each other package goes to
// exactly one part, weighed by the times file (an other package by its whole run, recorded as the test "."), so N
// machines each running one part run everything once.
//
// With -record the times file is rewritten from this run's sharded packages and the whole-run time of the others; with
// -record-from FILE it is rewritten the same way from a run already made, the go test -json in FILE, and nothing runs.
// A run with -times and no -record names on standard error the packages the file has no such time for, which no plan can
// balance. A plan changes only when the times or a package's tests do, which keeps go test's cache valid between runs.
//
// Exit codes: 0 every process passed and every listed test ran once; 1 a test failed or the cover did not hold;
// 2 usage, or a package that cannot be listed.
package main

import (
	"bufio"
	"cmp"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// split is a -shard flag's package and the number of processes it runs in.
type split struct {
	pkg string
	k   int
}

type splits []split

func (s *splits) String() string { return fmt.Sprint(*s) }

func (s *splits) Set(v string) error {
	pkg, n, ok := strings.Cut(v, "=")
	k, err := strconv.Atoi(n)
	if !ok || pkg == "" || err != nil || k < 1 {
		return fmt.Errorf("%q is not PACKAGE=COUNT", v)
	}
	*s = append(*s, split{pkg, k})
	return nil
}

// extra is an -also flag's package and the tests of it to run; nil runs the whole package.
type extra struct {
	pkg   string
	tests []string
}

type extras []extra

func (e *extras) String() string { return fmt.Sprint(*e) }

func (e *extras) Set(v string) error {
	pkg, names, named := strings.Cut(v, "=")
	x := extra{pkg: pkg}
	if named {
		x.tests = strings.Split(names, ",")
	}
	if pkg == "" || slices.Contains(x.tests, "") {
		return fmt.Errorf("%q is not PACKAGE, or PACKAGE= and tests separated by commas", v)
	}
	*e = append(*e, x)
	return nil
}

// pkgs is a repeated flag's packages.
type pkgs []string

func (p *pkgs) String() string { return fmt.Sprint(*p) }

func (p *pkgs) Set(v string) error {
	*p = append(*p, v)
	return nil
}

// part is a -part flag's K of N, counted from 1.
type part struct{ k, n int }

func (p *part) String() string { return fmt.Sprintf("%d/%d", p.k, p.n) }

func (p *part) Set(v string) error {
	ks, ns, ok := strings.Cut(v, "/")
	k, kerr := strconv.Atoi(ks)
	n, nerr := strconv.Atoi(ns)
	if !ok || kerr != nil || nerr != nil || k < 1 || k > n {
		return fmt.Errorf("%q is not K/N with 1 <= K <= N", v)
	}
	*p = part{k, n}
	return nil
}

func run(args []string, stdout, stderr io.Writer) int {
	var shards splits
	var short, skip pkgs
	var also extras
	var only part
	var flags []string
	if i := slices.Index(args, "--"); i >= 0 {
		args, flags = args[:i], args[i+1:]
	}
	fs := flag.NewFlagSet("shard", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "write the merged run as go test -json")
	jsonOut := fs.String("json-out", "", "also write the merged run as go test -json to this file")
	times := fs.String("times", "", "the file of recorded test times")
	record := fs.Bool("record", false, "rewrite the times file from this run")
	recordFrom := fs.String("record-from", "", "rewrite the times file from this go test -json run, and run nothing")
	goBin := fs.String("go", "go", "the go command to run")
	fs.Var(&only, "part", "K/N: run only part K of N balanced parts of the whole run")
	fs.Var(&shards, "shard", "PACKAGE=COUNT: split a package's tests into COUNT processes")
	untagged := fs.String("untagged-only", "", "TAG: run only the tests that exist only without the tag")
	needsGo := fs.Bool("race-needs-go", false,
		"run only the packages whose test binary has a go statement of this module's code; -also or -skip names each e2e one")
	fs.Var(&also, "also", "PACKAGE[=TEST,...]: keep a package, or add those tests of it, in a narrowed run")
	fs.Var(&skip, "skip", "PACKAGE: leave a package out of the run")
	fs.Var(&short, "short", "PACKAGE: run a package's tests with -short")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *asJSON && *jsonOut != "" {
		fmt.Fprintln(stderr, "shard: -json-out is for a run printed as text, not -json")
		return 2
	}
	if (*record || *recordFrom != "") && *times == "" {
		fmt.Fprintln(stderr, "shard: -record and -record-from need -times")
		return 2
	}
	if *record && *recordFrom != "" {
		fmt.Fprintln(stderr, "shard: -record records this run, -record-from another: not both")
		return 2
	}
	if len(also) > 0 && *untagged == "" && !*needsGo {
		fmt.Fprintln(stderr, "shard: -also needs -untagged-only or -race-needs-go")
		return 2
	}
	if *untagged == "" && slices.ContainsFunc(also, func(x extra) bool { return x.tests != nil }) {
		fmt.Fprintln(stderr, "shard: -also PACKAGE=TEST,... needs -untagged-only")
		return 2
	}
	if *record && *untagged != "" {
		fmt.Fprintln(stderr, "shard: -record needs every test, not -untagged-only")
		return 2
	}
	if *record && only.n > 0 {
		fmt.Fprintln(stderr, "shard: -record needs the whole run, not a -part")
		return 2
	}
	patterns := fs.Args()
	if len(patterns) == 0 {
		patterns = []string{"./..."}
	}
	if err := checkFlags(flags); err != nil {
		fmt.Fprintf(stderr, "shard: %v\n", err)
		return 2
	}
	recorded := map[string]map[string]float64{}
	if *times != "" {
		f, err := os.Open(*times)
		if err == nil {
			recorded, err = ParseTimes(f)
			f.Close()
		}
		if err != nil && (!*record && *recordFrom == "" || !errors.Is(err, os.ErrNotExist)) {
			fmt.Fprintf(stderr, "shard: %v\n", err)
			return 2
		}
	}
	// More processes than CPUs only slow each other: every one already runs its tests in parallel.
	r := &runner{goBin: *goBin, flags: flags, stderr: &lockedWriter{w: stderr}, whole: map[string]float64{},
		slots: min(runtime.NumCPU(), runtime.GOMAXPROCS(0))}
	if *recordFrom != "" {
		if err := r.recordFrom(*recordFrom, shards, recorded); err != nil {
			fmt.Fprintf(stderr, "shard: %v\n", err)
			return 2
		}
		if err := os.WriteFile(*times, []byte(FormatTimes(recorded)), 0o600); err != nil {
			fmt.Fprintf(stderr, "shard: %v\n", err)
			return 1
		}
		return 0
	}
	if *asJSON {
		r.out = &jsonSink{w: stdout}
	} else {
		r.out = &textSink{w: stdout, bufs: map[string][]string{}}
	}
	if *jsonOut != "" {
		f, err := os.Create(*jsonOut)
		if err != nil {
			fmt.Fprintf(stderr, "shard: %v\n", err)
			return 2
		}
		defer f.Close()
		r.out = sinks{r.out, &jsonSink{w: f}}
	}
	if err := r.plan(patterns, shards, short, &only, recorded, scope{*untagged, *needsGo, skip, also}); err != nil {
		fmt.Fprintf(stderr, "shard: %v\n", err)
		return 2
	}
	if len(r.untimed) > 0 && *times != "" && !*record {
		fmt.Fprintf(stderr, "shard: no recorded time, so weighed by a guess, for %s\n", strings.Join(r.untimed, " "))
	}
	ok := r.run()
	if *record && ok {
		for pkg, e := range r.whole {
			recorded[pkg] = map[string]float64{".": e}
		}
		for pkg, st := range r.states {
			recorded[pkg] = st.elapsed
		}
		if err := os.WriteFile(*times, []byte(FormatTimes(recorded)), 0o600); err != nil {
			fmt.Fprintf(stderr, "shard: %v\n", err)
			return 1
		}
	}
	if !ok {
		return 1
	}
	return 0
}

// checkFlags refuses the go test flags the merge cannot honour: it picks each process's tests and reads its events.
func checkFlags(flags []string) error {
	for i, f := range flags {
		name, value, hasValue := strings.Cut(strings.TrimLeft(f, "-"), "=")
		if !hasValue && name == "count" && i+1 < len(flags) {
			value = flags[i+1]
		}
		switch {
		case name == "run" || name == "json" || name == "list" || name == "fuzz" || name == "bench":
			return fmt.Errorf("-%s is not allowed", name)
		case name == "count" && value != "1":
			return errors.New("-count other than 1 is not allowed")
		}
	}
	return nil
}

// job is one go test process of the run: a shard of a package, or packages that are not sharded.
type job struct {
	args []string
	st   *state // nil for packages that are not sharded
	w    float64
}

type runner struct {
	goBin  string
	flags  []string
	stderr io.Writer
	out    sink
	jobs   []job
	states map[string]*state
	whole  map[string]float64 // the run time of each package that is not sharded
	slots  int                // the most jobs that run at once
	// untimed is the packages of the whole run, every part's, whose recorded times are missing, or are not of the kind
	// its plan weighs: by test where it is sharded, else of the whole package.
	untimed []string
	runs    func(job) bool // runs a job; runJob when nil
	mu      sync.Mutex
}

func (r *runner) command(args ...string) *exec.Cmd {
	cmd := exec.Command(r.goBin, args...)
	cmd.Stderr = r.stderr
	return cmd
}

// listing is the command that lists a package's tests. The test binary runs only to list, so what a run's variables
// would switch on is cleared.
func (r *runner) listing(pkg string) *exec.Cmd {
	cmd := r.command(append(append([]string{"test"}, r.flags...), "-list", ".*", pkg)...)
	cmd.Env = slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "TYTO_") })
	return cmd
}

// buildFlags are the flags a list must be given too: the tags choose which packages and tests there are.
func (r *runner) buildFlags() (out []string) {
	for i, f := range r.flags {
		switch {
		case strings.HasPrefix(f, "-tags="):
			out = append(out, f)
		case f == "-tags" && i+1 < len(r.flags):
			out = append(out, f, r.flags[i+1])
		}
	}
	return out
}

func (r *runner) importPaths(patterns ...string) ([]string, error) {
	args := append([]string{"list", "-f", "{{.ImportPath}}"}, r.buildFlags()...)
	out, err := r.command(append(args, patterns...)...).Output()
	if err != nil {
		return nil, fmt.Errorf("go list %s failed", strings.Join(patterns, " "))
	}
	return strings.Fields(string(out)), nil
}

// scope narrows the packages of a run to those it can find something in.
type scope struct {
	untaggedOnly string // only the tests that exist only without this tag
	needsGo      bool   // only the packages whose test binary starts goroutines, each end-to-end one named below
	skip         pkgs   // never these
	also         extras // these whole, or these tests of them, whatever the two above leave out
}

// narrow returns the packages left, and with untaggedOnly the tests to run of each, nil without it, but for the
// packages that run whole, which whole names.
func (r *runner) narrow(all, patterns []string, sc scope) (left []string, tests map[string][]string, whole map[string]bool,
	err error) {
	for _, p := range sc.skip {
		paths, err := r.importPaths(p)
		if err != nil || len(paths) != 1 {
			return nil, nil, nil, fmt.Errorf("%s is not one package", p)
		}
		all = slices.DeleteFunc(all, func(q string) bool { return q == paths[0] })
	}
	named := map[string][]string{}
	whole = map[string]bool{}
	for _, x := range sc.also {
		paths, err := r.importPaths(x.pkg)
		if err != nil || len(paths) != 1 || !slices.Contains(all, paths[0]) {
			return nil, nil, nil, fmt.Errorf("%s is not one package of the run", x.pkg)
		}
		if x.tests == nil {
			whole[paths[0]] = true
		}
		named[paths[0]] = append(named[paths[0]], x.tests...)
	}
	left = all
	if sc.untaggedOnly != "" {
		if tests, err = r.untaggedOnly(all, patterns, sc.untaggedOnly); err != nil {
			return nil, nil, nil, err
		}
		for pkg, names := range named {
			tests[pkg] = append(tests[pkg], names...)
			slices.Sort(tests[pkg])
			tests[pkg] = slices.Compact(tests[pkg])
		}
	}
	if sc.needsGo {
		unnamed := slices.DeleteFunc(slices.Clone(all), func(p string) bool { return whole[p] || !strings.HasSuffix(p, "/e2e") })
		if len(unnamed) > 0 {
			return nil, nil, nil, fmt.Errorf("in neither -also nor -skip: %s; add each to RACEALSO in the Makefile if its tests "+
				"exercise concurrency, or else to RACESKIP, with the reason", strings.Join(unnamed, " "))
		}
		if left, err = r.startsGoroutines(all, patterns); err != nil {
			return nil, nil, nil, err
		}
		left = slices.DeleteFunc(slices.Clone(all), func(p string) bool { return !whole[p] && !slices.Contains(left, p) })
	}
	return left, tests, whole, nil
}

// item is what one go test process runs, and what its part weighs: a sharded package's set of tests, or one package whole.
type item struct {
	w   float64
	key string
	pkg string
	set []string // nil for a package run whole
}

// partition splits items into n parts of about the same weight, heaviest first onto the lightest part, the one with
// fewer items of two as light. It depends on the weights and keys, not on the order of items, so a part keeps its work
// from one run to the next.
func partition(items []item, n int) [][]item {
	sorted := slices.Clone(items)
	slices.SortFunc(sorted, func(a, b item) int {
		if a.w != b.w {
			if a.w > b.w {
				return -1
			}
			return 1
		}
		return strings.Compare(a.key, b.key)
	})
	parts := make([][]item, n)
	load := make([]float64, n)
	for _, it := range sorted {
		lightest := 0
		for i := range load {
			if load[i] < load[lightest] || load[i] == load[lightest] && len(parts[i]) < len(parts[lightest]) {
				lightest = i
			}
		}
		parts[lightest] = append(parts[lightest], it)
		load[lightest] += it.w
	}
	return parts
}

// plan lists the sharded packages, splits their tests and sets up the jobs, of one part when only names one, the
// heaviest first.
func (r *runner) plan(patterns []string, shards splits, short pkgs, only *part, recorded map[string]map[string]float64,
	sc scope) error {
	all, err := r.importPaths(patterns...)
	if err != nil {
		return err
	}
	all, selected, whole, err := r.narrow(all, patterns, sc)
	if err != nil {
		return err
	}
	// A package runs by name when the run is narrowed to named tests and it is not kept whole.
	byName := func(pkg string) bool { return selected != nil && !whole[pkg] }
	shorts := map[string]bool{}
	for _, p := range short {
		paths, err := r.importPaths(p)
		if err != nil || len(paths) != 1 {
			return fmt.Errorf("%s is not one package", p)
		}
		shorts[paths[0]] = true
	}
	flagsFor := func(pkg string) []string {
		f := append([]string{"test", "-json"}, r.flags...)
		if shorts[pkg] {
			f = append(f, "-short")
		}
		return f
	}
	rest := slices.Clone(all)
	var items []item
	addSets := func(pkg string, names []string, k int) {
		for _, set := range Plan(names, recorded[pkg], k) {
			var w float64
			for _, n := range set {
				w += recorded[pkg][n]
			}
			items = append(items, item{w, pkg + " " + slices.Min(set), pkg, set})
		}
	}
	ks := map[string]int{}
	for _, sh := range shards {
		paths, err := r.importPaths(sh.pkg)
		if err != nil || len(paths) != 1 {
			return fmt.Errorf("%s is not one package", sh.pkg)
		}
		pkg := paths[0]
		if !slices.Contains(all, pkg) {
			continue
		}
		ks[pkg] = sh.k
		if byName(pkg) {
			continue
		}
		rest = slices.DeleteFunc(rest, func(p string) bool { return p == pkg })
		out, err := r.listing(pkg).Output()
		if err != nil {
			_, _ = r.stderr.Write(out)
			return fmt.Errorf("go test -list %s failed", pkg)
		}
		var names []string
		for _, l := range strings.Split(string(out), "\n") {
			if strings.HasPrefix(l, "Test") || strings.HasPrefix(l, "Fuzz") || strings.HasPrefix(l, "Example") {
				names = append(names, l)
			}
		}
		if len(names) == 0 {
			rest = append(rest, pkg)
			continue
		}
		addSets(pkg, names, sh.k)
	}
	// The selected tests run by name, sharded or not, so that each is checked to have run once; a package with none has
	// no set and does not run.
	for _, pkg := range slices.DeleteFunc(slices.Clone(all), func(p string) bool { return !byName(p) }) {
		addSets(pkg, selected[pkg], max(ks[pkg], 1))
	}
	rest = slices.DeleteFunc(rest, byName)
	items = append(items, wholeItems(rest, recorded)...)
	for _, it := range items {
		_, whole := recorded[it.pkg]["."]
		if !byName(it.pkg) && (len(recorded[it.pkg]) == 0 || whole != (it.set == nil)) {
			r.untimed = append(r.untimed, it.pkg)
		}
	}
	slices.Sort(r.untimed)
	r.untimed = slices.Compact(r.untimed)
	if only.n > 0 {
		items = partition(items, only.n)[only.k-1]
	}
	// The sets are cut by the counts the flags give, so that every part, on whatever machine, cuts the same; only then
	// are a package's sets of this part joined down to the slots, as more of its processes than slots buy no time.
	items = joined(items, r.slots)
	r.states = map[string]*state{}
	listed := map[string][]string{}
	var plain []string
	var plainW float64
	for _, it := range items {
		switch {
		case it.set == nil && shorts[it.pkg]:
			r.jobs = append(r.jobs, job{append(flagsFor(it.pkg), it.pkg), nil, it.w})
			continue
		case it.set == nil:
			plain = append(plain, it.pkg)
			plainW += it.w
			continue
		}
		listed[it.pkg] = append(listed[it.pkg], it.set...)
		args := append(flagsFor(it.pkg), "-run", Pattern(it.set), it.pkg)
		if r.states[it.pkg] == nil {
			r.states[it.pkg] = newState(it.pkg, nil)
		}
		r.jobs = append(r.jobs, job{args, r.states[it.pkg], it.w})
	}
	for pkg, names := range listed {
		r.states[pkg].listed = names
	}
	if len(plain) > 0 {
		slices.Sort(plain)
		r.jobs = append(r.jobs, job{append(append([]string{"test", "-json"}, r.flags...), plain...), nil, plainW})
	}
	slices.SortStableFunc(r.jobs, func(a, b job) int { return cmp.Compare(b.w, a.w) })
	return nil
}

// recordFrom folds into recorded the times of the go test -json run in file, the shards' packages by their tests.
func (r *runner) recordFrom(file string, shards splits, recorded map[string]map[string]float64) error {
	sharded := map[string]bool{}
	for _, sh := range shards {
		paths, err := r.importPaths(sh.pkg)
		if err != nil || len(paths) != 1 {
			return fmt.Errorf("%s is not one package", sh.pkg)
		}
		sharded[paths[0]] = true
	}
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	times, err := TimesFrom(f, sharded)
	if err != nil {
		return fmt.Errorf("%s: %w", file, err)
	}
	maps.Copy(recorded, times)
	return nil
}

// joined joins each package's sets in items down to at most slots, balanced by weight; slots 0 joins none.
func joined(items []item, slots int) []item {
	if slots < 1 {
		return items
	}
	sets := map[string][]item{}
	var out []item
	for _, it := range items {
		if it.set == nil {
			out = append(out, it)
			continue
		}
		sets[it.pkg] = append(sets[it.pkg], it)
	}
	for _, pkg := range slices.Sorted(maps.Keys(sets)) {
		for _, part := range partition(sets[pkg], min(slots, len(sets[pkg]))) {
			one := item{pkg: pkg, key: part[0].key}
			for _, it := range part {
				one.w += it.w
				one.set = append(one.set, it.set...)
				one.key = min(one.key, it.key)
			}
			out = append(out, one)
		}
	}
	return out
}

// wholeItems weighs each package by its recorded whole run, an unrecorded one at the median of the others or 1.
func wholeItems(pkgs []string, recorded map[string]map[string]float64) []item {
	var known []float64
	for _, p := range pkgs {
		if w, ok := recorded[p]["."]; ok {
			known = append(known, w)
		}
	}
	unknown := 1.0
	if len(known) > 0 {
		slices.Sort(known)
		unknown = known[len(known)/2]
	}
	items := make([]item, len(pkgs))
	for i, p := range pkgs {
		w, ok := recorded[p]["."]
		if !ok {
			w = unknown
		}
		items[i] = item{w, p, p, nil}
	}
	return items
}

// run runs the jobs in order, at most r.slots at once, and says whether all passed and every sharded package's tests ran
// once.
func (r *runner) run() bool {
	runs := r.runs
	if runs == nil {
		runs = r.runJob
	}
	var wg sync.WaitGroup
	var bad bool
	slot := make(chan struct{}, max(r.slots, 1))
	for _, j := range r.jobs {
		slot <- struct{}{}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-slot }()
			if !runs(j) {
				r.mu.Lock()
				bad = true
				r.mu.Unlock()
			}
		}()
	}
	wg.Wait()
	for _, st := range r.states {
		for _, p := range st.finish(r.out) {
			fmt.Fprintln(r.stderr, "shard:", p)
			bad = true
		}
	}
	return !bad
}

func (r *runner) runJob(j job) bool {
	cmd := r.command(j.args...)
	pipe, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		return false
	}
	br := bufio.NewReaderSize(pipe, 1<<20)
	ok := true
	for {
		line, rerr := br.ReadBytes('\n')
		if len(strings.TrimSpace(string(line))) > 0 {
			r.mu.Lock()
			if j.st != nil {
				ok = j.st.handle(line, r.out) == nil && ok
			} else {
				var ev event
				if json.Unmarshal(line, &ev) != nil {
					ok = false
				} else {
					if ev.Test == "" && ev.Action == "pass" && ev.Package != "" {
						r.whole[ev.Package] = ev.Elapsed
					}
					r.out.emit(ev, line)
				}
			}
			r.mu.Unlock()
		}
		if rerr != nil {
			break
		}
	}
	if cmd.Wait() != nil {
		ok = false
		if j.st != nil {
			r.mu.Lock()
			j.st.failed = true
			r.mu.Unlock()
		}
	}
	return ok
}

// lockedWriter keeps the concurrent go processes' standard errors from interleaving mid-write, or racing on a buffer.
type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}
