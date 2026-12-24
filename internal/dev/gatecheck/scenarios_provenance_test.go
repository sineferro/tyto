// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/operator"
	"github.com/sineferro/tyto/testing/roostrun"
)

func TestRoostProvenance(t *testing.T) {
	t.Run("T-ROOST-071", func(t *testing.T) {
		gates := gatesFile(t, "GCX T-GCX-001: s1\n")
		digest := "sha256:" + strings.Repeat("0a", 32)
		judged := func(t *testing.T, body string, args ...string) (int, string) {
			t.Helper()
			p := filepath.Join(t.TempDir(), "results.jsonl")
			if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			code, out, _ := runGate(append(args, "-scenarios", p, gates), "")
			return code, out
		}
		good := string(roostrun.Line(roostrun.Result{Scenario: "s1", Machine: "a", Status: roostrun.Pass}))
		for _, c := range []struct {
			name, revision, want string
		}{
			{"a digest", "", "roost " + digest + "\n"},
			{"a digest and a revision", "v1-2-gabc", "roost " + digest + " revision v1-2-gabc\n"},
			{"a revision at its longest", strings.Repeat("r", 128), "roost " + digest + " revision " +
				strings.Repeat("r", 128) + "\n"},
		} {
			t.Run(c.name, func(t *testing.T) {
				body := good + string(roostrun.Count(1, digest, c.revision, nil))
				if code, out := judged(t, body); code != 0 || out != c.want+wantSummary(1, 1) {
					t.Errorf("exit %d, stdout %q; want 0 and the roost named first", code, out)
				}
				code, out := judged(t, body, "-external")
				if code != 0 || !strings.HasPrefix(out, c.want) || strings.Count(out, "roost ") != 1 {
					t.Errorf("external: exit %d, stdout %q; want 0 and the roost named first, once", code, out)
				}
			})
		}
		t.Run("a run that names no roost is judged as before", func(t *testing.T) {
			if code, out := judged(t, good+string(roostrun.Count(1, "", "", nil))); code != 0 || out != wantSummary(1, 1) {
				t.Errorf("exit %d, stdout %q; want 0 and the summary alone", code, out)
			}
		})
		refusal := wantLines(refusedResults)
		for name, count := range map[string]string{
			"a digest of another hash":  `{"results":1,"roost":"md5:` + strings.Repeat("0", 32) + `"}`,
			"a digest one digit short":  `{"results":1,"roost":"sha256:` + strings.Repeat("0", 63) + `"}`,
			"a digest in upper case":    `{"results":1,"roost":"sha256:` + strings.Repeat("A", 64) + `"}`,
			"a digest that is a number": `{"results":1,"roost":1}`,
			"an empty digest":           `{"results":1,"roost":""}`,
			"a revision with no digest": `{"results":1,"revision":"v1"}`,
			"an empty revision":         `{"results":1,"roost":"` + digest + `","revision":""}`,
			"a revision with a space":   `{"results":1,"roost":"` + digest + `","revision":"HUNTER2 two"}`,
			"a revision past 128 bytes": `{"results":1,"roost":"` + digest + `","revision":"` +
				strings.Repeat("r", 129) + `"}`,
			"a revision that is not ASCII": `{"results":1,"roost":"` + digest + `","revision":"caf` + "\u00e9" + `"}`,
			"a roost key in other case":    `{"results":1,"Roost":"` + digest + `"}`,
			"another field beside it":      `{"results":1,"roost":"` + digest + `","own":false}`,
		} {
			if code, out := judged(t, good+count+"\n"); code != 1 || out != refusal {
				t.Errorf("%s: exit %d, stdout %q; want 1 and %q", name, code, out, refusal)
			}
		}
	})
}

