// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"bytes"
	"encoding/json"
	"go/build"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
)

// testdata is the fixtures' directory, found before any test changes directory.
var testdata, _ = filepath.Abs("testdata")

func shardRun(t *testing.T, args ...string) (code int, out, errs string) {
	t.Helper()
	t.Chdir(filepath.Join(testdata, "mod"))
	var o, e bytes.Buffer
	code = run(args, &o, &e)
	return code, o.String(), e.String()
}

func results(t *testing.T, out string) map[string]int {
	t.Helper()
	got := map[string]int{}
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		var ev event
		if err := json.Unmarshal([]byte(l), &ev); err != nil {
			t.Fatalf("line %q: %v", l, err)
		}
		if ev.Test != "" && !strings.Contains(ev.Test, "/") &&
			(ev.Action == "pass" || ev.Action == "fail" || ev.Action == "skip") {
			got[ev.Package[strings.LastIndex(ev.Package, "/")+1:]+"."+ev.Test+"="+ev.Action]++
		}
	}
	return got
}

func TestRunShardsAPackage(t *testing.T) {
	code, out, errs := shardRun(t, "-json", "-shard", "./a=3", "./a/...", "--")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	got := results(t, out)
	for _, want := range []string{"a.TestOne=pass", "a.TestTwo=pass", "a.TestThree=pass", "a.TestThreeMore=pass",
		"a.TestSkipped=skip"} {
		if got[want] != 1 {
			t.Errorf("%s seen %d times in %v", want, got[want], got)
		}
	}
}

func TestRunFailsOnAFailingTest(t *testing.T) {
	code, out, _ := shardRun(t, "-json", "-shard", "./b=2", "./b", "--")
	if code != 1 {
		t.Errorf("exit %d, want 1", code)
	}
	if got := results(t, out); got["b.TestBroken=fail"] != 1 || got["b.TestFine=pass"] != 1 {
		t.Errorf("results %v", got)
	}
}

func TestRunMixesShardedAndPlainPackages(t *testing.T) {
	code, out, errs := shardRun(t, "-json", "-shard", "./a=2", "./a", "./c", "--")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	if !strings.Contains(out, `"Package":"fixture/c"`) || results(t, out)["a.TestOne=pass"] != 1 {
		t.Errorf("a package left out of %s", out)
	}
}

func TestRunRefusesFlagsItOwns(t *testing.T) {
	for _, flag := range []string{"-run=TestOne", "-json", "-list=.", "-count=2", "-fuzz=FuzzX", "-bench=."} {
		if code, _, errs := shardRun(t, "-shard", "./a=2", "./a", "--", flag); code != 2 || errs == "" {
			t.Errorf("%s: exit %d, stderr %q, want 2 and a reason", flag, code, errs)
		}
	}
	if code, _, errs := shardRun(t, "-shard", "./a=2", "./a", "--", "-count=1"); code != 0 {
		t.Errorf("-count=1 refused: %s", errs)
	}
	if code, _, _ := shardRun(t, "-shard", "./a", "./a", "--"); code != 2 {
		t.Errorf("a shard with no count: exit %d, want 2", code)
	}
}

// A run can keep its events for later while it prints what go test prints, so that a CI job keeps every test's time
// and its log stays readable.
func TestRunKeepsTheEventsInAFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), "run.json")
	code, out, errs := shardRun(t, "-json-out", file, "-shard", "./b=2", "./b", "--")
	if code != 1 {
		t.Fatalf("exit %d, want 1: %s", code, errs)
	}
	if !strings.Contains(out, "TestBroken") || strings.Contains(out, `"Action"`) {
		t.Errorf("the printed run is not go test's text: %q", out)
	}
	kept, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if got := results(t, string(kept)); got["b.TestBroken=fail"] != 1 || got["b.TestFine=pass"] != 1 {
		t.Errorf("the kept events hold %v", got)
	}
	if code, _, _ := shardRun(t, "-json", "-json-out", file, "./b", "--"); code != 2 {
		t.Errorf("-json with -json-out: exit %d, want 2", code)
	}
}

