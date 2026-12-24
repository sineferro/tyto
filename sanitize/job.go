// SPDX-License-Identifier: BSD-3-Clause

package sanitize

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sineferro/tyto/internal/atrest"
	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/identity"
	"github.com/sineferro/tyto/internal/marker"
	"github.com/sineferro/tyto/internal/rules"
)

// job is what a run sanitizes and how: the input read, the originals collected, and the pseudonyms drawn.
type job struct {
	*runner
	set       *rules.Set
	deny      []string
	waivers   []Waiver
	key       []byte
	opts      identity.Options
	c         *collector
	plan      *plan
	form      form
	in, inR   string
	keepLogs  bool
	dropETags bool
	lim       limits
	ignored   int

	d       *capdir.Dir
	line    []byte
	leaf    string
	ipmi    []ipmiFile
	also    []string // the paired outputs written with the output: a trace's directory, the metrics file
	fileOut bool     // the output is the metrics file alone, which is one file
	written *written
	scanned *scanResult
	kept    []finding
}

// read opens the input, a capture directory, and collects its originals.
func (j *job) read() error {
	dir := j.inR
	root, err := os.OpenRoot(dir)
	if err != nil {
		return exit.Usagef("the input is not a capture directory it can read")
	}
	j.temp = append(j.temp, func() { root.Close() })
	// The marker is read first, so a directory without one is refused before the rest of it is read.
	if j.line, err = capdir.ReadMarkerIn(root); err != nil {
		return exit.Usagef("the input has no usable marker")
	}
	d, err := openIn(root, dir, j.lim, "input")
	if errors.Is(err, capdir.ErrLimit) {
		return exit.Usagef("the input passes a limit")
	}
	if err != nil {
		return exit.Usagef("the input is not a capture directory it can read")
	}
	j.temp = append(j.temp, func() { d.Close() })
	j.d = d
	if j.ignored, err = countIgnored(root, d); err != nil {
		return exit.Usagef("the input cannot be listed")
	}
	step("held", j.in)
	most := capdir.BodyLimit(d.Capture, j.lim.body)
	read := func(r capdir.Request) ([]byte, error) {
		if err := j.ctx.Err(); err != nil {
			return nil, err
		}
		if int64(r.Body.Len) > most {
			return nil, capdir.ErrLimit
		}
		return d.Body(r)
	}
	if err := j.c.collect(d, read, !j.keepLogs); err != nil {
		if stop := j.stopped(); stop != nil {
			return stop
		}
		if errors.Is(err, errTooMany) {
			return exit.Usagef("the input holds too many identifiers")
		}
		if errors.Is(err, capdir.ErrLimit) {
			return exit.Usagef("the input passes a limit")
		}
		return exit.Usagef("the input differs from its records or passes a limit")
	}
	j.leaf = strings.ToLower(d.Capture.TLS.LeafSHA256)
	return nil
}

func (j *job) draw() error {
	c := j.c
	draw := func() (*plan, error) {
		members := names{all: c.names.all, word: c.isWord, vendor: c.isVendor}
		return buildPlan(j.key, c.list, j.opts, j.leaf, j.set, members, maxValueBytes-c.bytes, c.aliases, c.classedBy)
	}
	p, err := draw()
	if errors.Is(err, identity.ErrIPv4Full) && c.dropShapedIPv4() {
		p, err = draw()
	}
	if p != nil {
		p.versions, p.common = c.guards.versions, c.common
	}
	switch {
	case errors.Is(err, errTooMany):
		return exit.Usagef("the input holds too many identifiers")
	case errors.Is(err, identity.ErrIPv4Full):
		return exit.Usagef("the input holds more IPv4 addresses than the reserved networks")
	case errors.Is(err, identity.ErrExhausted):
		return exit.Usagef("the input holds too many identifiers of one shape")
	case err != nil:
		return refusal(exit.Internal, "a pseudonym could not be drawn")
	}
	j.plan = p
	return nil
}

// write sweeps the input into out, and scans what it wrote.
func (j *job) write(out string) error {
	p := j.plan
	if j.form == formIPMI {
		j.written = &written{types: map[string]int{}}
		files, err := writeIPMI(out, j.ipmi, p, j.written)
		if err != nil {
			return refusal(atrest.Kind(err), "the output could not be written")
		}
		j.scanned, err = scanIPMI(files, j.deny, j.waivers, j.scanOptions())
		return j.scanFailed(err)
	}
	e := &etagDrop{}
	if j.dropETags {
		var err error
		if e, err = j.droppedTags(); err != nil {
			return err
		}
		p = j.plan
	}
	w, err := write(j.ctx, out, j.line, j.d, j.c, p, e)
	if stop := j.stopped(); stop != nil {
		return stop
	}
	if errors.Is(err, capdir.ErrLong) || errors.Is(err, capdir.ErrHeader) {
		return exit.Usagef("a line the sweep lengthens passes the line or header limit")
	}
	if err != nil {
		return refusal(atrest.Kind(err), "the output could not be written")
	}
	j.written = w
	j.scanned, err = scanTree(out, j.lim, "output", j.set, j.deny, j.waivers, j.scanOptions())
	return j.scanFailed(err)
}

func (j *job) scanFailed(err error) error {
	switch {
	case errors.Is(err, errTooFindings):
		return exit.Usagef("the input holds too many residual findings")
	case errors.Is(err, capdir.ErrLimit):
		return exit.Usagef("what the sweep made passes a limit")
	case err != nil:
		return refusal(exit.Internal, "the output could not be scanned")
	}
	return nil
}

