// SPDX-License-Identifier: BSD-3-Clause

package importer

import (
	"cmp"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/marker"
)

// refusal is the import's refusal that an error from a reader stands for. It returns a sentinel, placed at most in a
// file of the format and a line of it, never the reader's error, which can quote the input or name a local path.
func refusal(err error) error {
	switch {
	case errors.Is(err, ErrUnsanitized), errors.Is(err, ErrLimit), errors.Is(err, ErrDefect), errors.Is(err, ErrMalformed):
		return err
	case errors.Is(err, capdir.ErrLimit), errors.Is(err, capdir.ErrLong):
		return ErrLimit
	case errors.Is(err, capdir.ErrFormat):
		return ErrVersion
	}
	if p, ok := errors.AsType[*capdir.Place](err); ok {
		switch {
		case p.Line > 0:
			return placed(ErrLine, p.File+" line "+strconv.Itoa(p.Line))
		case errors.Is(p.Err, fs.ErrNotExist):
			return placed(ErrNoFile, p.File)
		}
		return placed(ErrFile, p.File)
	}
	return ErrMalformed
}

// maxBytes is the most an import's byte limit counts, far past any input, so that a read adding to it never wraps.
const maxBytes = 1 << 62

// resolve fills the zero fields of l from the defaults; a negative field admits nothing, so is refused up front.
func resolve(l Limits) (Limits, error) {
	if min(l.Bytes, l.Held) < 0 || min(l.Records, l.Body, l.Headers, l.Header, l.AllHeaders, l.Entries) < 0 {
		return l, ErrLimit
	}
	d := defaults
	l.Bytes = min(l.Bytes, maxBytes)
	l.Bytes, l.Records, l.Body = cmp.Or(l.Bytes, d.Bytes), cmp.Or(l.Records, d.Records), cmp.Or(l.Body, d.Body)
	l.Headers, l.Header = cmp.Or(l.Headers, d.Headers), cmp.Or(l.Header, d.Header)
	l.AllHeaders, l.Entries, l.Held = cmp.Or(l.AllHeaders, d.AllHeaders), cmp.Or(l.Entries, d.Entries), cmp.Or(l.Held, d.Held)
	return l, nil
}

// An imported answer takes about 1.3 KiB past its bytes, measured on answers of a short path and no body, and each
// header a pair of strings held twice over while the list of them grows.
const (
	answerCost = 1300
	headerCost = 64
)

// heldWithin refuses answers that would hold more than lim takes once imported.
func heldWithin(lim Limits, answers []answer) error {
	var n int64
	for _, a := range answers {
		n += answerCost + int64(len(a.url()))
		if a.rec != nil {
			n += int64(len(a.rec.Body))
			for _, h := range a.rec.Headers {
				n += headerCost + int64(len(h.Name)+len(h.Value))
			}
		} else {
			if a.req.Body != nil {
				n += int64(a.req.Body.Len)
			}
			for _, h := range a.req.RespHeaders {
				n += headerCost + int64(len(h[0])+len(h[1]))
			}
		}
		if n > lim.Held {
			return ErrLimit
		}
	}
	return nil
}

// input is the path an import was given, made absolute, and the real path the operator's own symlinks lead to.
func input(path string) (given, real string, info fs.FileInfo, err error) {
	if given, err = filepath.Abs(path); err == nil {
		real, err = filepath.EvalSymlinks(given)
	}
	if err == nil {
		info, err = os.Stat(real)
	}
	if err != nil {
		return "", "", nil, placed(ErrNoInput, "")
	}
	return given, real, info, nil
}

// unmarked refuses an input with a marker in it or above it. in is open on the input directory: the marker is looked for
// in it and in every directory above, climbed by handle. The path given, which a symlink may have led elsewhere, is
// looked above by path, unless it is empty, which an input opened by handle alone has. Nothing of a marker is read, and an
// input that cannot be checked is refused.
func unmarked(given string, in *os.Root, entries int) error {
	marked := false
	err := walk(in, entries, func(_ string, e fs.DirEntry) error {
		if marked = marker.Marks(e); marked {
			return fs.SkipAll
		}
		return nil
	})
	if err == nil && !marked {
		marked, err = markedAbove(in)
	}
	// The climb sees the directories above what is read; this sees those above the path given. Two renames, one before
	// the root is opened and one after, can leave the climb on a clean tree while the path given is still marked.
	if err == nil && !marked && given != "" {
		marked, err = marker.Above(given)
	}
	switch {
	case errors.Is(err, ErrLimit):
		return err
	case err != nil:
		return placed(ErrTree, "")
	case marked:
		return ErrUnsanitized
	}
	return nil
}

// walkBatch is how many entries a walk reads of a directory at once.
const walkBatch = 256

// maxDepth is how many directories below the input a walk goes.
const maxDepth = 64

