// SPDX-License-Identifier: BSD-3-Clause

package sanitize

import (
	"cmp"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/sineferro/tyto/internal/atrest"
	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/roost"
)

// placement is where the output, its report and its staging go, as placed. The refusals are all made while it is
// placed, so a refused run has made nothing; the output itself is made last, by makeOutput.
type placement struct {
	explicit   bool   // --out was given, so the output is made where it says
	outR, repR string // --out and the report as resolved; a default output's report is beside its staging
	dest, root string // a default output's destination, and the roost it is staged and moved under
	staged     string // a default output's staging directory
	repDest    string // where a clean default output's report moves to; empty when --report names it
}

// placeOutputs places the output and the report, the identity map and the paired outputs, refusing any that would
// overlap the input or each other.
func placeOutputs(s *settings, in *input) (*placement, error) {
	pl := &placement{explicit: s.out != ""}
	var err error
	if pl.explicit {
		err = pl.placeExplicit(s, in)
	} else {
		err = pl.placeDefault(s, in)
	}
	if err != nil {
		return nil, err
	}
	// A default output is staged under captures/raw, which must not be inside the input; an input may well be
	// staged there itself. An explicit output stages nothing there.
	if !pl.explicit && inside(filepath.Join(pl.root, atrest.Captures, atrest.Staging), in.resolved) {
		return nil, exit.Usagef("the staging area captures/raw would be inside the input")
	}
	if s.emitMap != "" {
		if err := pl.placeMap(s, in.resolved); err != nil {
			return nil, err
		}
	}
	if err := pairedPaths(s, in.resolved, pl.outR, pl.dest, pl.staged, pl.repR, pl.repDest); err != nil {
		return nil, err
	}
	return pl, nil
}

func (pl *placement) placeExplicit(s *settings, in *input) error {
	outAbs, err := filepath.Abs(s.out)
	if err != nil {
		return exit.Usagef("--out is not usable")
	}
	reportPath := s.report
	if reportPath == "" {
		reportPath = filepath.Join(filepath.Dir(outAbs), filepath.Base(outAbs)+".sanitize-report.json")
	}
	if pl.outR, err = resolve(s.out); err != nil {
		return exit.Usagef("--out is not usable")
	}
	inR, outR := in.resolved, pl.outR
	if pl.repR, err = resolve(reportPath); err != nil || inside(outR, inR) || inside(inR, outR) {
		return exit.Usagef("--out and --report must be new paths outside the input and each other")
	}
	repR := pl.repR
	if inside(repR, inR) || inside(repR, outR) || inside(inR, repR) || inside(outR, repR) {
		return exit.Usagef("--out and --report must be new paths outside the input and each other")
	}
	if exists(outR) {
		return exit.Usagef("--out exists")
	}
	if exists(repR) {
		return exit.Usagef("the report file exists")
	}
	if s.report != "" && !writableDir(filepath.Dir(repR)) {
		return exit.Usagef("the report's directory does not exist or cannot be written")
	}
	return nil
}

func (pl *placement) placeDefault(s *settings, in *input) error {
	var err error
	if pl.root, err = roostDir(s.roost); err != nil {
		return err
	}
	name := filepath.Base(in.abs)
	if pl.dest, err = destination(pl.root, name); err != nil {
		return err
	}
	pl.staged = filepath.Join(pl.root, atrest.Captures, atrest.Staging, name+".sanitized")
	pl.repR = pl.staged + reportSuffix
	if s.report == "" {
		pl.repDest = pl.dest + reportSuffix
	} else if pl.repR, err = resolve(s.report); err != nil {
		return exit.Usagef("--report must be a new path outside the input and the output, in a directory that can be written")
	}
	inR := in.resolved
	for _, out := range []string{pl.dest, pl.staged} {
		if inside(out, inR) || inside(inR, out) {
			return exit.Usagef("the default output would be inside the input, or the input inside it: give --out")
		}
	}
	if exists(pl.staged) || exists(pl.repR) || pl.repDest != "" && exists(pl.repDest) {
		return exit.Usagef("the staging name or the destination exists")
	}
	for _, p := range []string{pl.dest, pl.repDest} {
		if p == "" {
			continue
		}
		if err := atrest.CheckIgnored(p); err != nil {
			return err
		}
	}
	if s.report != "" && (inside(pl.repR, inR) || inside(inR, pl.repR) || !writableDir(filepath.Dir(pl.repR)) ||
		inside(pl.repR, pl.dest) || inside(pl.dest, pl.repR)) {
		return exit.Usagef("--report must be a new path outside the input and the output, in a directory that can be written")
	}
	return nil
}

// reportSuffix is what a report's name adds to its output's.
const reportSuffix = ".sanitize-report.json"

// roostDir is the roost at path, resolved.
func roostDir(path string) (string, error) {
	if path == "" {
		return "", exit.Usagef("--out or --roost is required: a default output goes into a roost")
	}
	r, dir, err := openRoost(path)
	if err != nil {
		return "", err
	}
	r.Close()
	return dir, nil
}

