// SPDX-License-Identifier: BSD-3-Clause

package capdir

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"

	"github.com/sineferro/tyto/internal/atrest"
	"github.com/sineferro/tyto/internal/marker"
)

// MaxMarker is the most bytes a marker line holds.
const MaxMarker = marker.MaxLine

// ReadMarker reads the marker of the capture directory at dir: a regular file, at most MaxMarker bytes, of one
// marker line.
func ReadMarker(dir string) ([]byte, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return ReadMarkerIn(root)
}

// ReadMarkerIn is ReadMarker for the directory root is open on.
func ReadMarkerIn(root *os.Root) ([]byte, error) {
	f, err := atrest.OpenRegular(root, marker.Name, os.O_RDONLY)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	line, err := io.ReadAll(io.LimitReader(f, MaxMarker+1))
	if err != nil {
		return nil, err
	}
	if err := checkMarker(line); err != nil {
		return nil, err
	}
	return line, nil
}

// boundedLine reads one line, its newline included, refusing one over MaxLine bytes with ErrLong before holding
// more of it.
func boundedLine(r *bufio.Reader) ([]byte, error) {
	var line []byte
	for {
		part, err := r.ReadSlice('\n')
		if len(line)+len(part) > MaxLine {
			return nil, ErrLong
		}
		line = append(line, part...)
		if err != bufio.ErrBufferFull {
			return line, err
		}
	}
}

// Place is a refusal of one of a directory's files, at a line of it where Line is above zero. File and Line name the
// place, and Err, the cause, says what is wrong in fixed words.
type Place struct {
	File string
	Line int
	Err  error
}

func (p *Place) Error() string {
	if p.Line > 0 {
		return fmt.Sprintf("capdir: %s line %d: %v", p.File, p.Line, p.Err)
	}
	return fmt.Sprintf("capdir: %s: %v", p.File, p.Err)
}

func (p *Place) Unwrap() error { return p.Err }

// in is err placed in the file name, unless it is placed already.
func in(name string, err error) error {
	if _, placed := errors.AsType[*Place](err); err == nil || placed {
		return err
	}
	return &Place{File: name, Err: err}
}

