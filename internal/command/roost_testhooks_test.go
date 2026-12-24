// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package command

import (
	"bytes"
	"context"
	"testing"

	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/internal/roostcheck"
)

// A check that fails of itself ends the command as an internal error, in fixed words that quote nothing of the failure.
func TestRoostCheckInternal(t *testing.T) {
	was := checkRoost
	t.Cleanup(func() { checkRoost = was })
	checkRoost = func(context.Context, string) ([]string, error) { return nil, roostcheck.ErrInternal }
	var out, errs bytes.Buffer
	if code := Main([]string{"roost", "check", t.TempDir()}, &out, &errs); code != 5 || out.String() != "" ||
		errs.String() != "tyto roost check: internal error\n" {
		t.Errorf("exit %d, stdout %q, stderr %q; want 5 and the fixed words", code, out.String(), errs.String())
	}
}

// A check whose context has ended goes no further, and says of the roost neither that it holds nor that it is refused.
func TestRoostCheckEnded(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var out, errs bytes.Buffer
	if code := Run(ctx, []string{"roost", "check", machines.Own(t)}, nil, nil, &out, &errs); code != 5 || out.String() != "" ||
		errs.String() != "tyto roost check: internal error\n" {
		t.Errorf("exit %d, stdout %q, stderr %q; want 5 and the fixed words", code, out.String(), errs.String())
	}
}
