// SPDX-License-Identifier: BSD-3-Clause

package record

import (
	"errors"
	"sync"

	"github.com/sineferro/tyto/internal/format/trace"
)

// maxQueueBytes bounds the heads of the lines waiting for the writer, which a hostile peer could make large.
const maxQueueBytes = 64 << 20

// item is one record waiting for the writer. A line's place is taken when its request completes, and the line
// is put in it once its bodies are on the disk, so lines keep the order of completion.
type item struct {
	line   *trace.Line
	gap    *trace.Gap
	role   string
	stop   *trace.Stop
	size   int64 // of a line's place, also the trace's bytes held for it, so bodies stored after it do not spend them
	place  bool  // a line's place, counted against the queue
	filled bool  // a line's place has its line, or what the debug log says of the line it lost
	over   bool  // a line's place the trace's limit refused
	turned bool  // a gap that holds the first connection turned away at the cap
	t      float64
	debug  *exchangeEvent   // what the debug log says of a line's place that became a gap
	sides  []*trace.Sidecar // of the bodies the line names, which go if the line is lost
}

// queue hands records to the one goroutine that writes them, so no disk fault touches the data path. A line
// that finds it full is lost to a gap, written before the next line that succeeds.
type queue struct {
	s *server

	mu    sync.Mutex
	items []*item
	// waiting counts the places taken, and those held for requests whose bodies are being stored; bytes, the
	// sizes of the lines in them.
	waiting int
	bytes   int64
	lost    *trace.Gap
	closed  bool
	given   bool  // the run gave up on the writer, which takes no more
	over    bool  // the trace refused a line for its limits: no body is stored from then on
	warned  bool  // the writer's alone: the run's log has said the trace is at its limits
	turned  bool  // a connection past the cap was turned away, and the writer told to say so
	holding *item // taken by the writer and not yet written
	wake    chan struct{}
	done    chan struct{}

	pending *trace.Gap // the writer's alone: the gap not yet written
	full    bool       // the writer's alone: the trace refused a line for its limits, and takes no more
}

func newQueue(s *server) *queue {
	q := &queue{s: s, wake: make(chan struct{}, 1), done: make(chan struct{})}
	go q.run()
	return q
}

func (q *queue) signal() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

func merge(g *trace.Gap, n int, from, to float64) *trace.Gap {
	if g == nil {
		return &trace.Gap{Lost: n, From: from, To: to}
	}
	g.Lost += n
	g.From, g.To = min(g.From, from), max(g.To, to)
	return g
}

func mergeGap(g, h *trace.Gap) *trace.Gap { return merge(g, h.Lost, h.From, h.To) }

// fieldCost is what a list's entry costs beyond its text, in keys, quotes and separators; partCost, what a part
// does beyond its headers.
const (
	fieldCost = 32
	partCost  = 256
)

// size bounds what a line takes written, from what it holds of a hostile peer's choosing, its lists and texts: a
// byte is written as at most two, escaped, or as four thirds of one in base64, which also costs a text a few
// bytes of its own, counted in its list entry's. A byte of the label, which no peer chooses, may be written as six.
// What it bounds the line by covers the gap and the role the writer may write before it, once its bytes are held.
func size(l *trace.Line) int64 {
	n := int64(0)
	fields := func(hs []trace.Field) {
		for _, h := range hs {
			n += int64(len(h.Name)+len(h.Value)) + fieldCost
		}
	}
	fields(l.ReqHeaderList)
	fields(l.RespHeaderList)
	fields(l.Trailers)
	for _, i := range l.Interim {
		fields(i.Headers)
		n += fieldCost
	}
	for _, p := range l.Query {
		n += int64(len(p.Name)) + fieldCost
		if p.Value != nil {
			n += int64(len(*p.Value))
		}
	}
	for _, b := range []*trace.Body{l.ReqBody, l.RespBody} {
		if b == nil {
			continue
		}
		n += int64(len(b.Type)) + partCost
		for _, p := range b.Parts {
			fields(p.Headers)
			n += partCost
		}
	}
	n += int64(len(l.RawPath) + len(l.RawQuery) + len(l.Path) + len(l.Method) + len(l.ReqHeaders.ContentType) +
		len(l.RespHeaders.Location) + len(l.RespHeaders.RetryAfter) + 3*len(l.Label))
	return 2*n + 2<<10
}

// hold keeps a place for a request whose bodies are about to be stored, and says whether there was one: a body
// stored waits for the disk, so the queue bounds how many may.
func (q *queue) hold() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed || q.over || q.waiting >= q.s.queueMax {
		return false
	}
	q.waiting++
	return true
}

// reserve takes the next place in the queue for a line of the time t and n bytes, or counts it lost when the queue
// is full. A request that holds a place has one; past the queue's bytes, its place is kept as a gap, until its
// bodies are done.
func (q *queue) reserve(t float64, n int64, held bool) *item {
	q.mu.Lock()
	defer q.mu.Unlock()
	if !held && (q.closed || q.waiting >= q.s.queueMax || q.bytes+n > maxQueueBytes) {
		q.lost = merge(q.lost, 1, t, t)
		q.s.lost()
		return nil
	}
	if !held {
		q.waiting++
	}
	q.flushLost()
	it := &item{t: t, place: true}
	switch {
	case q.bytes+n > maxQueueBytes:
		it.gap = &trace.Gap{Lost: 1, From: t, To: t}
		q.s.lost()
	case !q.s.w.Hold(n):
		it.gap = &trace.Gap{Lost: 1, From: t, To: t}
		it.over, q.over = true, true
		q.s.lost()
	default:
		it.size = n
		q.bytes += n
	}
	q.items = append(q.items, it)
	return it
}

