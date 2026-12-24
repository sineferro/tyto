// SPDX-License-Identifier: BSD-3-Clause

package sanitize

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/format/trace"
	"github.com/sineferro/tyto/internal/marker"
	"github.com/sineferro/tyto/internal/marker/unmark"
	"github.com/sineferro/tyto/internal/rules"
)

// TraceFinding is one unwaived finding of a trace scan: the file, relative to the trace's directory, the place in
// it as the report shows one, and what found it.
type TraceFinding struct{ File, Pointer, Matcher string }

// TraceScan is a residual scan of a trace output, which holds the output's directory open from its first read
// until Close, so all it judges, reads and removes is of that one directory.
type TraceScan struct {
	Header   trace.Header
	Findings []TraceFinding
	// Sum is the hash of the files the trace names, each as read once for the scan, as a stamp names an output's.
	Sum string
	// Strays says the directory holds an entry the trace does not name.
	Strays bool
	// Flagged are the seqs, in order, of the lines the scan's flag picked.
	Flagged []int
	dir     string
	root    *os.Root
	handle  *os.File
	sums    map[string][sha256.Size]byte // each file the scan read, the trace's own among them
}

// ScanTrace runs on the trace at dir the residual scan sanitize runs on its trace output, with the denylist and
// waiver files when they are named; a waiver names its file as the report does, under trace/, or relative to dir.
// The trace's marker may be missing. flag picks lines of the same read for the caller's own rule. The caller
// closes the scan.
func ScanTrace(dir, denylist, waiverFile string, flag func(trace.Line) bool) (*TraceScan, error) {
	deny, waivers, err := lists(denylist, waiverFile)
	if err != nil {
		return nil, err
	}
	for i, w := range waivers {
		if !strings.HasPrefix(w.File, "trace/") {
			waivers[i].File = "trace/" + w.File
		}
	}
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
		return nil, errTraceRead
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, errTraceRead
	}
	ts := &TraceScan{dir: dir, root: root}
	if ts.handle, err = root.Open("."); err != nil {
		ts.Close()
		return nil, errTraceRead
	}
	if err := ts.scan(deny, waivers, flag); err != nil {
		ts.Close()
		return nil, err
	}
	return ts, nil
}

func (ts *TraceScan) scan(deny []string, waivers []Waiver, flag func(trace.Line) bool) error {
	tr, err := readTraceRoot(ts.root, ts.dir, limits{total: capdir.DefaultTotal, body: capdir.DefaultBody}, traceCost(), true,
		false)
	if err != nil {
		return err
	}
	// A small error page is swept as text by sanitize, so its scan raises no notice.
	pages := map[string]bool{}
	for _, rec := range tr.recs {
		if l := rec.Line; l != nil && l.RespBody != nil && l.RespBody.File != "" &&
			errorPageOf(l.Status.Code, fieldPairs(l.RespHeaderList), int(l.RespBody.Stored)) {
			pages["trace/"+l.RespBody.File] = true
		}
	}
	// A trace names its rules but holds none of them, so its bodies are read for credentials by base's alone: what a
	// roost's rule replaced as a secret is a redaction there; what one kept or drew in another class needs a waiver.
	base, err := ruleSet("", "")
	if err != nil {
		return err
	}
	sc, err := newScanner(scanOptions{pages: pages, creds: base}, deny)
	if err != nil {
		return err
	}
	if err := scanPaired(sc, tr, ""); err != nil {
		return err
	}
	res, err := sc.done(waivers)
	if err != nil {
		return err
	}
	ts.Header = tr.header
	for _, f := range res.findings {
		if !f.Waived {
			ts.Findings = append(ts.Findings, TraceFinding{File: strings.TrimPrefix(f.File, "trace/"), Pointer: f.Pointer,
				Matcher: f.Matcher})
		}
	}
	for _, rec := range tr.recs {
		if rec.Line != nil && flag(*rec.Line) {
			ts.Flagged = append(ts.Flagged, rec.Line.Seq)
		}
	}
	slices.Sort(ts.Flagged)
	sums := map[string][sha256.Size]byte{trace.File: tr.whole}
	for name, s := range tr.sums {
		sums[name] = s
	}
	ts.Sum, ts.sums = treeSum(sums), sums
	if ts.Strays, err = ts.strays(); err != nil {
		return errTraceRead
	}
	return nil
}

// strays says whether the directory holds an entry but the trace, its sidecars, their directory and the marker.
func (ts *TraceScan) strays() (bool, error) {
	found := false
	err := fs.WalkDir(ts.root.FS(), ".", func(rel string, d fs.DirEntry, err error) error {
		_, read := ts.sums[rel]
		switch {
		case err != nil:
			return err
		case rel == ".", rel == "bodies" && d.IsDir(), rel == marker.Name && marker.Marks(d):
		case read && !d.IsDir():
		default:
			found = true
			return fs.SkipAll
		}
		return nil
	})
	return found, err
}

