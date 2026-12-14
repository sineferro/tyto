// SPDX-License-Identifier: BSD-3-Clause

package author

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/platform/profile"
	"github.com/sineferro/tyto/roost"
	"github.com/sineferro/tyto/sanitize"
)

// The refusals of the aids, in fixed words that quote nothing of a capture. A roost that is not a directory is the
// roost package's own, and a capture the importer refuses is the importer's.
var (
	ErrCapture = errors.New("author: the capture is not one of the roost's sanitized captures")
	ErrReport  = errors.New("author: the capture's sanitize report is missing or does not verify")
	ErrFamily  = errors.New("author: the capture is of a family the roost and tyto do not have")
	ErrKey     = errors.New("author: the capture gives no image, or relayed controller's level, that its family's key reads")
	ErrRelays  = errors.New("author: the capture relays a controller its image's profile does not")
	ErrTree    = errors.New("author: the platform tree or machine is not named as an id")
	ErrExists  = errors.New("author: a file to write is there already")
	ErrBounds  = errors.New("author: the files to write pass the bounds on a scaffold")
	ErrWrite   = errors.New("author: a file cannot be written")
	ErrVerify  = errors.New("author: the capture could not be verified")
	ErrLists   = errors.New("author: the denylist or waivers file is not there")
	// ErrInterrupted is a scaffold whose context ended before it wrote every file; it removed those it wrote.
	ErrInterrupted = errors.New("author: the scaffold was interrupted before it wrote every file")
	// ErrLeft is a scaffold that could not remove all it wrote once it failed or was interrupted; it wraps why.
	ErrLeft = errors.New("author: what the scaffold wrote could not all be removed")
)

// Request is what the aids are asked of: the roost, the sanitized capture of it, and for a scaffold the name of the
// platform tree to write and, optionally, of the machine.
type Request struct {
	// Roost is the roost's directory.
	Roost string
	// Capture is a sanitized capture of the roost: its name in captures/sanitized, or its directory there.
	Capture string
	// Platform and Machine name what a scaffold writes; a Machine left empty writes none.
	Platform, Machine string
	// Denylist and Waivers are the files tyto capture verify takes as --denylist and --waivers, which the capture's report
	// is verified with; empty is none.
	Denylist, Waivers string
}

// verifyReport is the verify of the sanitizer, which a test replaces to reach what a capture it would refuse holds.
var verifyReport = sanitize.Verify

// importLimits bound the import of a capture; the importer's own where zero, which a test lowers.
var importLimits importer.Limits

// opened is a capture read: the roost it is of, its families, and what the importer made of it.
type opened struct {
	roost *roost.Roost
	name  string
	table profile.Table
	store *importer.Store
	rep   importer.Report
	sets  bound // the sets of the roost's trees that name the capture
}

func (o *opened) close() { o.roost.Close() }

// open reads the capture of req as a roost holds it, after its report verifies. A capture is read only once it has no
// marker and a report that holds it to the rule files it was swept with, so what is read is what the sanitizer left.
func open(req Request, strict bool) (o *opened, err error) {
	r, err := roost.Open(req.Roost)
	if err != nil {
		return nil, err
	}
	o = &opened{roost: r}
	defer func() {
		if err != nil {
			r.Close()
		}
	}()
	if o.name, err = nameOf(req); err != nil {
		return nil, err
	}
	if err = verified(r, req, o.name); err != nil {
		return nil, err
	}
	if o.table, err = profile.Families(r.Families()); err != nil {
		return nil, err
	}
	if o.sets, err = setsNaming(r, o.name); err != nil && strict {
		return nil, err
	}
	opts := importer.Options{Families: o.table, Limits: importLimits, Defects: o.sets.faults()}
	if o.store, o.rep, err = importer.ImportRoot(r.Dir(), o.name, opts); err != nil {
		return nil, err
	}
	if !o.table.Has(o.store.Family()) {
		return nil, ErrFamily
	}
	return o, nil
}

// nameOf is the name of the capture a request gives, which is one of the roost's: a directory is taken for the capture it
// is only where it is one of the roost's.
func nameOf(req Request) (string, error) {
	if roost.ValidID(req.Capture) {
		return req.Capture, nil
	}
	dir, err := filepath.Abs(req.Capture)
	if err != nil {
		return "", ErrCapture
	}
	base, err := filepath.Abs(filepath.Join(req.Roost, roost.SanitizedDir))
	if err != nil || filepath.Dir(dir) != base || !roost.ValidID(filepath.Base(dir)) {
		return "", ErrCapture
	}
	return filepath.Base(dir), nil
}

// verified refuses a capture that carries the marker, or whose report is not beside it or does not verify.
func verified(r *roost.Roost, req Request, name string) error {
	at := roost.SanitizedDir + "/" + name
	if _, err := r.Dir().Lstat(at + "/UNSANITIZED"); err == nil {
		return importer.ErrUnsanitized
	} else if !errors.Is(err, fs.ErrNotExist) {
		return ErrCapture
	}
	switch fi, err := r.Dir().Lstat(at); {
	case errors.Is(err, fs.ErrNotExist), err == nil && !fi.IsDir():
		return ErrCapture
	case err != nil:
		return ErrCapture
	}
	if fi, err := r.Dir().Lstat(at + ".sanitize-report.json"); err != nil || !fi.Mode().IsRegular() {
		return ErrReport
	}
	abs, err := filepath.Abs(req.Roost)
	if err != nil {
		return ErrCapture
	}
	flags := map[string]string{"in": filepath.Join(abs, roost.SanitizedDir, name), "roost": abs}
	for name, file := range map[string]string{"denylist": req.Denylist, "waivers": req.Waivers} {
		if file == "" {
			continue
		}
		if fi, err := os.Stat(file); err != nil || !fi.Mode().IsRegular() {
			return ErrLists
		}
		flags[name] = file
	}
	return verdict(verifyReport(sanitize.Env{Stdout: io.Discard, Stderr: io.Discard}, flags))
}

// verdict is the refusal a verify that failed is: a finding, or input it cannot use, is the capture's report refused, and
// anything else is a failure of the check itself.
func verdict(err error) error {
	if err == nil {
		return nil
	}
	var typed *exit.Error
	if errors.As(err, &typed) && (typed.Kind == exit.Findings || typed.Kind == exit.Usage) {
		return ErrReport
	}
	return ErrVerify
}