func TestRunRecordsTimes(t *testing.T) {
	file := filepath.Join(t.TempDir(), "times")
	if code, _, errs := shardRun(t, "-json", "-record", "-times", file, "-shard", "./a=2", "./a", "--"); code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	f, err := os.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	times, err := ParseTimes(f)
	if err != nil || len(times["fixture/a"]) != 5 {
		t.Errorf("recorded %v, %v; want the package's five tests", times, err)
	}
	missing := filepath.Join(t.TempDir(), "none")
	if code, _, _ := shardRun(t, "-json", "-times", missing, "-shard", "./a=2", "./a", "--"); code != 2 {
		t.Errorf("a times file that is not there: exit %d, want 2", code)
	}
}

func TestRunRecordsNothingFromAFailedRun(t *testing.T) {
	file := filepath.Join(t.TempDir(), "times")
	if code, _, _ := shardRun(t, "-json", "-record", "-times", file, "-shard", "./b=2", "./b", "--"); code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	if _, err := os.Stat(file); err == nil {
		t.Error("a failed run wrote times")
	}
}

func TestRunTakesGoFlagsAfterTheDashes(t *testing.T) {
	// With no pattern the run is every package, so the fixture's broken one fails it.
	code, out, errs := shardRun(t, "-json", "-shard", "./a=2", "--", "-count=1")
	if got := results(t, out); code != 1 || got["a.TestOne=pass"] != 1 || got["b.TestBroken=fail"] != 1 {
		t.Errorf("exit %d, results %v: %s", code, got, errs)
	}
}

func TestRunFindsTheTestsExamplesToo(t *testing.T) {
	code, out, _ := shardRun(t, "-json", "-shard", "./d=2", "./d", "--")
	got := results(t, out)
	if code != 1 || got["d.Example_broken=fail"] != 1 || got["d.Example=pass"] != 1 || got["d.TestFine=pass"] != 1 {
		t.Errorf("exit %d, results %v: an example was dropped or its failure missed", code, got)
	}
}

func TestRunsInSeveralProcesses(t *testing.T) {
	_, out, _ := shardRun(t, "-json", "-shard", "./a=3", "./a", "--")
	pids := map[string]bool{}
	for _, l := range strings.Split(out, "\n") {
		var ev event
		if json.Unmarshal([]byte(l), &ev) == nil && strings.Contains(ev.Output, "pid=") {
			pids[strings.TrimSpace(ev.Output)] = true
		}
	}
	if len(pids) < 2 {
		t.Errorf("the tests ran in %d processes, want several: %v", len(pids), pids)
	}
}

func TestRunAcceptsCountAsTwoArguments(t *testing.T) {
	if code, _, errs := shardRun(t, "-shard", "./a=2", "./a", "--", "-count", "1"); code != 0 {
		t.Errorf("-count 1: exit %d: %s", code, errs)
	}
	if code, _, _ := shardRun(t, "-shard", "./a=2", "./a", "--", "-count", "2"); code != 2 {
		t.Errorf("-count 2: exit %d, want 2", code)
	}
}

func TestRunRecordNeedsTimes(t *testing.T) {
	if code, _, errs := shardRun(t, "-record", "-shard", "./a=2", "./a", "--"); code != 2 || !strings.Contains(errs, "-times") {
		t.Errorf("exit %d, stderr %q, want 2 and a mention of -times", code, errs)
	}
}

func TestRunShowsWhyAPackageCannotBeListed(t *testing.T) {
	t.Chdir(filepath.Join(testdata, "broken"))
	var o, e bytes.Buffer
	code := run([]string{"-shard", "./x=2", "./x", "--"}, &o, &e)
	if code != 2 || !strings.Contains(e.String(), "undefinedName") {
		t.Errorf("exit %d, stderr %q, want 2 and the compile error", code, e.String())
	}
}

func TestRunListsWithoutTheRunVariables(t *testing.T) {
	t.Setenv("TYTO_TEST_SHARDFX", "1")
	code, out, errs := shardRun(t, "-json", "-shard", "./e=2", "./e", "--")
	if code != 1 {
		t.Errorf("exit %d, want 1: the run, not the listing, sees the variable: %s", code, errs)
	}
	if strings.Contains(errs, "cannot be listed") || strings.Contains(errs, "-list") {
		t.Errorf("the listing saw the variable: %s %s", errs, out)
	}
}

