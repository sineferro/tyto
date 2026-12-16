// SPDX-License-Identifier: BSD-3-Clause

package trace

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"hash"
	"io/fs"
	"os"
	"sync"

	"github.com/sineferro/tyto/internal/marker"
)

var (
	errClosed = errors.New("trace: closed")
	errBroken = errors.New("trace: a failed write was not cut back")
)

// Writer writes a trace and its sidecars into one directory. It is safe for concurrent use.
type Writer struct {
	root *os.Root
	f    *os.File

	// mu is held across each write to the trace file; nothing else waits on it, so a stalled disk holds back
	// only the lines after the one it holds.
	mu      sync.Mutex
	off     int64
	seen    seqs
	lines   int
	cost    int64
	stopped bool
	roled   bool
	// broken says a failed write could not be cut back: the trace may end in part of a line.
	broken bool

	state  sync.Mutex // closed, and the directory, which Close shuts while a write may be held
	closed bool

	budget sync.Mutex
	room   int64
	pend   int64
	lim    *Limits
	// spent is the bytes of the trace, written or about to be, and of the sidecars together, which lim bounds.
	spent int64
	full  bool // the limit refused a line or a body's bytes, and no line is taken again

	abandon   sync.Once
	abandoned chan struct{}
}

// Create writes the marker into dir, which must be empty, then the trace with h as its first line. stored
// bounds the bytes all sidecars hold together.
func Create(dir string, h Header, stored int64) (*Writer, error) {
	line, err := encodeHeader(h)
	if err != nil {
		return nil, err
	}
	if err := marker.Create(dir, marker.Record, Format, h.Start); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	// Appending, a write cut short and cut back leaves the next one at the end, not past a hole.
	f, err := root.OpenFile(File, os.O_WRONLY|os.O_CREATE|os.O_EXCL|os.O_APPEND, 0o600)
	if err != nil {
		return nil, errors.Join(err, root.Close())
	}
	w := &Writer{root: root, f: f, room: stored, pend: maxPendingTotal, abandoned: make(chan struct{})}
	if err := w.write(line); err != nil {
		return nil, errors.Join(err, f.Close(), root.Close())
	}
	w.spent = int64(len(line))
	return w, nil
}

var errShort = errors.New("trace: short write")

// put writes b to f as far as the disk takes it.
func put(f *os.File, name string, b []byte) (int, error) {
	k, gerr := grant(name, len(b))
	k = max(0, min(k, len(b)))
	n, err := f.Write(b[:k])
	if err == nil && k < len(b) {
		err = errors.Join(gerr, errShort)
	}
	return n, err
}

// write appends b to the trace, and cuts back a write that failed, so no half line is left. w.mu is held.
func (w *Writer) write(b []byte) error {
	n, err := put(w.f, File, b)
	if err != nil || n < len(b) {
		if w.f.Truncate(w.off) != nil {
			w.broken = true
		}
		return errors.Join(err, errShort)
	}
	w.off += int64(n)
	return nil
}

// Add writes l as one line and flushes it. A line Read would refuse, one whose seq is already written, or
// one over MaxLine, is refused and nothing is written.
func (w *Writer) Add(l Line) error { return w.add(l, 0, false) }

// AddHeld is Add for a line whose bytes Hold held: they are given back whatever comes of it, and the limit having
// been reached since does not refuse it where its hold covers it, as Hold says.
func (w *Writer) AddHeld(l Line, held int64) error { return w.add(l, held, true) }

func (w *Writer) add(l Line, held int64, isHeld bool) error {
	line, err := encodeLine(l)
	var read Line
	if err == nil {
		read, err = parseLine(line[:len(line)-1])
	}
	if err != nil {
		w.Unhold(held)
		return err
	}
	c := read.cost()
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.open(); err != nil {
		w.Unhold(held)
		return err
	}
	if w.seen.has(l.Seq) {
		w.Unhold(held)
		return bad("seq repeated")
	}
	if !w.admit(lastRoom, int64(len(line)), c, held, true, isHeld) {
		return over("limit")
	}
	if err := w.write(line); err != nil {
		w.unspend(int64(len(line)))
		return err
	}
	w.seen.add(l.Seq)
	w.lines, w.cost = w.lines+1, w.cost+c
	return nil
}

