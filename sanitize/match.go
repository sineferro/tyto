// SPDX-License-Identifier: BSD-3-Clause

package sanitize

import (
	"math"
	"math/bits"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// matcher finds a set of patterns in a text, ASCII case aside, in time linear in the text. It is an
// Aho-Corasick automaton over the reversed patterns, run from the text's end, so that at each offset it holds
// the patterns starting there, longest first. A bounded matcher takes only a pattern no letter or digit
// touches on either side; to keep that linear, its state is the longest pattern suffix whose end is such a
// boundary, and each node links to the next shorter pattern whose end, inside the node's own text, is one.
//
// A node costs 17 bytes and a node is a byte of a distinct pattern at most, the only memory that grows with the
// patterns.
type matcher struct {
	label   []byte  // the byte on the edge into each node
	first   []int32 // node k's children are first[k] to first[k+1]-1, in order of label
	fail    []int32
	next    []int32  // the next shorter pattern node a bounded match may take, or -1
	dict    []int32  // the next shorter pattern node, or -1
	levels  []int32  // the first node of each depth: nodes are made in order of depth
	term    []uint64 // a bit per node that ends a pattern
	pats    []int32  // the pattern each ending node ends, in node order of term's set bits
	ranks   []int32  // the set bits of term before each word
	root    [256]int32
	bounded bool
}

// i32 is n as an int32: the caps on what is collected and read keep every offset and count far inside it.
func i32(n int) int32 {
	if n < math.MinInt32 || n > math.MaxInt32 {
		panic("sanitize: past the matcher's range")
	}
	return int32(n)
}

func lower(b byte) byte {
	if b >= 'A' && b <= 'Z' {
		return b + 'a' - 'A'
	}
	return b
}

func wordRune(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }

// freeBefore says whether no letter or digit ends right before offset i of t.
func freeBefore(t string, i int) bool {
	if i == 0 {
		return true
	}
	r, _ := utf8.DecodeLastRuneInString(t[:i])
	return !wordRune(r)
}

// freeAt says whether no letter or digit starts at offset j of t.
func freeAt(t string, j int) bool {
	if j >= len(t) {
		return true
	}
	r, _ := utf8.DecodeRuneInString(t[j:])
	return !wordRune(r)
}

func (m *matcher) isTerm(n int32) bool { return m.term[n>>6]&(1<<(n&63)) != 0 }

// pattern is the index of the pattern node n ends.
func (m *matcher) pattern(n int32) int {
	w := n >> 6
	return int(m.pats[int(m.ranks[w])+bits.OnesCount64(m.term[w]&(1<<(n&63)-1))])
}

// depthOf is the depth of node n, the length of its text.
func (m *matcher) depthOf(n int32) int {
	k, found := slices.BinarySearch(m.levels, n)
	if found {
		return k
	}
	return k - 1
}

func (m *matcher) child(n int32, c byte) int32 {
	if n == 0 {
		return m.root[c]
	}
	lo, hi := int(m.first[n]), int(m.first[n+1])
	k, ok := slices.BinarySearch(m.label[lo:hi], c)
	if !ok {
		return -1
	}
	return i32(lo + k)
}

// newMatcher builds the automaton of texts; of texts equal case aside, the first is the one matched.
func newMatcher(texts []string, bounded bool) *matcher {
	revs := make([]string, len(texts))
	order := make([]int32, 0, len(texts))
	for i, t := range texts {
		if t == "" {
			continue
		}
		b := []byte(t)
		for j := range b {
			b[j] = lower(b[j])
		}
		slices.Reverse(b)
		revs[i] = string(b)
		order = append(order, i32(i))
	}
	slices.SortStableFunc(order, func(a, b int32) int { return strings.Compare(revs[a], revs[b]) })
	// A node is a byte of a pattern at most, so the arrays are made once, never grown by copying.
	most := 1
	for _, r := range revs {
		most += len(r)
	}
	m := &matcher{bounded: bounded, label: make([]byte, 1, most), first: make([]int32, 0, most+1),
		fail: make([]int32, 1, most), next: append(make([]int32, 0, most), -1), dict: append(make([]int32, 0, most), -1),
		levels: []int32{0},
		term:   make([]uint64, 1, (most+63)/64)}
	for i := range m.root {
		m.root[i] = -1
	}
	// runs holds, for each node made and not yet expanded, in node order, the run of order whose reversed texts
	// begin with its text.
	type run struct{ a, b int32 }
	runs := []run{{0, i32(len(order))}}
	d := 0
	for n := int32(0); int(n) < len(m.label); n++ {
		m.first = append(m.first, i32(len(m.label)))
		for d+1 < len(m.levels) && n >= m.levels[d+1] {
			d++
		}
		a, b := runs[0].a, runs[0].b
		runs = runs[1:]
		if a < b && len(revs[order[a]]) == d {
			least := order[a]
			for a < b && len(revs[order[a]]) == d {
				least = min(least, order[a])
				a++
			}
			m.pats = append(m.pats, least)
		}
		for a < b {
			c := revs[order[a]][d]
			e := a
			for e < b && revs[order[e]][d] == c {
				e++
			}
			child := i32(len(m.label))
			if len(m.levels) == d+1 {
				m.levels = append(m.levels, child)
			}
			m.label = append(m.label, c)
			runs = append(runs, run{a, e})
			if n == 0 {
				m.root[c] = child
			}
			if child&63 == 0 {
				m.term = append(m.term, 0)
			}
			if len(revs[order[a]]) == d+1 {
				m.term[child>>6] |= 1 << (child & 63)
			}
			f := int32(0)
			if n != 0 {
				for f = m.fail[n]; ; f = m.fail[f] {
					if g := m.child(f, c); g >= 0 {
						f = g
						break
					}
					if f == 0 {
						break
					}
				}
			}
			m.fail = append(m.fail, f)
			if f != 0 && m.isTerm(f) {
				m.dict = append(m.dict, f)
			} else {
				m.dict = append(m.dict, m.dict[f])
			}
			if bounded && f != 0 && m.isTerm(f) && m.endFree(revs[order[a]], d+1, m.depthOf(f)) {
				m.next = append(m.next, f)
			} else if bounded {
				m.next = append(m.next, m.next[f])
			}
			a = e
		}
	}
	m.first = append(m.first, i32(len(m.label)))
	if !bounded {
		m.next = m.dict
	}
	m.ranks = make([]int32, len(m.term))
	k := int32(0)
	for w, x := range m.term {
		m.ranks[w] = k
		k += i32(bits.OnesCount64(x))
	}
	return m
}

// endFree says whether, inside a node's text of length d (rev, reversed), no letter or digit follows the
// shorter pattern of length du that it ends with when read forward; part of a rune there counts as none, for
// the search to settle against the text.
func (m *matcher) endFree(rev string, d, du int) bool {
	var b [utf8.UTFMax]byte
	n := 0
	for k := d - du - 1; k >= 0 && n < len(b); k-- {
		b[n] = rev[k]
		n++
	}
	r, size := utf8.DecodeRune(b[:n])
	return r == utf8.RuneError && size <= 1 || !wordRune(r)
}

// each calls f with every match in t at each offset, from the last offset to the first, and at each offset
// from the longest; bounded, only those no letter or digit touches, which a matcher built unbounded cannot
// tell. f returns whether to go on to shorter patterns at the offset.
func (m *matcher) each(t string, bounded bool, f func(at, n, pat int) bool) {
	bounded = bounded && m.bounded
	links := m.dict
	if bounded {
		links = m.next
	}
	if len(m.label) == 1 {
		return
	}
	s, ds := int32(0), 0
	for i := len(t) - 1; i >= 0; i-- {
		c := lower(t[i])
		for {
			if g := m.child(s, c); g >= 0 {
				s, ds = g, ds+1
				break
			}
			if s == 0 {
				break
			}
			s = m.fail[s]
			ds = m.depthOf(s)
		}
		if bounded {
			for s != 0 && !freeAt(t, i+ds) {
				s = m.fail[s]
				ds = m.depthOf(s)
			}
			if !freeBefore(t, i) {
				continue
			}
		}
		cand := s
		if !m.isTerm(cand) {
			cand = links[cand]
		}
		for ; cand > 0; cand = links[cand] {
			n := ds
			if cand != s {
				n = m.depthOf(cand)
			}
			// A link is exact unless a pattern holds part of a rune, which only the text can settle.
			if bounded && !freeAt(t, i+n) {
				continue
			}
			if !f(i, n, m.pattern(cand)) {
				break
			}
		}
	}
}
