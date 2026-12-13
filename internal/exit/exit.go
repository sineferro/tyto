// SPDX-License-Identifier: BSD-3-Clause

package exit

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
)

// Kind is an error kind with a fixed exit code.
// Codes 0-5 are shared by every tyto subcommand; tools add codes from 10.
type Kind int

// The kinds every command shares; the package doc says who returns each.
const (
	OK          Kind = 0 // success; an Error of this kind exits as Internal
	Findings    Kind = 1 // the run finished and found problems in what it examined
	Usage       Kind = 2 // the operator's flags, arguments, settings or input files are wrong
	Unreachable Kind = 3 // no connection to the upstream succeeded
	Policy      Kind = 4 // the tool refused to proceed on a safety rule
	Internal    Kind = 5 // a failure of the tool itself, and every untyped error
)

// Error is a typed error. Its text is the text of Err, or the kind's number when Err is nil, so Err must never carry
// bytes a hostile peer sent.
type Error struct {
	Kind Kind
	Err  error
	// child is a child process's exit code, which Code passes on unchanged; 0 when there is none.
	child int
}

// Child is the error of a command that ran another program which exited with code, so that tyto exits as that
// program did, codes 6 to 9 included, which no Kind may take. A code outside 1 to 255 is Internal. Its Kind is Internal
// whatever the code, so only Code reports the program's own.
func Child(code int, err error) *Error {
	return &Error{Kind: Internal, Err: err, child: code}
}

func (e *Error) Error() string {
	if e.Err == nil {
		return fmt.Sprintf("exit kind %d", int(e.Kind))
	}
	return e.Err.Error()
}

func (e *Error) Unwrap() error { return e.Err }

// Tool returns the kind of a tool's own exit code. n must be 10 to 255; anything else is Internal, not an error.
func Tool(n int) Kind {
	if n < 10 { // else Tool(3) would alias Unreachable; valid catches the top end
		return Internal
	}
	return Kind(n)
}

func (k Kind) valid() bool { return (k >= OK && k <= Internal) || (k >= 10 && k <= 255) }

// kindOf is the Kind that err reports: Internal for anything untyped, nil-typed, OK or out of range.
func kindOf(err error) Kind {
	var e *Error
	if errors.As(err, &e) && e != nil && e.child >= 1 && e.child <= 255 {
		return Kind(e.child)
	}
	if !errors.As(err, &e) || e == nil || e.Kind == OK || !e.Kind.valid() {
		return Internal
	}
	return e.Kind
}

// Code is the exit code for err: 0 for nil, else that of the outermost *Error in err's chain (a Child's own code
// included), and Internal for an error with none, a nil *Error, or a Kind that is OK or out of range.
func Code(err error) int {
	if err == nil {
		return 0
	}
	return int(kindOf(err))
}

// Resolve picks the kind a run exits with from the kinds it met; order is the tool's precedence, most severe first. It
// returns OK when kinds holds nothing but OK. OK is no condition, and a kind out of range, codes 6 to 9 included, is
// Internal. Internal ranks first whether listed or not,
// so a crash never exits as an ordinary condition. Kinds missing from order rank below every
// listed kind, the higher code first.
func Resolve(order []Kind, kinds ...Kind) Kind {
	rank := func(k Kind) int {
		if k == Internal {
			return -1
		}
		if i := slices.Index(order, k); i >= 0 {
			return i
		}
		return len(order)
	}
	best := OK
	for _, k := range kinds {
		if !k.valid() {
			k = Internal
		}
		if best == OK || rank(k) < rank(best) || rank(k) == rank(best) && k > best {
			best = k
		}
	}
	return best
}

// Usagef is a Usage error. The words must never repeat a value the operator gave, which may be a secret.
func Usagef(format string, a ...any) *Error {
	return &Error{Kind: Usage, Err: fmt.Errorf(format, a...)}
}

// Report prints err on w for the command at path, in the words of its Error alone, and returns its exit code. A
// failure of the tool itself prints no words of its own, since they may hold bytes of what it read, and a Child's
// program has said what it had to.
func Report(w io.Writer, path string, err error) int {
	var e *Error
	switch {
	case err == nil:
	case errors.As(err, &e) && e != nil && e.child >= 1 && e.child <= 255:
	case kindOf(err) == Internal:
		fmt.Fprintf(w, "%s: internal error\n", path)
	default:
		fmt.Fprintf(w, "%s: %v\n", path, e)
	}
	return Code(err)
}

// Row is one line of a command's help of its exit codes: the code and when it is given. A negative code is written
// "else". A row's words may run over several lines.
type Row struct {
	Kind  Kind
	Words string
}

// Block is the "Exit codes:" paragraph of a command's help, drawn from its rows.
func Block(rows []Row) string {
	var b strings.Builder
	b.WriteString("Exit codes:")
	for _, r := range rows {
		code := "else"
		if r.Kind >= 0 {
			code = strconv.Itoa(int(r.Kind))
		}
		fmt.Fprintf(&b, "\n  %-3s %s", code, strings.ReplaceAll(r.Words, "\n", "\n      "))
	}
	return b.String()
}
