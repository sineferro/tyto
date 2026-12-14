// SPDX-License-Identifier: BSD-3-Clause

package command

import (
	"encoding/json"
	"fmt"
	"slices"

	"github.com/spf13/cobra"

	"github.com/sineferro/tyto/author"
	"github.com/sineferro/tyto/internal/config"
	"github.com/sineferro/tyto/internal/exit"
)

var gapsExits = []exit.Row{
	{Kind: exit.OK, Words: "the roost says all the capture shows"},
	{Kind: exit.Findings, Words: "gaps were listed"},
	{Kind: exit.Usage, Words: "usage error: a bad flag, or a directory, capture, denylist or waivers file that is not\n" +
		"there or cannot be used"},
	{Kind: exit.Policy, Words: "a capture or the roost is refused"},
	{Kind: exit.Internal, Words: "internal error: the capture could not be verified"},
}

var gapsFlags = slices.Concat([]config.Flag{
	{Name: "capture", Help: "a sanitized capture of the roost, by its name in captures/sanitized or its directory there; " +
		"every capture of the roost by default"},
	{Name: "json", Kind: config.Bool, Help: "print the gaps as one JSON object"},
	roostFlag,
}, verifyFlags)

const roostGapsLong = `List what a sanitized capture shows that the roost's family and platform trees do not say. Each capture is
read only once its sanitize report verifies, with the --denylist and --waivers given, as roost scaffold reads one, and only
if its family is one the roost or tyto has; tyto capture tag --family records it on a capture that lacks it. Nothing is
written.

A line holds the capture, the class of the gap, the file of the roost that would say it, how many answers or states show it,
and where in that file, or for a measure in the capture, it belongs. The classes:

  answer-form    an answer the capture shows, the form of a not-found or an unauthorised one, that the family states no form of
  header-order   the headers of the unauthorised answer, which the family states in another order
  etag-form      the ETags of the capture's answers, which the family states no form of
  error-form     the error bodies of its failures: the envelope, the code and the message id, which the family states none of
  quantity       a measure the capture shows that no stated row of the platform tree binds
  state          a named state the capture records that the set's entry for it does not tag
  level          the level of a relayed controller that the set's entry for it does not tag
  untagged       a capture that no set of any platform tree names
  unlinked       a set keyed by the image the capture shows that names a machine and no capture, as scaffold --machine
                 writes one: what the capture shows cannot be compared with what the set binds, so no measure of such a
                 capture is listed

A roost that holds no captures prints the line "the roost holds no captures to compare", and --json an "empty" member with
it. That is no error, so the exit is 0, but it is no claim that anything is covered.

A value of a capture is never printed: a gap is a class, a place in the roost and a count. With --json the output is one
object of the captures and their gaps.`

// noCaptures is the words that say the roost holds no capture to compare, which an empty list alone would read as all covered;
// none where there are captures.
func noCaptures(all []author.Gaps) string {
	if len(all) > 0 {
		return ""
	}
	return "the roost holds no captures to compare"
}

func gapsCommand(environ []string) *cobra.Command {
	return tool{use: "gaps", short: "List what a capture shows that the roost does not say", long: roostGapsLong,
		exits: gapsExits, flags: gapsFlags, noArgs: true,
		run: func(cmd *cobra.Command, set map[string]string, _ []string) error {
			req, err := authorRequest(environ, set, gapsFlags)
			if err != nil {
				return err
			}
			all, err := author.Find(req)
			if err != nil {
				return authorExit(err)
			}
			found := 0
			for _, g := range all {
				found += len(g.Gaps) + g.More
			}
			out := cmd.OutOrStdout()
			if set["json"] == "true" {
				if all == nil {
					all = []author.Gaps{}
				}
				data, err := json.Marshal(struct {
					Captures []author.Gaps `json:"captures"`
					Empty    string        `json:"empty,omitempty"`
				}{all, noCaptures(all)})
				if err != nil {
					return &exit.Error{Kind: exit.Internal}
				}
				fmt.Fprintf(out, "%s\n", data)
			} else {
				if say := noCaptures(all); say != "" {
					fmt.Fprintln(out, say)
				}
				for _, g := range all {
					fmt.Fprint(out, g.Text())
				}
			}
			if found > 0 {
				return &exit.Error{Kind: exit.Findings, Err: fmt.Errorf("%d gaps", found)}
			}
			return nil
		}}.command(environ)
}
