// SPDX-License-Identifier: BSD-3-Clause

package sanitize

import (
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"strings"
	"syscall"

	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/internal/format/trace"
	"github.com/sineferro/tyto/internal/marker"
)

const (
	maxMetrics = 64 << 20
	traceBase  = 1 << 40
	traceSlots = 2 + 2*trace.MaxParts
)

// traceIn is a trace as read: its records, and its sidecars by name, each read from dir only when it is used, so
// a run holds one at a time.
type traceIn struct {
	header trace.Header
	lim    trace.Limits // what it was read under, which its output is written to
	recs   []trace.Record
	dir    string
	sizes  map[string]int64
	sums   map[string][sha256.Size]byte // each sidecar as first read, which every later read must match
	root   *os.Root                     // what the sidecars are read through while the reader holds it open
	whole  [sha256.Size]byte            // the trace file's hash as read, its header without a stamp
	idx    map[string]int               // each sidecar's place in reading order
	weak   map[string]bool              // weak secrets, blanked whole and in their own answers
	own    map[int][]string             // the secrets of each line's request
	owned  map[ownKey]bool
	all    map[string]bool // every secret, of any strength
	forced []string        // numeric secrets, swept everywhere
	held   *matcher        // the weak secrets, for finding their echoes
	strong *matcher        // the strong secrets, blanked wherever they stand
	// dropped are the records whose lines are log entries, left out; cleared those whose answers are log entry
	// collections, which keep no member.
	dropped, cleared map[int]bool
}

type ownKey struct {
	line  int
	value string
}

func secretName(name string) bool {
	n := strings.ToLower(name)
	return strings.Contains(n, "token") || strings.Contains(n, "auth") || strings.Contains(n, "cookie") ||
		strings.Contains(n, "session")
}

func credName(name string) bool {
	n := strings.ToLower(name)
	return strings.Contains(n, "password") || strings.Contains(n, "secret") || strings.Contains(n, "token") ||
		strings.Contains(n, "key") || strings.Contains(n, "pwd") || strings.Contains(n, "passwd") ||
		strings.Contains(n, "passphrase") || strings.Contains(n, "community") || n == "pass"
}

var (
	errTraceLimit   = exit.Usagef("the trace passes a limit")
	errTraceRead    = exit.Usagef("the trace is not one the proxy writes")
	errTraceChanged = exit.Usagef("the trace changed while it was read")
)

func readTraceIn(dir string, lim limits) (*traceIn, error) {
	return readTraceUnder(dir, lim, traceCost(), true, true)
}

// readTraceUnder reads the trace at dir under lim and a decoded cost of cost, its bounds the hooks' when hooked;
// marked requires its marker.
func readTraceUnder(dir string, lim limits, cost int64, hooked, marked bool) (*traceIn, error) {
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() {
		return nil, errTraceRead
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, errTraceRead
	}
	defer root.Close()
	t, err := readTraceRoot(root, dir, lim, cost, hooked, marked)
	if t != nil {
		t.root = nil
	}
	return t, err
}