func TestRunUsesTheGoItIsGiven(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "used")
	script := filepath.Join(t.TempDir(), "gowrap")
	body := "#!/bin/sh\necho used >> " + marker + "\nexec go \"$@\"\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	if code, _, errs := shardRun(t, "-json", "-go", script, "-shard", "./a=2", "./a", "--"); code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Errorf("the given go was never run: %v", err)
	}
	if code, _, _ := shardRun(t, "-json", "-go", "/nonexistent/go", "-shard", "./a=2", "./a", "--"); code != 2 {
		t.Errorf("a go that is not there: exit %d, want 2", code)
	}
}

func TestPartsRunEveryTestOnce(t *testing.T) {
	for n := 1; n <= 5; n++ {
		seen := map[string]int{}
		for k := 1; k <= n; k++ {
			part := strings.Join([]string{string(rune('0' + k)), string(rune('0' + n))}, "/")
			code, out, errs := shardRun(t, "-json", "-part", part, "-shard", "./a=3", "-short", "./f", "./a", "./c", "./f", "--")
			if code != 0 {
				t.Fatalf("part %s: exit %d: %s", part, code, errs)
			}
			if out == "" {
				continue
			}
			for name, c := range results(t, out) {
				seen[name] += c
			}
			if k == 1 && n == 1 && seen["a.TestOne=pass"] != 1 {
				t.Fatalf("the one part ran %v", seen)
			}
		}
		for _, want := range []string{"a.TestOne=pass", "a.TestTwo=pass", "a.TestThree=pass", "a.TestThreeMore=pass",
			"a.TestSkipped=skip", "f.TestOnly=pass"} {
			if seen[want] != 1 {
				t.Errorf("n=%d: %s ran %d times over the parts, want once", n, want, seen[want])
			}
		}
	}
}

func TestPartIsRefusedWhenMalformedOrRecorded(t *testing.T) {
	for _, bad := range []string{"0/4", "5/4", "1", "a/b", "1/0", "-1/2"} {
		if code, _, errs := shardRun(t, "-part", bad, "./a", "--"); code != 2 || errs == "" {
			t.Errorf("-part %s: exit %d, stderr %q, want 2 and a reason", bad, code, errs)
		}
	}
	file := filepath.Join(t.TempDir(), "times")
	if code, _, _ := shardRun(t, "-record", "-times", file, "-part", "1/2", "./a", "--"); code != 2 {
		t.Errorf("-record with -part: exit %d, want 2", code)
	}
}

func TestRunRecordsThePackagesThatAreNotShardedToo(t *testing.T) {
	file := filepath.Join(t.TempDir(), "times")
	if code, _, errs := shardRun(t, "-json", "-record", "-times", file, "-shard", "./a=2", "./a", "./f", "--"); code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	f, err := os.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	times, err := ParseTimes(f)
	if _, ok := times["fixture/f"]["."]; err != nil || !ok || len(times["fixture/a"]) != 5 {
		t.Errorf("recorded %v, %v; want the whole run of f and the five tests of a", times, err)
	}
}

func TestShortPackages(t *testing.T) {
	for _, c := range []struct {
		name string
		args []string
		want []string
	}{
		{"a package named runs with -short, the others without", []string{"-short", "./g", "./f", "./g"},
			[]string{"g.TestLong=skip", "g.TestQuick=pass", "f.TestOnly=pass"}},
		{"a sharded package named runs with -short in every shard", []string{"-short", "./g", "-shard", "./g=2", "./g"},
			[]string{"g.TestLong=skip", "g.TestQuick=pass"}},
		{"a package not named runs without -short", []string{"-short", "./f", "./f", "./g"},
			[]string{"g.TestLong=pass", "g.TestQuick=pass", "f.TestOnly=pass"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			code, out, errs := shardRun(t, append(append([]string{"-json"}, c.args...), "--")...)
			got := results(t, out)
			if code != 0 || len(got) != len(c.want) {
				t.Fatalf("exit %d, results %v, want %v: %s", code, got, c.want, errs)
			}
			for _, w := range c.want {
				if got[w] != 1 {
					t.Errorf("%s seen %d times in %v", w, got[w], got)
				}
			}
		})
	}
	if code, _, errs := shardRun(t, "-short", "./nosuch", "./f", "--"); code != 2 || errs == "" {
		t.Errorf("-short of no package: exit %d, stderr %q, want 2 and a reason", code, errs)
	}
}

