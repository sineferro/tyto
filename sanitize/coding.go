// SPDX-License-Identifier: BSD-3-Clause

package sanitize

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"io"
	"strings"
)

// maxDecoded is the most bytes a body decodes to.
const maxDecoded = 64 << 20

// opened is a body as it is read: its content, decoded when its coding is one that is read.
type opened struct {
	plain  []byte
	coding string // gzip or deflate; empty for none
	zlib   bool   // a deflate body is zlib-wrapped
	dirty  bool   // a gzip header carries what writing the body again drops
	opaque bool   // a coding that is not read, or a body not settled to be decoded
	bom    bool   // plain had a leading byte-order mark, which out writes back
}

// unmarked is o with the byte-order mark cut from its content, as a JSON reader ignores it.
func (o opened) unmarked() opened {
	if !o.opaque {
		o.plain, o.bom = cutBOM(o.plain)
	}
	return o
}

// codingOf is a response's one content coding in lower case: empty for none or identity. It says false for a
// coding that is not read and for more than one.
func codingOf(headers [][2]string) (string, bool) {
	var all []string
	for _, h := range headers {
		if !strings.EqualFold(h[0], "Content-Encoding") {
			continue
		}
		for c := range strings.SplitSeq(h[1], ",") {
			if c = strings.ToLower(strings.TrimSpace(c)); c != "" && c != "identity" {
				all = append(all, c)
			}
		}
	}
	switch {
	case len(all) == 0:
		return "", true
	case len(all) == 1 && (all[0] == "gzip" || all[0] == "x-gzip"):
		return "gzip", true
	case len(all) == 1 && all[0] == "deflate":
		return "deflate", true
	}
	return "", false
}

// budget settles which coded bodies a run decodes, in reading order: each within the cap and within what is left
// of the run's budget of decoded bytes. A body refused is charged what was inflated, which bounds the time spent
// inflating as well as the bytes held.
type budget struct {
	left    int64
	most    int64          // the most a body decodes to
	sizes   map[int]stream // by the body's place in reading order
	scratch []byte         // what the first pass reads each body into
}

// stream is how a body settled to be decoded reads: its decoded size, and for deflate whether it is raw.
type stream struct {
	n   int
	raw bool
}

func newBudget() *budget {
	return &budget{left: decodeBudget(), most: decodeCap(), sizes: map[int]stream{}}
}

// held is the most a body decodes to that the first pass holds as it inflates; a longer one is counted first and
// read again once it fits, so a body refused past the cap is never held.
const held = 1 << 20

// first reads body key in the first pass over the bodies, deciding whether it is decoded: within the cap and what
// is left of the budget. A body of at most held bytes is inflated once; the content returned is good until the next
// call.
func (b *budget) first(key int, headers [][2]string, data []byte) opened {
	return b.firstRead(key, headers, data).unmarked()
}

func (b *budget) firstRead(key int, headers [][2]string, data []byte) opened {
	c, ok := codingOf(headers)
	if !ok || c == "" || len(data) == 0 || b.left <= 0 {
		return b.read(key, headers, data)
	}
	read := func(wrapped bool) (*spill, opened, error) {
		w := &spill{b: b.scratch[:0], limit: int(min(b.most, b.left))}
		n, zl, dirty, err := decodeTo(c, data, wrapped, w, int64(w.limit))
		b.scratch, b.left = w.b, b.left-n
		return w, opened{plain: w.b, coding: c, zlib: zl, dirty: dirty}, err
	}
	w, o, err := read(true)
	raw := false
	if err != nil && c == "deflate" && b.left > 0 {
		// Deflate is served both zlib-wrapped and raw.
		w, o, err = read(false)
		raw = true
	}
	if err != nil {
		return opened{plain: data, opaque: true}
	}
	b.sizes[key] = stream{w.n, raw}
	if w.over {
		return b.read(key, headers, data)
	}
	return o
}

// settled lets go of what the first pass read into.
func (b *budget) settled() { b.scratch = nil }

