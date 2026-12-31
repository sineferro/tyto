// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// listedPkg is what go list -test -deps says of one package of a test build.
type listedPkg struct {
	ImportPath   string
	Dir          string
	Deps         []string
	GoFiles      []string
	TestGoFiles  []string
	XTestGoFiles []string
	Standard     bool
	Module       *struct{ Main bool }
}

// testGraph lists the packages of the patterns' test builds, with all they depend on, under the build flags.
func (r *runner) testGraph(patterns, build []string) (map[string]listedPkg, error) {
	fields := "-json=ImportPath,Dir,Deps,GoFiles,TestGoFiles,XTestGoFiles,Standard,Module"
	args := append([]string{"list", "-test", "-deps", fields}, build...)
	out, err := r.command(append(args, patterns...)...).Output()
	if err != nil {
		return nil, fmt.Errorf("go list -test %s failed", strings.Join(patterns, " "))
	}
	graph := map[string]listedPkg{}
	for dec := json.NewDecoder(strings.NewReader(string(out))); dec.More(); {
		var p listedPkg
		if err := dec.Decode(&p); err != nil {
			return nil, fmt.Errorf("go list -test %s gave unreadable output", strings.Join(patterns, " "))
		}
		graph[p.ImportPath] = p
	}
	return graph, nil
}

// startsGoroutines keeps the packages whose test binary starts a goroutine in the package's own tests, or in the non-test
// code of a package of this module: the packages of the standard library, the test harness among them, do not count. A
// package that skips the race detector for want of one runs no concurrent code of its own for it to see.
func (r *runner) startsGoroutines(pkgs, patterns []string) ([]string, error) {
	graph, err := r.testGraph(patterns, r.buildFlags())
	if err != nil {
		return nil, err
	}
	has := map[string]bool{}
	starts := func(name string) bool {
		p := graph[name]
		if p.Standard || p.Module == nil || !p.Module.Main {
			return false
		}
		if v, ok := has[name]; ok {
			return v
		}
		// A test variant lists its tests among its files.
		code := slices.DeleteFunc(slices.Clone(p.GoFiles), func(f string) bool { return strings.HasSuffix(f, "_test.go") })
		has[name] = startsOne(p.Dir, code) // remembered either way, so a shared dependency is parsed once
		return has[name]
	}
	return slices.DeleteFunc(slices.Clone(pkgs), func(p string) bool {
		root, ok := graph[p+".test"]
		if !ok {
			return true
		}
		own := graph[p]
		return !startsOne(own.Dir, slices.Concat(own.TestGoFiles, own.XTestGoFiles)) && !slices.ContainsFunc(root.Deps, starts)
	}), nil
}

// starters are the methods and functions that run what they are given on a goroutine of its own, by their names alone, as
// the types are not known here: those of a sync.WaitGroup, of time, of context and of a clock.
var starters = []string{"Go", "AfterFunc", "AfterFuncAt"}

// startsOne says whether one of the files in dir holds a go statement or calls a starter, or cannot be read, which keeps its
// package under the detector.
func startsOne(dir string, files []string) bool {
	return slices.ContainsFunc(files, func(f string) bool {
		file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, f), nil, parser.SkipObjectResolution)
		if err != nil {
			return true
		}
		found := false
		ast.Inspect(file, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.GoStmt:
				found = true
			case *ast.CallExpr:
				sel, ok := n.Fun.(*ast.SelectorExpr)
				found = found || ok && slices.Contains(starters, sel.Sel.Name)
			}
			return !found
		})
		return found
	})
}

// untaggedOnly is each package's tests that only the build without the tag has: the release build's own tests, which a
// run with the tag cannot reach. A test the tag merely moves to another file is in both builds and is not one.
func (r *runner) untaggedOnly(pkgs, patterns []string, tag string) (map[string][]string, error) {
	listed, err := r.list("{{.ImportPath}}\t{{.Dir}}", patterns)
	if err != nil {
		return nil, err
	}
	dirs := map[string]string{}
	for _, l := range listed {
		if pkg, dir, ok := strings.Cut(l, "\t"); ok {
			dirs[pkg] = dir
		}
	}
	names := map[string][]string{}
	for _, p := range pkgs {
		if names[p], err = onlyWithout(build.Default, dirs[p], tag); err != nil {
			return nil, err
		}
	}
	return names, nil
}

// onlyWithout is the sorted top-level tests and fuzz targets of the test files in dir that the context builds without
// the tag and not with it. Which files a build takes is go/build's to say, by build line and by file name alike.
func onlyWithout(ctxt build.Context, dir, tag string) ([]string, error) {
	tagged := ctxt
	tagged.BuildTags = append(slices.Clip(ctxt.BuildTags), tag)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("%s cannot be read", dir)
	}
	without, with := map[string]bool{}, map[string]bool{}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, "_test.go") {
			continue
		}
		inWithout, err := ctxt.MatchFile(dir, name)
		inWith, terr := tagged.MatchFile(dir, name)
		if err != nil || terr != nil {
			return nil, fmt.Errorf("%s cannot be read", filepath.Join(dir, name))
		}
		if !inWithout && !inWith {
			continue
		}
		tests, err := declaredTests(filepath.Join(dir, name))
		if err != nil {
			return nil, err
		}
		for _, t := range tests {
			without[t] = without[t] || inWithout
			with[t] = with[t] || inWith
		}
	}
	var out []string
	for t := range without {
		if without[t] && !with[t] {
			out = append(out, t)
		}
	}
	slices.Sort(out)
	return out, nil
}

// declaredTests is the top-level functions of a test file that go test runs as tests or fuzz targets.
func declaredTests(path string) ([]string, error) {
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
	if err != nil {
		return nil, fmt.Errorf("%s cannot be parsed", path)
	}
	var out []string
	for _, d := range file.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || fn.Name.Name == "TestMain" {
			continue
		}
		if runsAs(fn.Name.Name, "Test") || runsAs(fn.Name.Name, "Fuzz") {
			out = append(out, fn.Name.Name)
		}
	}
	return out, nil
}

// runsAs says whether go test takes name for a function of the prefix's kind: Testify is not a test.
func runsAs(name, prefix string) bool {
	rest, ok := strings.CutPrefix(name, prefix)
	if !ok {
		return false
	}
	r, _ := utf8.DecodeRuneInString(rest)
	return rest == "" || !unicode.IsLower(r)
}
