// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/roost/program/version"
)

// pkgRun is a go test -json run of the package pkg, in which each of ids passed as a subtest of TestX.
func pkgRun(pkg string, ids ...string) string {
	var b strings.Builder
	for _, id := range ids {
		fmt.Fprintf(&b, `{"Action":"run","Package":%q,"Test":"TestX/%s"}`+"\n", pkg, id)
		fmt.Fprintf(&b, `{"Action":"pass","Package":%q,"Test":"TestX/%s"}`+"\n", pkg, id)
	}
	fmt.Fprintf(&b, `{"Action":"pass","Package":%q,"Test":"TestX"}`+"\n"+`{"Action":"pass","Package":%q}`+"\n", pkg, pkg)
	return b.String()
}

func wantSummary(passed, of int) string {
	return fmt.Sprintf("gatecheck %s: %d of %d gate cases passed\n", version.String(), passed, of)
}

// bareGates is a valid gates file in a directory no go.mod is above.
func bareGates(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "gates.txt")
	if err := os.WriteFile(p, []byte("GCX ./node: T-GCX-001\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestModuleResolution(t *testing.T) {
	const mod = "example.com/m"
	t.Run("a dir is of the module of the go.mod beside the gates file", func(t *testing.T) {
		code, out, errs := runGate([]string{gatesIn(t, mod, "GCX ./node: T-GCX-001\n")}, pkgRun(mod+"/node", "T-GCX-001"))
		if code != 0 || out != wantSummary(1, 1) {
			t.Errorf("exit %d, stdout %q, stderr %q; want 0 and every case passed", code, out, errs)
		}
	})
	t.Run("the go.mod may be above the gates file, its module line quoted and commented", func(t *testing.T) {
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, "testing", "gates"), 0o700); err != nil {
			t.Fatal(err)
		}
		gomod := "// the module\n\nmodule \"" + mod + "\" // of gatecheck's test\n\ngo 1.27\n"
		if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte(gomod), 0o600); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(root, "testing", "gates", "g.txt")
		if err := os.WriteFile(p, []byte("GCX ./node: T-GCX-001\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if code, out, _ := runGate([]string{p}, pkgRun(mod+"/node", "T-GCX-001")); code != 0 || out != wantSummary(1, 1) {
			t.Errorf("exit %d, stdout %q; want 0 and every case passed", code, out)
		}
	})
	t.Run("no go.mod above the gates file is a usage error in fixed words", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "gates.txt")
		if err := os.WriteFile(p, []byte("GCX ./node: T-GCX-001\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		code, out, errs := runGate([]string{p}, pkgRun(mod+"/node", "T-GCX-001"))
		if code != 2 || out != "gatecheck "+version.String()+": "+usageError+"\n" ||
			errs != "gatecheck: "+p+": no go.mod holds the module its package directories are of\n" {
			t.Errorf("exit %d, stdout %q, stderr %q; want 2 and the words that name the file", code, out, errs)
		}
	})
	t.Run("a go.mod with no module line is the same error", func(t *testing.T) {
		p := gatesIn(t, mod, "GCX ./node: T-GCX-001\n")
		if err := os.WriteFile(filepath.Join(filepath.Dir(p), "go.mod"), []byte("go 1.27\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if code, _, errs := runGate([]string{p}, ""); code != 2 || !strings.Contains(errs, "no go.mod holds the module") {
			t.Errorf("exit %d, stderr %q; want 2 and the words that name the module", code, errs)
		}
	})
}

