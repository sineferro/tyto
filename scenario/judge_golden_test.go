// SPDX-License-Identifier: BSD-3-Clause

package scenario_test

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"
	"unicode"

	"github.com/sineferro/roost/format/roostdir"
	"github.com/sineferro/tyto/scenario"
)

// goldens is a roost's goldens by name, which keeps the names it was asked for.
type goldens struct {
	held  map[string]string
	asked []string
	err   error // what every read fails with, if set
}

func (g *goldens) read(name string) ([]byte, error) {
	g.asked = append(g.asked, name)
	b, ok := g.held[name]
	if g.err != nil {
		return nil, g.err
	}
	if !ok {
		return nil, errors.New("no such golden")
	}
	return []byte(b), nil
}

// goldenStep is a run of the client c whose output is held to the golden g, after an exit check.
const goldenStep = "  - client: {name: c, auth: basic, args: [x], expect: {exit: 0, golden: g}}\n"

func TestScenarioGolden(t *testing.T) {
	run := func(t *testing.T, g *goldens, out []byte) scenario.Report {
		t.Helper()
		c, tg := oneClient(t)
		c.out = scenario.Ran{Out: out}
		tg.Golden = g.read
		return scRun(t, "", goldenStep, tg)
	}
	t.Run("output that is the golden passes, and the step names the golden it is held to", func(t *testing.T) {
		g := &goldens{held: map[string]string{"g": "a\nb\n", "h": "other"}}
		scPassed(t, run(t, g, []byte("a\nb\n")))
		if len(g.asked) != 1 || g.asked[0] != "g" {
			t.Errorf("goldens asked for %q, want g alone", g.asked)
		}
	})
	t.Run("white space around the output or the golden is no difference", func(t *testing.T) {
		for _, c := range []struct{ name, golden, out string }{
			{"a trailing newline of the output", "a\nb", "a\nb\n"},
			{"a trailing newline of the golden", "a\nb\n", "a\nb"},
			{"leading and trailing space of the output", "a\nb", " \t\r\n a\nb \r\n\n"},
			{"leading and trailing space of the golden", "\n\n  a\nb\t\n\n", "a\nb"},
			{"two empty documents", " \n", "\n\t"},
		} {
			scPassed(t, run(t, &goldens{held: map[string]string{"g": c.golden}}, []byte(c.out)))
		}
	})
	t.Run("white space inside the output is a difference", func(t *testing.T) {
		for _, c := range []struct{ name, golden, out string }{
			{"a space more", "a b", "a  b"},
			{"a newline for a space", "a b", "a\nb"},
			{"a carriage return", "a\nb", "a\r\nb"},
			{"an empty line", "a\nb", "a\n\nb"},
		} {
			scFailed(t, run(t, &goldens{held: map[string]string{"g": c.golden}}, []byte(c.out)), 0, -1, 1, "golden g")
		}
	})
	t.Run("output that differs fails by the golden's name and check, and the report holds none of it", func(t *testing.T) {
		g := &goldens{held: map[string]string{"g": "PLANTED-GOLDEN"}}
		rep := run(t, g, []byte("PLANTED-OUTPUT"))
		scFailed(t, rep, 0, -1, 1, "golden g")
		if s := rep.String(); strings.Contains(s, "PLANTED") {
			t.Errorf("the report %q holds what was compared", s)
		}
	})
	t.Run("output that is a prefix or an extension of the golden, or nothing for one, differs", func(t *testing.T) {
		for _, c := range []struct{ golden, out string }{{"ab", "a"}, {"a", "ab"}, {"a", ""}, {"", "a"}} {
			scFailed(t, run(t, &goldens{held: map[string]string{"g": c.golden}}, []byte(c.out)), 0, -1, 1, "golden g")
		}
	})
	t.Run("a golden that cannot be read, or a target with none, fails the check", func(t *testing.T) {
		scFailed(t, run(t, &goldens{}, []byte("a")), 0, -1, 1, "golden g")
		scFailed(t, run(t, &goldens{}, nil), 0, -1, 1, "golden g")
		c, tg := oneClient(t)
		c.out = scenario.Ran{Out: []byte("a")}
		scFailed(t, scRun(t, "", goldenStep, tg), 0, -1, 1, "golden g")
		c.out = scenario.Ran{}
		scFailed(t, scRun(t, "", goldenStep, tg), 0, -1, 1, "golden g")
	})
	t.Run("a golden over the bytes a roost allows fails as a bound, not as a mismatch", func(t *testing.T) {
		g := &goldens{held: map[string]string{"g": "a"}, err: fmt.Errorf("roost: goldens/g %w", roostdir.ErrGoldenSize)}
		scFailed(t, run(t, g, []byte("a")), 0, -1, 1, "bound exceeded")
	})
	t.Run("a golden of 4 MiB is held to output of as much, and a byte of difference fails", func(t *testing.T) {
		big := bytes.Repeat([]byte("a"), 4<<20)
		g := &goldens{held: map[string]string{"g": string(big)}}
		scPassed(t, run(t, g, big))
		other := bytes.Clone(big)
		other[len(other)-1] = 'b'
		scFailed(t, run(t, g, other), 0, -1, 1, "golden g")
	})
	t.Run("cut output fails as a bound and is never compared, though what was kept is the golden", func(t *testing.T) {
		g := &goldens{held: map[string]string{"g": "a"}}
		c, tg := oneClient(t)
		c.out = scenario.Ran{Out: []byte("a"), Cut: true}
		tg.Golden = g.read
		scFailed(t, scRun(t, "", goldenStep, tg), 0, -1, -1, "bound exceeded")
		if len(g.asked) != 0 {
			t.Errorf("goldens asked for %q of output that was cut, want none", g.asked)
		}
	})
	t.Run("a tool step is held to a golden as a client's is", func(t *testing.T) {
		tool := &scClient{out: scenario.Ran{Out: []byte("a\n")}}
		tg := clientTarget(t, nil)
		tg.Tools = map[string]scenario.Client{"p": tool}
		tg.Golden = (&goldens{held: map[string]string{"g": "a"}}).read
		step := "  - client: {tool: p, auth: basic, args: [x], expect: {golden: g}}\n"
		scPassed(t, scRun(t, "", step, tg))
		tool.out.Out = []byte("b\n")
		scFailed(t, scRun(t, "", step, tg), 0, -1, 0, "golden g")
	})
}

