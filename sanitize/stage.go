// SPDX-License-Identifier: BSD-3-Clause

package sanitize

import (
	"cmp"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/sineferro/tyto/internal/atrest"
	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/marker"
	"github.com/sineferro/tyto/roost"
)

// made is the output as makeOutput made it.
type made struct {
	out    string // the directory or file the output is written to
	staged string // a default output's staging directory
	marked string // the marker an output carries until it is clean
	report string // the report, reserved
}

// makeOutput makes the output, marked, and reserves its report. It comes last, so a refusal until now has made
// nothing. The output is written and scanned where it is made, and loses its marker only on a clean run, before a
// default output moves to its destination.
func (r *runner) makeOutput(s *settings, in *input, pl *placement) (*made, error) {
	now := r.clk.Now()
	m := &made{report: pl.repR}
	if pl.explicit {
		if err := r.makeExplicit(s, m, now); err != nil {
			return nil, err
		}
	} else {
		dir, err := atrest.Open("", pl.staged, "sanitized", now)
		if err != nil {
			return nil, err
		}
		m.staged, m.out = dir.Path, dir.Path
		r.undo = append(r.undo, removing(m.staged))
	}
	if err := reserve(m.report); err != nil {
		return nil, err
	}
	r.undo = append(r.undo, func() { os.Remove(m.report) })
	step("output", cmp.Or(m.staged, m.out))
	if in.form != formCapture {
		dir := cmp.Or(m.staged, m.out)
		m.marked = filepath.Join(dir, marker.Name)
		if err := marker.Create(dir, marker.Sanitize, capdir.Format, now); err != nil {
			return nil, refusal(atrest.Kind(err), "the output's marker could not be made")
		}
	}
	if in.form == formCapture {
		m.marked = filepath.Join(m.out, marker.Name)
	}
	return m, nil
}

// makeExplicit makes the output --out names.
func (r *runner) makeExplicit(s *settings, m *made, now time.Time) error {
	dir, err := atrest.Open("", s.out, "sanitized", now)
	if err != nil {
		return err
	}
	m.out = dir.Path
	r.undo = append(r.undo, removing(m.out))
	return nil
}

// promote moves staged to dest, which it makes first so one that appeared since is never replaced, and the report,
// when there is one, to repDest.
func promote(base, staged, dest, report, repDest string) error {
	root, err := os.OpenRoot(base)
	if err != nil {
		return err
	}
	defer root.Close()
	rel := func(p string) string {
		r, _ := filepath.Rel(base, p)
		return r
	}
	sanitized := filepath.FromSlash(roost.SanitizedDir)
	for _, d := range []string{filepath.Dir(sanitized), sanitized} {
		if err := root.Mkdir(d, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
		if info, err := root.Lstat(d); err != nil || !info.IsDir() {
			return errInput
		}
	}
	if err := root.Mkdir(rel(dest), 0o700); err != nil {
		return err
	}
	// A rename onto the directory just made may not replace it, so the entries move one by one into it.
	entries, err := fs.ReadDir(root.FS(), rel(staged))
	if err != nil {
		return errors.Join(err, root.Remove(rel(dest)))
	}
	var moved []string
	undo := func(err error) error {
		for _, name := range slices.Backward(moved) {
			err = errors.Join(err, root.Rename(filepath.Join(rel(dest), name), filepath.Join(rel(staged), name)))
		}
		return errors.Join(err, root.Remove(rel(dest)))
	}
	for _, e := range entries {
		if err = root.Rename(filepath.Join(rel(staged), e.Name()), filepath.Join(rel(dest), e.Name())); err != nil {
			return undo(err)
		}
		moved = append(moved, e.Name())
	}
	if repDest != "" {
		if err := root.Rename(rel(report), rel(repDest)); err != nil {
			return undo(err)
		}
	}
	// Everything has moved: an emptied staging directory left behind is no failed move.
	_ = root.Remove(rel(staged))
	return nil
}

// unpromote moves a promoted output back from dest into staged, which promote removed or left empty, and removes dest; then the
// report goes back from repDest to report. The output goes first, since it is what must be marked again.
func unpromote(base, staged, dest, report, repDest string) error {
	root, err := os.OpenRoot(base)
	if err != nil {
		return err
	}
	defer root.Close()
	rel := func(p string) string {
		r, _ := filepath.Rel(base, p)
		return r
	}
	if err := root.Mkdir(rel(staged), 0o700); errors.Is(err, fs.ErrExist) {
		// Only the directory promote emptied and left: entries in one are never replaced.
		if left, rerr := fs.ReadDir(root.FS(), rel(staged)); rerr != nil || len(left) != 0 {
			return errors.Join(err, rerr)
		}
	} else if err != nil {
		return err
	}
	entries, err := fs.ReadDir(root.FS(), rel(dest))
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := root.Rename(filepath.Join(rel(dest), e.Name()), filepath.Join(rel(staged), e.Name())); err != nil {
			return err
		}
	}
	if err := root.Remove(rel(dest)); err != nil || repDest == "" {
		return err
	}
	return root.Rename(rel(repDest), rel(report))
}

// reserve makes path a new empty file, private to its owner, which the report is later written into.
func reserve(path string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return exit.Usagef("the report file exists or cannot be made")
	}
	return f.Close()
}
