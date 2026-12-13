// SPDX-License-Identifier: BSD-3-Clause

package credential

import (
	"io"
	"math"
	"slices"
	"sort"
	"strconv"
)

// Again is r, a body a Reader replaced, with every secret s holds now replaced again from its start. It recalls
// nothing, so it reads a body the same however it is read. A redaction in r stands for as many bytes as it says,
// at least one, of any value: a recalled form that a redaction took part of is met through it, and the bytes of
// the form beside the redaction are joined to it, so it says how many it now stands for. Other redactions are kept
// as they are. It reads r once: a redaction it wrote is not one it reads.
func (s *Scrub) Again(r io.Reader) io.Reader {
	return &again{s: s, r: r, lefts: map[int64]int64{}, rights: map[int64]int64{}}
}

// AgainCut is Again of r, a body cut short: its end decides nothing, so what is written is what Again would have
// written of it were more to follow, a start of what it writes of the whole body, and the rest is dropped.
func (s *Scrub) AgainCut(r io.Reader) io.Reader {
	return &again{s: s, r: r, cut: true, lefts: map[int64]int64{}, rights: map[int64]int64{}}
}

type again struct {
	s       *Scrub
	r       io.Reader
	in, out []byte
	off     int
	base    int64 // the body's offset of in
	covered int   // the bytes in starts with that a union already redacted, or a fragment's when folded
	folded  bool
	err     error
	cut     bool // r was cut short, so its end is not the body's
	// A redaction written once it is known what joins it: its count, and as it came when nothing did.
	pending bool
	count   int64
	as      []byte
	joined  bool
	lefts   map[int64]int64 // by the body's offset of a redaction's end, the length of the fragment after it
	rights  map[int64]int64 // by the body's offset of a redaction, where the fragment before it starts
	z, lcp  []int           // scratch for lcps
	rev     []byte          // scratch for a text's tail, back to front
}

// piece is a run of text between redactions, or a redaction, in the bytes held.
type piece struct {
	start, end int
	n          int64 // the bytes a redaction stands for, or -1 for text
}

func (x *again) Read(p []byte) (int, error) {
	for x.off == len(x.out) {
		x.out, x.off = x.out[:0], 0
		if x.err != nil && (x.err != io.EOF || len(x.in) == 0) {
			if x.pending {
				x.flush()
				continue
			}
			return 0, x.err
		}
		want := max(2*max(x.s.longest, maxMarker, len(x.in)), 1)
		for len(x.in) < want && x.err == nil {
			x.in = slices.Grow(x.in, scrubChunk)
			n, err := x.r.Read(x.in[len(x.in) : len(x.in)+scrubChunk])
			x.in, x.err = x.in[:len(x.in)+n], err
		}
		ended := x.err
		if x.cut && ended == io.EOF {
			x.err = nil // decided as though more followed
		}
		pieces := x.split()
		x.fragments(pieces)
		took := x.emit(pieces, x.upto(pieces))
		x.in = x.in[:copy(x.in, x.in[took:])]
		x.base += int64(took)
		if x.err != ended {
			// A redaction still pending may yet be joined to what follows, so it is undecided too.
			x.in, x.err, x.pending = x.in[:0], ended, false
		}
		for _, m := range []map[int64]int64{x.lefts, x.rights} {
			for at := range m {
				if at < x.base {
					delete(m, at)
				}
			}
		}
	}
	n := copy(p, x.out[x.off:])
	x.off += n
	return n, nil
}

// split is the held bytes as text and redactions, as far as a redaction may start: one starting in the last few
// bytes may run past them.
func (x *again) split() []piece {
	safe := len(x.in)
	if x.err == nil {
		safe = max(0, safe-(maxMarker-1))
	}
	var out []piece
	text := 0
	for i := 0; i < safe; i++ {
		if x.in[i] != '<' {
			continue
		}
		n := MarkedAt(string(x.in[i:min(len(x.in), i+maxMarker)]))
		if n == 0 {
			continue
		}
		if i > text {
			out = append(out, piece{text, i, -1})
		}
		v, _ := strconv.ParseInt(string(x.in[i+len(markerPrefix):i+n-1]), 10, 64)
		out = append(out, piece{i, i + n, max(v, 1)})
		text, i = i+n, i+n-1
	}
	if end := max(text, safe); end > text {
		out = append(out, piece{text, end, -1})
	}
	return out
}