// fill puts a line, whose bodies sides store, in the place reserved for it, which was sized for it, or, where the
// place is a gap, keeps what the debug log says of the line and removes the bodies.
func (q *queue) fill(it *item, l trace.Line, sides ...*trace.Sidecar) {
	q.mu.Lock()
	kept := it.gap == nil
	if kept {
		it.line, it.sides = &l, sides
	} else {
		it.debug = debugOf(l)
	}
	it.filled = true
	q.signal()
	q.mu.Unlock()
	if !kept {
		drop(sides)
	}
}

// warn says, the first time, that the trace refused a line for its limits. The writer alone calls it, so a log that
// holds its write holds no client.
func (q *queue) warn() {
	if !q.warned {
		q.warned = true
		q.s.log.Warn("the trace is at its limits: the lines after it are lost")
	}
}

// turnAway counts a connection closed unread at the cap lost, as one line of the time t. The first has the writer
// say so in the run's log, which no accept waits on; the rest join the gap the next line written comes after.
func (q *queue) turnAway(t float64) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return
	}
	q.lost = merge(q.lost, 1, t, t)
	q.s.lost()
	if !q.turned {
		q.turned = true
		q.flushLost()
		q.items[len(q.items)-1].turned = true
		q.signal()
	}
}

// push queues a line whose place is not held, and whose bodies sides store.
func (q *queue) push(l trace.Line, sides ...*trace.Sidecar) {
	it := q.reserve(l.T, size(&l), false)
	if it == nil {
		drop(sides)
		return
	}
	q.fill(it, l, sides...)
}

// flushLost queues the gap of what was lost since the last line queued. q.mu is held.
func (q *queue) flushLost() {
	if q.lost != nil {
		q.items = append(q.items, &item{gap: q.lost, filled: true})
		q.lost = nil
	}
}

func (q *queue) pushRole(role string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return
	}
	q.items = append(q.items, &item{role: role, filled: true})
	q.signal()
}

func (q *queue) finish(stop trace.Stop) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.flushLost()
	q.items = append(q.items, &item{stop: &stop, filled: true})
	q.closed = true
	q.signal()
}

// next waits for the writer's next item, which is the first one in the queue once it is filled; false when the
// queue has ended or the run has given up on the writer.
func (q *queue) next() (*item, bool) {
	for {
		q.mu.Lock()
		if q.given {
			q.mu.Unlock()
			return nil, false
		}
		if len(q.items) > 0 && q.items[0].filled {
			it := q.items[0]
			q.items = q.items[1:]
			if it.place {
				q.bytes -= it.size
				q.waiting--
			}
			q.holding = it
			q.mu.Unlock()
			return it, true
		}
		closed := q.closed && len(q.items) == 0
		q.mu.Unlock()
		if closed {
			return nil, false
		}
		<-q.wake
	}
}

func (q *queue) run() {
	defer close(q.done)
	for {
		it, ok := q.next()
		if !ok {
			return
		}
		if it.line != nil {
			writing(it.line.Seq)
		}
		q.write(it)
		q.mu.Lock()
		q.holding = nil
		q.mu.Unlock()
	}
}

// write writes it, and keeps the loss of what the disk will not take for the gap.
func (q *queue) write(it *item) {
	w, s := q.s.w, q.s
	switch {
	case it.gap != nil:
		q.pending = mergeGap(q.pending, it.gap)
		if it.over {
			q.warn()
		}
		if it.turned {
			s.log.Warn("a connection past the cap was closed unread: its requests are lost")
		}
		if it.debug != nil {
			s.debugExchange(it.debug)
		}
	case it.line != nil:
		l := *it.line
		s.debugExchange(debugOf(l))
		if q.full {
			w.Unhold(it.size)
			q.lose(it)
			return
		}
		if q.pending != nil {
			if err := w.Gap(*q.pending); err != nil {
				w.Unhold(it.size)
				q.lose(it)
				return
			}
			q.pending = nil
		}
		if err := w.AddHeld(l, it.size); errors.Is(err, trace.ErrOver) {
			q.full = true
			q.mu.Lock()
			q.over = true
			q.mu.Unlock()
			q.warn()
			q.lose(it)
			return
		} else if err != nil {
			q.lose(it)
			return
		}
		flushed(l.Seq)
	case it.stop != nil:
		if q.pending != nil {
			if w.Gap(*q.pending) == nil {
				q.pending = nil
			}
		}
		if err := w.Stop(*it.stop); err != nil {
			s.lost()
		}
	default:
		if err := w.Role(it.role); err != nil {
			s.lost()
		}
	}
}

// lose counts the line of a place the writer could not write lost to the gap, and removes its sidecars, which no
// line names, giving their bytes back to the trace.
func (q *queue) lose(it *item) {
	q.pending = merge(q.pending, 1, it.line.T, it.line.T)
	q.s.lost()
	drop(it.sides)
}

// current is the item the writer holds, nil when it waits for one.
func (q *queue) current() *item {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.holding
}

// giveUp has the writer take nothing more once it is done with what it holds.
func (q *queue) giveUp() {
	q.mu.Lock()
	q.given = true
	q.mu.Unlock()
	q.signal()
}

type exchangeEvent struct {
	seq, conn int
	status    any
}

func debugOf(l trace.Line) *exchangeEvent {
	var status any = l.Status.Code
	if l.Status.Failure != "" {
		status = l.Status.Failure
	}
	return &exchangeEvent{seq: l.Seq, conn: l.Conn, status: status}
}

// debugExchange writes the debug log's event for an exchange. The writer alone calls it, so a stalled disk holds
// no client.
func (s *server) debugExchange(e *exchangeEvent) {
	if s.debug != nil {
		s.debug.Info("exchange", "seq", e.seq, "conn", e.conn, "status", e.status)
	}
}