// FuzzGolden holds any output to any golden: the same bytes, or the bytes with white space around them, pass; a pass
// of any other pair differs only by the white space around them, and a report never holds either.
func FuzzGolden(f *testing.F) {
	for _, c := range [][2]string{{"a\nb", "a\nb\n"}, {"a b", "a  b"}, {"", ""}, {"a", ""}, {" a ", "\ta\r\n"},
		{"a\nb", "a\r\nb"}, {"\u00a0a", "a"}, {"PLANTED-G", "PLANTED-O"}} {
		f.Add([]byte(c[0]), []byte(c[1]))
	}
	f.Fuzz(func(t *testing.T, golden, out []byte) {
		g := &goldens{held: map[string]string{"g": string(golden)}}
		c, tg := oneClient(t)
		c.out = scenario.Ran{Out: out}
		tg.Golden = g.read
		rep := scRun(t, "", goldenStep, tg)
		if got := rep.String(); got != "pass" && got != "fail: step 0 check 1: golden g" {
			t.Fatalf("the report %q is neither a pass nor the golden's failure", got)
		}
		same := bytes.Equal(golden, out)
		around := string(golden) == string(append(append([]byte(" \t\r\n"), out...), " \n\n"...))
		if (same || around) && rep.Status != scenario.Passed {
			t.Fatalf("output %q against golden %q: %s, want a pass", out, golden, rep)
		}
		trim := func(b []byte) string { return strings.TrimFunc(string(b), unicode.IsSpace) }
		if rep.Status == scenario.Passed && trim(golden) != trim(out) {
			t.Fatalf("output %q passed against golden %q", out, golden)
		}
		if rep.Status != scenario.Passed && trim(golden) == trim(out) {
			t.Fatalf("output %q failed against golden %q: %s", out, golden, rep)
		}
	})
}