// lastRoom is what a run may write after the last line its limit takes: the gap before the line refused, the role,
// the gap of the lines after it, and the stop, each at its longest.
var lastRoom = Limits{Lines: 4, Bytes: 16 << 10, Cost: 4*recordCost + 8*MaxCut + MaxRole}

// Limit holds the trace to lim, less the room its last records take, its Bytes bounding the trace and its sidecars
// together, so a reader under lim that reads both takes all of it. A line past it is refused with ErrOver, a body is
// stored only to it, and once either happens no line is taken again but one whose bytes Hold held before. A hold
// refused takes the writer past it too, and a hold may ask for more than its line writes, so that can come while
// the bytes written are still short of it.
func (w *Writer) Limit(lim Limits) {
	w.budget.Lock()
	w.lim = &lim
	w.budget.Unlock()
}

// admit says whether a record of n bytes that costs c leaves room under the limit for what keep holds, and reserves
// its bytes when it does, in place of the bytes Hold held for it. A line refused, with line set, takes the writer past
// its limit, and once it is past it a line is refused unless its bytes were held. w.mu is held.
func (w *Writer) admit(keep Limits, n, c, held int64, line, isHeld bool) bool {
	w.budget.Lock()
	defer w.budget.Unlock()
	w.spent -= held
	if w.lim == nil {
		w.spent += n
		return true
	}
	lim := *w.lim
	if line && w.full && !isHeld || w.lines+1+keep.Lines > lim.Lines || w.spent+n+keep.Bytes > lim.Bytes ||
		w.cost+c+keep.Cost > lim.Cost {
		w.full = w.full || line
		return false
	}
	w.spent += n
	return true
}

// Hold holds n of the trace's bytes for a line AddHeld will be given, so that bodies stored before it is added do not
// spend its room; false where the limit leaves none, which takes the writer past it. The records written before the
// line are admitted with no room kept for them, so its hold covers it, as far as the limit's bytes go, where n is no
// less than its length and theirs, less what the lines added in that time gave back of what they held.
func (w *Writer) Hold(n int64) bool {
	w.budget.Lock()
	defer w.budget.Unlock()
	if w.lim != nil && (w.full || w.spent+n+lastRoom.Bytes > w.lim.Bytes) {
		w.full = true
		return false
	}
	w.spent += n
	return true
}

// Unhold gives back n bytes Hold held for a line that will not be added.
func (w *Writer) Unhold(n int64) { w.unspend(n) }

func (w *Writer) unspend(n int64) {
	w.budget.Lock()
	w.spent -= n
	w.budget.Unlock()
}

// Sidecar creates the body file named file, bodies/<seq>.req or .resp, a part's with .<n> after it, which
// keeps at most most bytes.
func (w *Writer) Sidecar(file string, most int64) (*Sidecar, error) {
	if _, _, _, ok := sidecarName(file); !ok {
		return nil, bad("sidecar name")
	}
	w.state.Lock()
	defer w.state.Unlock()
	if w.closed {
		return nil, errClosed
	}
	if err := w.root.Mkdir("bodies", 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, err
	}
	f, err := w.root.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	return &Sidecar{w: w, f: f, name: file, most: most, h: sha256.New()}, nil
}

// Put stores data whole as the sidecar named file before it returns, or refuses it whole: a tool that rewrites a
// trace holds each body in hand, and must lose none of it to a disk slower than its writes.
func (w *Writer) Put(file string, data []byte) (Body, error) {
	if _, _, _, ok := sidecarName(file); !ok {
		return Body{}, bad("sidecar name")
	}
	n := int64(len(data))
	if got := w.take(n); got < n {
		w.give(got)
		return Body{}, over("stored")
	}
	w.state.Lock()
	var f *os.File
	err := errClosed
	if !w.closed {
		if err = w.root.Mkdir("bodies", 0o700); err == nil || errors.Is(err, fs.ErrExist) {
			f, err = w.root.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		}
	}
	w.state.Unlock()
	if err != nil {
		w.give(n)
		return Body{}, err
	}
	k, err := put(f, file, data)
	if err = errors.Join(err, f.Close()); err != nil || k < len(data) {
		w.give(n)
		_ = w.root.Remove(file)
		return Body{}, errors.Join(err, errShort)
	}
	sum := sha256.Sum256(data)
	return Body{File: file, Len: n, SHA256: hex.EncodeToString(sum[:]), Stored: n}, nil
}

