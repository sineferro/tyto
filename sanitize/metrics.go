// SPDX-License-Identifier: BSD-3-Clause

package sanitize

import (
	"bytes"
	"io"
	"math"
	"os"
	"strconv"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/sineferro/tyto/internal/exit"
)

// The release binary may not link the exposition format's library, so its text is read here.
func readMetricsIn(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, exit.Usagef("the metrics file is not usable")
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, exit.Usagef("the metrics file is not usable")
	}
	var buf bytes.Buffer
	buf.Grow(int(min(info.Size(), maxMetrics)) + bytes.MinRead)
	if _, err := buf.ReadFrom(io.LimitReader(f, maxMetrics+1)); err != nil {
		return nil, exit.Usagef("the metrics file is not usable")
	}
	if buf.Len() > maxMetrics {
		return nil, exit.Usagef("the metrics file passes a limit")
	}
	if _, ok := metricsText(buf.Bytes(), nil); !ok {
		return nil, exit.Usagef("the metrics file is not exposition text")
	}
	return buf.Bytes(), nil
}

func sweepMetrics(p *plan, w *written, data []byte) []byte {
	// A finding is noted at its line and its place in the line, as the scan of the output notes one, so that no two are one.
	out, _ := metricsPlaced(data, func(s string, line, at int) string {
		r := p.sw.sweep(s, false)
		if w != nil {
			path := []string{strconv.Itoa(line)}
			for i := range r.places {
				r.places[i].at = at + len(escapes.Replace(r.text[:r.places[i].at]))
			}
			w.redacted += r.redacted
			w.note("metrics.prom", path, nil, r.places)
			w.reviewed(r, placeRef{"metrics.prom", path, nil})
		}
		return r.text
	})
	return out
}

// The kinds of metric family, numbered as the exposition library numbers them.
const (
	kindCounter = iota
	kindGauge
	kindSummary
	kindUntyped
	kindHistogram
	kindGaugeHistogram
)

var metricKinds = map[string]int{"COUNTER": kindCounter, "GAUGE": kindGauge, "SUMMARY": kindSummary,
	"UNTYPED": kindUntyped, "HISTOGRAM": kindHistogram, "GAUGE_HISTOGRAM": kindGaugeHistogram,
	"GAUGEHISTOGRAM": kindGaugeHistogram}