// upto is how far the pieces held decide: to the end once r has, and otherwise to where what follows stands for
// as many bytes as the longest recalled form, so each match that starts before it is whole in them.
func (x *again) upto(pieces []piece) int {
	if x.err != nil {
		return len(x.in)
	}
	if len(pieces) == 0 {
		return 0
	}
	if x.s.wildest == 0 {
		return pieces[len(pieces)-1].end
	}
	after := int64(0)
	for i := len(pieces) - 1; i >= 0; i-- {
		pc := pieces[i]
		if pc.n < 0 {
			if l := int64(x.s.wildest) - after; int64(pc.end-pc.start) >= l {
				return pc.end - int(max(l, 0))
			}
			after += int64(pc.end - pc.start)
			continue
		}
		if after += min(pc.n, int64(x.s.wildest)); after >= int64(x.s.wildest) {
			return pc.start
		}
	}
	return 0
}

// fragments notes, for each redaction in pieces a recalled form was met through, where the fragment of it in the
// text before the redaction starts, and the length of the one in the text after.
func (x *again) fragments(pieces []piece) {
	for _, k := range x.s.wild {
		f := x.s.needles[k]
		if m := len(f); m >= 2 {
			x.through(f, pieces)
		}
	}
}

// through finds where f is met through a redaction in pieces, by the prefixes of f each place may end, and notes
// its fragments. A redaction stands there for no more than f's length: a match cannot run through more.
func (x *again) through(f []byte, pieces []piece) {
	m := len(f)
	states, next, back := make([]bool, m), make([]bool, m), reversed(nil, f)
	live := false
	rep := make([]int64, len(pieces)+1) // where each piece starts, a redaction counted as it stands for f
	type span struct{ from, to int64 }
	var spans []span
	for i, pc := range pieces {
		clear(next)
		lo, hi, more := m, 0, false
		if pc.n < 0 {
			l := x.in[pc.start:pc.end]
			rep[i+1] = rep[i] + int64(len(l))
			if live {
				lcp := x.lcps(l[:min(len(l), m)], f)
				for k, on := range states {
					switch {
					case !on:
					case m-k <= len(l) && lcp[k] >= m-k:
						lo, hi = min(lo, k), max(hi, k)
					case lcp[k] == len(l):
						next[k+len(l)], more = true, true
					}
				}
			}
			if i+1 < len(pieces) && pieces[i+1].n >= 0 {
				tail := min(len(l), m-1)
				x.rev = reversed(x.rev[:0], l[len(l)-tail:])
				lcp := x.lcps(x.rev, back)
				for j := 1; j <= tail; j++ {
					if lcp[m-j] >= j {
						next[j], more = true, true
					}
				}
			}
		} else {
			w := int(min(pc.n, int64(m)))
			rep[i+1] = rep[i] + int64(w)
			step(m)
			for k, on := range states {
				switch {
				case !on:
				case k+w >= m:
					lo, hi = min(lo, k), max(hi, k)
				default:
					next[k+w], more = true, true
				}
			}
			for j := 1; j <= min(w, m-1); j++ {
				next[j], more = true, true
			}
		}
		if lo <= hi { // the matches ending here all hold the start of this piece, so their union is one span
			spans = append(spans, span{rep[i] - int64(hi), rep[i] - int64(lo) + int64(m)})
		}
		states, next, live = next, states, more
	}
	for _, sp := range spans {
		for i := sort.Search(len(pieces), func(i int) bool { return rep[i+1] > sp.from }); i < len(pieces) &&
			rep[i] < sp.to; i++ {
			pc := pieces[i]
			from, to := max(sp.from, rep[i]), min(sp.to, rep[i+1])
			if pc.n >= 0 || from >= to {
				continue
			}
			if from == rep[i] && sp.from < rep[i] {
				at := x.base + int64(pc.start)
				x.lefts[at] = max(x.lefts[at], to-rep[i])
			}
			if to == rep[i+1] && sp.to > rep[i+1] {
				at, start := x.base+int64(pc.end), x.base+int64(pc.start)+from-rep[i]
				if old, ok := x.rights[at]; !ok || start < old {
					x.rights[at] = start
				}
			}
		}
	}
}

