// SPDX-License-Identifier: BSD-3-Clause

package exit

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestReport(t *testing.T) {
	for _, c := range []struct {
		name   string
		err    error
		code   int
		stderr string
	}{
		{"nil prints nothing", nil, 0, ""},
		{"a Child's code passes through, unprinted", Child(7, errors.New("HUNTER2")), 7, ""},
		{"an Internal error hides its text", &Error{Kind: Internal, Err: errors.New("HUNTER2")}, 5,
			"tyto x: internal error\n"},
		{"an untyped error is Internal, its text hidden", fmt.Errorf("wrapped: %w", errors.New("HUNTER2")), 5,
			"tyto x: internal error\n"},
		{"a usage error prints its words", Usagef("--max-body is a size"), 2, "tyto x: --max-body is a size\n"},
		{"a tool's own kind prints its words", &Error{Kind: Tool(10), Err: errors.New("stopped: signal")}, 10,
			"tyto x: stopped: signal\n"},
		{"a wrapped typed error prints the outermost's words", fmt.Errorf("ctx: %w", Usagef("a fixed refusal")), 2,
			"tyto x: a fixed refusal\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var w bytes.Buffer
			if code := Report(&w, "tyto x", c.err); code != c.code || w.String() != c.stderr {
				t.Errorf("Report = %d, %q; want %d, %q", code, w.String(), c.code, c.stderr)
			}
			if strings.Contains(w.String(), "HUNTER2") {
				t.Errorf("Report printed a hidden text: %q", w.String())
			}
		})
	}
}

func TestBlock(t *testing.T) {
	rows := []Row{{OK, "done"}, {Usage, "a bad flag,\nor a bad file"}, {Tool(10), "partial"}, {-1, "the child's own"}}
	const want = "Exit codes:\n  0   done\n  2   a bad flag,\n      or a bad file\n  10  partial\n  else the child's own"
	if got := Block(rows); got != want {
		t.Errorf("Block =\n%s\nwant\n%s", got, want)
	}
	if got := Block(rows[:3]); got == want {
		t.Error("Block of fewer rows is the same block: it draws nothing from them")
	}
}