// walk calls f with each entry under root, its path and its entry, reading each directory a batch at a time,
// descending by handle and following no symlink. An entry past most, each file counted whether or not f takes it, or a
// directory past maxDepth, is refused with ErrLimit; f may return fs.SkipAll to stop.
func walk(root *os.Root, most int, f func(rel string, e fs.DirEntry) error) error {
	seen := 0
	if err := walkDir(root, ".", 0, most, &seen, f); !errors.Is(err, fs.SkipAll) {
		return err
	}
	return nil
}

func walkDir(dir *os.Root, rel string, depth, most int, seen *int, f func(rel string, e fs.DirEntry) error) error {
	d, err := dir.Open(".")
	if err != nil {
		return err
	}
	defer d.Close()
	for {
		batch, rerr := d.ReadDir(walkBatch)
		for _, e := range batch {
			if *seen++; *seen > most {
				return ErrLimit
			}
			child := path.Join(rel, e.Name())
			if err := f(child, e); err != nil {
				return err
			}
			if !e.IsDir() {
				continue
			}
			if depth == maxDepth {
				return ErrLimit
			}
			sub, err := dir.OpenRoot(e.Name())
			if err != nil {
				return err
			}
			err = walkDir(sub, child, depth+1, most, seen, f)
			if cerr := sub.Close(); err == nil {
				err = cerr
			}
			if err != nil {
				return err
			}
		}
		if rerr == io.EOF {
			return nil
		}
		if rerr != nil {
			return rerr
		}
	}
}

// Import reads the capture directory at path; anything else is refused by its shape, unopened and before any marker.
func Import(path string, opts Options) (*Store, Report, error) {
	lim, err := resolve(opts.Limits)
	if err != nil {
		return nil, Report{}, err
	}
	given, real, info, err := input(path)
	if err != nil {
		return nil, Report{}, err
	}
	if !info.IsDir() {
		return nil, Report{}, placed(ErrNotDir, "")
	}
	s, rep, err := importDir(given, real, opts, lim)
	if err != nil {
		return nil, Report{}, refusal(err)
	}
	return s, rep, nil
}

// ImportRoot reads the sanitized capture name of the roost root, at captures/sanitized/name, as Import reads a capture
// directory. Each directory of the path is opened by handle from the one above, and a symlink at any of them, or a
// shape that is not a directory, is refused unopened; what the roost does not hold is ErrAbsent.
func ImportRoot(root *os.Root, name string, opts Options) (*Store, Report, error) {
	lim, err := resolve(opts.Limits)
	if err != nil {
		return nil, Report{}, err
	}
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\x00") {
		return nil, Report{}, placed(ErrName, "")
	}
	dir, err := openBelow(root, "captures", "sanitized", name)
	if err != nil {
		return nil, Report{}, err
	}
	defer dir.Close()
	s, rep, err := importRoot("", dir, opts, lim)
	if err != nil {
		return nil, Report{}, refusal(err)
	}
	return s, rep, nil
}

// openBelow opens the directory root holds at the path of names, one component at a time, each opened from the last. A
// component that is absent makes the whole ErrAbsent; one that is a link, or no directory, or that is not the directory
// that was looked at once it is open, is ErrPath.
func openBelow(root *os.Root, names ...string) (*os.Root, error) {
	cur := root
	for _, n := range names {
		next, err := openDir(cur, n)
		if cur != root {
			cur.Close()
		}
		if err != nil {
			return nil, err
		}
		cur = next
	}
	return cur, nil
}

func openDir(in *os.Root, name string) (*os.Root, error) {
	fi, err := in.Lstat(name)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, ErrAbsent
	case err != nil || !fi.IsDir():
		return nil, placed(ErrPath, "")
	}
	dir, err := in.OpenRoot(name)
	if err != nil {
		return nil, placed(ErrPath, "")
	}
	f, err := dir.Open(".")
	if err != nil {
		dir.Close()
		return nil, placed(ErrPath, "")
	}
	defer f.Close()
	if now, err := f.Stat(); err != nil || !os.SameFile(fi, now) {
		dir.Close()
		return nil, placed(ErrPath, "")
	}
	return dir, nil
}

// ImportRecords reads the answers held in memory, as Import reads a capture directory, and under the
// same limits. The records are the caller's still: the import does not change them, and a body it keeps is
// the caller's bytes, which the store copies when it is read.
func ImportRecords(recs []Record, opts Options) (*Store, Report, error) {
	lim, err := resolve(opts.Limits)
	if err != nil {
		return nil, Report{}, err
	}
	if err := recordsWithin(lim, recs); err != nil {
		return nil, Report{}, refusal(err)
	}
	own := slices.Clone(recs)
	b := builder{family: opts.Family, families: opts.Families, label: opts.Label, lim: lim, answers: make([]answer, len(own)),
		defects: opts.Defects, keep: opts.Undeclared}
	for i := range own {
		b.answers[i] = answer{rec: &own[i], n: i}
	}
	if err := heldWithin(lim, b.answers); err != nil {
		return nil, Report{}, refusal(err)
	}
	s, rep, err := b.build()
	if err != nil {
		return nil, Report{}, refusal(err)
	}
	return s, rep, nil
}