// openRoost is the roost at path, which the caller closes, and the path resolved.
func openRoost(path string) (*roost.Roost, string, error) {
	dir, err := resolve(path)
	if err != nil {
		return nil, "", exit.Usagef("--roost names no directory")
	}
	r, err := roost.Open(dir)
	switch {
	case errors.Is(err, roost.ErrNoDir):
		return nil, "", exit.Usagef("--roost names no directory")
	case err != nil:
		return nil, "", exit.Usagef("--roost is no roost")
	}
	return r, dir, nil
}

// placeMap refuses an identity map that would overlap the input, the output, the report or a paired file.
func (pl *placement) placeMap(s *settings, inR string) error {
	em, err := resolve(s.emitMap)
	if err != nil || !outsideAll(em, inR, pl.outR, pl.dest, pl.staged, pl.repR, pl.repDest) {
		return exit.Usagef("%s", emitMapPlace)
	}
	if !outsideAll(em, s.trace, s.traceOut, s.metrics, s.metricsOut) {
		return exit.Usagef("%s", emitMapPlace)
	}
	return nil
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// destination is where a default output lands: in the roost's sanitized directory, with every directory on its path a
// real one. An existing destination is refused.
func destination(base, name string) (string, error) {
	if name == "" || name == "." || name == ".." || name == string(filepath.Separator) {
		return "", exit.Usagef("--in has no name to give the output")
	}
	sanitized := filepath.Join(base, filepath.FromSlash(roost.SanitizedDir))
	dest := filepath.Join(sanitized, name)
	for _, p := range []string{filepath.Dir(sanitized), sanitized} {
		info, err := os.Lstat(p)
		if errors.Is(err, fs.ErrNotExist) {
			return dest, nil
		}
		if err != nil || !info.IsDir() {
			return "", exit.Usagef("captures/sanitized is not a real directory")
		}
	}
	if _, err := os.Lstat(dest); !errors.Is(err, fs.ErrNotExist) {
		return "", exit.Usagef("the destination exists")
	}
	return dest, nil
}

const emitMapPlace = "--emit-map must be a new path outside the inputs, the outputs and the report"

// outsideAll says whether path p stands outside each of paths given, and holds none of them.
func outsideAll(p string, paths ...string) bool {
	for _, x := range paths {
		if x == "" {
			continue
		}
		r, err := resolve(x)
		if err != nil || inside(p, r) || inside(r, p) {
			return false
		}
	}
	return true
}

// placePaired places the report of a run with no --in, beside its trace output, else its metrics output, its
// paired outputs and its identity map, and returns the report as resolved.
func placePaired(s *settings) (string, error) {
	reportPath := s.report
	if reportPath == "" {
		reportPath = cmp.Or(s.traceOut, s.metricsOut) + reportSuffix
	}
	repR, err := resolve(reportPath)
	if err != nil || exists(repR) {
		return "", exit.Usagef("the report file exists")
	}
	if err := pairedPaths(s, repR); err != nil {
		return "", err
	}
	if s.emitMap != "" {
		if em, err := resolve(s.emitMap); err != nil || !outsideAll(em, s.trace, s.traceOut, s.metrics, s.metricsOut, repR) {
			return "", exit.Usagef("%s", emitMapPlace)
		}
	}
	return repR, nil
}

// pairedPaths checks the paired outputs' paths: new, outside the inputs and each other, and the metrics output one
// git ignores.
func pairedPaths(s *settings, others ...string) error {
	if (s.trace == "") != (s.traceOut == "") || (s.metrics == "") != (s.metricsOut == "") {
		return exit.Usagef("--trace and --trace-out, and --metrics and --metrics-out, are given together")
	}
	var outs []string
	for _, o := range []string{s.traceOut, s.metricsOut} {
		if o == "" {
			continue
		}
		r, err := resolve(o)
		if err != nil || exists(r) {
			return exit.Usagef("a paired output must be a new path")
		}
		for _, x := range append(append([]string{}, others...), outs...) {
			if x != "" && (inside(r, x) || inside(x, r)) {
				return exit.Usagef("a paired output must be outside the other outputs and the inputs")
			}
		}
		if !writableDir(filepath.Dir(r)) {
			return exit.Usagef("a paired output's directory cannot be written")
		}
		outs = append(outs, r)
	}
	// A trace output is a directory, which atrest.Open holds to being ignored as it makes it.
	if s.metricsOut != "" {
		if err := atrest.CheckIgnoredFile(outs[len(outs)-1]); err != nil {
			return err
		}
	}
	for _, i := range []string{s.trace, s.metrics} {
		if i == "" {
			continue
		}
		r, err := resolve(i)
		if err != nil {
			return exit.Usagef("a paired input is not usable")
		}
		for _, o := range append(slices.Clone(outs), others...) {
			if o == "" {
				continue
			}
			if inside(o, r) || inside(r, o) {
				return exit.Usagef("a paired output must be outside the inputs")
			}
		}
	}
	return nil
}