func (j *job) scanOptions() scanOptions {
	return scanOptions{originals: j.plan.sw.spans, regenerated: j.plan.regenerated, kept: j.written.kept,
		words: j.written.words, opaque: j.written.opaque, pages: j.written.pages, live: j.c.liveSet()}
}

// report writes the report and returns the unwaived findings. An output that will lose its marker is hashed
// without it, as a trace output always is, whose files are named under trace/; out is empty for a run that wrote
// only paired outputs.
func (j *job) report(out, reportPath string) (int, error) {
	open := 0
	for _, f := range j.scanned.findings {
		if !f.Waived {
			open++
		}
	}
	unmarked := func(name string) bool { return name == marker.Name }
	var lines []string
	var err error
	switch {
	case out == "":
	case j.fileOut:
		var line string
		line, err = fileLine(out, filepath.Base(out))
		lines = []string{line}
	case open == 0:
		lines, err = treeLines(out, "", unmarked)
	default:
		lines, err = treeLines(out, "", nil)
	}
	for _, o := range j.also {
		if err != nil {
			break
		}
		var more []string
		if info, serr := os.Stat(o); serr == nil && info.IsDir() {
			more, err = treeLines(o, "trace/", unmarked)
		} else {
			var line string
			line, err = fileLine(o, "metrics.prom")
			more = []string{line}
		}
		lines = append(lines, more...)
	}
	sum := hashLines(lines)
	if err != nil {
		return 0, refusal(exit.Internal, "the output could not be hashed")
	}
	p, w, c := j.plan, j.written, j.c
	doc := reportDoc{Report: 2, Findings: j.scanned.findings, UnusedWaivers: unused(j.waivers, j.scanned.used),
		Rules: j.set.Files(), OutputSHA256: sum, Review: j.scanned.review, Ignored: j.ignored, Drops: []map[string]string{},
		DroppedETags: []map[string]string{}}
	doc.Counts.Classes, doc.Counts.Types = map[string]int{}, map[string]int{}
	doc.Counts.Redacted, doc.Counts.ErrorPages = w.redacted, w.errorPages
	for t, n := range w.types {
		// A type is a schema's name; one that is not a plain name may hold anything, so it shows as hidden.
		if strings.Trim(t, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_") != "" {
			t = hidden
		}
		doc.Counts.Types[maskWith(p.sw.masks, t)] += n
	}
	distinct := map[string]bool{}
	for _, o := range c.list {
		if k := string(o.Class) + "\x00" + o.Class.Canon(o.Value); !distinct[k] {
			distinct[k] = true
			doc.Counts.Classes[string(o.Class)]++
		}
	}
	doc.Counts.Fallbacks = len(c.fallbacks)
	for _, u := range w.etags {
		doc.DroppedETags = append(doc.DroppedETags, map[string]string{"url": maskWith(p.sw.masks, u)})
	}
	for _, u := range w.drops {
		doc.Drops = append(doc.Drops, map[string]string{"url": maskWith(p.sw.masks, u)})
	}
	if doc.Findings == nil {
		doc.Findings = []finding{}
	}
	if doc.UnusedWaivers == nil {
		doc.UnusedWaivers = []Waiver{}
	}
	if doc.Review == nil {
		doc.Review = []reviewEntry{}
	}
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return 0, refusal(exit.Internal, "the report could not be made")
	}
	if err := os.WriteFile(reportPath, append(data, '\n'), 0o600); err != nil {
		return 0, refusal(atrest.Kind(err), "the report could not be written")
	}
	for _, x := range j.scanned.findings {
		if class, ok := strings.CutPrefix(x.Matcher, keptPrefix); ok && x.Kind == kindKept && printedKept[identity.Class(class)] {
			j.kept = append(j.kept, x)
		}
	}
	return open, nil
}

// fileLine is the line of an output's hash for the file at path, by name.
func fileLine(path, name string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return sumLine(name, h.Sum(nil)), nil
}

// sumLine is a file's line of an output's hash: its name, a NUL, its SHA-256 in hex and a newline.
func sumLine(name string, sum []byte) string { return name + "\x00" + hex.EncodeToString(sum) + "\n" }

// treeLines are the lines of an output's hash for each regular file of the directory, each path after prefix. A
// file skip names is left out.
func treeLines(dir, prefix string, skip func(name string) bool) ([]string, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	var names []string
	err = fs.WalkDir(root.FS(), ".", func(p string, e fs.DirEntry, err error) error {
		if err == nil && e.Type().IsRegular() && (skip == nil || !skip(p)) {
			names = append(names, p)
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	var lines []string
	buf := make([]byte, 32<<10)
	for _, name := range names {
		f, err := root.Open(name)
		if err != nil {
			return nil, err
		}
		h := sha256.New()
		_, err = io.CopyBuffer(h, struct{ io.Reader }{f}, buf) // the file alone would make a buffer of its own
		f.Close()
		if err != nil {
			return nil, err
		}
		lines = append(lines, sumLine(prefix+name, h.Sum(nil)))
	}
	return lines, nil
}

// hashLines is the SHA-256 of an output's lines, sorted.
func hashLines(lines []string) string {
	slices.Sort(lines)
	all := sha256.New()
	for _, l := range lines {
		all.Write([]byte(l))
	}
	return hex.EncodeToString(all.Sum(nil))
}