// Marker is the head of the marker at the directory's root, read only when it is a regular file, never waiting on
// one that is not.
func (ts *TraceScan) Marker() ([]byte, error) {
	before, err := ts.root.Lstat(marker.Name)
	if err != nil || !before.Mode().IsRegular() {
		return nil, errors.New("sanitizer: no marker file")
	}
	f, err := ts.root.OpenFile(marker.Name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if now, err := f.Stat(); err != nil || !os.SameFile(before, now) {
		return nil, errors.New("sanitizer: the marker changed")
	}
	return io.ReadAll(io.LimitReader(f, 4<<10))
}

// Unmark removes the marker of the directory scanned, through the handle held since its first read.
func (ts *TraceScan) Unmark() error { return unmark.RemoveFrom(ts.handle) }

// Close lets the directory go.
func (ts *TraceScan) Close() error {
	var err error
	if ts.handle != nil {
		err = ts.handle.Close()
	}
	return errors.Join(err, ts.root.Close())
}

// scanPaired scans the paired outputs: every string of every written trace line, then each sidecar in record order,
// one at a time, as the capture's bodies are scanned; then the metrics, line by line.
func scanPaired(s *scanner, tr *traceIn, metricsOut string) error {
	if tr != nil {
		if err := scanTraceLines(s, tr); err != nil {
			return err
		}
		// The registries are read first, as an answer may come before the registry of its attributes.
		for _, read := range []func(*scanner, *traceIn, *trace.Line, side) error{readSide, scanSide} {
			for _, rec := range tr.recs {
				if rec.Line == nil {
					continue
				}
				if err := eachSide(rec.Line, func(sd side) error { return read(s, tr, rec.Line, sd) }); err != nil {
					return err
				}
			}
			s.budget.settled()
		}
	}
	if metricsOut != "" {
		data, err := os.ReadFile(metricsOut)
		if err != nil {
			return err
		}
		n := 0
		for line := range strings.Lines(string(data)) {
			n++
			if err := s.text(where{file: "metrics.prom", path: []string{strconv.Itoa(n)}}, line,
				textOpts{shapes: true}); err != nil {
				return err
			}
		}
	}
	return nil
}

// scanTraceLines scans each record of the trace as written, the header first. The hashes are the sanitizer's own,
// of what it wrote, and the downstream fingerprint is kept by rule, so they are not read.
func scanTraceLines(s *scanner, tr *traceIn) error {
	const file = "trace/trace.jsonl"
	h := tr.header
	h.DownstreamSHA256 = ""
	// A stamp's hashes are the sanitizer's own; what else it names is scanned like any string.
	if z := h.Sanitized; z != nil {
		c := *z
		c.Output, c.Report, c.Rules = "", "", slices.Clone(c.Rules)
		for i := range c.Rules {
			c.Rules[i].SHA256 = ""
		}
		h.Sanitized = &c
	}
	// Each record is marshalled and scanned in turn, so no copy of every line is held at once.
	n := 0
	scan := func(d any) error {
		n++
		data, err := json.Marshal(d)
		if err != nil {
			return err
		}
		return (&jsonScan{s: s, file: file, prefix: []string{strconv.Itoa(n)}}).run(data)
	}
	if err := scan(h); err != nil {
		return err
	}
	for _, rec := range tr.recs {
		var d any
		switch {
		case rec.Line != nil:
			l := *rec.Line
			for _, bp := range []**trace.Body{&l.ReqBody, &l.RespBody} {
				if *bp == nil {
					continue
				}
				b := **bp
				b.SHA256, b.Parts = "", slices.Clone(b.Parts)
				for i := range b.Parts {
					b.Parts[i].SHA256 = ""
				}
				*bp = &b
			}
			d = l
		case rec.Gap != nil:
			d = rec.Gap
		case rec.Stop != nil:
			d = rec.Stop
		default:
			d = rec.Role
		}
		if err := scan(d); err != nil {
			return err
		}
	}
	return nil
}

// readSide settles whether one sidecar is decoded, and reads the attributes it types Password where it is a registry.
func readSide(s *scanner, tr *traceIn, l *trace.Line, sd side) error {
	data, err := tr.load(sd.file)
	if err != nil {
		return err
	}
	ob := s.budget.first(tr.idx[sd.file], fieldPairs(sd.headers), data)
	if !sd.resp || sd.part > 0 || ob.opaque {
		return nil
	}
	typ, _ := rules.TypeOf(ob.plain)
	return s.learn(typ, "trace/"+sd.file, string(l.RawPath), ob.plain)
}

// scanSide scans one sidecar of the trace's output as a capture's body is, with no rule exempting any of it.
func scanSide(s *scanner, tr *traceIn, l *trace.Line, sd side) error {
	data, err := tr.load(sd.file)
	if err != nil {
		return err
	}
	ob := s.budget.open(tr.idx[sd.file], fieldPairs(sd.headers), data)
	return s.scanBody("trace/"+sd.file, string(l.RawPath), l.Status.Code, fieldPairs(sd.headers), ob, nil, sd.resp)
}
