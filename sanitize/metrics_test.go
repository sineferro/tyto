// SPDX-License-Identifier: BSD-3-Clause

package sanitize

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"
	"google.golang.org/protobuf/proto"
)

// exposedCases are texts the exposition library reads or refuses, each paired where it can be with the nearest text
// of the other verdict.
var exposedCases = []struct {
	text string
	want bool
}{
	{"", true},
	{"x 1\n", true},
	{"x 1", false},
	{"x 1\n \t", true},
	{"\tx 1\n", true},
	{"x\n", false},
	{"x{a=\"b\"}1\n", true},
	{"x{a=\"b\"}\n", false},
	{"x 1 2\n", true},
	{"x 1 -5\n", true},
	{"x 1 2 3\n", false},
	{"x 1 \n", false},
	{"x 1 2 \n", false},
	{"x 1 1.5\n", false},
	{"x 1 2", false},
	{"x NaN\n", true},
	{"x -Inf\n", true},
	{"x 1e3\n", true},
	{"x 1e\n", false},
	{"x 1e999\n", false},
	{"x 0x1p3\n", false},
	{"x 0x_1p0\n", false},
	{"x 1_0\n", false},
	{"x 1\r\n", false},
	{"x \u00a01\n", false},
	{"x\u00a01\n", false},
	{"\r\n", false},
	{"x{a=\"1\",a=\"2\"} 1\n", false},
	{"x{a=\"1\",b=\"2\"} 1\n", true},
	{"x{__name__=\"y\"} 1\n", false},
	{"x{__name__x=\"y\"} 1\n", true},
	{"x{a=\"\xc3\x28\"} 1\n", false},
	{"x{a=\"\xc3\xa9\"} 1\n", true},
	{"x{a=\"b\" } 1\n", true},
	{"x{ a=\"b\"} 1\n", true},
	{"x {a=\"b\"} 1\n", true},
	{"x{a=\"b\",} 1\n", true},
	{"x{a = \"b\"} 1\n", true},
	{"x{,a=\"b\"} 1\n", false},
	{"x{a=\"b\",,} 1\n", false},
	{"x{a=b} 1\n", false},
	{"x{a=\"b\"c} 1\n", false},
	{"x{} 1\n", true},
	{"x{a} 1\n", false},
	{"x 1\n\n \ny 2\n", true},
	{"{} 1\n", false},
	{"x{a=\"b\"} 1 # c\n", false},
	{"x{a=\"\\\\\\\"\\n\"} 1\n", true},
	{"x{a=\"\\q\"} 1\n", false},
	{"x{a=\"b\nc\"} 1\n", false},
	{"x{a=\"b", false},
	{"x{a=\"b\"\x00} 1\n", false},
	{"x{a=\"\x00\"} 1\n", true},
	{"# HELP x a\\\\b\\nc\\\"d\n", true},
	{"# HELP x a\\qb\n", false},
	{"# HELP x a\\\n", false},
	{"# HELP x one\n# HELP x two\n", false},
	{"# HELP x one\n# HELP y two\n", true},
	{"# HELP  x t\n", true},
	{"#HELP x t\n", true},
	{"# HELP x\n", true},
	{"# HELP x \n", true},
	{"# HELP\n", true},
	{"# HELP 1x t\n", false},
	{"# HELP x t", false},
	{"# HELP x \xff\x00\n", true},
	{"# HELP \"\xff\"\n", true},
	{"# HELP \"\xff\" t\n", false},
	{"# HELP \"x.y\" t\n", true},
	{"# anything \xff\x00 at all\n", true},
	{"#\n", true},
	{"# c", false},
	{"#", false},
	{"# TYPE x gauge\nx 1\n", true},
	{"# TYPE x gauge\n# TYPE x counter\nx 1\n", false},
	{"# TYPE x gauge\n# TYPE y counter\nx 1\n", true},
	{"x 1\n# TYPE x gauge\n", false},
	{"x 1\n# TYPE y gauge\n", true},
	{"{\"x\"} 1\n# TYPE x gauge\n", false},
	{"# TYPE x gauge\n{\"x\"} 1\n", true},
	{"# TYPE x Gauge\n", true},
	{"# TYPE x gaugehistogram\n", true},
	{"# TYPE x gauge_histogram\n", true},
	{"# TYPE x \u017fummary\n", true},
	{"# TYPE x gauge \n", false},
	{"# TYPE x meter\n", false},
	{"# TYPE x histo\\grAm\n", true},
	{"# TYPE x \\gau\\\\ge\n", true},
	{"# TYPE x gau\\ze\n", false},
	{"# TYPE x summary\n# TYPE x_count gauge\n", false},
	{"# TYPE x summary\n# TYPE x_total gauge\n", true},
	{"# TYPE x summary\n# HELP x a\n# HELP x_sum b\n", false},
	{"# HELP x a\n# HELP x_sum b\n", true},
	{"{\"x.y\"} 1\n", true},
	{"{\"x.y\",a=\"b\"} 1\n", true},
	{"{a=\"b\",\"x.y\"} 1\n", true},
	{"{x} 1\n", true},
	{"{x,a=\"b\"} 1\n", true},
	{"{\"x\",\"y\"} 1\n", false},
	{"{\"\"} 1\n", false},
	{"{\"x\xff\"} 1\n", false},
	{"{\"a\\qb\"} 1\n", false},
	{"{\"a\\\"b\"} 1\n", true},
	{"{a:b} 1\n", false},
	{"\"x.y\"{a=\"b\"} 1\n", true},
	{"x\"a b\" 1\n", true},
	{"x\"a\nb\" 1\n", false},
	{"\"\" 1\n", false},
	{"x{\"a.b\"=\"c\"} 1\n", true},
	{"x{\"a\xff\"=\"c\"} 1\n", false},
	{"x{a:b=\"c\"} 1\n", false},
	{"x 1\n{a=\"b\"} 2\n", true},
	{"{a=\"b\"} 2\n", false},
	{"# HELP x h\n{a=\"b\"} 2\n", false},
	{"# TYPE x gauge\n{} 2\n", false},
	{"y 1\n# HELP x \n{} 1\n", true},
	{"# TYPE s summary\ns{quantile=\"0.5\"} 1\n", true},
	{"# TYPE s summary\ns{quantile=\"x\"} 1\n", false},
	{"# TYPE s summary\ns{quantile=\"0x1p-1\"} 1\n", false},
	{"# TYPE s summary\ns{quantile=\"0.5\",quantile=\"0.9\"} 1\n", true},
	{"# TYPE s gauge\ns{quantile=\"0.5\",quantile=\"0.9\"} 1\n", false},
	{"# TYPE s summary\ns_count -1\n", true},
	{"# TYPE s summary\nx 1\n{\"s\",a=\"b\"} 1\n", false},
	{"# TYPE s summary\ns 1\nx 1\n{\"s\",a=\"b\"} 1\n", true},
	{"# TYPE h histogram\nh_bucket{le=\"1\"} 1\n", true},
	{"# TYPE h histogram\nh_bucket{le=\"x\"} 1\n", false},
	{"# TYPE h histogram\nh_bucket{le=\"1\",le=\"2\"} 1\n", true},
	{"# TYPE h gaugehistogram\nh_bucket{le=\"x\"} 1\n", false},
	{"# TYPE h histogram\nh_count -1\n", false},
	{"# TYPE h histogram\nh_count 1.5\n", true},
	{"# TYPE h histogram\nh_sum -1\n", true},
	{"# TYPE h histogram\nh_bucket{le=\"1\"} -0.5\n", false},
	{"# TYPE h histogram\nh -1\n", true},
	{"# TYPE h histogram\nh_bucket{le=\"1\"} 1\nh -1\n", true},
	{"# TYPE h histogram\n{le=\"1\",\"h_sum\"} -1\n", true},
	{"# TYPE h histogram\n{le=\"1\",\"h\"} -1\n", false},
	{"# TYPE h histogram\nx 1\n{\"h_bucket\"} -0.5\n", true},
	{"# TYPE h histogram\nh_bucket{le=\"1\"} 1\nx 1\n{\"h_bucket\"} -0.5\n", false},
	{"# TYPE h histogram\n# HELP h_count c\nh 1\n{} -1\n", true},
	{"# TYPE h histogram\nh 1\n# HELP h_count c\n{} -1\n", false},
}

