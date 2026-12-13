// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sineferro/tyto/testing/machines"
)

// base is a copy of the roostrun tests' hand-written roost.
func base(t *testing.T) string {
	return machines.WithLevels(t, filepath.Join("..", "..", "..", "testing", "roostrun", "testdata", "base"))
}

// gaterun runs the command with args, and gives its exit code and what it wrote.
func gaterun(t *testing.T, args ...string) (code int, out, errs string) {
	t.Helper()
	var o, e bytes.Buffer
	code = run(t.Context(), args, &o, &e)
	return code, o.String(), e.String()
}

type line struct {
	Scenario string `json:"scenario"`
	Machine  string `json:"machine"`
	Status   string `json:"status"`
	Why      string `json:"why"`
	Own      *bool  `json:"own"`
}

// lines are the result lines of a JSON run's output, which must end in the count of them.
func lines(t *testing.T, out string) []line {
	t.Helper()
	all := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if count := fmt.Sprintf(`{"results":%d}`, len(all)-1); all[len(all)-1] != count {
		t.Fatalf("the output ends %q, want %q", all[len(all)-1], count)
	}
	var got []line
	for _, l := range all[:len(all)-1] {
		var x line
		d := json.NewDecoder(strings.NewReader(l))
		d.DisallowUnknownFields()
		if err := d.Decode(&x); err != nil || d.More() {
			t.Fatalf("%q is not a result line: %v", l, err)
		}
		got = append(got, x)
	}
	return got
}

func TestJSON(t *testing.T) {
	code, out, errs := gaterun(t, "-roost", base(t), "-json", "holds", "wrong-value", "nosuch")
	if code != 0 || errs != "" {
		t.Fatalf("exit %d with %q: a run with failures is still a run", code, errs)
	}
	got := lines(t, out)
	if len(got) != 5 {
		t.Fatalf("%d lines, want 2 machines for each of two scenarios and one absent:\n%s", len(got), out)
	}
	if x := got[0]; x.Scenario != "holds" || x.Machine != "levels" || x.Status != "pass" || x.Own == nil {
		t.Errorf("first line %+v", x)
	}
	if x := got[2]; x.Scenario != "nosuch" || x.Status != "absent" || x.Machine != "" || x.Own != nil {
		t.Errorf("absent line %+v", x)
	}
	if x := got[3]; x.Scenario != "wrong-value" || x.Status != "fail" || x.Why == "" {
		t.Errorf("failing line %+v", x)
	}
}

func TestText(t *testing.T) {
	t.Run("a scenario that passed on no machine is exit 2", func(t *testing.T) {
		code, out, _ := gaterun(t, "-roost", base(t), "holds", "require-unmet")
		want := "scenarios: holds levels pass\nscenarios: holds replay pass\n" +
			"scenarios: require-unmet levels n/a: require (equals)\nscenarios: require-unmet replay n/a: require (equals)\n"
		if code != 2 || out != want+"scenarios: require-unmet passed on no machine\n" {
			t.Errorf("exit %d, output\n%s", code, out)
		}
	})
	t.Run("a scenario that passes somewhere, and is n/a elsewhere, is clean", func(t *testing.T) {
		code, out, _ := gaterun(t, "-roost", base(t), "level")
		if code != 0 || out != "scenarios: level levels pass\nscenarios: level replay n/a: needs or roles\n" {
			t.Errorf("exit %d, output\n%s", code, out)
		}
	})
	t.Run("a failure is exit 2, with its why", func(t *testing.T) {
		code, out, _ := gaterun(t, "-roost", base(t), "wrong-value")
		if code != 2 || !strings.Contains(out, "scenarios: wrong-value levels fail: step 0 request 0 check 0: equals\n") {
			t.Errorf("exit %d, output\n%s", code, out)
		}
	})
	t.Run("a pending scenario is exit 2, though it failed nowhere", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		code, out, _ := gaterun(t, "-roost", base(t), "uses-redfishtool")
		want := "scenarios: uses-redfishtool levels pending: client unfetched\n" +
			"scenarios: uses-redfishtool replay n/a: needs or roles\n"
		if code != 2 || out != want {
			t.Errorf("exit %d, output\n%s", code, out)
		}
	})
	t.Run("an absent scenario is exit 2", func(t *testing.T) {
		code, out, _ := gaterun(t, "-roost", base(t), "nosuch")
		if code != 2 || out != "scenarios: nosuch absent\n" {
			t.Errorf("exit %d, output\n%s", code, out)
		}
	})
}

func TestUsage(t *testing.T) {
	for _, c := range []struct {
		name string
		args []string
	}{
		{"no roost", []string{"-json"}},
		{"a roost that is not there", []string{"-roost", filepath.Join(t.TempDir(), "nosuch")}},
		{"a roost that is not there, in JSON", []string{"-json", "-roost", filepath.Join(t.TempDir(), "nosuch")}},
		{"a name with a slash", []string{"-roost", base(t), "a/b"}},
		{"a name with a leading dot", []string{"-roost", base(t), ".hidden"}},
		{"an unknown flag", []string{"-roost", base(t), "-nosuch"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			code, out, errs := gaterun(t, c.args...)
			if code != 2 || out != "" || errs == "" {
				t.Errorf("exit %d with output %q and %q, want 2, none and a word on stderr", code, out, errs)
			}
			if c.args[0] == "-json" && len(c.args) == 1 && !strings.Contains(errs, "-roost") {
				t.Errorf("stderr %q does not name -roost", errs)
			}
		})
	}
}

type failing struct{}

func (failing) Write([]byte) (int, error) { return 0, errors.New("closed") }

func TestInternal(t *testing.T) {
	t.Run("results that cannot be written are exit 1", func(t *testing.T) {
		if code := run(t.Context(), []string{"-roost", base(t), "-json", "holds"}, failing{}, &bytes.Buffer{}); code != 1 {
			t.Errorf("exit %d, want 1", code)
		}
	})
	t.Run("a run the context ends is exit 1, and its lines have no count", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		var out bytes.Buffer
		if code := run(ctx, []string{"-roost", base(t), "-json", "holds"}, &out, &bytes.Buffer{}); code != 1 ||
			strings.Contains(out.String(), "results") {
			t.Errorf("exit %d with %q, want 1 and no count", code, out.String())
		}
	})
}