// readTraceRoot is readTraceUnder through root, open on dir, which the trace's sidecars are read through as well
// until the trace is let go.
func readTraceRoot(root *os.Root, dir string, lim limits, cost int64, hooked, marked bool) (*traceIn, error) {
	if mi, err := root.Lstat(marker.Name); marked && (err != nil || !mi.Mode().IsRegular()) {
		return nil, exit.Usagef("the trace has no usable marker")
	}
	if bi, err := root.Lstat("bodies"); err == nil && !bi.IsDir() {
		return nil, errTraceRead
	}
	lines, total, body := trace.RunLimits.Lines, lim.total, lim.body
	if hooked {
		lines, total, body = traceBounded(lines, lim.total, lim.body)
	}
	ti, err := root.Lstat(trace.File)
	if err != nil || !ti.Mode().IsRegular() {
		return nil, errTraceRead
	}
	f, err := root.OpenFile(trace.File, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, errTraceRead
	}
	defer f.Close()
	if opened, err := f.Stat(); err != nil || !os.SameFile(ti, opened) {
		return nil, errTraceChanged
	}
	hh := &headHash{h: sha256.New()}
	read := trace.Limits{Lines: lines, Bytes: total, Cost: cost}
	rd, err := trace.NewReader(io.TeeReader(f, hh), read)
	if errors.Is(err, trace.ErrOver) {
		return nil, errTraceLimit
	}
	if err != nil {
		return nil, errTraceRead
	}
	t := &traceIn{header: rd.Header(), lim: read, dir: dir, root: root, sizes: map[string]int64{},
		sums: map[string][sha256.Size]byte{}, idx: map[string]int{}}
	for {
		rec, err := rd.Record()
		if errors.Is(err, io.EOF) {
			break
		}
		if errors.Is(err, trace.ErrOver) {
			return nil, errTraceLimit
		}
		if err != nil {
			return nil, errTraceRead
		}
		t.recs = append(t.recs, rec)
	}
	if at, err := f.Stat(); err != nil || !os.SameFile(ti, at) {
		return nil, errTraceChanged
	}
	copy(t.whole[:], hh.h.Sum(nil))
	spent := ti.Size()
	for k, rec := range t.recs {
		if rec.Line == nil {
			continue
		}
		err := eachSide(rec.Line, func(sd side) error {
			si, err := root.Lstat(sd.file)
			switch {
			case err != nil || !si.Mode().IsRegular():
				return errTraceRead
			case si.Size() > body:
				return errTraceLimit
			case si.Size() != sd.size:
				return errTraceRead
			}
			if spent += si.Size(); spent > total {
				return errTraceLimit
			}
			t.sizes[sd.file], t.idx[sd.file] = sd.size, traceBase+k*traceSlots+sd.slot
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return t, nil
}

// readTraceOut reads back the trace a run wrote, whose pseudonyms and redactions may be longer than what they stand
// for.
func readTraceOut(dir string) (*traceIn, error) {
	return readTraceUnder(dir, limits{total: 1 << 40, body: 1 << 40}, 2*traceCost(), false, true)
}

// side is one stored sidecar of a line: its name and size, the headers that say how it is coded, whether it is
// the answer, its slot among the line's sidecars, and which part it is, from 1, or 0 for a whole body.
type side struct {
	file    string
	size    int64
	headers []trace.Field
	resp    bool
	slot    int
	part    int
}

// eachSide calls f with each stored sidecar of l, in reading order.
func eachSide(l *trace.Line, f func(side) error) error {
	for s, b := range []*trace.Body{l.ReqBody, l.RespBody} {
		if b == nil {
			continue
		}
		hs := l.ReqHeaderList
		if s == 1 {
			hs = l.RespHeaderList
		}
		if b.File != "" {
			if err := f(side{file: b.File, size: b.Stored, headers: hs, resp: s == 1, slot: s}); err != nil {
				return err
			}
		}
		for j, p := range b.Parts {
			if p.File != "" {
				sd := side{file: p.File, size: p.Len, headers: p.Headers, resp: s == 1, slot: 2 + s*trace.MaxParts + j,
					part: j + 1}
				if err := f(sd); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// load reads one sidecar whole, as a regular file of the size its line gives, the same bytes at every read.
func (t *traceIn) load(file string) ([]byte, error) {
	step("trace sidecar", file)
	root := t.root
	if root == nil {
		var err error
		if root, err = os.OpenRoot(t.dir); err != nil {
			return nil, errTraceRead
		}
		defer root.Close()
	}
	size := t.sizes[file]
	before, err := root.Lstat(file)
	if err != nil || !before.Mode().IsRegular() || before.Size() != size {
		return nil, errTraceChanged
	}
	f, err := root.OpenFile(file, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, errTraceChanged
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, size+1))
	if err != nil || int64(len(data)) != size {
		return nil, errTraceChanged
	}
	sum := sha256.Sum256(data)
	if was, ok := t.sums[file]; ok && was != sum {
		return nil, errTraceChanged
	}
	t.sums[file] = sum
	return data, nil
}

// fieldPairs is a header list as the codings read one.
func fieldPairs(fs []trace.Field) [][2]string {
	out := make([][2]string, len(fs))
	for i, f := range fs {
		out[i] = [2]string{string(f.Name), string(f.Value)}
	}
	return out
}