func TestScopedToPackages(t *testing.T) {
	const mod = "example.com/m"
	gates := gatesIn(t, mod, "GCX ./node: T-GCX-001\n")
	t.Run("a case in a package its suite names passes", func(t *testing.T) {
		if code, out, _ := runGate([]string{gates}, pkgRun(mod+"/node", "T-GCX-001")); code != 0 || out != wantSummary(1, 1) {
			t.Errorf("exit %d, stdout %q; want 0 and the case passed", code, out)
		}
	})
	for _, other := range []string{mod + "/x/node", mod + "/nodes", mod + "/node/sub", "other.example/m/node"} {
		t.Run("a case only in "+other+" reads as elsewhere, and the named package is absent", func(t *testing.T) {
			code, out, _ := runGate([]string{gates}, pkgRun(other, "T-GCX-001"))
			want := "T-GCX-001\t" + string(Elsewhere) + "\n./node\t" + string(Absent) + "\n" + wantSummary(0, 1)
			if code != 1 || out != want {
				t.Errorf("exit %d, stdout %q; want 1 and %q", code, out, want)
			}
		})
	}
	t.Run("a case in a package its suite names and in one it does not is a duplicate", func(t *testing.T) {
		code, out, _ := runGate([]string{gates}, pkgRun(mod+"/node", "T-GCX-001")+pkgRun(mod+"/other", "T-GCX-001"))
		if code != 1 || !listed(out, "T-GCX-001", Duplicate) || listed(out, "T-GCX-001", Elsewhere) {
			t.Errorf("exit %d, stdout %q; want 1 and a duplicate", code, out)
		}
	})
	t.Run("a case twice in the package its suite names is a duplicate", func(t *testing.T) {
		code, out, _ := runGate([]string{gates}, pkgRun(mod+"/node", "T-GCX-001", "T-GCX-001#01"))
		if code != 1 || !listed(out, "T-GCX-001", Duplicate) {
			t.Errorf("exit %d, stdout %q; want 1 and a duplicate", code, out)
		}
	})
	t.Run("a case that never ran in the packages it ran in reads missing, not elsewhere", func(t *testing.T) {
		in := `{"Action":"run","Package":"` + mod + `/other","Test":"TestX/T-GCX-001/sub"}` + "\n" +
			`{"Action":"pass","Package":"` + mod + `/other","Test":"TestX/T-GCX-001/sub"}` + "\n" +
			`{"Action":"pass","Package":"` + mod + `/other"}` + "\n"
		if code, out, _ := runGate([]string{gates}, in); code != 1 || !listed(out, "T-GCX-001", Missing) {
			t.Errorf("exit %d, stdout %q; want 1 and the case missing", code, out)
		}
	})
}

func TestAbsentPackages(t *testing.T) {
	const mod = "example.com/m"
	gates := gatesIn(t, mod, "GCX ./a ./b: T-GCX-001\nGCY ./c: T-GCY-001\n")
	both := pkgRun(mod+"/a", "T-GCX-001") + pkgRun(mod+"/c", "T-GCY-001")
	t.Run("every named package with a result adds no line", func(t *testing.T) {
		in := both + pkgRun(mod+"/b")
		if code, out, _ := runGate([]string{gates}, in); code != 0 || out != wantSummary(2, 2) {
			t.Errorf("exit %d, stdout %q; want 0 and only the summary", code, out)
		}
	})
	t.Run("a named package with no result is listed, and no case is counted for it", func(t *testing.T) {
		code, out, _ := runGate([]string{gates}, both)
		if want := "./b\t" + string(Absent) + "\n" + wantSummary(2, 2); code != 1 || out != want {
			t.Errorf("exit %d, stdout %q; want 1 and %q", code, out, want)
		}
	})
	t.Run("a package whose stream stops before its result is not in this run", func(t *testing.T) {
		in := both + `{"Action":"run","Package":"` + mod + `/b","Test":"TestX"}` + "\n"
		if code, out, _ := runGate([]string{gates}, in); code != 1 || !listed(out, "./b", Absent) {
			t.Errorf("exit %d, stdout %q; want 1 and ./b not in this run", code, out)
		}
	})
	t.Run("a package two suites name is listed once, in order", func(t *testing.T) {
		g := gatesIn(t, mod, "GCX ./b ./a: T-GCX-001\nGCY ./a ./c: T-GCY-001\n")
		_, out, _ := runGate([]string{g}, "")
		var lines []string
		for _, l := range strings.Split(out, "\n") {
			if strings.HasSuffix(l, string(Absent)) {
				lines = append(lines, l)
			}
		}
		want := []string{"./a\t" + string(Absent), "./b\t" + string(Absent), "./c\t" + string(Absent)}
		if !slices.Equal(lines, want) {
			t.Errorf("lines %q, want %q", lines, want)
		}
	})
	t.Run("-suite needs only that suite's packages", func(t *testing.T) {
		in := pkgRun(mod+"/a", "T-GCX-001") + pkgRun(mod+"/b")
		if code, out, _ := runGate([]string{"-suite", "GCX", gates}, in); code != 0 || out != wantSummary(1, 1) {
			t.Errorf("-suite GCX: exit %d, stdout %q; want 0 and only the summary", code, out)
		}
		if code, out, _ := runGate([]string{gates}, in); code != 1 || !listed(out, "./c", Absent) {
			t.Errorf("no -suite: exit %d, stdout %q; want 1 and ./c not in this run", code, out)
		}
	})
}

