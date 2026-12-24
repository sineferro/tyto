// SPDX-License-Identifier: BSD-3-Clause

package importer

import (
	"errors"
	"fmt"
	"io/fs"
	"strconv"

	"github.com/sineferro/roost/format/capdir"
	"github.com/sineferro/roost/program/exit"
)

// The refusals, each in words that quote nothing of the input. A refusal for the marker exits as a policy refusal.
var (
	ErrUnsanitized error = &exit.Error{Kind: exit.Policy,
		Err: errors.New("the input carries the UNSANITIZED marker")}
	ErrVersion   = errors.New("importer: the input's format version is not one this build reads")
	ErrLimit     = errors.New("importer: the input passes a limit")
	ErrMalformed = errors.New("importer: the input is not in its format")
	// ErrAbsent is a capture the roost does not hold, which is not a capture refused.
	ErrAbsent = errors.New("importer: the capture is not held")
	// ErrDefect is a declared defect that does not hold: a path the input lacks, or a body that is not broken in the way
	// declared.
	ErrDefect = errors.New("importer: a declared defect does not hold")
)

// The causes of ErrMalformed, each of which it wraps. A refusal names the rule and, where it has one, the place: a file of
// the capture directory and its line, a request by its seq, or a record by its index, never the input's bytes.
var (
	ErrNoInput   = malformed("the input cannot be found or read")
	ErrNotDir    = malformed("the input is not a directory")
	ErrName      = malformed("the capture's name is not one path component")
	ErrPath      = malformed("a directory on the capture's path is a link, no directory, or changed as it was opened")
	ErrTree      = malformed("the input's tree cannot be walked")
	ErrNoFile    = malformed("a file the format requires is missing")
	ErrFile      = malformed("a file is not one the format reads")
	ErrLine      = malformed("a line breaks its file's format")
	ErrBodyFile  = malformed("a body file is missing or differs from its request's record of it")
	ErrProbeSeq  = malformed("a probe names a seq no request has, or that another probe names")
	ErrProbeLine = malformed("a probe's request is not a probe of its target")
	ErrHeader    = malformed("an answer holds a header no writer writes")
	ErrStrict    = malformed("a body is JSON that the strict decode refuses, and no defect is declared")
	ErrRoot      = malformed("the service root's body is no strict JSON its links can be read from, which no defect may cover")
)

func malformed(rule string) error { return fmt.Errorf("%w: %s", ErrMalformed, rule) }

// Refusal is an input refused as malformed: Cause, one of ErrMalformed's causes, and the place it points to, if any.
// Both are fixed words and numbers, so a caller may print it whole.
type Refusal struct {
	Cause error
	Place string
}

func (r *Refusal) Error() string {
	if r.Place == "" {
		return r.Cause.Error()
	}
	return r.Cause.Error() + ", at " + r.Place
}

func (r *Refusal) Unwrap() error { return r.Cause }

func placed(cause error, place string) error { return &Refusal{Cause: cause, Place: place} }

// refusal is the import's refusal that an error from a reader stands for. It returns a sentinel, placed at most in a
// file of the format and a line of it, never the reader's error, which can quote the input or name a local path.
func refusal(err error) error {
	switch {
	case errors.Is(err, ErrUnsanitized), errors.Is(err, ErrLimit), errors.Is(err, ErrDefect), errors.Is(err, ErrMalformed):
		return err
	case errors.Is(err, capdir.ErrLimit), errors.Is(err, capdir.ErrLong):
		return ErrLimit
	case errors.Is(err, capdir.ErrFormat):
		return ErrVersion
	}
	if p, ok := errors.AsType[*capdir.Place](err); ok {
		switch {
		case p.Line > 0:
			return placed(ErrLine, p.File+" line "+strconv.Itoa(p.Line))
		case errors.Is(p.Err, fs.ErrNotExist):
			return placed(ErrNoFile, p.File)
		}
		return placed(ErrFile, p.File)
	}
	return ErrMalformed
}
