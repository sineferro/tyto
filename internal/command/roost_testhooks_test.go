// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package command

import (
	"bytes"
	"testing"

	"github.com/sineferro/tyto/internal/roostcheck"
)

// A check that fails of itself ends the command as an internal error, in fixed words that quote nothing of the failure.
func TestRoostCheckInternal(t *testing.T) {
	was := checkRoost
	t.Cleanup(func() { checkRoost = was })
	checkRoost = func(string) ([]string, error) { return nil, roostcheck.ErrInternal }
	var out, errs bytes.Buffer
	if code := Main([]string{"roost", "check", t.TempDir()}, &out, &errs); code != 5 || out.String() != "" ||
		errs.String() != "tyto roost check: internal error\n" {
		t.Errorf("exit %d, stdout %q, stderr %q; want 5 and the fixed words", code, out.String(), errs.String())
	}
}