// heldJobs is a runner of n jobs that each count themselves started and then wait for a release, at most slots at once.
// free lets go every job still held, so that a failure ends the bubble rather than deadlocking it.
func heldJobs(n, slots int) (r *runner, started *atomic.Int32, release chan struct{}, free func()) {
	started, release = new(atomic.Int32), make(chan struct{})
	var all sync.Once
	free = func() { all.Do(func() { close(release) }) }
	r = &runner{stderr: io.Discard, slots: slots, jobs: make([]job, n), runs: func(job) bool {
		started.Add(1)
		<-release
		return true
	}}
	return r, started, release, free
}

func TestRunHoldsJobsToTheSlots(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, started, release, free := heldJobs(5, 2)
		defer free()
		done := make(chan bool, 1)
		go func() { done <- r.run() }()
		synctest.Wait()
		if n := started.Load(); n != 2 {
			t.Fatalf("%d jobs started with 2 slots, want 2", n)
		}
		release <- struct{}{}
		synctest.Wait()
		if n := started.Load(); n != 3 {
			t.Fatalf("%d jobs started once one of 2 ended, want 3", n)
		}
		for range 4 {
			release <- struct{}{}
		}
		if !<-done || started.Load() != 5 {
			t.Errorf("%d of 5 jobs ran", started.Load())
		}
	})
}

func TestRunStartsJobsTogetherUpToTheSlots(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, started, release, free := heldJobs(5, 8)
		defer free()
		done := make(chan bool, 1)
		go func() { done <- r.run() }()
		synctest.Wait()
		if n := started.Load(); n != 5 {
			t.Errorf("%d of 5 jobs started with 8 slots, want all at once", n)
		}
		for range 5 {
			release <- struct{}{}
		}
		<-done
	})
}

func TestPlanRunsTheHeaviestFirst(t *testing.T) {
	t.Chdir(filepath.Join(testdata, "mod"))
	r := &runner{goBin: "go", stderr: io.Discard}
	recorded := map[string]map[string]float64{
		"fixture/a": {"TestOne": 1, "TestTwo": 2, "TestThree": 3, "TestThreeMore": 4, "TestSkipped": 5},
		"fixture/c": {".": 30}, "fixture/f": {".": 1}, "fixture/g": {".": 20},
	}
	patterns := []string{"./a", "./c", "./f", "./g"}
	if err := r.plan(patterns, splits{{"./a", 2}}, pkgs{"./g"}, &part{}, recorded, scope{}); err != nil {
		t.Fatal(err)
	}
	var ws []float64
	for _, j := range r.jobs {
		ws = append(ws, j.w)
	}
	if want := []float64{31, 20, 8, 7}; !slices.Equal(ws, want) {
		t.Errorf("the jobs weigh %v in order, want %v: the heaviest first", ws, want)
	}
}

func ran(t *testing.T, args ...string) []string {
	t.Helper()
	code, out, errs := shardRun(t, append(append([]string{"-json"}, args...), "--")...)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	var pkgs []string
	for k := range results(t, out) {
		name, _, _ := strings.Cut(k, ".")
		pkgs = append(pkgs, name)
	}
	slices.Sort(pkgs)
	return pkgs
}

func runResults(t *testing.T, args ...string) map[string]int {
	t.Helper()
	code, out, errs := shardRun(t, append(append([]string{"-json"}, args...), "--")...)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	if out == "" { // a part with nothing to run
		return nil
	}
	return results(t, out)
}