// The reader takes exactly what the exposition library takes.
func TestMetricsReadAsExposed(t *testing.T) {
	for _, c := range exposedCases {
		if got := exposed(c.text); got != c.want {
			t.Errorf("%q: the library reads it %v, want %v", c.text, got, c.want)
		}
		if _, got := metricsText([]byte(c.text), nil); got != c.want {
			t.Errorf("%q: read %v, want %v", c.text, got, c.want)
		}
	}
}

// familiesOf is the families the exposition library reads from s, each label value and help passed through mapped.
func familiesOf(t testing.TB, s string, mapped func(string) string) map[string]*dto.MetricFamily {
	t.Helper()
	tp := expfmt.NewTextParser(model.UTF8Validation)
	fams, err := tp.TextToMetricFamilies(strings.NewReader(s))
	if err != nil {
		t.Fatalf("%q is not read: %v", s, err)
	}
	// A line of labels alone adds to the series before it, which a family then holds twice.
	done := map[*dto.LabelPair]bool{}
	for _, f := range fams {
		if f.Help != nil {
			f.Help = proto.String(mapped(f.GetHelp()))
		}
		for _, m := range f.Metric {
			for _, l := range m.Label {
				if !done[l] {
					l.Value, done[l] = proto.String(mapped(l.GetValue())), true
				}
			}
		}
	}
	return fams
}

