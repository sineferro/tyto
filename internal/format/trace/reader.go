// SPDX-License-Identifier: BSD-3-Clause

package trace

import (
	"bufio"
	"bytes"
	"errors"
	"io"
)

// Trace is a trace as read.
type Trace struct {
	Header Header
	Lines  []Line
	// Role is the RoleId of the account the client authenticated as, as the run read it; empty when it
	// never authenticated.
	Role string
	// Stop is the run's last line, when it stopped rather than died.
	Stop *Stop
	// Gaps are the runs of lines the writer lost, in the order written.
	Gaps []Gap
}

// Reader reads a trace a line at a time, holding at most MaxLine bytes of it. A line is taken only when it
// is exactly what Add would write for it.
type Reader struct {
	br      *bufio.Reader
	lim     Limits
	header  Header
	buf     []byte
	read    int64
	n       int
	cost    int64
	seen    seqs
	err     error
	roled   bool
	stopped bool
}

// NewReader reads the header line under lim.
func NewReader(r io.Reader, lim Limits) (*Reader, error) {
	rd := &Reader{br: bufio.NewReaderSize(r, 64<<10), lim: lim}
	line, whole, err := rd.line()
	if err == nil && !whole {
		err = bad("header incomplete")
	}
	if err == nil {
		rd.header, err = parseHeader(line)
	}
	if err != nil {
		return nil, lineErr(1, err)
	}
	return rd, nil
}

// line reads up to the next newline, which it drops; whole is false when the input ended first.
func (r *Reader) line() (line []byte, whole bool, err error) {
	acc := r.buf[:0]
	for {
		chunk, err := r.br.ReadSlice('\n')
		if cap(acc)-len(acc) < len(chunk) {
			// Doubling, a long line costs twice its size to gather, not the five times append's growth would.
			acc = append(make([]byte, 0, 2*len(acc)+len(chunk)), acc...)
		}
		acc = append(acc, chunk...)
		if len(acc) > MaxLine {
			return nil, false, over("line")
		}
		if r.read+int64(len(acc)) > r.lim.Bytes {
			return nil, false, over("bytes")
		}
		switch {
		case err == nil:
			r.read += int64(len(acc))
			r.buf = acc
			return acc[:len(acc)-1], true, nil
		case errors.Is(err, bufio.ErrBufferFull):
		case errors.Is(err, io.EOF):
			r.read += int64(len(acc))
			r.buf = acc
			return acc, false, nil
		default:
			return nil, false, err
		}
	}
}

// Header is the trace's first line.
func (r *Reader) Header() Header { return r.header }

// Record returns the next record of any kind, io.EOF after the last, and ErrPartial for a last line without its
// newline.
func (r *Reader) Record() (Record, error) {
	if r.err != nil {
		return Record{}, r.err
	}
	rec, err := r.record()
	if err != nil {
		r.err = err
	}
	return rec, err
}

// Next returns the next request's line, passing over the role and gap records; io.EOF after the last line or
// the stop, and ErrPartial for a last line without its newline.
func (r *Reader) Next() (Line, error) {
	for {
		rec, err := r.Record()
		switch {
		case err != nil:
			return Line{}, err
		case rec.Line != nil:
			return *rec.Line, nil
		case rec.Stop != nil:
			// A reader that stops at the stop would take what follows it for the end.
			_, err := r.Record()
			return Line{}, err
		}
	}
}

func (r *Reader) record() (Record, error) {
	line, whole, err := r.line()
	r.n++
	switch {
	case err != nil:
		return Record{}, lineErr(r.n+1, err)
	case !whole && len(line) == 0:
		return Record{}, io.EOF
	case r.stopped:
		return Record{}, lineErr(r.n+1, bad("after the stop"))
	case !whole:
		return Record{}, lineErr(r.n+1, ErrPartial)
	case r.n > r.lim.Lines:
		return Record{}, lineErr(r.n+1, over("lines"))
	}
	rec, err := r.parse(line)
	if err != nil {
		return Record{}, lineErr(r.n+1, err)
	}
	if r.cost += rec.cost(); r.cost > r.lim.Cost {
		return Record{}, lineErr(r.n+1, over("cost"))
	}
	return rec, nil
}

func (r *Reader) parse(line []byte) (Record, error) {
	if bytes.HasPrefix(line, []byte(`{"seq":`)) {
		l, err := parseLine(line)
		if err == nil && !r.seen.add(l.Seq) {
			err = bad("seq repeated")
		}
		return Record{Line: &l}, err
	}
	rr, err := parseRecord(line)
	if err != nil {
		return Record{}, err
	}
	switch {
	case rr.Role != nil:
		if r.roled {
			return Record{}, bad("role repeated")
		}
		r.roled = true
		return Record{Role: *rr.Role}, nil
	case rr.Gap != nil:
		return Record{Gap: rr.Gap}, nil
	}
	r.stopped = true
	if rr.Stop.Cut == nil {
		rr.Stop.Cut = []int{}
	}
	return Record{Stop: rr.Stop}, nil
}

// Read reads a whole trace under lim and holds every line of it, so it is for traces known to be small; Next
// streams one of any size. A last line without its newline returns the lines before it with ErrPartial.
func Read(r io.Reader, lim Limits) (*Trace, error) {
	rd, err := NewReader(r, lim)
	if err != nil {
		return nil, err
	}
	t := &Trace{Header: rd.Header()}
	for {
		rec, err := rd.Record()
		switch {
		case errors.Is(err, io.EOF):
			return t, nil
		case errors.Is(err, ErrPartial):
			return t, err
		case err != nil:
			return nil, err
		}
		switch {
		case rec.Line != nil:
			t.Lines = append(t.Lines, *rec.Line)
		case rec.Gap != nil:
			t.Gaps = append(t.Gaps, *rec.Gap)
		case rec.Stop != nil:
			t.Stop = rec.Stop
		default:
			t.Role = rec.Role
		}
	}
}