// A run without the tag proves the release build, so it runs only the tests the tag leaves out of the build: the rest
// already ran with it. A package with none, though its build differs with the tag, is not run at all.
func TestUntaggedOnlyRunsTheTestsTheTagLeavesOut(t *testing.T) {
	want := map[string]int{"m.TestRelease=pass": 1, "m.FuzzRelease=pass": 1}
	for _, c := range []struct {
		name string
		args []string
	}{
		{"whole", nil},
		{"sharded", []string{"-shard", "./m=3", "-shard", "./f=2"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			args := append(append([]string{"-untagged-only", "testhooks"}, c.args...), "./f", "./h", "./m", "./n")
			if got := runResults(t, args...); !maps.Equal(got, want) {
				t.Errorf("ran %v, want %v", got, want)
			}
		})
	}
	if got := runResults(t, "./m"); got["m.TestPlain=pass"] != 1 || got["m.TestRelease=pass"] != 1 {
		t.Errorf("without -untagged-only ran %v, want every test", got)
	}
}

func TestUntaggedOnlyPartsRunEachSelectedTestOnce(t *testing.T) {
	got := map[string]int{}
	for _, p := range []string{"1/2", "2/2"} {
		for k, n := range runResults(t, "-untagged-only", "testhooks", "-part", p, "-shard", "./m=2", "./f", "./m") {
			got[k] += n
		}
	}
	if want := map[string]int{"m.TestRelease=pass": 1, "m.FuzzRelease=pass": 1}; !maps.Equal(got, want) {
		t.Errorf("the parts ran %v, want %v", got, want)
	}
}

func TestUntaggedOnlyIsNotRecorded(t *testing.T) {
	file := filepath.Join(t.TempDir(), "times")
	code, _, errs := shardRun(t, "-untagged-only", "testhooks", "-record", "-times", file, "./m", "--")
	if code != 2 || !strings.Contains(errs, "-untagged-only") {
		t.Errorf("exit %d, stderr %q, want 2 and a mention of -untagged-only", code, errs)
	}
}

// Which files a build takes is the build line's and the file name's to say, for the system the run is on.
func TestOnlyWithoutFollowsTheBuild(t *testing.T) {
	for _, c := range []struct {
		pkg, goos string
		want      []string
	}{
		{"m", "linux", []string{"FuzzRelease", "TestRelease"}},
		{"o", "linux", []string{"TestAndLinux", "TestNamedLinux"}},
		{"o", "darwin", []string{"TestNamedDarwin"}},
		{"n", "linux", nil},
		{"f", "linux", nil},
	} {
		ctxt := build.Default
		ctxt.GOOS = c.goos
		got, err := onlyWithout(ctxt, filepath.Join(testdata, "mod", c.pkg), "testhooks")
		if err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%s on %s: %v, %v; want %v", c.pkg, c.goos, got, err, c.want)
		}
	}
}

// The race detector sees only code that runs concurrently: a package whose test binary has no go statement of the
// module's, its own or a dependency's, has nothing for it.
func TestRaceNeedsGoKeepsThePackagesThatStartGoroutines(t *testing.T) {
	got := ran(t, "-race-needs-go", "./f", "./i", "./k", "./l")
	if want := []string{"k", "l"}; !slices.Equal(got, want) {
		t.Errorf("ran %v, want %v", got, want)
	}
}

// An end-to-end package builds most of the module, goroutines and all, whatever its tests are about, so a go statement
// alone does not say whether to race it: the run names it one way or the other, or does not start.
func TestRaceNeedsGoWantsAnEndToEndPackageNamed(t *testing.T) {
	code, out, errs := shardRun(t, "-race-needs-go", "./k", "./k/e2e", "--")
	if code != 2 || out != "" || !strings.Contains(errs, "fixture/k/e2e;") || !strings.Contains(errs, "RACEALSO") ||
		!strings.Contains(errs, "RACESKIP") {
		t.Errorf("a package not named: exit %d, stdout %q, stderr %q; want 2, the package and both lists", code, out, errs)
	}
	for flag, want := range map[string][]string{"-also": {"e2e", "k"}, "-skip": {"k"}} {
		if got := ran(t, "-race-needs-go", flag, "./k/e2e", "./k", "./k/e2e"); !slices.Equal(got, want) {
			t.Errorf("named by %s ran %v, want %v", flag, got, want)
		}
	}
}