// sameExposed requires out to read as the families of in, their label values and help passed through mapped.
func sameExposed(t testing.TB, in, out string, mapped func(string) string) {
	t.Helper()
	want, got := familiesOf(t, in, mapped), familiesOf(t, out, func(s string) string { return s })
	if len(got) != len(want) {
		t.Fatalf("%q became %q: %d families, want %d", in, out, len(got), len(want))
	}
	for name, w := range want {
		if !proto.Equal(got[name], w) {
			t.Errorf("%q became %q: family %s is %v, want %v", in, out, name, got[name], w)
		}
	}
}

// hostile wraps a string in the bytes an exposition text has to escape.
func hostile(s string) string { return "<\"" + s + "\\\n>" }

var richText = "# HELP up Up, with \\\"quotes\\\", one \" bare, a \\\\ and a \\n.\n# TYPE up gauge\n" +
	"up{host=\"h\\\\1\",note=\"a \\\"b\\\"\\nc\",x=\"\"} 1 1700000000\n" +
	"# TYPE s summary\ns{quantile=\"0.5\",job=\"j\"} 2.5e-3\ns_sum{job=\"j\"} 4\ns_count{job=\"j\"} 2\n" +
	"# TYPE h histogram\nh_bucket{le=\"+Inf\",job=\"j\"} 3\nh_sum 1\nh_count 3\n" +
	"{\"a.b\",\"c.d\"=\"e\"} NaN\n"

// Each label value and help is swept and written escaped; values, types, timestamps and the numbers a summary or
// a histogram reads from its labels are kept.
func TestMetricsSweptAndEscaped(t *testing.T) {
	in := richText + "# scraped from somewhere\n"
	out, ok := metricsText([]byte(in), hostile)
	if !ok {
		t.Fatalf("%q is refused", in)
	}
	sameExposed(t, in, string(out), hostile)
	for _, kept := range []string{"le=\"+Inf\"", "quantile=\"0.5\"", " 1700000000\n", " 2.5e-3\n", "# TYPE h histogram\n"} {
		if !strings.Contains(string(out), kept) {
			t.Errorf("the output lacks %q:\n%s", kept, out)
		}
	}
	if strings.Contains(string(out), "scraped") {
		t.Errorf("a comment was kept:\n%s", out)
	}
}

// A text the sweep leaves alone is written as it came, escapes and all, less its comments.
func TestMetricsKeptAsWritten(t *testing.T) {
	in := "# scraped\n" + richText + "  # and more\n"
	out, ok := metricsText([]byte(in), func(s string) string { return s })
	if !ok || string(out) != richText {
		t.Errorf("%q became %q (%v), want %q", in, out, ok, richText)
	}
}