// EachLink calls f with each link, in order, read from links.jsonl a line at a time, each at most MaxLine bytes.
func (d *Dir) EachLink(f func(Link) error) error {
	file, err := atrest.OpenRegular(d.root, "links.jsonl", os.O_RDONLY)
	if err != nil {
		return in("links.jsonl", err)
	}
	defer file.Close()
	most := d.linkSize
	r := bufio.NewReader(io.LimitReader(file, most+1))
	read := int64(0)
	for n := 1; ; n++ {
		line, err := boundedLine(r)
		if errors.Is(err, ErrLong) {
			return fmt.Errorf("capdir: links.jsonl line %d: %w", n, err)
		}
		read += int64(len(line))
		if read > most {
			return fmt.Errorf("capdir: links.jsonl over %d bytes: %w", most, ErrLimit)
		}
		if most := d.bounds.Links; most > 0 && n > most && len(line) > 0 {
			return fmt.Errorf("capdir: links.jsonl over %d lines: %w", most, ErrLimit)
		}
		if len(line) > 0 {
			var l Link
			if derr := decode(line, &l); derr != nil {
				return &Place{File: "links.jsonl", Line: n, Err: derr}
			}
			if cerr := checkLink(l); cerr != nil {
				return &Place{File: "links.jsonl", Line: n, Err: cerr}
			}
			if ferr := f(l); ferr != nil {
				return ferr
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func (d *Dir) read() error {
	data, err := d.file("capture.json", MaxLine)
	if err != nil {
		return in("capture.json", err)
	}
	if d.Capture, err = parseCapture(data); err != nil {
		return err
	}
	if d.Requests, err = d.readRequests(); err != nil {
		return in("requests.jsonl", err)
	}
	if d.linkSize, err = d.sized("links.jsonl", MaxLinkFile); err != nil {
		return in("links.jsonl", err)
	}
	if d.Probes, err = readLines[Probe](d, "probes.jsonl", MaxLine); err != nil {
		return in("probes.jsonl", err)
	}
	for i, p := range d.Probes {
		if err := checkProbe(p); err != nil {
			return &Place{File: "probes.jsonl", Line: i + 1, Err: err}
		}
	}
	most := int64(MaxLinkFile)
	if d.bounds.Volatile > 0 {
		most = min(most, d.bounds.Volatile)
	}
	if data, err = d.file("volatile.json", most); err != nil {
		return in("volatile.json", err)
	}
	if err := entriesWithin(data); err != nil {
		return in("volatile.json", err)
	}
	if err := decode(data, &d.Volatile); err != nil {
		return in("volatile.json", err)
	}
	if err := checkVolatile(d.Volatile); err != nil {
		return in("volatile.json", err)
	}
	return nil
}

// parseCapture is capture.json, refused as Open refuses it.
func parseCapture(data []byte) (Capture, error) {
	var c Capture
	if err := checkFormat(data); err != nil {
		return Capture{}, in("capture.json", err)
	}
	if err := decode(data, &c); err != nil {
		return Capture{}, in("capture.json", err)
	}
	if err := checkCapture(c); err != nil {
		return Capture{}, in("capture.json", err)
	}
	return c, nil
}

// sized checks the file name of the directory as sizedRegular does, without reading it, and returns its size.
func (d *Dir) sized(name string, most int64) (int64, error) {
	size, err := sizedRegular(d.root, name, d.within(most))
	if err == nil {
		d.left -= size
	}
	return size, err
}

// readRequests reads requests.jsonl a line at a time, checking each line, and each bound, as it is read: no more is
// decoded once one line fails. A file that grows past the size charged for it is refused.
func (d *Dir) readRequests() ([]Request, error) {
	const name = "requests.jsonl"
	f, err := atrest.OpenRegular(d.root, name, os.O_RDONLY)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	size := info.Size()
	if size > d.within(MaxLines) {
		return nil, fmt.Errorf("capdir: %s over %d bytes: %w", name, d.within(MaxLines), ErrLimit)
	}
	d.left -= size
	if err := d.counted(f, size); err != nil {
		return nil, err
	}
	r := bufio.NewReader(io.LimitReader(f, size+1))
	var out []Request
	var read, held int64
	headers, reqs, resps := 0, 0, 0
	for n := 1; ; n++ {
		line, err := boundedLine(r)
		if errors.Is(err, ErrLong) {
			return nil, fmt.Errorf("capdir: %s line %d over %d bytes: %w", name, n, MaxLine, ErrLong)
		}
		if read += int64(len(line)); read > size {
			return nil, fmt.Errorf("capdir: %s grew past %d bytes: %w", name, size, ErrLimit)
		}
		if len(line) > 0 {
			var req Request
			if derr := decode(line, &req); derr != nil {
				return nil, &Place{File: name, Line: n, Err: derr}
			}
			if k := len(out); k > 0 && req.Seq <= out[k-1].Seq {
				return nil, &Place{File: name, Line: n, Err: fmt.Errorf("seq %d after %d", req.Seq, out[k-1].Seq)}
			}
			if cerr := checkRequest(req); cerr != nil {
				return nil, &Place{File: name, Line: n, Err: cerr}
			}
			headers += len(req.ReqHeaders) + len(req.RespHeaders)
			reqs, resps = reqs+len(req.ReqHeaders), resps+len(req.RespHeaders)
			held += int64(len(line)) + lineCost + headerCost*int64(len(req.ReqHeaders)+len(req.RespHeaders))
			if d.bounds.past(len(out)+1, headers, max(reqs, resps), req.ReqHeaders, req.RespHeaders) ||
				d.bounds.Held > 0 && held > d.bounds.Held {
				return nil, fmt.Errorf("capdir: %s line %d: %w", name, n, ErrLimit)
			}
			out = append(out, req)
		}
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
	}
}

// counted refuses requests.jsonl, f, of size bytes, when its lines are more than the bounds take, or would hold more
// than they take at lineCost alone, before any is decoded; f is left at its start.
func (d *Dir) counted(f *os.File, size int64) error {
	lines, h := d.bounds.Lines, d.bounds.Held
	if h > 0 && (lines == 0 || h/lineCost < int64(lines)) {
		lines = int(h / lineCost)
	} else if lines == 0 {
		return nil
	}
	n, buf := 0, make([]byte, 64<<10)
	r := io.LimitReader(f, size)
	for {
		k, err := r.Read(buf)
		n += bytes.Count(buf[:k], []byte{'\n'})
		if n > lines {
			return fmt.Errorf("capdir: requests.jsonl over %d lines: %w", lines, ErrLimit)
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
	}
	_, err := f.Seek(0, io.SeekStart)
	return err
}

// past says whether the lines'th line, with all the headers so far, the most of one list so far, and its request and
// response headers, each list bounded alone, passes b.
func (b Bounds) past(lines, all, list int, lists ...[][2]string) bool {
	over := func(n, most int) bool { return most > 0 && n > most }
	long := func(h [2]string) bool { return b.Header > 0 && len(h[0])+len(h[1]) > b.Header }
	return over(lines, b.Lines) || over(all, b.AllHeaders) || over(list, b.ListHeaders) ||
		slices.ContainsFunc(lists, func(l [][2]string) bool {
			return over(len(l), b.Headers) || slices.ContainsFunc(l, long)
		})
}

// Read is the bytes read so far of a directory OpenRoot opened, the files and the bodies together.
func (d *Dir) Read() int64 { return d.bounds.Bytes - d.left }

// within is most, or the budget still left if that is less.
func (d *Dir) within(most int64) int64 { return min(most, d.left) }

// file is the file name of the directory, read as ReadRegular reads it.
func (d *Dir) file(name string, most int64) ([]byte, error) {
	data, err := ReadRegular(d.root, name, d.within(most))
	d.left -= int64(len(data))
	return data, err
}

func readLines[T any](d *Dir, name string, most int64) ([]T, error) {
	data, err := d.file(name, most)
	if err != nil {
		return nil, err
	}
	return parseLines[T](data, name)
}

// Body returns r's body, refusing a file whose length or hash differs from r's record of it.
func (d *Dir) Body(r Request) ([]byte, error) {
	if r.Body == nil {
		return nil, fmt.Errorf("capdir: request %d has no body", r.Seq)
	}
	if !d.charged[r.Seq] {
		if int64(r.Body.Len) > d.left {
			return nil, fmt.Errorf("capdir: request %d: %w", r.Seq, ErrLimit)
		}
		d.left -= int64(r.Body.Len)
		if d.charged == nil {
			d.charged = map[int]bool{}
		}
		d.charged[r.Seq] = true
	}
	return readBody(d.root, *r.Body)
}

// matches says whether n bytes of the hash sum are the body its line records.
func (b Body) matches(n int64, sum []byte) bool {
	return n == int64(b.Len) && hex.EncodeToString(sum) == b.SHA256
}

// readBody reads no more than one byte past b's length, which is enough to refuse a longer file, and refuses a
// length over MaxBody unread.
func readBody(root *os.Root, b Body) ([]byte, error) {
	if b.Len > MaxBody {
		return nil, fmt.Errorf("capdir: a body over %d bytes: %w", MaxBody, ErrLimit)
	}
	f, err := atrest.OpenRegular(root, b.File, os.O_RDONLY)
	if err != nil {
		return nil, err
	}
	if info, err := f.Stat(); err != nil || info.Size() != int64(b.Len) {
		return nil, errors.Join(errBodyRecord, err, f.Close())
	}
	// The file is as long as its record says, so the record's length is no more than there is to read.
	data := make([]byte, b.Len)
	n, err := io.ReadFull(f, data)
	if err == io.EOF || err == io.ErrUnexpectedEOF {
		err = nil // a file cut since it was measured differs from its record
	}
	past, _ := f.Read(make([]byte, 1))
	if err = errors.Join(err, f.Close()); err != nil {
		return nil, err
	}
	if sum := sha256.Sum256(data); !b.matches(int64(n+past), sum[:]) {
		return nil, errBodyRecord
	}
	return data, nil
}

// Close releases the directory.
func (d *Dir) Close() error {
	if d.borrowed {
		return nil
	}
	return d.root.Close()
}