func TestPackagesFlag(t *testing.T) {
	a := gatesIn(t, "m", "GCX ./b ./a: T-GCX-001\nGCY ./c: T-GCY-001\n")
	b := gatesIn(t, "m", "GCZ ./a ./d/e: T-GCZ-001\n")
	t.Run("the sorted union of the dirs of the files, on one line", func(t *testing.T) {
		code, out, errs := runGate([]string{"-packages", a, b}, "")
		if want := "./a ./b ./c ./d/e\n"; code != 0 || out != want || errs != "" {
			t.Errorf("exit %d, stdout %q, stderr %q; want 0 and %q", code, out, errs, want)
		}
	})
	t.Run("a file of one dir prints it alone", func(t *testing.T) {
		if code, out, _ := runGate([]string{"-packages", b}, ""); code != 0 || out != "./a ./d/e\n" {
			t.Errorf("exit %d, stdout %q", code, out)
		}
	})
	t.Run("the dirs of the suites named alone", func(t *testing.T) {
		if code, out, _ := runGate([]string{"-packages", "-suite", "GCX", a}, ""); code != 0 || out != "./a ./b\n" {
			t.Errorf("exit %d, stdout %q; want 0 and the dirs of GCX", code, out)
		}
	})
	for name, args := range map[string][]string{
		"an invalid file": {"-packages", a, gatesFile(t, "GCX: T-GCX-001\n")},
		"no module":       {"-packages", bareGates(t)},
		"no file":         {"-packages"},
		"unknown suite":   {"-packages", "-suite", "GCX", a, b},
	} {
		t.Run(name+" is a usage error", func(t *testing.T) {
			if code, out, _ := runGate(args, ""); code != 2 || strings.Contains(out, "./") {
				t.Errorf("exit %d, stdout %q; want 2 and no package", code, out)
			}
		})
	}
}

// packageProblems are the package lines of suites, of the module at root, that name a directory with no test files, and the
// suites that name nothing to run: neither a package nor a case carried by scenarios.
func packageProblems(suites map[string]Suite, root string) []string {
	var out []string
	for _, name := range slices.Sorted(maps.Keys(suites)) {
		if len(suites[name].Dirs) == 0 && len(suites[name].Cases) == 0 {
			out = append(out, "suite "+name+" names no package")
		}
		for _, dir := range suites[name].Dirs {
			if tests, err := filepath.Glob(filepath.Join(root, dir, "*_test.go")); err != nil || len(tests) == 0 {
				out = append(out, "suite "+name+" names "+dir+", which holds no test files")
			}
		}
	}
	return out
}

func TestPackageProblems(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "full"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "empty"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "full", "x_test.go"), []byte("package x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Run("a suite of case lines alone has no package and is not a problem", func(t *testing.T) {
		suites := map[string]Suite{"A": {IDs: []string{"T-GCX-001"}, Cases: map[string][]string{"T-GCX-001": {"s"}}},
			"B": {IDs: []string{"T-GCX-002"}, Dirs: []string{"./full"}}}
		if got := packageProblems(suites, root); len(got) != 0 {
			t.Errorf("problems %q, want none", got)
		}
	})
	t.Run("a package line naming a directory with no tests still is, with or without case lines", func(t *testing.T) {
		suites := map[string]Suite{"A": {IDs: []string{"T-GCX-001", "T-GCX-002"}, Dirs: []string{"./empty"},
			Cases: map[string][]string{"T-GCX-002": {"s"}}}, "B": {IDs: []string{"T-GCX-003"}, Dirs: []string{"./nowhere"}}}
		want := []string{"suite A names ./empty, which holds no test files", "suite B names ./nowhere, which holds no test files"}
		if got := packageProblems(suites, root); !slices.Equal(got, want) {
			t.Errorf("problems %q, want %q", got, want)
		}
	})
	t.Run("a suite of nothing is a problem", func(t *testing.T) {
		if got := packageProblems(map[string]Suite{"A": {}}, root); !slices.Equal(got, []string{"suite A names no package"}) {
			t.Errorf("problems %q", got)
		}
	})
}