var (
	escapes   = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)
	unescapes = strings.NewReplacer(`\\`, `\`, `\"`, `"`, `\n`, "\n")
)

type metricFamily struct {
	typed, helped bool
	kind          int
}

// expo reads exposition text byte by byte with the states of the exposition library's text parser, holding only
// what decides whether that parser takes the text. Where that parser would panic, the text is refused.
type expo struct {
	s string
	i int  // the offset of the byte after c
	c byte // the byte last read

	fams      map[string]*metricFamily
	mf        *metricFamily // the family last named, kept from line to line as the parser keeps it
	metric    bool          // the line has named its metric
	labelsMap bool          // the parser has made the map a summary's or histogram's labels are put in
	count     bool          // the family last named was a histogram's, by its _count name
	sum       bool          // or by its _sum name
	bucket    float64       // the le of the histogram line, NaN without one
	seen      map[string]struct{}
	buf       []byte

	sweep func(s string, line, at int) string
	out   bytes.Buffer
	last  int // the offset up to which the text is written
	line  int // the lines written whole
	from  int // the offset in out of the line being written
}

// metricsText says whether data is exposition text and, with a sweep, writes it back with each label value and help
// passed through sweep and every other comment dropped. The le of a histogram and the quantile of a summary are
// numbers the format reads, kept as sample values are.
func metricsText(data []byte, sweep func(string) string) ([]byte, bool) {
	if sweep == nil {
		return metricsPlaced(data, nil)
	}
	return metricsPlaced(data, func(s string, _, _ int) string { return sweep(s) })
}

// metricsPlaced is metricsText whose sweep is also given where the text is written: its line, from 1, and its offset in it.
func metricsPlaced(data []byte, sweep func(s string, line, at int) string) ([]byte, bool) {
	r := &expo{s: string(data), fams: map[string]*metricFamily{}, seen: map[string]struct{}{}, bucket: math.NaN(),
		sweep: sweep}
	if sweep != nil {
		r.out.Grow(len(data))
	}
	for {
		start := r.i
		r.metric = false
		if !r.skipBlank() {
			break
		}
		ok := true
		switch r.c {
		case '#':
			ok = r.comment(start)
		case '\n':
		case '{':
			ok = r.labels()
		default:
			ok = r.sample()
		}
		if !ok {
			return nil, false
		}
	}
	if sweep == nil {
		return nil, true
	}
	r.out.WriteString(r.s[r.last:])
	return r.out.Bytes(), true
}

func (r *expo) next() bool {
	if r.i >= len(r.s) {
		r.c = 0
		return false
	}
	r.c = r.s[r.i]
	r.i++
	return true
}

func blank(c byte) bool { return c == ' ' || c == '\t' }

// skipBlank reads past the next byte and every blank after it.
func (r *expo) skipBlank() bool {
	for r.next() {
		if !blank(r.c) {
			return true
		}
	}
	return false
}

// until reads from the current byte up to a newline, or to a blank too, and gives what it read.
func (r *expo) until(blanks bool) (string, bool) {
	start := r.i - 1
	for r.c != '\n' && (!blanks || !blank(r.c)) {
		if !r.next() {
			return "", false
		}
	}
	return r.s[start : r.i-1], true
}

// escaped reads from the current byte up to a newline, or from the next byte up to a quote, taking the escapes
// the format has, and gives what it read as written.
func (r *expo) escaped(quote bool) (string, bool) {
	start := r.i - 1
	if quote {
		start = r.i
		if !r.next() {
			return "", false
		}
	}
	for r.c != '\n' && (!quote || r.c != '"') {
		if r.c == '\\' && (!r.next() || r.c != '\\' && r.c != 'n' && r.c != '"') {
			return "", false
		}
		if !r.next() {
			return "", false
		}
	}
	return r.s[start : r.i-1], !quote || r.c == '"'
}

// name reads a metric name, or with colon false a label name, from the current byte, quoted in part or whole or
// not at all. A byte that cannot start one gives an empty name.
func (r *expo) name(colon bool) (string, bool) {
	c := r.c
	if c != '_' && c != '"' && (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (!colon || c != ':') {
		return "", true
	}
	start, plain := r.i-1, true
	quoted, escape := false, false
	r.buf = r.buf[:0]
	for {
		switch {
		case escape:
			switch r.c {
			case '\\', '"':
				r.buf = append(r.buf, r.c)
			case 'n':
				r.buf = append(r.buf, '\n')
			default:
				return "", false
			}
			escape = false
		case r.c == '"':
			plain, quoted = false, !quoted
			if !quoted {
				return string(r.buf), r.next()
			}
		case r.c == '\n':
			return "", false
		case r.c == '\\':
			plain, escape = false, true
		default:
			r.buf = append(r.buf, r.c)
		}
		if !r.next() {
			return "", false
		}
		c := r.c
		if !quoted && c != '_' && c != '"' && (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') &&
			(!colon || c != ':') {
			break
		}
	}
	if plain {
		return r.s[start : r.i-1], true
	}
	return string(r.buf), true
}

// family makes the family named the current one, as the parser finds or makes it: a summary's or histogram's
// _sum, _count or _bucket name is its family's.
func (r *expo) family(name string) bool {
	r.count, r.sum = false, false
	if name == "" || !utf8.ValidString(name) {
		return false
	}
	if r.mf = r.fams[name]; r.mf != nil {
		return true
	}
	count := len(name) > 6 && strings.HasSuffix(name, "_count")
	sum := len(name) > 4 && strings.HasSuffix(name, "_sum")
	bucket := len(name) > 7 && strings.HasSuffix(name, "_bucket")
	base := name
	switch {
	case count:
		base = name[:len(name)-6]
	case sum:
		base = name[:len(name)-4]
	}
	if f := r.fams[base]; f != nil && f.kindOf() == kindSummary {
		r.mf = f
		return true
	}
	if bucket {
		base = name[:len(name)-7]
	}
	if f := r.fams[base]; f != nil && (f.kindOf() == kindHistogram || f.kindOf() == kindGaugeHistogram) {
		r.mf, r.count, r.sum = f, count, sum
		return true
	}
	r.mf = &metricFamily{}
	r.fams[name] = r.mf
	return true
}

// kindOf is the family's kind as the parser reads it: a counter for a family not yet typed, or none at all.
func (f *metricFamily) kindOf() int {
	if f == nil || !f.typed {
		return kindCounter
	}
	return f.kind
}

func (r *expo) comment(start int) bool {
	if !r.skipBlank() {
		return false
	}
	if r.c == '\n' {
		r.drop(start)
		return true
	}
	keyword, ok := r.until(true)
	if !ok {
		return false
	}
	if keyword != "HELP" && keyword != "TYPE" {
		if _, ok := r.until(false); !ok {
			return false
		}
		r.drop(start)
		return true
	}
	if r.c == '\n' {
		return true
	}
	if !r.skipBlank() {
		return false
	}
	name, ok := r.name(true)
	if !ok || r.c == '\n' {
		return ok
	}
	if !blank(r.c) || !r.family(name) || !r.skipBlank() {
		return false
	}
	if r.c == '\n' {
		return true
	}
	if keyword == "HELP" {
		if r.mf.helped {
			return false
		}
		r.mf.helped = true
		at := r.i - 1
		help, ok := r.escaped(false)
		if ok {
			r.swap(at, help)
		}
		return ok
	}
	if r.mf.typed {
		return false
	}
	t, ok := r.until(false)
	// The library drops every backslash of a type, escaping nothing.
	k, known := metricKinds[strings.ToUpper(strings.ReplaceAll(t, `\`, ""))]
	r.mf.typed, r.mf.kind = true, k
	return ok && known
}

func (r *expo) sample() bool {
	name, ok := r.name(true)
	if !ok || !r.family(name) {
		return false
	}
	if !r.mf.typed {
		r.mf.typed, r.mf.kind = true, kindUntyped
	}
	r.metric = true
	if blank(r.c) && !r.skipBlank() {
		return false
	}
	return r.labels()
}

func (r *expo) labels() bool {
	switch r.mf.kindOf() {
	case kindSummary, kindHistogram, kindGaugeHistogram:
		r.labelsMap, r.bucket = true, math.NaN()
	}
	if r.c != '{' {
		return r.value()
	}
	if len(r.seen) > 64 {
		r.seen = map[string]struct{}{}
	}
	clear(r.seen)
	for {
		if !r.skipBlank() {
			return false
		}
		if r.c == '}' {
			return r.metric && r.skipBlank() && r.value()
		}
		name, ok := r.name(false)
		if !ok || name == "" || blank(r.c) && !r.skipBlank() {
			return false
		}
		if r.c != '=' {
			if r.metric || r.c != ',' && r.c != '}' || !r.family(name) {
				return false
			}
			if !r.mf.typed {
				r.mf.typed, r.mf.kind = true, kindUntyped
			}
			r.metric = true
			if r.c == ',' {
				continue
			}
			return r.skipBlank() && r.value()
		}
		if !r.label(name) || !r.skipBlank() {
			return false
		}
		switch r.c {
		case ',':
		case '}':
			return r.metric && r.skipBlank() && r.value()
		default:
			return false
		}
	}
}

// label reads the value of the label named, from the blanks before its quote, and sweeps it.
func (r *expo) label(name string) bool {
	k := r.mf.kindOf()
	quantile := k == kindSummary && name == "quantile"
	le := (k == kindHistogram || k == kindGaugeHistogram) && name == "le"
	if name == "__name__" || !utf8.ValidString(name) {
		return false
	}
	if !quantile && !le {
		if _, dup := r.seen[name]; dup {
			return false
		}
		r.seen[name] = struct{}{}
	}
	if !r.skipBlank() || r.c != '"' {
		return false
	}
	at := r.i
	v, ok := r.escaped(true)
	if !ok || !utf8.ValidString(v) {
		return false
	}
	switch {
	case quantile || le:
		f, err := metricFloat(unescape(v))
		if err != nil {
			return false
		}
		if le {
			r.bucket = f
		}
		return true
	case k == kindSummary || k == kindHistogram || k == kindGaugeHistogram:
		if !r.labelsMap {
			return false
		}
	}
	r.swap(at, v)
	return true
}

func (r *expo) value() bool {
	k := r.mf.kindOf()
	t, ok := r.until(true)
	if !ok {
		return false
	}
	v, err := metricFloat(t)
	if err != nil {
		return false
	}
	if (k == kindHistogram || k == kindGaugeHistogram) && (r.count || !r.sum && !math.IsNaN(r.bucket)) && v < 0 {
		return false
	}
	if r.c == '\n' {
		return true
	}
	if !r.skipBlank() {
		return false
	}
	if t, ok = r.until(true); !ok {
		return false
	}
	_, err = strconv.ParseInt(t, 10, 64)
	return err == nil && r.c == '\n'
}

func metricFloat(s string) (float64, error) {
	if strings.ContainsAny(s, "pP_") {
		return 0, strconv.ErrSyntax
	}
	return strconv.ParseFloat(s, 64)
}

func unescape(s string) string {
	if strings.IndexByte(s, '\\') < 0 {
		return s
	}
	return unescapes.Replace(s)
}

// swap writes the text read up to at, then in place of written, a value or help as the text writes it, the value
// swept and escaped again, or as it was when the sweep leaves it alone.
func (r *expo) swap(at int, written string) {
	if r.sweep == nil {
		return
	}
	v := unescape(written)
	r.write(r.s[r.last:at])
	swept := r.sweep(v, r.line+1, r.out.Len()-r.from)
	if swept == v {
		r.out.WriteString(written)
	} else {
		_, _ = escapes.WriteString(&r.out, swept)
	}
	r.last = at + len(written)
}

// drop leaves out the line from start, which has been read.
func (r *expo) drop(start int) {
	if r.sweep == nil {
		return
	}
	r.write(r.s[r.last:start])
	r.last = r.i
}

// write writes s, which may end lines, as a value swept or a help never does.
func (r *expo) write(s string) {
	r.out.WriteString(s)
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		r.line += strings.Count(s, "\n")
		r.from = r.out.Len() - len(s) + i + 1
	}
}