// emit writes the pieces that start before upto, and says how many bytes of in it took.
func (x *again) emit(pieces []piece, upto int) int {
	took := 0
	for i, pc := range pieces {
		if pc.start >= upto {
			break
		}
		if pc.n >= 0 {
			x.mark(pc)
			took = pc.end
			continue
		}
		end, final, fold := min(pc.end, upto), x.err != nil && pc.end == len(x.in), -1
		if i+1 < len(pieces) && pieces[i+1].start < upto {
			end, final = pc.end, true
			if at, ok := x.rights[x.base+int64(pc.end)]; ok {
				fold = int(at - x.base - int64(pc.start))
			}
		}
		if !final && x.covered >= end-pc.start {
			break
		}
		n := x.text(pc.start, end, final, fold)
		if took = pc.start + n; n < end-pc.start {
			break
		}
	}
	if x.err != nil && took == len(x.in) && x.pending {
		x.flush()
	}
	return took
}

// text cuts the text from start to end, a fragment's union joined to the redaction it touches, and says how many
// bytes it took.
func (x *again) text(start, end int, final bool, fold int) int {
	at := len(x.out)
	out, n, covered, res := x.s.cutFold(x.out, x.in[start:end], x.covered, final, &stream{again: true}, x.folded,
		fold)
	x.out = out
	if x.folded {
		if !res.ended {
			x.out = x.out[:at]
			return 0
		}
		x.count, x.joined, x.folded = sat(x.count, int64(res.lead)), true, false
		if !res.bridge {
			written := slices.Clone(x.out[at:])
			x.out = x.out[:at]
			x.flush()
			x.out = append(x.out, written...)
		}
	}
	if res.tail >= 0 {
		x.pending, x.count, x.joined = true, int64(res.tail), true
	}
	x.covered = covered
	return n
}

// mark takes the redaction pc: joined to a fragment's union before it, and to the fragment after it.
func (x *again) mark(pc piece) {
	if x.pending {
		x.count, x.joined = sat(x.count, pc.n), true
	} else {
		x.pending, x.count, x.joined, x.as = true, pc.n, false, append(x.as[:0], x.in[pc.start:pc.end]...)
	}
	x.covered, x.folded = 0, false
	if l, ok := x.lefts[x.base+int64(pc.end)]; ok {
		x.covered, x.folded = int(l), true
		x.count, x.joined = sat(x.count, l), true
		return
	}
	x.flush()
}

// flush writes the redaction pending.
func (x *again) flush() {
	if x.joined {
		x.out = append(x.out, Redaction(int(x.count))...)
	} else {
		x.out = append(x.out, x.as...)
	}
	x.pending, x.joined = false, false
}

// sat is a+b, or the most an int64 holds when that is more.
func sat(a, b int64) int64 {
	if a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}

// lcps is, for each place in t, how many bytes from there agree with p from its start. What it returns is good
// until its next call.
func (x *again) lcps(p, t []byte) []int {
	step(len(p) + len(t))
	x.z, x.lcp = slices.Grow(x.z[:0], len(p))[:len(p)], slices.Grow(x.lcp[:0], len(t))[:len(t)]
	z, out := x.z, x.lcp
	if len(p) > 0 {
		z[0] = len(p)
	}
	for i, l, r := 1, 0, 0; i < len(p); i++ {
		k := 0
		if i < r {
			k = min(z[i-l], r-i)
		}
		for i+k < len(p) && p[k] == p[i+k] {
			k++
		}
		if z[i] = k; i+k > r {
			l, r = i, i+k
		}
	}
	for i, l, r := 0, 0, 0; i < len(t); i++ {
		k := 0
		if i < r {
			k = min(z[i-l], r-i)
		}
		for k < len(p) && i+k < len(t) && t[i+k] == p[k] {
			k++
		}
		if out[i] = k; i+k > r {
			l, r = i, i+k
		}
	}
	return out
}

// reversed is dst with b appended back to front.
func reversed(dst, b []byte) []byte {
	dst = append(dst, b...)
	slices.Reverse(dst[len(dst)-len(b):])
	return dst
}