// The repository's gates files name packages that exist and hold tests.
func TestRepoGatesNamePackages(t *testing.T) {
	files, err := filepath.Glob("../../../testing/gates/*.txt")
	if err != nil || len(files) == 0 {
		t.Fatalf("no gates files: %v", err)
	}
	for _, f := range files {
		for _, p := range packageProblems(repoSuites(t, filepath.Base(f)), "../../..") {
			t.Errorf("%s: %s", filepath.Base(f), p)
		}
	}
}

// scenarioProblems are the disagreements between the scenarios the case lines of the gates files name and the scenario
// files of a roost: a name with no file, and a file no case line of the gated files names. files is each gates file's
// suites by file name, and gated the names of those files a run of the gate judges.
func scenarioProblems(files map[string]map[string]Suite, gated []string, scenarios string) []string {
	var out []string
	named := map[string]bool{}
	for _, file := range slices.Sorted(maps.Keys(files)) {
		for _, name := range slices.Sorted(maps.Keys(files[file])) {
			for _, id := range slices.Sorted(maps.Keys(files[file][name].Cases)) {
				for _, s := range files[file][name].Cases[id] {
					if _, err := os.Stat(filepath.Join(scenarios, s+".yaml")); err != nil {
						out = append(out, file+": "+id+" names the scenario "+s+", which the roost does not hold")
					}
					if slices.Contains(gated, file) {
						named[s] = true
					}
				}
			}
		}
	}
	held, _ := filepath.Glob(filepath.Join(scenarios, "*.yaml"))
	for _, p := range held {
		if s := strings.TrimSuffix(filepath.Base(p), ".yaml"); !named[s] {
			out = append(out, "the scenario "+s+" is named by no case line of the gated files")
		}
	}
	return out
}