// Reading allocates per line read, not per label: a text of many small labels, on many lines or on one, is read
// in time that grows with its length alone.
func TestMetricsAllocsBounded(t *testing.T) {
	line := "x{a=\"b\",c=\"d\",e=\"f\",g=\"h\",i=\"j\",k=\"l\",m=\"n\",o=\"p\"} 1\n"
	var one strings.Builder
	one.WriteString("x{")
	for i := range 4096 {
		one.WriteString("l" + strings.Repeat("a", i%7) + strconv.Itoa(i) + "=\"v\",")
	}
	one.WriteString("} 1\n")
	same := func(s string) string { return s }
	for name, text := range map[string]string{"lines": strings.Repeat(line, 2000), "one line": one.String()} {
		data := []byte(text)
		for _, sweep := range []func(string) string{nil, same} {
			if n := testing.AllocsPerRun(3, func() { metricsText(data, sweep) }); n > 64 {
				t.Errorf("%s (sweeping %v): %v allocations, want at most 64", name, sweep != nil, n)
			}
		}
	}
}

// metricsAt writes text to a new file and gives its path.
func metricsAt(t *testing.T, text string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "m.prom")
	if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// A metrics file is a regular file of exposition text, read as it is.
func TestMetricsFileRead(t *testing.T) {
	good := metricsAt(t, "x 1\n")
	if got, err := readMetricsIn(good); err != nil || string(got) != "x 1\n" {
		t.Fatalf("a metrics file: %q, %v", got, err)
	}
	dir := t.TempDir()
	link := filepath.Join(dir, "link.prom")
	if err := os.Symlink(good, link); err != nil {
		t.Fatal(err)
	}
	for name, p := range map[string]string{"a link": link, "a directory": dir,
		"missing": filepath.Join(dir, "none"), "not exposition text": metricsAt(t, "x 1")} {
		if got, err := readMetricsIn(p); err == nil {
			t.Errorf("%s is read as %q", name, got)
		}
	}
}

// The metrics file is read up to its size limit and refused past it.
func TestMetricsFileLimit(t *testing.T) {
	for _, size := range []int64{maxMetrics, maxMetrics + 1} {
		p := filepath.Join(t.TempDir(), "m.prom")
		f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		// One comment line, NULs between its mark and its newline at the limit, then a blank line past it: a read
		// cut at the limit still reads as exposition text.
		if _, err := f.WriteString("# "); err != nil {
			t.Fatal(err)
		}
		for _, at := range []int64{maxMetrics - 1, size - 1} {
			if _, err := f.WriteAt([]byte("\n"), at); err != nil {
				t.Fatal(err)
			}
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		got, err := readMetricsIn(p)
		if size <= maxMetrics && (err != nil || int64(len(got)) != size) {
			t.Errorf("a file at the limit: %d bytes, %v", len(got), err)
		}
		if size > maxMetrics && err == nil {
			t.Errorf("a file past the limit is read")
		}
	}
}

// exposed says whether the library that writes exposition text reads s.
func exposed(s string) (ok bool) {
	defer func() {
		if recover() != nil {
			ok = false
		}
	}()
	tp := expfmt.NewTextParser(model.UTF8Validation)
	_, err := tp.TextToMetricFamilies(strings.NewReader(s))
	return err == nil
}

// Any text is read iff the exposition library reads it, and what is written from it, swept as a run sweeps or with
// every value made hostile, reads as the same families.
func FuzzMetricsExposition(f *testing.F) {
	for _, c := range exposedCases {
		f.Add(c.text)
	}
	f.Add(richText)
	f.Add("# HELP up Up for plantedhost.example.\n# TYPE up gauge\nup{host=\"plantedhost.example\",sn=\"S-PLANTED-0001\"} 1\n")
	p := textPlan(f)
	f.Fuzz(func(t *testing.T, text string) {
		_, ok := metricsText([]byte(text), nil)
		if want := exposed(text); ok != want {
			t.Fatalf("read %v, the library %v", ok, want)
		}
		if !ok {
			return
		}
		out, ok := metricsText([]byte(text), hostile)
		if !ok {
			t.Fatal("the text is refused when swept")
		}
		sameExposed(t, text, string(out), hostile)
		if swept := sweepMetrics(p, nil, []byte(text)); !exposed(string(swept)) {
			t.Errorf("the swept output %q is not exposition text", swept)
		}
	})
}