// spill takes writes into a buffer it grows up to held bytes, past which it only counts them; it refuses what
// passes limit.
type spill struct {
	b        []byte
	n, limit int
	over     bool
}

func (w *spill) Write(p []byte) (int, error) {
	n := min(len(p), w.limit-w.n)
	if w.over = w.over || w.n+n > held; !w.over {
		if len(w.b)+n > cap(w.b) {
			grown := make([]byte, len(w.b), min(held, max(2*cap(w.b), len(w.b)+n, 64<<10)))
			copy(grown, w.b)
			w.b = grown
		}
		w.b = append(w.b, p[:n]...)
	}
	w.n += n
	if n < len(p) {
		return n, errInput
	}
	return n, nil
}

// open reads body key with the headers of its response, decoded when the first pass let it be. An empty body holds no
// stream to read, so it is no content.
func (b *budget) open(key int, headers [][2]string, data []byte) opened {
	return b.read(key, headers, data).unmarked()
}

func (b *budget) read(key int, headers [][2]string, data []byte) opened {
	c, ok := codingOf(headers)
	if !ok {
		return opened{plain: data, opaque: len(data) > 0}
	}
	if c == "" || len(data) == 0 {
		return opened{plain: data}
	}
	f, ok := b.sizes[key]
	if !ok {
		return opened{plain: data, opaque: true}
	}
	buf := &sized{b: make([]byte, 0, f.n)}
	if _, zl, dirty, err := decodeTo(c, data, !f.raw, buf, int64(f.n)); err == nil {
		return opened{plain: buf.b, coding: c, zlib: zl, dirty: dirty}
	}
	return opened{plain: data, opaque: true}
}

// sized takes writes into a buffer made to its size and never grows it.
type sized struct{ b []byte }

func (s *sized) Write(p []byte) (int, error) {
	if len(s.b)+len(p) > cap(s.b) {
		return 0, errInput
	}
	s.b = append(s.b, p...)
	return len(p), nil
}

// decodeTo reads one stream of the coding into dst, and returns the bytes it inflated. It refuses a stream past
// limit, cut off, failing its checksum or followed by any byte.
func decodeTo(c string, data []byte, wrapped bool, dst io.Writer, limit int64) (n int64, zl, dirty bool, err error) {
	src := bytes.NewReader(data)
	var r io.Reader
	switch {
	case c == "gzip":
		zr, err := gzip.NewReader(src)
		if err != nil {
			return 0, false, false, err
		}
		zr.Multistream(false)
		dirty = zr.Name != "" || zr.Comment != "" || zr.Extra != nil || !zr.ModTime.IsZero()
		r = zr
	case wrapped:
		zr, err := zlib.NewReader(src)
		if err != nil {
			return 0, false, false, err
		}
		r, zl = zr, true
	default:
		r = flate.NewReader(src)
	}
	n, err = io.Copy(dst, io.LimitReader(r, limit+1))
	counted("decoded", int(n))
	if err != nil || n > limit || src.Len() != 0 {
		return n, false, false, errInput
	}
	return n, zl, dirty, nil
}

// out is the bytes a body is written as once swept to content: as it was read when nothing changed, else the
// content coded again as it was read, at a fixed level.
func (o opened) out(original, content []byte) []byte {
	if o.coding == "" || o.opaque {
		if o.bom {
			return append([]byte(bom), content...)
		}
		return content
	}
	if bytes.Equal(content, o.plain) && !o.dirty {
		return original
	}
	var b bytes.Buffer
	var w io.WriteCloser
	switch {
	case o.coding == "gzip":
		w, _ = gzip.NewWriterLevel(&b, gzip.BestCompression)
	case o.zlib:
		w, _ = zlib.NewWriterLevel(&b, zlib.BestCompression)
	default:
		w, _ = flate.NewWriter(&b, flate.BestCompression)
	}
	if o.bom {
		_, _ = w.Write([]byte(bom))
	}
	_, _ = w.Write(content)
	_ = w.Close()
	return b.Bytes()
}
