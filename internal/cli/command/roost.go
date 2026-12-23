// SPDX-License-Identifier: BSD-3-Clause

package command

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/sineferro/tyto/admission"
	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/compare"
	"github.com/sineferro/tyto/internal/config"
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

const roostLong = `Make, check or compare a roost: a directory laid out to hold one site's characterization data beside its
captures. capture and serve take one with --roost.

  roost.yaml            marks the directory a roost
  .gitignore            keeps captures/raw/ and captures/sanitized/ out of the roost's history
  families/<name>.yaml  a family: one of tyto's baselines, and what the family supplements it with, and the sanitizer
                        rule files its captures apply
  sanitizer/<name>.yaml a sanitizer rule file, which may only make sanitizing stricter
  waivers/<capture>.jsonl
                        the waivers a sanitized capture's report is verified with, as it was sanitized with them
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
capture the checkout does not hold is listed, one line for its set, and the check goes on.

A roost that passes is named first on standard output, as "roost sha256:<hex>": the SHA-256 of its tracked content,
roost.yaml and every file and link under families, goldens, machines, platforms, sanitizer, scenarios and tools, by
name and bytes, dotfiles left out but in a tool's sources. captures and anything else beside the layout are not
tracked content. --roost-revision, or TYTO_ROOST_REVISION, adds " revision <label>": an opaque label, such as the
version control revision a make target fills in; check runs no version control itself.`

const roostCompareLong = `Prove that what tyto serves of the roost at DIR, the working directory by default, is what was captured.
The roost is checked first, as roost check checks it, and refused before anything is served. Then each set whose file
lists captures, or each that --set names, is served as tyto serve serves its tree: its primary capture, the first it
lists, at the first bundle whose exposing controller takes its templates from the set, on loopback alone, with its time
held at the instant the capture shows, so that the model answers as captured however long the crawl takes: the capture's
start, or the latest metric report entry Timestamp it holds where that is later. The other captures a set lists are not
compared, since no start serves them. tyto's own capture crawls the served node into a private directory it removes,
under the crawl caps the capture records (a capture that records no member cap followed every member), from the family's
seeds and each path the capture holds that none of its answers links, which a seed its family named when it was taken
reached, and what it read is held to the capture the node was built from: every answer as captured, but for what is live
state: its Date, a DateTime that shows the controller's clock, where both are dates of one form, the session and account
collections' members, a metric report's times, and the ETag and length that move with them. A read with a query, such as a
page of a collection, is held to the capture's answer to that same query, in any spelling serve answers alike. A body that
came content-coded is held decoded, as tyto's capture writes it, and its coding as its Content-Encoding header; its length,
which coding it again moves, is not compared. Nor is the framing of an answer either side gave chunked alone, a
Transfer-Encoding of chunked and the Content-Length: they are the transport's, which a client reads either way, and a node
frames every answer by its length. Another transfer coding, and an answer framed both ways, are not the transport's, and are
compared. A set is named <tree>/<controller>/<level>, as its file under platforms/<tree>/controllers/ is.

Each set gets a line: "same"; "not compared" and why: its capture is not in this checkout, no bundle serves it, or the
capture of the served node stopped, and the reason it stopped; or its differences counted by class, then one line each,
at most 200: the resource's path and query, the class and, for a header, its name, for a body, a JSON pointer. No value
of either side is shown.

  missing    the capture holds an answer that another links, a page's included, and the crawl never read it
  extra      the crawl read a path the capture never held, and was answered other than 404
  query      the crawl read a query of a path the capture holds, and the capture never held that query
  unsteady   a path the capture never held was answered otherwise when read again
  status     the status
  header     a header, by its name; with none, the same headers in another order
  value, type, presence, length
             a member of the body, at its pointer
  more       changes of one body past the first 64
  form       the bodies' bytes differ where their JSON does not, or one of them is no JSON

It proves that served equals captured, and nothing of the hardware the capture was taken from.`

// compareFlags are tyto roost compare's settings.
var compareFlags = []config.Flag{
	{Name: "set", Help: "the sets to compare, comma-separated, each <tree>/<controller>/<level>; every set that lists " +
		"captures, by default"},
}

// checkFlags are tyto roost check's settings.
var checkFlags = []config.Flag{serve.RevisionFlag}

// checkRoost is the check roost check runs, which a test may replace.
var checkRoost = serve.CheckRoost

func roostCommand(environ []string) *cobra.Command {
	cmd := tool{use: "roost", short: "Make, check or compare a roost", long: roostLong, exits: roostExits,
		noArgs: true}.command(environ)
	cmd.AddCommand(
		tool{use: "init DIR", short: "Make a directory a roost", long: roostInitLong, exits: roostExits,
			run: func(cmd *cobra.Command, _ map[string]string, args []string) error {
				if len(args) != 1 {
					return malformed(cmd)
				}
				return roostExit(roost.Init(args[0]))
			}}.command(environ),
		tool{use: "check [DIR]", short: "Check a roost", long: roostCheckLong, exits: roostExits,
			flags: checkFlags,
			run: func(cmd *cobra.Command, set map[string]string, args []string) error {
				if len(args) > 1 {
					return malformed(cmd)
				}
				dir := "."
				if len(args) == 1 {
					dir = args[0]
				}
				eff, err := config.Settings(checkFlags, set, lookup(environ))
				if err != nil {
					return err
				}
				revision, err := serve.Revision(eff)
				if err != nil {
					return err
				}
				report, err := checkRoost(dir)
				var digest string
				if err == nil {
					digest, err = roost.DigestOf(dir)
				}
				out := &written{w: cmd.OutOrStdout()}
				if err == nil {
					fmt.Fprintln(out, roost.Provenance(digest, revision))
					for _, line := range report {
						fmt.Fprintln(out, line)
					}
				}
				return out.or(roostExit(err))
			}}.command(environ),
		tool{use: "compare [DIR]", short: "Prove that what tyto serves of a roost is what was captured", long: roostCompareLong,
			exits: compare.Exits, flags: compareFlags,
			run: func(cmd *cobra.Command, set map[string]string, args []string) error {
				if len(args) > 1 {
					return malformed(cmd)
				}
				dir := "."
				if len(args) == 1 {
					dir = args[0]
				}
				var names []string
				if v, ok := set["set"]; ok {
					if names = strings.Split(v, ","); slices.Contains(names, "") {
						return exit.Usagef("--set names an empty set: name each <tree>/<controller>/<level>")
					}
				}
				err := compare.Run(cmd.Context(), dir, names, cmd.OutOrStdout(), clock.Real())
				if _, own := errors.AsType[*exit.Error](err); own || err == nil {
					return err
				}
				return roostExit(err)
			}}.command(environ),
		scaffoldCommand(environ), gapsCommand(environ),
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
