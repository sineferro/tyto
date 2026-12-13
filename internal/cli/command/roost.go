// SPDX-License-Identifier: BSD-3-Clause

package command

import (
	"errors"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/sineferro/tyto/admission"
	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/roost"
	"github.com/sineferro/tyto/serve"
)

var roostExits = []exit.Row{
	{Kind: exit.OK, Words: "done"},
	{Kind: exit.Usage, Words: "usage error: a bad flag or argument, or a directory that is not there or cannot be used"},
	{Kind: exit.Policy, Words: "the roost is refused"},
	{Kind: exit.Internal, Words: "internal error"},
}

const roostLong = `Make or check a roost: a directory laid out to hold one site's characterization data beside its captures.
capture and serve take one with --roost.

  roost.yaml            marks the directory a roost
  .gitignore            keeps captures/raw/ and captures/sanitized/ out of the roost's history
  families/<name>.yaml  a family: one of tyto's baselines, and what the family supplements it with, and the sanitizer
                        rule files its captures apply
  sanitizer/<name>.yaml a sanitizer rule file, which may only make sanitizing stricter
  platforms/<name>/     a platform tree
  machines/<name>.yaml  a machine: the oracle a test builds its fixture from
  scenarios/<name>.yaml a scenario: steps run against every machine that has what it needs
  tools/<name>.yaml     a tool under test: how it is built or found, run, and what it writes
  tools/<name>/         the sources a tool's build copies (optional)`

const roostInitLong = `Make DIR a roost. DIR, absent or empty, gains roost.yaml, the .gitignore and the families and
platforms directories; its parent must exist. init never runs git.`

const roostCheckLong = `Check the roost at DIR, the working directory by default: roost.yaml, every family over its baseline,
every platform tree for each of its bundles, each sanitizer rule file against base and each family's against the files
there, each machine over the platform tree that models it and the profile of its family, as serve would at a node's
start, each tool file and the source directories it names, which are walked but never built or run, and each
scenario's operator steps and scheduled entries against the operator API: an act it does not have, a body it refuses or
a status it does not answer is refused with the scenario's file and the step's or entry's index, and a client step that
names a tool the roost lacks, or checks what the tool's output cannot give, is refused. Nothing outside the layout is
read but the sanitized captures the platform trees name, one at a time, within a byte budget for them all; a tree whose
capture the checkout does not hold is listed, one line for its set, and the check goes on.`

// checkRoost is the check roost check runs, which a test may replace.
var checkRoost = serve.CheckRoost

func roostCommand(environ []string) *cobra.Command {
	cmd := tool{use: "roost", short: "Make or check a roost", long: roostLong, exits: roostExits, noArgs: true}.command(environ)
	cmd.AddCommand(
		tool{use: "init DIR", short: "Make a directory a roost", long: roostInitLong, exits: roostExits,
			run: func(cmd *cobra.Command, _ map[string]string, args []string) error {
				if len(args) != 1 {
					return malformed(cmd)
				}
				return roostExit(roost.Init(args[0]))
			}}.command(environ),
		tool{use: "check [DIR]", short: "Check a roost", long: roostCheckLong, exits: roostExits,
			run: func(cmd *cobra.Command, _ map[string]string, args []string) error {
				if len(args) > 1 {
					return malformed(cmd)
				}
				dir := "."
				if len(args) == 1 {
					dir = args[0]
				}
				report, err := checkRoost(dir)
				if err == nil {
					for _, line := range report {
						fmt.Fprintln(cmd.OutOrStdout(), line)
					}
				}
				return roostExit(err)
			}}.command(environ),
	)
	return cmd
}

// roostExit is err as the command's exit: a node's refusal takes its kind's, a check that failed of itself is internal,
// whose words the report hides, a directory the caller must fix is a usage error, and anything else the roost refused.
func roostExit(err error) error {
	kind := exit.Policy
	switch k, refusal := admission.KindOf(err); {
	case err == nil:
		return nil
	case errors.Is(err, serve.ErrInternal):
		kind = exit.Internal
	case refusal:
		kind = k.Exit()
	case errors.Is(err, roost.ErrNoDir), errors.Is(err, roost.ErrNotEmpty), errors.Is(err, roost.ErrMake):
		kind = exit.Usage
	}
	return &exit.Error{Kind: kind, Err: errors.New(strings.TrimPrefix(err.Error(), "roost: "))}
}