func TestSkipLeavesAPackageOut(t *testing.T) {
	if got, want := ran(t, "-skip", "./k", "./f", "./k", "./l"), []string{"f", "l"}; !slices.Equal(got, want) {
		t.Errorf("ran %v, want %v", got, want)
	}
	if code, _, _ := shardRun(t, "-skip", "./nosuch", "./f", "--"); code != 2 {
		t.Errorf("-skip of no package: exit %d, want 2", code)
	}
}

// A narrowed run can still name what it needs beside what it finds: a package whole, or tests of it by name, each
// checked to have run once.
func TestAlsoKeepsWhatANarrowedRunWouldDrop(t *testing.T) {
	for _, c := range []struct {
		name string
		args []string
		want map[string]int
	}{
		{"a package whole, beside the release tests", []string{"-untagged-only", "testhooks", "-also", "./f", "./f", "./m"},
			map[string]int{"m.TestRelease=pass": 1, "m.FuzzRelease=pass": 1, "f.TestOnly=pass": 1}},
		{"tests by name, sharded", []string{"-untagged-only", "testhooks", "-shard", "./a=2", "-also", "./a=TestOne,TestTwo",
			"-also", "./m=TestPlain", "./a", "./m"},
			map[string]int{"m.TestRelease=pass": 1, "m.FuzzRelease=pass": 1, "m.TestPlain=pass": 1, "a.TestOne=pass": 1,
				"a.TestTwo=pass": 1}},
		{"a package with no goroutine, under the race selection", []string{"-race-needs-go", "-also", "./f", "./f", "./i",
			"./k"}, map[string]int{"f.TestOnly=pass": 1, "k.TestIt=pass": 1}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := runResults(t, c.args...); !maps.Equal(got, c.want) {
				t.Errorf("ran %v, want %v", got, c.want)
			}
		})
	}
	code, _, errs := shardRun(t, "-json", "-untagged-only", "testhooks", "-also", "./a=TestGone", "./a", "--")
	if code != 1 || !strings.Contains(errs, "TestGone ran 0 times") {
		t.Errorf("a named test that is not there: exit %d, stderr %q; want 1 and the name", code, errs)
	}
	for _, args := range [][]string{
		{"-also", "./f", "./f"},
		{"-race-needs-go", "-also", "./f=TestOnly", "./f"},
		{"-untagged-only", "testhooks", "-also", "./f=", "./f"},
		{"-untagged-only", "testhooks", "-also", "./f", "./m"},
		{"-untagged-only", "testhooks", "-skip", "./f", "-also", "./f", "./f", "./m"},
	} {
		if code, _, errs := shardRun(t, append(args, "--")...); code != 2 || errs == "" {
			t.Errorf("%q: exit %d, stderr %q, want 2 and a reason", args, code, errs)
		}
	}
}

// A package runs in no more processes at once than there are slots, but every part cuts its sets alike, whatever
// the machine it runs on, so that parts on machines of different sizes still run each test once.
func TestSetsJoinDownToTheSlots(t *testing.T) {
	t.Chdir(filepath.Join(testdata, "mod"))
	recorded := map[string]map[string]float64{"fixture/a": {"TestOne": 1, "TestTwo": 2, "TestThree": 3,
		"TestThreeMore": 4, "TestSkipped": 5}}
	plan := func(slots int, only part) (jobs int, tests []string) {
		r := &runner{goBin: "go", stderr: io.Discard, slots: slots}
		if err := r.plan([]string{"./a"}, splits{{"./a", 4}}, nil, &only, recorded, scope{}); err != nil {
			t.Fatal(err)
		}
		for _, j := range r.jobs {
			jobs++
			i := slices.Index(j.args, "-run")
			for n := range strings.SplitSeq(strings.Trim(j.args[i+1], "^()$"), "|") {
				tests = append(tests, n)
			}
		}
		return jobs, tests
	}
	for _, c := range []struct{ slots, jobs int }{{1, 1}, {2, 2}, {3, 3}, {8, 4}} {
		if jobs, tests := plan(c.slots, part{}); jobs != c.jobs || len(tests) != 5 {
			t.Errorf("%d slots: %d jobs running %v, want %d jobs running all five tests", c.slots, jobs, tests, c.jobs)
		}
	}
	_, one := plan(1, part{1, 2})
	_, two := plan(8, part{2, 2})
	all := slices.Concat(one, two)
	slices.Sort(all)
	if want := []string{"TestOne", "TestSkipped", "TestThree", "TestThreeMore", "TestTwo"}; !slices.Equal(all, want) {
		t.Errorf("part 1 on one slot and part 2 on eight ran %v, want each test once: %v", all, want)
	}
}

