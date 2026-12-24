// SPDX-License-Identifier: BSD-3-Clause

package command

import (
	"errors"
	"fmt"
	"testing"

	"github.com/sineferro/roost/format/roostdir"
	"github.com/sineferro/roost/program/exit"
	"github.com/sineferro/tyto/author"
	"github.com/sineferro/tyto/ingest/importer"
)

func TestAuthorExit(t *testing.T) {
	t.Run("T-ROOST-026", func(t *testing.T) {
		for _, c := range []struct {
			err  error
			want exit.Kind
		}{
			{author.ErrCapture, exit.Usage}, {author.ErrTree, exit.Usage}, {author.ErrWrite, exit.Usage},
			{author.ErrLists, exit.Usage}, {roostdir.ErrNoDir, exit.Usage}, {importer.ErrAbsent, exit.Usage},
			{author.ErrReport, exit.Policy}, {author.ErrFamily, exit.Policy}, {author.ErrKey, exit.Policy},
			{author.ErrRelays, exit.Policy},
			{author.ErrExists, exit.Policy}, {author.ErrBounds, exit.Policy}, {author.ErrSets, exit.Policy},
			{importer.ErrUnsanitized, exit.Policy}, {importer.ErrLimit, exit.Policy},
			{author.ErrVerify, exit.Internal},
		} {
			var got *exit.Error
			if !errors.As(authorExit(c.err), &got) || got.Kind != c.want {
				t.Errorf("%v exits as %v, want %v", c.err, got, c.want)
			}
		}
	})
}

func TestScaffoldExit(t *testing.T) {
	for _, c := range []struct {
		err   error
		kind  exit.Kind
		words string
	}{
		{author.ErrInterrupted, exitInterrupted, "a signal ended the run; nothing was written"},
		{fmt.Errorf("%w: %w", author.ErrLeft, author.ErrInterrupted), exitInterrupted,
			"a signal ended the run; what it wrote could not all be removed"},
		{fmt.Errorf("%w: %w", author.ErrLeft, author.ErrWrite), exit.Usage,
			"a file cannot be written, and what was written could not all be removed"},
		{author.ErrWrite, exit.Usage, "a file cannot be written"},
	} {
		var got *exit.Error
		if !errors.As(scaffoldExit(c.err), &got) || got.Kind != c.kind || got.Err.Error() != c.words {
			t.Errorf("scaffoldExit(%v) = %v, want kind %d saying %q", c.err, got, c.kind, c.words)
		}
	}
}