func TestScenarioProblems(t *testing.T) {
	roost := t.TempDir()
	for _, s := range []string{"a", "b"} {
		if err := os.WriteFile(filepath.Join(roost, s+".yaml"), []byte("name: "+s+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	files := func(scenarios ...string) map[string]map[string]Suite {
		return map[string]map[string]Suite{"g.txt": {"G": {IDs: []string{"T-GCX-001"},
			Cases: map[string][]string{"T-GCX-001": scenarios}}}}
	}
	t.Run("every scenario named and every name held is no problem", func(t *testing.T) {
		if got := scenarioProblems(files("a", "b"), []string{"g.txt"}, roost); len(got) != 0 {
			t.Errorf("problems %q, want none", got)
		}
	})
	t.Run("a scenario no case line names is a problem", func(t *testing.T) {
		want := []string{"the scenario b is named by no case line of the gated files"}
		if got := scenarioProblems(files("a"), []string{"g.txt"}, roost); !slices.Equal(got, want) {
			t.Errorf("problems %q, want %q", got, want)
		}
	})
	t.Run("a name the roost does not hold is a problem", func(t *testing.T) {
		want := []string{"g.txt: T-GCX-001 names the scenario c, which the roost does not hold"}
		if got := scenarioProblems(files("a", "b", "c"), []string{"g.txt"}, roost); !slices.Equal(got, want) {
			t.Errorf("problems %q, want %q", got, want)
		}
	})
	t.Run("a file the gate does not judge does not name a scenario", func(t *testing.T) {
		want := []string{"the scenario a is named by no case line of the gated files",
			"the scenario b is named by no case line of the gated files"}
		if got := scenarioProblems(files("a", "b"), nil, roost); !slices.Equal(got, want) {
			t.Errorf("problems %q, want %q", got, want)
		}
	})
}

// ciGated are the names of the gates files CI's one gate run judges: the Makefile's list, which the workflow runs
// by make gate-ci, so the two never drift.
func ciGated(t *testing.T) []string {
	t.Helper()
	read := func(path string) []byte {
		b, err := os.ReadFile("../../../" + path)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	if n := len(regexp.MustCompile(`make gate-ci\b`).FindAll(read(".github/workflows/ci.yml"), -1)); n != 1 {
		t.Fatalf("the workflow ci holds %d make gate-ci runs, want one", n)
	}
	m := regexp.MustCompile(`(?m)^CIGATES +:= \$\(addprefix testing/gates/,([^)]+)\)$`).FindSubmatch(read("Makefile"))
	if m == nil {
		t.Fatal("the Makefile holds no list of the gates files CI judges")
	}
	return strings.Fields(string(m[1]))
}

// Every gates file is judged by a run of CI's, as a case of one that is not may skip for ever: by make gate-ci, or for the
// two whose cases need QEMU by make journeys and make emulation.
func TestRepoGatesAreJudged(t *testing.T) {
	paths, err := filepath.Glob("../../../testing/gates/*.txt")
	if err != nil {
		t.Fatal(err)
	}
	var files []string
	for _, p := range paths {
		files = append(files, filepath.Base(p))
	}
	slices.Sort(files)
	if want := slices.Sorted(slices.Values(append(ciGated(t), "host-vm.txt", "emulated-live.txt"))); !slices.Equal(files, want) {
		t.Errorf("the gates files are %q, and CI judges %q: name a new one in CIGATES, or give it a target of its own",
			files, want)
	}
}

// The repository's case lines name scenarios the test roost holds, and the test roost holds no scenario that no case line
// of the files CI gates names.
func TestRepoGatesNameScenarios(t *testing.T) {
	paths, err := filepath.Glob("../../../testing/gates/*.txt")
	if err != nil || len(paths) == 0 {
		t.Fatalf("no gates files: %v", err)
	}
	files := map[string]map[string]Suite{}
	for _, p := range paths {
		files[filepath.Base(p)] = repoSuites(t, filepath.Base(p))
	}
	gated := ciGated(t)
	for _, p := range scenarioProblems(files, gated, "../../../testing/roost/scenarios") {
		t.Error(p)
	}
	if len(scenarioProblems(files, nil, "../../../testing/roost/scenarios")) == 0 {
		t.Error("the repository's scenarios are named with no gated file: the check judges nothing")
	}
}

// The forms of a line of the emulated run's list: a scenario that runs there, and one left off with why.
var (
	emulatedRun  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
	emulatedLeft = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9._-]*): \S`)
)

// emulatedProblems are the disagreements between the text of the emulated run's list and the scenario files of a roost:
// each scenario is to be on one line of the list, its name alone where it runs and its name and why where it does not.
func emulatedProblems(list, scenarios string) []string {
	var out []string
	listed, runs := map[string]bool{}, false
	for line := range strings.Lines(list) {
		line = strings.TrimSuffix(line, "\n")
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		s := emulatedRun.FindString(line)
		runs = runs || s != ""
		if m := emulatedLeft.FindStringSubmatch(line); m != nil {
			s = m[1]
		}
		switch {
		case s == "":
			out = append(out, "the line "+line+" is neither a scenario nor one with why it is left off")
			continue
		case listed[s]:
			out = append(out, "the scenario "+s+" is listed twice")
		}
		listed[s] = true
		if _, err := os.Stat(filepath.Join(scenarios, s+".yaml")); err != nil {
			out = append(out, "the list names the scenario "+s+", which the roost does not hold")
		}
	}
	held, _ := filepath.Glob(filepath.Join(scenarios, "*.yaml"))
	for _, p := range held {
		if s := strings.TrimSuffix(filepath.Base(p), ".yaml"); !listed[s] {
			out = append(out, "the scenario "+s+" is neither run emulated nor left off")
		}
	}
	if !runs {
		out = append(out, "the list runs no scenario")
	}
	return out
}

func TestEmulatedProblems(t *testing.T) {
	roost := t.TempDir()
	for _, s := range []string{"a", "b"} {
		if err := os.WriteFile(filepath.Join(roost, s+".yaml"), []byte("name: "+s+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for name, c := range map[string]struct {
		list string
		want []string
	}{
		"one run and one left off": {"# why\n\na\nb: needs a relay\n", nil},
		"a scenario on no line":    {"a\n", []string{"the scenario b is neither run emulated nor left off"}},
		"a name the roost lacks":   {"a\nb\nc: gone\n", []string{"the list names the scenario c, which the roost does not hold"}},
		"a scenario twice":         {"a\nb\na: not yet\n", []string{"the scenario a is listed twice"}},
		"left off with no reason": {"a\nb:\n", []string{"the line b: is neither a scenario nor one with why it is left off",
			"the scenario b is neither run emulated nor left off"}},
		"nothing run": {"a: x\nb: y\n", []string{"the list runs no scenario"}},
	} {
		if got := emulatedProblems(c.list, roost); !slices.Equal(got, c.want) {
			t.Errorf("%s: problems %q, want %q", name, got, c.want)
		}
	}
}

// Every scenario of the test roost is run on an emulated BMC or left off it with a reason.
func TestRepoEmulatedScenarios(t *testing.T) {
	list, err := os.ReadFile("../../../testing/gates/emulated-scenarios.list")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range emulatedProblems(string(list), "../../../testing/roost/scenarios") {
		t.Error(p)
	}
}

// liveProblems are the disagreements between the suites of the live tests' gates file, the suites that the Makefile gives
// each journey, and the journeys that CI's workflow runs, by a target emulation-JOURNEY for each: each suite is judged by one
// journey, and one runs the scenarios.
func liveProblems(suites map[string]Suite, makefile, workflow string) []string {
	given := map[string][]string{}
	for _, m := range regexp.MustCompile(`(?m)^SUITES\.(\S+) += ([A-Z0-9 -]+)$`).FindAllStringSubmatch(makefile, -1) {
		given[m[1]] = strings.Fields(m[2])
	}
	var journeys, scenarios []string
	for _, line := range regexp.MustCompile(`(?m)^ +(?:journeys:|- run: make) .+$`).FindAllString(workflow, -1) {
		for _, m := range regexp.MustCompile(` emulation-([a-z0-9-]+)`).FindAllStringSubmatch(line, -1) {
			journeys = append(journeys, m[1])
		}
	}
	if m := regexp.MustCompile(`(?m)^WITHSCENARIOS += \$\(filter ([^,]+),`).FindStringSubmatch(makefile); m != nil {
		scenarios = strings.Fields(m[1])
	}
	var out []string
	judged, runs := map[string]int{}, 0
	for _, j := range journeys {
		for _, s := range given[j] {
			judged[s]++
		}
		if slices.Contains(scenarios, j) {
			runs++
		} else if len(given[j]) == 0 {
			out = append(out, "the journey "+j+" judges no suite and runs no scenario")
		}
	}
	for _, s := range slices.Sorted(maps.Keys(suites)) {
		if judged[s] != 1 {
			out = append(out, fmt.Sprintf("the suite %s is judged by %d journeys, want one", s, judged[s]))
		}
	}
	if runs != 1 {
		out = append(out, fmt.Sprintf("%d journeys run the scenarios, want one", runs))
	}
	return out
}

func TestLiveProblems(t *testing.T) {
	const makefile = "SUITES.x-a = XA\nSUITES.y   = Y\nWITHSCENARIOS = $(filter x x-s,$(JOURNEY))\n"
	for name, c := range map[string]struct{ one, other, suites, want string }{
		"each suite and the scenarios once": {"x-a x-s", "y", "XA Y", ""},
		"a suite no journey is given":       {"x-a x-s", "y", "XA XB Y", "the suite XB is judged by 0 journeys, want one"},
		"a part no job runs":                {"x-s", "y", "XA Y", "the suite XA is judged by 0 journeys, want one"},
		"a part two jobs run":               {"x-a x-s", "x-a y", "XA Y", "the suite XA is judged by 2 journeys, want one"},
		"no job of the scenarios":           {"x-a", "y", "XA Y", "0 journeys run the scenarios, want one"},
		"a journey of nothing":              {"x-a x-s", "y z", "XA Y", "the journey z judges no suite and runs no scenario"},
	} {
		suites := map[string]Suite{}
		for _, s := range strings.Fields(c.suites) {
			suites[s] = Suite{}
		}
		targets := func(journeys string) string {
			return " emulation-" + strings.ReplaceAll(journeys, " ", " emulation-") + "\n"
		}
		workflow := "            journeys:" + targets(c.one) + "      - run: make -k test" + targets(c.other)
		if got := liveProblems(suites, makefile, workflow); strings.Join(got, "\n") != c.want {
			t.Errorf("%s: problems %q, want %q", name, got, c.want)
		}
	}
}

// Every case of the live tests is judged by a job of CI's, however its journeys are split.
func TestRepoLiveSuitesAreRun(t *testing.T) {
	var texts []string
	for _, p := range []string{"Makefile", ".github/workflows/ci.yml"} {
		b, err := os.ReadFile("../../../" + p)
		if err != nil {
			t.Fatal(err)
		}
		texts = append(texts, string(b))
	}
	for _, p := range liveProblems(repoSuites(t, "emulated-live.txt"), texts[0], texts[1]) {
		t.Error(p)
	}
}

// docsProblems are the ways in which a workflow would pass over its tests where the script that tells a change of
// documentation alone fails: a step that runs it in the shell GitHub takes by itself, which sees no failure ahead of a pipe,
// and a condition that takes no answer for a yes.
func docsProblems(workflow string) []string {
	var out []string
	for _, step := range regexp.MustCompile(`(?m)^ +- `).Split(workflow, -1) {
		if strings.Contains(step, "scripts/docs-alone.sh") && !regexp.MustCompile(`(?m)^ +shell: bash$`).MatchString(step) {
			out = append(out, "a step runs docs-alone.sh without shell: bash")
		}
	}
	for _, m := range regexp.MustCompile(`outputs\.docs\b[^&|}\n]*`).FindAllString(workflow, -1) {
		if m = strings.TrimSpace(m); m != "outputs.docs != 'yes'" {
			out = append(out, "a condition is "+m+", want outputs.docs != 'yes'")
		}
	}
	return out
}

func TestDocsProblems(t *testing.T) {
	const run, shell = "      - name: x\n        run: scripts/docs-alone.sh | tee y\n", "        shell: bash\n"
	const cond = "      - run: make race\n        if: ${{ !cancelled() && steps.change.outputs.docs != 'yes' }}\n"
	for name, c := range map[string]struct {
		workflow string
		want     []string
	}{
		"a step in bash":       {run + shell + cond, nil},
		"a step in no shell":   {run + cond, []string{"a step runs docs-alone.sh without shell: bash"}},
		"another step's shell": {run + cond + shell, []string{"a step runs docs-alone.sh without shell: bash"}},
		"a condition that is a no": {run + shell + strings.Replace(cond, "!= 'yes'", "== 'no'", 1),
			[]string{"a condition is outputs.docs == 'no', want outputs.docs != 'yes'"}},
	} {
		if got := docsProblems(c.workflow); !slices.Equal(got, c.want) {
			t.Errorf("%s: problems %q, want %q", name, got, c.want)
		}
	}
}

// A job whose question of what a pull request changes fails or goes unanswered does not pass without its tests.
func TestRepoWorkflowsAskOfDocs(t *testing.T) {
	paths, err := filepath.Glob("../../../.github/workflows/*.yml")
	if err != nil {
		t.Fatal(err)
	}
	asked := false
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		asked = asked || strings.Contains(string(b), "scripts/docs-alone.sh")
		for _, problem := range docsProblems(string(b)) {
			t.Errorf("%s: %s", filepath.Base(p), problem)
		}
	}
	if !asked {
		t.Error("no workflow runs docs-alone.sh: the check judges nothing")
	}
}
