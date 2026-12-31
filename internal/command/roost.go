// SPDX-License-Identifier: BSD-3-Clause

package command

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/format/roostdir"
	"github.com/sineferro/roost/program/cli"
	"github.com/sineferro/roost/program/commands"
	"github.com/sineferro/roost/program/config"
	"github.com/sineferro/roost/program/exit"
	"github.com/sineferro/roost/start/admission"
	"github.com/sineferro/tyto/compare"
	"github.com/sineferro/tyto/internal/provenance"
	"github.com/sineferro/tyto/internal/roostcheck"
	"github.com/sineferro/tyto/serve"
)

const roostLong = `Make, check or compare a roost: a directory laid out to hold one site's characterization data beside its
captures. capture and serve take one with --roost.

  roost.yaml            marks the directory a roost
  .gitignore            keeps captures/raw/ and captures/sanitized/ out of the roost's history
  families/<name>.yaml  a family: one of the built-in baselines, and what the family supplements it with, and the sanitizer
                        rule files its captures apply
  sanitizer/<name>.yaml a sanitizer rule file, which may only make sanitizing stricter
  waivers/<capture>.jsonl
                        the waivers a sanitized capture's report is verified with, as it was sanitized with them
  platforms/<name>/     a platform tree
  machines/<name>.yaml  a machine: the oracle a test builds its fixture from
  scenarios/<name>.yaml a scenario: steps run against every machine that has what it needs
  tools/<name>.yaml     a tool under test: how it is built or found, run, and what it writes
  tools/<name>/         the sources a tool's build copies (optional)`

const roostCheckLong = `Check the roost at DIR, the working directory by default: roost.yaml, every family over its baseline,
every platform tree for each of its bundles, each sanitizer rule file against base and each family's against the files
there, each machine over the platform tree that models it and the profile of its family, as serve would at a node's
start, each tool file and the source directories it names, which are walked but never built or run, and each
scenario's operator steps and scheduled entries against the operator API: an act it does not have, a body it refuses or
a status it does not answer is refused with the scenario's file and the step's or entry's index, and a client step that
names a tool the roost lacks, or checks what the tool's output cannot give, is refused. Each recipe of an emulation
file that asks for what tyto cannot play, and each IPMI command of a scenario under a cipher suite that tyto does not
serve, is refused with the file and the pointer, whether or not a node would emulate. Nothing outside the layout is
read but the sanitized captures the platform trees name, one at a time, within a byte budget for them all, and of every
other sanitized capture its capture.json, for the sanitizer's stamp; a tree whose capture the checkout does not hold is
listed, one line for its set, and the check goes on.
--roost or TYTO_ROOST may name the roost in place of DIR.

A roost that passes is named first on standard output, as "roost sha256:<hex>": the SHA-256 of its tracked content,
roost.yaml and every file and link under families, goldens, machines, platforms, sanitizer, scenarios and tools, by
name and bytes, dotfiles left out but in a tool's sources. captures and anything else beside the layout are not
tracked content. --roost-revision, or TYTO_ROOST_REVISION, adds " revision <label>": an opaque label, such as the
version control revision a make target fills in; check runs no version control itself.`

const roostCompareLong = `Prove that what tyto serves of the roost at DIR, the working directory by default, is what was captured.
The roost is checked first, as roost check checks it, and refused before anything is served. Then each set whose file
lists captures, or each that --set names, is served as tyto serve serves its tree: its primary capture, the first it
lists, at the first bundle whose exposing controller takes its templates from the set, on loopback alone, with its time
held at the first whole second past the instant the capture shows, however long the crawl takes: the capture's start, or
the latest metric report entry Timestamp it holds where that is later. On that second the model samples every signal
the tree states, so one that the capture shows and whose definition reads other than was captured is a difference. A
signal that draws with noise, or reads one that does, is taken to read as captured where its range reaches that; a
range that cannot give what was captured is a difference. A counter goes on from what was captured, so its rate is not
compared. A reading captured at another value than the sensor it repeats, as one read a moment later is, is held to
neither. The other captures a set lists are not compared, since no start serves them, but a machine beside a sanitized
capture is looked through for collections that it holds cut short. tyto's own capture crawls the served node into a
private directory it removes, under the crawl caps the capture records (a capture that records no member cap followed
every member), from the family's seeds and each path the capture holds that none of its answers links, which a seed
its family named when it was taken reached, and what it read is held to the capture the node was built from: every
answer as captured, but for what is live state: its Date, a DateTime that shows the controller's clock, where both are
dates of one form, the session and account collections' members, a metric report's times, and the ETag and length that
move with them. A read with a query, such as a page of a collection, is held to the capture's answer to that same
query, in any spelling serve answers alike. A body that came content-coded is held decoded, as tyto's capture writes
it, and its coding as its Content-Encoding header; its length, which coding it again moves, is not compared. Nor is
the framing of an answer either side gave chunked alone, a Transfer-Encoding of chunked and the Content-Length: they
are the transport's, which a client reads either way, and a node frames every answer by its length. Another transfer
coding, and an answer framed both ways, are not the transport's, and are compared. A set is named
<tree>/<controller>/<level>, as its file under platforms/<tree>/controllers/ is.
--roost or TYTO_ROOST may name the roost in place of DIR.

Each set gets a line: "same"; "not compared" and why: its capture is not in this checkout, no bundle serves it, or the
capture of the served node stopped, and the reason it stopped; or its differences counted by class, then one line each,
at most 200: the resource's path and query, the class and, for a header, its name, for a body, a JSON pointer. No value
of either side is shown.

  failed     a read got no whole answer: the crawl's, and three more of it by its path. Nothing is held to it, so
             it says nothing of what is served. What only its links reach is read by its path, and is missing where that
             answers 404 and the capture holds another status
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
  outside    what was captured lies outside the range a signal of the tree draws from: the line names the tree's
             hardware.yaml, and the pointer to the signal's definition in it
  cut        a machine that the set lists beside its sanitized capture lists fewer members of the collection than belong to
             it by its own count or next page, and the capture lists more: the line names the machine's file

It proves that served equals captured, and nothing of the hardware the capture was taken from.`