// Remove removes the sidecar named file, which no line names.
func (w *Writer) Remove(file string) error {
	if _, _, _, ok := sidecarName(file); !ok {
		return bad("sidecar name")
	}
	w.state.Lock()
	defer w.state.Unlock()
	if w.closed {
		return errClosed
	}
	return w.root.Remove(file)
}

// open says why nothing may be written now. w.mu is held.
func (w *Writer) open() error {
	w.state.Lock()
	closed := w.closed
	w.state.Unlock()
	switch {
	case closed:
		return errClosed
	case w.broken:
		return errBroken
	case w.stopped:
		return bad("after the stop")
	}
	return nil
}

// record writes r as one line, once it is valid.
func (w *Writer) record(r record) error {
	line, err := encodeRecord(r)
	if err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.open(); err != nil {
		return err
	}
	if r.Role != nil && w.roled {
		return bad("role repeated")
	}
	c := Record{Gap: r.Gap, Stop: r.Stop}.cost()
	if r.Role != nil {
		c = Record{Role: *r.Role}.cost()
	}
	if !w.admit(Limits{}, int64(len(line)), c, 0, false, false) {
		return over("limit")
	}
	if err := w.write(line); err != nil {
		w.unspend(int64(len(line)))
		return err
	}
	w.lines, w.cost = w.lines+1, w.cost+c
	w.roled = w.roled || r.Role != nil
	w.stopped = r.Stop != nil
	return nil
}

// Role writes the line that records the account's role, once a run.
func (w *Writer) Role(role string) error { return w.record(record{Role: &role}) }

// Stop writes the trace's last line; nothing may be added after it.
func (w *Writer) Stop(s Stop) error { return w.record(record{Stop: &s}) }

// Gap writes a line that records lines lost.
func (w *Writer) Gap(g Gap) error { return w.record(record{Gap: &g}) }

// Close closes the trace. It does not wait for a write the disk holds: that write then fails, and the trace ends
// at its last whole line.
func (w *Writer) Close() error {
	w.state.Lock()
	defer w.state.Unlock()
	if w.closed {
		return errClosed
	}
	w.closed = true
	w.Abandon()
	return errors.Join(w.f.Close(), w.root.Close())
}

// take reserves up to n of the bytes all sidecars may hold; a body cut by the limit takes the writer past it.
func (w *Writer) take(n int64) int64 {
	w.budget.Lock()
	defer w.budget.Unlock()
	n = max(0, min(n, w.room))
	if w.lim != nil {
		if left := max(0, w.lim.Bytes-lastRoom.Bytes-w.spent); n > left {
			n, w.full = left, true
		}
	}
	w.room -= n
	w.spent += n
	return n
}

func (w *Writer) give(n int64) {
	w.budget.Lock()
	w.room += n
	w.spent -= n
	w.budget.Unlock()
}

// Pending bytes, which the disk has not yet taken, are held per sidecar and over the run; past either, a body's
// bytes are counted and hashed but no longer stored, so a slow disk never holds a transfer back.
const (
	maxPending      = 8 << 20
	maxPendingTotal = 128 << 20
)

// takePending reserves n of the bytes all sidecars may hold unwritten, all or none.
func (w *Writer) takePending(n int64) bool {
	w.budget.Lock()
	defer w.budget.Unlock()
	if n > w.pend {
		return false
	}
	w.pend -= n
	return true
}

func (w *Writer) givePending(n int64) {
	w.budget.Lock()
	w.pend += n
	w.budget.Unlock()
}

// Abandon ends every wait of a Sidecar for its disk writes, which a stalled disk would hold for ever: a body is
// then closed with what was written by then.
func (w *Writer) Abandon() { w.abandon.Do(func() { close(w.abandoned) }) }

// Sidecar stores a body as it streams by. Its writes never fail and never wait for the disk: a body's bytes
// are hashed and counted at once, and stored by a goroutine of its own. Bytes past its cap, past the trace's,
// past what is waiting for the disk, or after a write error are counted and hashed but not stored, and
// storing never resumes after the first it skips.
type Sidecar struct {
	w    *Writer
	f    *os.File
	name string
	most int64
	h    hash.Hash

	length int64 // the data path alone writes it

	mu        sync.Mutex
	queue     [][]byte
	queued    int64 // bytes in queue
	reserved  int64 // bytes accepted, against most
	held      int64 // bytes of the trace's cap it holds
	stored    int64
	started   bool
	closed    bool
	skipped   bool // a byte was not stored: no later one is
	faulted   bool // the skip was a fault, not a cap
	abandoned bool
	dropped   bool
	wake      chan struct{}
	done      chan struct{}
}

