// SPDX-License-Identifier: BSD-3-Clause

package sanitize

import (
	"context"
	"io"
	"path/filepath"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/atrest"
	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/roost"
)

// Settings are what a command that composes sanitizing with a run of its own resolves for it: the flags of the same
// names, with no flag, variable or settings file left to read.
type Settings struct {
	Key, Rules, Denylist, Waivers string
	Out, Roost                    string
}

// Plan is a run settled before its input exists.
type Plan struct {
	env  Env
	s    *settings
	opts *options
}

// Prepare makes every check of the settings that needs no input, so a command can refuse before it does anything
// else, and makes nothing. The run's words go to stdout and stderr.
func Prepare(stdout, stderr io.Writer, st Settings) (*Plan, error) {
	lim, err := ceilings(maxInputDefault, maxBodyDefault)
	if err != nil {
		return nil, err
	}
	s := &settings{key: st.Key, rules: st.Rules, denylist: st.Denylist, waivers: st.Waivers, out: st.Out, roost: st.Roost,
		lim: lim}
	o, err := readOptions(s)
	if err != nil {
		return nil, err
	}
	if err := checkWhere(s); err != nil {
		return nil, err
	}
	return &Plan{env: Env{Stdout: stdout, Stderr: stderr}, s: s, opts: o}, nil
}

// checkWhere refuses an output that cannot go where the settings say: an --out that is there or that git would not
// ignore, or no --out and no roost that takes a sanitized output.
func checkWhere(s *settings) error {
	if s.out != "" {
		out, err := resolve(s.out)
		if err != nil {
			return exit.Usagef("--out is not usable")
		}
		if exists(out) {
			return exit.Usagef("--out exists")
		}
		return atrest.CheckIgnored(out)
	}
	root, err := roostDir(s.roost)
	if err != nil {
		return err
	}
	return atrest.CheckIgnored(filepath.Join(root, filepath.FromSlash(roost.SanitizedDir), "unit"))
}

// Run sanitizes the capture directory in, which the caller holds when held is set, so the run takes no lock of its
// own. A run whose context is done stops at its next body, takes away what it made and returns a usage error that
// wraps the context's.
func (p *Plan) Run(ctx context.Context, in string, held bool) error {
	r := &runner{env: p.env, name: captureSanitize, ctx: ctx, clk: runClock(clock.Real()), held: held}
	s := *p.s
	s.in = in
	return r.execute(func() error { return r.capture(&s, p.opts) })
}