// A package with no recorded time, or one recorded whole and now sharded, is weighed by a guess, so each run names it.
func TestRunNamesThePackagesWithNoRecordedTime(t *testing.T) {
	file := filepath.Join(t.TempDir(), "times")
	for _, c := range []struct{ name, times, want string }{
		{"none recorded", "", "fixture/a fixture/f"},
		{"each as it runs", "fixture/a TestOne 1\nfixture/f . 1\n", ""},
		{"a sharded package recorded whole", "fixture/a . 1\nfixture/f . 1\n", "fixture/a"},
		{"a whole package recorded by test", "fixture/a TestOne 1\nfixture/f TestOnly 1\n", "fixture/f"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if err := os.WriteFile(file, []byte(c.times), 0o600); err != nil {
				t.Fatal(err)
			}
			// Part 2 runs one of the two, and names both.
			code, _, errs := shardRun(t, "-times", file, "-part", "2/2", "-shard", "./a=1", "./a", "./f", "--")
			want := ""
			if c.want != "" {
				want = "shard: no recorded time, so weighed by a guess, for " + c.want + "\n"
			}
			if code != 0 || errs != want {
				t.Errorf("exit %d, stderr %q, want %q", code, errs, want)
			}
		})
	}
	if _, _, errs := shardRun(t, "./f", "--"); errs != "" {
		t.Errorf("with no times file, stderr %q, want nothing", errs)
	}
	// A run of tests by name weighs little, and records nothing.
	if _, _, errs := shardRun(t, "-times", file, "-untagged-only", "testhooks", "./m", "--"); errs != "" {
		t.Errorf("a run of the release build's tests, stderr %q, want nothing", errs)
	}
	if _, _, errs := shardRun(t, "-record", "-times", file, "./f", "--"); errs != "" {
		t.Errorf("a run that records them, stderr %q, want nothing", errs)
	}
}

func TestRunRecordsFromARunAlreadyMade(t *testing.T) {
	dir := t.TempDir()
	run := filepath.Join(dir, "run.json")
	events := `{"Action":"pass","Package":"fixture/a","Test":"TestOne","Elapsed":3}
{"Action":"pass","Package":"fixture/a","Elapsed":9}
{"Action":"pass","Package":"fixture/f","Test":"TestOnly","Elapsed":2}
{"Action":"pass","Package":"fixture/f","Elapsed":4}
`
	if err := os.WriteFile(run, []byte(events), 0o600); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "times")
	if err := os.WriteFile(file, []byte("fixture/c . 7\nfixture/f . 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out, errs := shardRun(t, "-record-from", run, "-times", file, "-shard", "./a=2"); code != 0 || out != "" {
		t.Fatalf("exit %d, out %q: %s", code, out, errs)
	}
	got, err := os.ReadFile(file)
	if want := "fixture/a TestOne 3.000\nfixture/c . 7.000\nfixture/f . 4.000\n"; err != nil || string(got) != want {
		t.Errorf("the times file holds %q, %v; want %q: the run's times over the file's", got, err, want)
	}
	for _, args := range [][]string{
		{"-record-from", run, "-shard", "./a=2"},
		{"-record-from", run, "-record", "-times", file},
		{"-record-from", filepath.Join(dir, "none"), "-times", file},
	} {
		if code, _, errs := shardRun(t, args...); code != 2 || errs == "" {
			t.Errorf("%q: exit %d, stderr %q, want 2 and a reason", args, code, errs)
		}
	}
}