// compareFlags are tyto roost compare's settings.
var compareFlags = []config.Flag{
	{Name: "set", Help: "the sets to compare, comma-separated, each <tree>/<controller>/<level>; every set that lists " +
		"captures, by default"},
	commands.RoostFlag,
}

// checkFlags are tyto roost check's settings.
var checkFlags = []config.Flag{commands.RoostFlag, serve.RevisionFlag}

func roostTool() cli.Tool {
	exits := commands.RoostExits()
	return cli.Tool{Use: "roost", Short: "Make, check or compare a roost", Long: roostLong, Exits: exits, Sub: []cli.Tool{
		commands.Init(),
		{Use: "check [DIR]", Short: "Check a roost", Long: roostCheckLong, Exits: exits,
			Flags: checkFlags, Args: 1,
			Run: func(ctx context.Context, env config.Env, set map[string]string, args []string) error {
				eff, err := commands.RoostSettings(env, checkFlags, set, args)
				if err != nil {
					return err
				}
				dir := eff["roost"].Val
				revision, err := serve.Revision(eff)
				if err != nil {
					return err
				}
				report, err := checkRoost(ctx, dir)
				var digest string
				if err == nil {
					digest, err = roostdir.DigestOf(dir)
				}
				out := cli.NewOutput(env.Stdout)
				if err == nil {
					fmt.Fprintln(out, provenance.Line(digest, revision))
					for _, line := range report {
						fmt.Fprintln(out, line)
					}
				}
				return out.Or(roostExit(err))
			}},
		{Use: "compare [DIR]", Short: "Prove that what tyto serves of a roost is what was captured", Long: roostCompareLong,
			Exits: compare.Exits, Flags: compareFlags, Args: 1,
			Run: func(ctx context.Context, env config.Env, set map[string]string, args []string) error {
				eff, err := commands.RoostSettings(env, compareFlags, set, args)
				if err != nil {
					return err
				}
				var names []string
				if v, ok := eff["set"]; ok {
					if names = strings.Split(v.Val, ","); slices.Contains(names, "") {
						return exit.Usagef("--set names an empty set: name each <tree>/<controller>/<level>")
					}
				}
				out := cli.NewOutput(env.Stdout)
				err = compare.Run(ctx, eff["roost"].Val, names, out, clock.Real())
				if _, own := errors.AsType[*exit.Error](err); !own && err != nil {
					err = roostExit(err)
				}
				return out.Or(err)
			}},
		commands.Scaffold(), commands.Gaps(roostcheck.Models), commands.PCI(), commands.Layout(), deviceTool(), gpusTool(),
	}}
}

// roostExit is err as commands.RoostExit has it, but that a node's refusal takes its kind's exit, and that a check that
// failed of itself or was ended is internal, whose words the report hides.
func roostExit(err error) error {
	if err == nil {
		return nil
	}
	as, refusal := commands.RoostExit(err).(*exit.Error), (*admission.Refusal)(nil)
	switch {
	case errors.Is(err, roostcheck.ErrInternal), errors.Is(err, context.Canceled):
		as.Kind = exit.Internal
	case errors.As(err, &refusal):
		as.Kind = refusal.Kind.Exit()
	}
	return as
}