func TestServedCaptures(t *testing.T) {
	t.Run("T-ROOST-073", func(t *testing.T) {
		gates := gatesFile(t, "GCX T-GCX-001: s1\n")
		digest, d1 := "sha256:"+strings.Repeat("0a", 32), "sha256:"+strings.Repeat("1b", 32)
		d2 := "sha256:" + strings.Repeat("2c", 32)
		judged := func(t *testing.T, count string) (int, string) {
			t.Helper()
			p := filepath.Join(t.TempDir(), "results.jsonl")
			good := string(roostrun.Line(roostrun.Result{Scenario: "s1", Machine: "a", Status: roostrun.Pass}))
			if err := os.WriteFile(p, []byte(good+count), 0o600); err != nil {
				t.Fatal(err)
			}
			code, out, _ := runGate([]string{"-scenarios", p, gates}, "")
			return code, out
		}
		t.Run("the captures a run served are named after its roost, each once, by name and then digest", func(t *testing.T) {
			count := string(roostrun.Count(1, digest, "", []operator.Captured{{Name: "b", Digest: d1}, {Name: "a", Digest: d2},
				{Name: "b", Digest: d1}, {Name: "a", Digest: d1}}))
			want := "roost " + digest + "\nserved a " + d1 + "\nserved a " + d2 + "\nserved b " + d1 + "\n"
			if code, out := judged(t, count); code != 0 || out != want+wantSummary(1, 1) {
				t.Errorf("exit %d, stdout %q; want 0 and %q first", code, out, want)
			}
		})
		refusal := wantLines(refusedResults)
		entry := func(name, d string) string { return `{"name":"` + name + `","digest":"` + d + `"}` }
		for name, captures := range map[string]string{
			"an empty list":             `[]`,
			"not a list":                entry("a", d1),
			"a name that is not a name": `[` + entry("a/b", d1) + `]`,
			"an empty name":             `[` + entry("", d1) + `]`,
			"a digest of another form":  `[` + entry("a", "sha256:"+strings.Repeat("A", 64)) + `]`,
			"another field beside them": `[{"name":"a","digest":"` + d1 + `","own":false}]`,
			"a name alone":              `[{"name":"a"}]`,
			"a field in other case":     `[{"Name":"a","digest":"` + d1 + `"}]`,
			"out of order":              `[` + entry("b", d1) + `,` + entry("a", d1) + `]`,
			"one capture twice":         `[` + entry("a", d1) + `,` + entry("a", d1) + `]`,
		} {
			if code, out := judged(t, `{"results":1,"roost":"`+digest+`","captures":`+captures+"}\n"); code != 1 ||
				out != refusal {
				t.Errorf("%s: exit %d, stdout %q; want 1 and %q", name, code, out, refusal)
			}
		}
		t.Run("captures with no roost are refused", func(t *testing.T) {
			if code, out := judged(t, `{"results":1,"captures":[`+entry("a", d1)+"]}\n"); code != 1 || out != refusal {
				t.Errorf("exit %d, stdout %q; want 1 and %q", code, out, refusal)
			}
		})
		t.Run("the most a count names are taken, and one more refused", func(t *testing.T) {
			var cs []operator.Captured
			for i := range 4097 {
				cs = append(cs, operator.Captured{Name: fmt.Sprintf("c%04d", i), Digest: d1})
			}
			if code, out := judged(t, string(roostrun.Count(1, digest, "", cs[:4096]))); code != 0 ||
				strings.Count(out, "\nserved ") != 4096 {
				t.Errorf("exit %d, %d captures named; want 0 and 4096", code, strings.Count(out, "\nserved "))
			}
			if code, out := judged(t, string(roostrun.Count(1, digest, "", cs))); code != 1 || out != refusal {
				t.Errorf("4097: exit %d, stdout %q; want 1 and %q", code, out, refusal)
			}
		})
	})
}

// FuzzCount holds the reader to take, of a run's count line, only a roost it names in full form, and to read back
// what the runner writes.
func FuzzCount(f *testing.F) {
	digest := `"sha256:` + strings.Repeat("0a", 32) + `"`
	for _, seed := range []string{`{"results":0}`, `{"results":0,"roost":` + digest + `}`,
		`{"results":0,"roost":` + digest + `,"revision":"v1-2-gabc"}`, `{"results":0,"revision":"v1"}`,
		`{"results":0,"roost":` + digest + `,"revision":"a b"}`, `{"results":0,"roost":1}`, `{"results":0,"own":false}`,
		`{"results":0,"roost":` + digest + `,"captures":[{"name":"a","digest":` + digest + `}]}`,
		`{"results":0,"roost":` + digest + `,"captures":[{"name":"b","digest":` + digest + `},{"name":"a","digest":` +
			digest + `}]}`} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, count string) {
		_, at, err := ReadScenarioRun(strings.NewReader(count + "\n"))
		if err != nil {
			return
		}
		if at.Digest == "" && at.Revision != "" || at.Digest != "" && !digestForm.MatchString(at.Digest) ||
			strings.ContainsFunc(at.Revision, func(c rune) bool { return c <= ' ' || c > '~' }) || len(at.Revision) > 128 ||
			at.Digest == "" && at.Captures != nil {
			t.Fatalf("%q read as %+v", count, at)
		}
		for _, c := range at.Captures {
			if !capdir.ValidFamily(c.Name) || !digestForm.MatchString(c.Digest) {
				t.Fatalf("%q read as %+v", count, at)
			}
		}
		_, again, err := ReadScenarioRun(strings.NewReader(string(roostrun.Count(0, at.Digest, at.Revision, at.Captures))))
		if err != nil || !reflect.DeepEqual(again, at) {
			t.Fatalf("%+v written and read again: %+v, %v", at, again, err)
		}
	})
}
