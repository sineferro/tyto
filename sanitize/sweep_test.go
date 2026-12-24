// SPDX-License-Identifier: BSD-3-Clause

package sanitize

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/identity"
	"github.com/sineferro/tyto/internal/rules"
)

// textPlan is the plan of a few planted originals, one of each class a body that is not JSON is swept for.
// wordSecret is a secret of textPlan that is an ordinary word.
const wordSecret = "Operator"

func textPlan(t testing.TB) *plan {
	t.Helper()
	base, err := rules.Embedded("base")
	if err != nil {
		t.Fatal(err)
	}
	list := []identity.Original{{Class: identity.Serial, Value: "S-PLANTED-0001"},
		{Class: identity.MAC, Value: "02:00:00:A1:B2:C3"},
		{Class: identity.IP, Value: "203.0.113.17"}, {Class: identity.Name, Value: "plantedhost.example"},
		{Class: identity.Secret, Value: "planted-community"}, {Class: identity.Session, Value: "PLANTEDSESSION01"},
		{Class: identity.Serial, Value: "/planted?k=<redacted:9>"}, {Class: identity.Secret, Value: wordSecret}}
	word := func(o identity.Original) bool {
		return o == identity.Original{Class: identity.Secret, Value: wordSecret}
	}
	p, err := buildPlan([]byte("0123456789abcdef0123456789abcdef"), list, identity.Options{}, "", baseSet(t, base),
		names{all: map[string]bool{}, word: word}, maxValueBytes, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// classSamples is a value of each class that draws.
var classSamples = map[identity.Class]string{
	identity.Serial: "S-PLANTED-0001", identity.UUID: "5f1a6c3e-9b2d-4e7f-8a01-c2d3e4f5a6b7",
	identity.MAC: "02:00:00:A1:B2:C3", identity.IP: "203.0.113.17", identity.Name: "plantedhost.example",
	identity.Account: "planted-operator", identity.Freetext: "planted words", identity.Timestamp: "2026-03-14T15:09:26Z",
	identity.Session: "PLANTEDSESSION01", identity.Secret: "planted-community",
	identity.Cert: "-----BEGIN CERTIFICATE-----\n" +
		"MIHoMIGboAMCAQICAQEwBQYDK2VwMB4xHDAaBgNVBAMTE2JtYy1wbGFudGVkLmV4\n" +
		"YW1wbGUwHhcNMjYwMTAxMDAwMDAwWhcNMzYwMTAxMDAwMDAwWjAeMRwwGgYDVQQD\n" +
		"ExNibWMtcGxhbnRlZC5leGFtcGxlMCowBQYDK2VwAyEAKQO0pG2frBeDtNvjvjRg\n" +
		"G/cGcbO1rshGtz9NvqKpergwBQYDK2VwA0EAUUpsrZSs/IemKnpiRSLR3pnVsRmJ\n" +
		"zqEyH60ZIvUlM0g42QLnUPqHC21MeFXVWsO+V0dADN6l0PYL2tHS2TKJAQ==\n" +
		"-----END CERTIFICATE-----\n",
}

// Each class the table lists has a sweep form and a printing rule, and the maps hold no class it does not list. Each
// is swept, but free text, which stands in other values: a plan of one original of it
// registers a pattern of its class.
func TestPlanSweepsEveryClass(t *testing.T) {
	base, err := rules.Embedded("base")
	if err != nil {
		t.Fatal(err)
	}
	if n := len(identity.Classes()); len(sweeps) != n || len(printedKept) != n {
		t.Errorf("%d sweep forms and %d printing rules for %d classes", len(sweeps), len(printedKept), n)
	}
	for _, c := range identity.Classes() {
		v, ok := classSamples[c]
		if !ok {
			t.Fatalf("no sample of class %s", c)
		}
		p, err := buildPlan([]byte("0123456789abcdef0123456789abcdef"), []identity.Original{{Class: c, Value: v}},
			identity.Options{TimeShift: 36 * time.Hour}, "", baseSet(t, base), names{all: map[string]bool{}}, maxValueBytes,
			nil, nil)
		if err != nil {
			t.Fatalf("%s: %v", c, err)
		}
		if _, ok := sweeps[c]; !ok {
			t.Errorf("class %s has no sweep form", c)
		}
		if _, ok := printedKept[c]; !ok {
			t.Errorf("class %s is not decided on for printing", c)
		}
		swept := slices.ContainsFunc(p.sw.pats, func(pt pattern) bool { return pt.class == string(c) })
		if swept == (c == identity.Freetext) {
			t.Errorf("a plan of one %s original has a pattern of its class: %v", c, swept)
		}
	}
}

// redactedAt matches a redaction mark, which stands for the text it replaced.
var redactedAt = regexp.MustCompile(`<redacted:[0-9]+>`)

// redactedFrom says whether out is text with some runs of it, each one byte or more, written as redaction marks.
func redactedFrom(text, out string) bool {
	pieces := redactedAt.Split(out, -1)
	last := pieces[len(pieces)-1]
	if len(pieces) == 1 {
		return text == out
	}
	if !strings.HasPrefix(text, pieces[0]) {
		return false
	}
	at := len(pieces[0])
	for _, p := range pieces[1 : len(pieces)-1] {
		if at+1 > len(text) {
			return false
		}
		k := strings.Index(text[at+1:], p)
		if k < 0 {
			return false
		}
		at += 1 + k + len(p)
	}
	return strings.HasSuffix(text, last) && len(text)-len(last) >= at+1
}

// FuzzSweepText holds what the sweep of a body that is not JSON keeps: a text holding no original and no slash comes
// back unchanged, one with a slash at most with parts redacted, every other byte as it was; a word secret whole comes
// back unchanged and listed; and once swept no original is left at a boundary, read escaped or not, but inside a
// pseudonym, reported as left, or a word kept and listed where it stands whole or as a segment of a link, never in a
// span holding a space.
func FuzzSweepText(f *testing.F) {
	for _, s := range []string{"", "plain text", "serial S-PLANTED-0001 on plantedhost.example at 203.0.113.17",
		"/x/S-PLANTED-0001%2F02%3A00%3A00%3AA1%3AB2%3AC3?q=plantedhost.example+203.0.113.17",
		"0200.00a1.b2c3 020000A1B2C3 02-00-00-a1-b2-c3 xS-PLANTED-0001 203.0.113.17.5", "planted-community%20",
		"<html>PLANTEDSESSION01</html>", "%%%2", "S-PLANTED-00%301", "x /planted?k=RVSER0001 y", "/planted?k=<redacted:9>",
		"Operator", "OPERATOR", "%4Fperator", "set to operator now", "/redfish/v1/Operator/x?o=Operator",
		"T3BlcmF0b3I=", "pw T3BlcmF0b3I= set", "got https://h.example/fw.bin, password Operator", "/var/log: Operator in",
		"nfs://h/x/Operator/y.iso", "/a/Operator#Operator", "/a/x.Operator/b", "see /a/Operator then Operator",
		"/a/Operator<b", "/a/Operator.bin", "got https://h/a then x/Operator", "/a?o=/b/Operator", "/a?/b/Operator",
		"/a#?/b/Operator", "https://Operator/x", "https://h.example/a\tOperator/b"} {
		f.Add(s)
	}
	p := textPlan(f)
	f.Fuzz(func(t *testing.T, text string) {
		if len(text) > 4096 {
			return
		}
		r := p.sw.sweep(text, false)
		quiet := true
		// An original may hold a redaction, so the text as its query values are redacted is read too.
		for _, v := range []view{unescapedView(text), {text, nil}, unescapedView(inPlace(text)), {inPlace(text), nil}} {
			quiet = quiet && len(p.sw.runs(v.text, nil, false)) == 0
		}
		if quiet && !strings.Contains(text, keyLabel) {
			if !strings.Contains(text, "/") && r.text != text || !redactedFrom(text, r.text) {
				t.Fatalf("%q holds no original and became %q", text, r.text)
			}
		}
		whole := false
		for _, v := range []view{unescapedView(text), {text, nil}} {
			whole = whole || strings.EqualFold(v.text, wordSecret)
		}
		if whole && (r.text != text || !r.word) {
			t.Fatalf("%q, the word whole, became %q, listed %v", text, r.text, r.word)
		}
		for _, v := range []view{unescapedView(r.text), {r.text, nil}} {
			for _, h := range hitsOf(p.sw.runs(v.text, nil, false)) {
				found := v.text[h.at:h.end]
				if p.sw.pats[h.pat].whole && (h.at == 0 && h.end == len(v.text) || inLink(v.text, h.at, h.end)) {
					if !r.word {
						t.Fatalf("%q became %q, which keeps %q unlisted", text, r.text, found)
					}
					continue
				}
				if !overlaps(r.pseudo, v.at(h.at), v.at(h.end)) && !slices.Contains(r.left, found) {
					t.Fatalf("%q became %q, which still holds %q, unreported", text, r.text, found)
				}
			}
		}
	})
}

// linkRun is a run of bytes a URL may hold.
var linkRun = regexp.MustCompile(`[A-Za-z0-9._~:/?#\[\]@!$&'()*+,;=%-]+`)

// inLink says whether [i, j) of t is a whole segment of a link's path in a run of bytes a URL may hold, which holds
// no space, read apart from the sweep: free text is never one.
func inLink(t string, i, j int) bool {
	for _, r := range linkRun.FindAllStringIndex(t, -1) {
		if r[0] > i || r[1] < j {
			continue
		}
		run := t[r[0]:r[1]]
		i, j = i-r[0], j-r[0]
		_, rest, scheme := strings.Cut(run[:i], "://")
		return i > 0 && (strings.HasPrefix(run, "/") || scheme && strings.Contains(rest, "/")) &&
			!strings.Contains(run[:i], "?") && run[i-1] == '/' && (j == len(run) || strings.ContainsRune("/?#", rune(run[j])))
	}
	return false
}

func TestSweepPasses(t *testing.T) {
	s := &sweeper{}
	s.add("abc", pattern{repl: constant("zz abc")})
	s.add("ROOM 12", pattern{repl: constant("MOOD 34")})
	s.add("12-5678", pattern{repl: constant("98-7654")})
	s.build()
	t.Run("a pseudonym holding an original is never swept again, read escaped or as written", func(t *testing.T) {
		for in, want := range map[string]string{"abc%20x": "zz abc%20x", "abc x": "zz abc x", "%61bc": "zz%20abc"} {
			if got := s.sweep(in, false); got.text != want || len(got.left) != 0 {
				t.Errorf("%q swept to %q, left %q; want %q", in, got.text, got.left, want)
			}
		}
	})
	t.Run("overlapping originals are replaced as one run, by their pseudonyms in order", func(t *testing.T) {
		if got := s.sweep("in ROOM 12-5678 now", false); got.text != "in MOOD 3498-7654 now" {
			t.Errorf("the run became %q", got.text)
		}
		if got := s.sweep("in ROOM 12 now", false); got.text != "in MOOD 34 now" {
			t.Errorf("a lone original became %q", got.text)
		}
	})
}

// wantHits is what the sweep takes, found the plain way: at each offset the longest text registered first among
// those equal case aside, whose ends no letter or digit touches and, for an address, no further group
// continues; then, from the start, each that ends past the last one taken, the runs it overlaps joined.
func wantHits(texts []string, ips []int, t string) []hit {
	first := map[string]int{}
	for i, x := range texts {
		if _, ok := first[lowered(x)]; !ok && x != "" {
			first[lowered(x)] = i
		}
	}
	var out []hit
	end := 0
	for i := 0; i < len(t); i++ {
		if !freeBefore(t, i) {
			continue
		}
		for j := len(t); j > i; j-- {
			if p, ok := first[lowered(t[i:j])]; ok && freeAt(t, j) && ipFree(t, i, j, ips[p]) {
				if j > end {
					out = append(out, hit{at: i, end: j, pat: p})
					end = j
				}
				break
			}
		}
	}
	return out
}

func lowered(s string) string {
	b := []byte(s)
	for i := range b {
		b[i] = lower(b[i])
	}
	return string(b)
}

func sweeperOf(texts []string, ips []int) *sweeper {
	s := &sweeper{}
	for i, x := range texts {
		s.add(x, pattern{repl: constant("x"), ip: ips[i]})
	}
	s.build()
	return s
}

// wantAll is every occurrence of each text in t, case aside, as offset and length.
func wantAll(texts []string, t string) [][2]int {
	var out [][2]int
	low := lowered(t)
	for i := range len(t) {
		for _, x := range texts {
			if x != "" && strings.HasPrefix(low[i:], lowered(x)) && !slices.Contains(out, [2]int{i, len(x)}) {
				out = append(out, [2]int{i, len(x)})
			}
		}
	}
	slices.SortFunc(out, func(a, b [2]int) int {
		if a[0] != b[0] {
			return a[0] - b[0]
		}
		return a[1] - b[1]
	})
	return out
}

func gotAll(texts []string, t string) [][2]int {
	var out [][2]int
	newMatcher(texts, false).each(t, false, func(at, n, _ int) bool {
		out = append(out, [2]int{at, n})
		return true
	})
	slices.SortFunc(out, func(a, b [2]int) int {
		if a[0] != b[0] {
			return a[0] - b[0]
		}
		return a[1] - b[1]
	})
	return slices.Compact(out)
}

var matchSets = []struct {
	texts []string
	ips   []int
}{
	{[]string{"a", "aa", "aaa", "a a", "a a a"}, []int{0, 0, 0, 0, 0}},
	{[]string{"ab", "b", "bab", "a.b", "ba.b"}, []int{0, 0, 0, 0, 0}},
	{[]string{"1.2", "1.2.3", "2.3"}, []int{4, 4, 4}},
	{[]string{"a:b", "b:a", "a"}, []int{6, 6, 0}},
	{[]string{"Ab", "aB", "é", "aé"}, []int{0, 0, 0, 0}},
	{[]string{"-a", "a-", "-"}, []int{0, 0, 0}},
}

// alphabet spans the cases that matter: letters, a separator, a boundary and a letter beyond ASCII.
var alphabet = []string{"a", "b", ".", " ", "é", "1", "2", ":", "-"}

// every calls f with each string of up to n symbols of alphabet.
func every(n int, f func(string)) {
	var walk func(prefix string, left int)
	walk = func(prefix string, left int) {
		f(prefix)
		if left == 0 {
			return
		}
		for _, a := range alphabet {
			walk(prefix+a, left-1)
		}
	}
	walk("", n)
}

func TestMatcher(t *testing.T) {
	t.Run("the sweep takes at each offset the longest bounded match, as found the plain way", func(t *testing.T) {
		for _, set := range matchSets {
			s := sweeperOf(set.texts, set.ips)
			every(5, func(text string) {
				want := wantHits(set.texts, set.ips, text)
				if got := hitsOf(s.runs(text, nil, false)); !slices.Equal(got, want) {
					t.Fatalf("patterns %q in %q: %+v, want %+v", set.texts, text, got, want)
				}
			})
		}
	})
	t.Run("a text matched nowhere in the string is taken nowhere", func(t *testing.T) {
		s := sweeperOf([]string{"S-PLANTED-0001"}, []int{0})
		for _, text := range []string{"", "S-PLANTED-0002", "xS-PLANTED-0001", "S-PLANTED-00011", "S-PLANTED-000"} {
			if got := hitsOf(s.runs(text, nil, false)); len(got) > 0 {
				t.Errorf("%q: %+v", text, got)
			}
		}
	})
	t.Run("the unbounded matcher finds every occurrence, nested and overlapping", func(t *testing.T) {
		for _, set := range matchSets {
			every(5, func(text string) {
				if got, want := gotAll(set.texts, text), wantAll(set.texts, text); !slices.Equal(got, want) {
					t.Fatalf("patterns %q in %q: %v, want %v", set.texts, text, got, want)
				}
			})
		}
	})
}

func FuzzMatcher(f *testing.F) {
	for _, set := range matchSets {
		f.Add(strings.Join(set.texts, "\n"), fmt.Sprint(set.ips), "a a.b ab é aé 1.2.3 a:b:a -a-")
	}
	f.Add("S-PLANTED-0001\nPLANTED", "[0 0]", "xS-PLANTED-0001 PLANTED S-PLANTED-0001")
	f.Fuzz(func(t *testing.T, patterns, kinds, text string) {
		if len(patterns) > 512 || len(text) > 512 {
			return
		}
		texts := slices.DeleteFunc(strings.Split(patterns, "\n"), func(x string) bool { return x == "" })
		ips := make([]int, len(texts))
		for i := range ips {
			ips[i] = []int{0, 4, 6}[(len(kinds)+i)%3]
		}
		got, want := hitsOf(sweeperOf(texts, ips).runs(text, nil, false)), wantHits(texts, ips, text)
		if !slices.Equal(got, want) {
			t.Fatalf("patterns %q in %q: %+v, want %+v", texts, text, got, want)
		}
		if got, want := gotAll(texts, text), wantAll(texts, text); !slices.Equal(got, want) {
			t.Fatalf("every occurrence of %q in %q: %v, want %v", texts, text, got, want)
		}
	})
}

// FuzzCoding fuzzes the bytes of a coded body: whatever they are, reading never panics, a body that is read and
// left as it is writes back unchanged, and a content written again reads back as itself.
func FuzzCoding(f *testing.F) {
	doc := []byte(`{"Oem": {"Rv": {"Note": "unit RVSER24201"}}}`)
	coded := func(w io.WriteCloser, b *bytes.Buffer) []byte {
		_, _ = w.Write(doc)
		_ = w.Close()
		return b.Bytes()
	}
	var g, z, d, m bytes.Buffer
	gz := coded(gzip.NewWriter(&g), &g)
	marked := append([]byte(bom), doc...)
	mz := gzip.NewWriter(&m)
	_, _ = mz.Write(marked)
	_ = mz.Close()
	seeds := [][]byte{gz, coded(zlib.NewWriter(&z), &z), coded(must(flate.NewWriter(&d, flate.BestSpeed)), &d), doc, nil,
		gz[:len(gz)-6], append(bytes.Clone(gz), 0), m.Bytes(), marked}
	for _, s := range seeds {
		f.Add(s, true)
		f.Add(s, false)
	}
	f.Fuzz(func(t *testing.T, data []byte, isGzip bool) {
		coding := "deflate"
		if isGzip {
			coding = "gzip"
		}
		headers := [][2]string{{"Content-Encoding", coding}}
		open := func(data []byte) opened {
			b := newBudget()
			first := b.first(0, headers, data)
			if again := b.open(0, headers, data); again.opaque != first.opaque || !bytes.Equal(again.plain, first.plain) {
				t.Fatal("a body reads otherwise after the first pass")
			}
			return b.open(0, headers, data)
		}
		o := open(data)
		if o.opaque {
			if !bytes.Equal(o.plain, data) {
				t.Fatal("a body that is not read changed")
			}
			return
		}
		if !o.dirty && !bytes.Equal(o.out(data, o.plain), data) {
			t.Fatal("a body read and left as it was changed")
		}
		if o.coding == "" {
			return // an empty body holds no stream
		}
		content := append(bytes.Clone(o.plain), ' ')
		if again := open(o.out(data, content)); again.opaque || !bytes.Equal(again.plain, content) {
			t.Fatal("a body written again does not read back as its content")
		} else if again.bom != o.bom {
			t.Fatal("a body written again lost or gained its mark")
		}
	})
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// baseSet is the set of the one rule file.
func baseSet(t testing.TB, base rules.File) *rules.Set {
	t.Helper()
	s, err := rules.New(base)
	if err != nil {
		t.Fatal(err)
	}
	return s
}