func (s *Sidecar) Write(p []byte) (int, error) {
	s.h.Write(p)
	s.length += int64(len(p))
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.skipped || s.closed || len(p) == 0 {
		return len(p), nil
	}
	want := s.w.take(min(int64(len(p)), s.most-s.reserved))
	if want < int64(len(p)) {
		s.skipped = true
	}
	if want == 0 {
		return len(p), nil
	}
	if s.queued+want > maxPending || !s.w.takePending(want) {
		s.w.give(want)
		s.skipped, s.faulted = true, true
		return len(p), nil
	}
	s.reserved += want
	s.held += want
	s.queued += want
	s.queue = append(s.queue, bytes.Clone(p[:want]))
	if !s.started {
		s.started = true
		s.wake, s.done = make(chan struct{}, 1), make(chan struct{})
		go s.run()
	}
	select {
	case s.wake <- struct{}{}:
	default:
	}
	return len(p), nil
}

// run stores the queued chunks in order.
func (s *Sidecar) run() {
	defer close(s.done)
	for {
		s.mu.Lock()
		for len(s.queue) == 0 {
			if s.closed || s.abandoned {
				s.mu.Unlock()
				return
			}
			s.mu.Unlock()
			<-s.wake
			s.mu.Lock()
		}
		chunk := s.queue[0]
		s.queue = s.queue[1:]
		s.mu.Unlock()
		n, err := put(s.f, s.name, chunk)
		s.mu.Lock()
		if s.abandoned || s.dropped {
			s.mu.Unlock()
			return
		}
		s.stored += int64(n)
		s.queued -= int64(len(chunk))
		s.w.givePending(int64(len(chunk)))
		if err != nil || n < len(chunk) {
			s.fail(int64(len(chunk) - n))
			s.mu.Unlock()
			return
		}
		s.mu.Unlock()
	}
}

// fail ends the storing after a write error, giving back what it reserved and did not write: unwritten bytes
// of the chunk that failed, and every chunk after it. s.mu is held.
func (s *Sidecar) fail(unwritten int64) {
	for _, c := range s.queue {
		unwritten += int64(len(c))
		s.w.givePending(int64(len(c)))
	}
	s.queue, s.queued = nil, 0
	s.held -= unwritten
	s.w.give(unwritten)
	s.skipped, s.faulted = true, true
}

// settle waits for the stored bytes to reach the disk, or for the writer to be abandoned, which the body then
// ends at. s.mu is not held.
func (s *Sidecar) settle() {
	s.mu.Lock()
	started := s.started
	s.closed = true
	if started {
		select {
		case s.wake <- struct{}{}:
		default:
		}
	}
	s.mu.Unlock()
	if !started {
		return
	}
	select {
	case <-s.done:
	case <-s.w.abandoned:
		s.mu.Lock()
		s.abandoned, s.faulted = true, true
		s.mu.Unlock()
	}
}

// Close ends the body and says what was recorded of it; the caller sets Type. It waits for what was stored to
// reach the disk, and its error says a byte was lost to a fault, not to a cap.
func (s *Sidecar) Close() (Body, error) {
	s.settle()
	s.mu.Lock()
	stored, faulted := s.stored, s.faulted
	s.mu.Unlock()
	err := s.f.Close()
	if faulted {
		err = errors.Join(err, errShort)
	}
	return Body{File: s.name, Len: s.length, SHA256: hex.EncodeToString(s.h.Sum(nil)), Stored: stored,
		Truncated: stored < s.length}, err
}

// Drop removes the sidecar, closing it if need be, and gives the bytes it held back to the trace's cap.
func (s *Sidecar) Drop() {
	s.mu.Lock()
	if s.dropped {
		s.mu.Unlock()
		return
	}
	s.dropped = true
	for _, c := range s.queue {
		s.w.givePending(int64(len(c)))
	}
	s.queue, s.queued = nil, 0
	s.mu.Unlock()
	s.settle()
	_ = s.f.Close()
	s.w.state.Lock()
	if !s.w.closed {
		_ = s.w.root.Remove(s.name)
	}
	s.w.state.Unlock()
	s.mu.Lock()
	held := s.held
	s.held = 0
	s.mu.Unlock()
	s.w.give(held)
}
