// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/marker"
)

// A collected secret glued to other text in a string that holds JSON is reported however the document spells it, each where
// it stands in the string, so that a waiver of one is of that one alone.
func TestGluedInEmbeddedJSON(t *testing.T) {
	const slash, amp, quote = "aB3/xY9kQ2", "cD5&wV8mR4", `eF7"uT6nS1`
	one := `{"Note":"q` + `aB3\/xY9kQ2` + `z"}`
	for name, c := range map[string]struct {
		text string
		held []string // each secret as the text spells it
	}{
		"a slash written escaped":        {one, []string{`aB3\/xY9kQ2`}},
		"a slash written plain":          {`{"Note":"q` + slash + `z"}`, []string{slash}},
		"a letter written by its number": {`{"Note":"qcD5\u0026wV8mR4z"}`, []string{`cD5\u0026wV8mR4`}},
		"in a member's name":             {`{"qaB3\/xY9kQ2z":1}`, []string{`aB3\/xY9kQ2`}},
		"two documents deep":             {`{"N":` + quoted(`{"Note":"qeF7\"uT6nS1z"}`) + `}`, []string{`eF7\\\"uT6nS1`}},
		"two at one place of two strings": {`{"A":"qaB3\/xY9kQ2z","B":"qcD5\u0026wV8mR4z"}`,
			[]string{`aB3\/xY9kQ2`, `cD5\u0026wV8mR4`}},
	} {
		t.Run(name, func(t *testing.T) {
			out, r := sanitized(t, small(t, nil,
				jsonAt(sys, `{"Password":`+quoted(slash)+`,"Description":`+quoted(c.text)+`}`),
				jsonAt(sys+"/b", `{"Password":`+quoted(amp)+`}`), jsonAt(sys+"/c", `{"Password":`+quoted(quote)+`}`)), testKey)
			var want, got []int
			for _, h := range c.held {
				want = append(want, strings.Index(c.text, h))
			}
			for _, f := range reportOf(t, out).Findings {
				if f.Pointer != "/Description" || f.Matcher != "kept-secret" {
					t.Errorf("finding %+v, want only kept secrets of the description", f)
				}
				got = append(got, f.Offset)
			}
			slices.Sort(got)
			if r.code != 1 || !slices.Equal(got, want) {
				t.Errorf("exit %d with findings at %v, want 1 and %v", r.code, got, want)
			}
			if _, err := os.Stat(filepath.Join(out, marker.Name)); err != nil {
				t.Errorf("the output is not marked: %v", err)
			}
		})
	}
}

// Each secret glued in a metrics file is a finding of its own, at its line and its place in that line, so that a waiver of one
// leaves the output marked for the others.
func TestGluedInMetrics(t *testing.T) {
	const first, second = "Rv7pw3secret", "Xk29plmvc77"
	lines := []string{"# HELP x of q" + first + "z", "# TYPE x gauge", "x{a=\"q" + first + "z\"} 1",
		"x{a=\"q" + second + "z\"} 1",
		"x{a=\"one\\\\two q" + first + "z\",b=\"q" + second + "z\"} 1"}
	prom := writeTemp(t, partMetrics, "# a comment, which is dropped\n"+strings.Join(lines, "\n")+"\n")
	run := func(t *testing.T, waived ...waiverLine) (ran, []reportFinding, string) {
		t.Helper()
		dir := t.TempDir()
		out, report := filepath.Join(dir, partMetrics), filepath.Join(dir, "report.json")
		args := []string{"--metrics", prom, "--metrics-out", out, "--key", keyFile(t, testKey), "--report", report,
			"--in", small(t, nil, jsonAt(sys, `{"Password":"`+first+`"}`), jsonAt(sys+"/b", `{"Password":"`+second+`"}`)),
			"--out", filepath.Join(dir, "capture")}
		if len(waived) > 0 {
			args = append(args, "--waivers", writeTemp(t, "waivers.txt", waivers(waived...)))
		}
		r := runCommand(t, args...)
		return r, reportAt(t, report).Findings, out
	}
	type place struct {
		pointer string
		offset  int
	}
	want := []place{{"/1", strings.Index(lines[0], first)}, {"/3", strings.Index(lines[2], first)},
		{"/4", strings.Index(lines[3], second)}, {"/5", strings.Index(lines[4], first)}, {"/5", strings.Index(lines[4], second)}}
	r, findings, out := run(t)
	var got []place
	var all []waiverLine
	for _, f := range findings {
		if f.File != partMetrics || f.Matcher != "kept-secret" {
			t.Errorf("finding %+v, want only kept secrets of the metrics", f)
		}
		got = append(got, place{f.Pointer, f.Offset})
		all = append(all, waiverLine{File: f.File, Pointer: f.Pointer, Offset: f.Offset, Matcher: f.Matcher, Reason: "read"})
	}
	if r.code != 1 || !slices.Equal(got, want) {
		t.Fatalf("exit %d with findings at %v, want 1 and %v", r.code, got, want)
	}
	if _, err := os.Stat(marker.Beside(out)); err != nil {
		t.Errorf("the output is not marked: %v", err)
	}
	if r, _, out := run(t, all[1:]...); r.code != 1 {
		t.Errorf("with one finding open: exit %d, want 1", r.code)
	} else if _, err := os.Stat(marker.Beside(out)); err != nil {
		t.Errorf("with one finding open the output is not marked: %v", err)
	}
	if r, _, _ := run(t, all...); r.code != 0 {
		t.Errorf("with each waived: exit %d (%s), want 0", r.code, r.stderr)
	}
}