// recordsWithin refuses records past the limits a capture directory is read under.
func recordsWithin(lim Limits, recs []Record) error {
	if len(recs) > lim.Records {
		return ErrLimit
	}
	all := 0
	for _, r := range recs {
		all += len(r.Headers)
		if len(r.Body) > lim.Body || len(r.Headers) > lim.Headers || all > lim.AllHeaders {
			return ErrLimit
		}
		for _, h := range r.Headers {
			if len(h.Name)+len(h.Value) > lim.Header {
				return ErrLimit
			}
		}
	}
	return nil
}

// toolBounds are the capture tool's bounds on a directory; a test lowers them.
var toolBounds = capdir.CaptureBounds

// dirBounds are the bounds a capture directory recording c is opened under: the capture tool's own, which sanitize
// and confirm open it under, or lim's where lim is tighter, on each field.
func dirBounds(c capdir.Capture, lim Limits) capdir.Bounds {
	b := toolBounds(c, lim.Bytes)
	b.Lines, b.Headers, b.Header = min(b.Lines, lim.Records), min(b.Headers, lim.Headers), min(b.Header, lim.Header)
	// Held stays lim's: the tool's share of the total would shrink with a low byte limit, which it does not bound.
	b.AllHeaders, b.Held = min(b.AllHeaders, lim.AllHeaders), lim.Held/4
	return b
}

func importDir(given, real string, opts Options, lim Limits) (*Store, Report, error) {
	root, err := os.OpenRoot(real)
	if err != nil {
		return nil, Report{}, placed(ErrNoInput, "")
	}
	defer root.Close()
	return importRoot(given, root, opts, lim)
}

// importRoot reads the capture directory root is open on; given is the path it was named by, or empty for one opened by
// handle alone.
func importRoot(given string, root *os.Root, opts Options, lim Limits) (*Store, Report, error) {
	if err := unmarked(given, root, lim.Entries); err != nil {
		return nil, Report{}, err
	}
	c, err := capdir.ReadCapture(root)
	if err != nil {
		return nil, Report{}, err
	}
	d, err := capdir.OpenRoot(root, dirBounds(c, lim))
	if err != nil {
		return nil, Report{}, err
	}
	defer d.Close()
	if err := d.EachLink(func(capdir.Link) error { return nil }); err != nil {
		return nil, Report{}, err
	}
	b := builder{family: cmp.Or(opts.Family, d.Capture.Family), families: opts.Families,
		label: cmp.Or(opts.Label, d.Capture.PlatformID), lim: lim, dir: d, defects: opts.Defects, keep: opts.Undeclared}
	var sessionRoot *capdir.Request
	crawledRoot := false
	for i := range d.Requests {
		r := &d.Requests[i]
		if r.Phase == capdir.PhaseSession && r.Method == "GET" && strings.TrimSuffix(r.URL, "/") == redfishRoot &&
			r.Status/100 == 2 {
			sessionRoot = r
		}
		crawledRoot = crawledRoot ||
			r.Phase == capdir.PhaseCrawl && r.Status != 0 && strings.TrimSuffix(r.URL, "/") == redfishRoot
		if r.Phase != capdir.PhaseCrawl && r.Phase != capdir.PhaseProbe || r.Status == 0 {
			continue
		}
		if r.Body != nil && r.Body.Len > lim.Body {
			return nil, Report{}, ErrLimit
		}
		if r.Phase == capdir.PhaseCrawl || strings.Contains(r.URL, "?") {
			b.answers = append(b.answers, answer{req: r})
		}
	}
	// capture reads the root, in either form, in its session phase, so its crawl may never fetch it again. Its last 2xx
	// answer there is the root only when the crawl answered neither form.
	if sessionRoot != nil && !crawledRoot {
		if sessionRoot.Body != nil && sessionRoot.Body.Len > lim.Body {
			return nil, Report{}, ErrLimit
		}
		b.answers = append([]answer{{req: sessionRoot}}, b.answers...)
	}
	if err := b.probeLines(); err != nil {
		return nil, Report{}, err
	}
	if err := heldWithin(lim, b.answers); err != nil {
		return nil, Report{}, err
	}
	s, rep, err := b.build()
	if err == nil {
		s.volatile, s.hasVolatile = d.Volatile, true
		rep.Read = d.Read()
		rep.States, rep.Unit = slices.Clone(d.Capture.States), d.Capture.Unit
		crawl := d.Capture.Limits
		rep.Crawl = &crawl
		rep.Moved = d.Capture.HostState.Changed != nil && *d.Capture.HostState.Changed
	}
	return s, rep, err
}
