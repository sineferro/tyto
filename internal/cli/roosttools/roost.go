// SPDX-License-Identifier: BSD-3-Clause

package roosttools

import (
	"context"
	"errors"
	"strings"

	"github.com/sineferro/tyto/internal/cli"
	"github.com/sineferro/tyto/internal/config"
	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/roost"
)

// RoostExits are the exits of the commands of a roost.
var RoostExits = []exit.Row{
	{Kind: exit.OK, Words: "done"},
	{Kind: exit.Usage, Words: "usage error: a bad flag or argument, or a directory that is not there or cannot be used"},
	{Kind: exit.Policy, Words: "the roost is refused"},
	{Kind: exit.Internal, Words: "internal error"},
}

const roostInitLong = `Make DIR a roost. DIR, absent or empty, gains roost.yaml, the .gitignore and the families and
platforms directories; its parent must exist. init never runs git.`

// Init is the init command of a roost.
func Init() cli.Tool {
	return cli.Tool{Use: "init DIR", Short: "Make a directory a roost", Long: roostInitLong, Exits: RoostExits, Args: 1,
		Run: func(_ context.Context, _ config.Env, _ map[string]string, args []string) error {
			if len(args) == 0 {
				return exit.Usagef("init takes one directory")
			}
			return RoostExit(roost.Init(args[0]))
		}}
}

// RoostExit is err, a roost's own, as a command's exit: a directory the caller must fix is a usage error, and anything else
// is a refusal of the roost.
func RoostExit(err error) error {
	kind := exit.Policy
	switch {
	case err == nil:
		return nil
	case errors.Is(err, roost.ErrNoDir), errors.Is(err, roost.ErrNotEmpty), errors.Is(err, roost.ErrMake):
		kind = exit.Usage
	}
	return &exit.Error{Kind: kind, Err: errors.New(strings.TrimPrefix(err.Error(), "roost: "))}
}
