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
	{Kind: exit.OK, Words: "the roost says all the capture shows, but for known answers"},
	{Kind: exit.Findings, Words: "gaps were listed, or a capture that cannot be read was, among every capture"},
	{Kind: exit.Usage, Words: "usage error: a bad flag, or a directory, capture, denylist or waivers file that is not\n" +
		"there or cannot be used"},
	{Kind: exit.Policy, Words: "a capture or the roost is refused"},
	{Kind: exit.Internal, Words: "internal error: the capture could not be verified, or standard output could not be written"},
}

var gapsFlags = slices.Concat([]config.Flag{
	{Name: "capture", Help: "a sanitized capture of the roost, by its name in captures/sanitized or its directory there; " +
		"every capture of the roost by default"},
	{Name: "json", Kind: config.Bool, Help: "print the gaps as one JSON object"},
	{Name: "propose", Kind: config.Bool, Help: "print the YAML that would close each gap, in place of the gaps; not with --json"},
	roostFlag,
}, verifyFlags)

const roostGapsLong = `List what a sanitized capture shows that the roost's family and platform trees do not say. Each capture is
read only once its sanitize report verifies, with the --denylist given and the capture's waivers, as roost scaffold reads
one: --waivers, which names one capture's and so needs --capture, or else the roost's waivers/<capture>.jsonl where it
holds one. It is read only if its family is one the roost or tyto has; tyto capture tag --family records it on a
capture that lacks it. Nothing is written. A capture --capture names that cannot be read is refused. With every capture
of the roost, one refused for what is its own (a report that is missing or cannot be held to its rules, its family, or
a body or file the importer refuses) gets the line "<capture> refused - 1 <why>", in the words of its refusal, and the
rest are read. A leak is no gap: a capture whose verify finds a value, as a denylist entry it holds, refuses the run,
as one that carries the UNSANITIZED marker, or whose marker cannot be looked for, does, and as a roost whose sets
cannot be read does, all with the exit of a policy refusal.

A line holds the capture, the class of the gap, the file of the roost that would say it, how many answers or states show it,
and where in that file, or for a measure in the capture, it belongs. The classes:

  answer-form    an answer the capture shows, the form of a not-found or an unauthorised one, that the family states no form of
  header-order   the headers of the unauthorised answer, which the family states in another order
  etag-form      the ETags of the capture's answers, which the family states no form of
  error-form     the error bodies of its failures: the envelope, the code and the message id, which the family states none of
  quantity       a measure the capture shows that no stated row of the platform tree binds, listed at the set of the
                 controller that answered it, where a row binds it
  state          a named state the capture records that the set's entry for it does not tag
  level          the level of a relayed controller that the set's entry for it does not tag
  fingerprint    answers the family's fingerprint names no controller of, but for the known ones below
  image-key      an inventory member naming the BMC's image, under a family with no image key rule
  unkeyed        the BMC's image, at /key/image, or the level of a relayed controller that answered, at /key/relays/<id>,
                 that the family's key cannot read: roost scaffold refuses the capture until it does
  page-size      a collection the capture shows in pages, of a type the family states no page size of
  defect         answers at a path that strict JSON refuses, which the set naming the capture does not declare: serve
                 refuses the capture until it does
  untagged       a capture that no set of any platform tree names
  unlinked       a set keyed by the image the capture shows that names a machine and no capture: roost compare holds
                 what the set binds to the machine, not to the capture, so no measure of such a capture is listed
  refused        a capture that cannot be read, with why, in a run over every capture

At most 4096 gaps of a class are listed for a capture; a line "<capture> more - <n> -" counts the rest.

Answers the family's fingerprint names no controller of at the Redfish service's own documents are known, and no gap:
$metadata and odata under /redfish/v1, and JsonSchemas, Schemas and Registries there with all under them. A BMC's web
server may tag those as it tags files, which no mark names. A line "<capture> known - <n> /fingerprint/controllers"
counts them, as a "known" member of the capture does with --json; neither the exit nor --propose heeds them. One whose
ETag has the digits the marks give a relayed controller may be the relay's, and is a gap as any other; no other mark
keeps one open.

A roost that holds no captures prints the line "the roost holds no captures to compare", and --json an "empty" member with
it. That is no error, so the exit is 0, but it is no claim that anything is covered.

A value of a capture is never printed: a gap is a class, a place in the roost and a count. With --json the output is one
object of the captures and their gaps.

With --propose, gaps prints in place of the gaps the YAML that would close them, and writes nothing. Each fragment is a
document headed by comments: "# proposed:" names the capture, the class and the count; "# file:" the file it goes in; "#
at:" the JSON Pointer it is added at (a list's entries are appended to the list there), "# replaces:" one whose value it
replaces, or "# create" a new file. "# judgement:" says what is left to decide, "# needs capability:" names what the
roost cannot state yet, with no YAML where nothing can be, and "# then:" a command to run once it is in. A value the
family states from a capture or by hand, or a key a file states that is no value, is never proposed again. An error's
envelope, code and message id are read over every capture of the family, each as it verifies with its own waivers, and
proposed only where they all agree; the unauthorised and not-found answers and the form of the tags too, the default the
form most images show and each other image stated apart, but a relayed controller's only where they all agree; a capture
tells the form of the tags only by what it shows, bodies its tags can be tested by and letters in them. A page size is the
step of the pages' links to the next, over every capture of the family, from capture where a page shows as many members,
else from manual and yours to own; it is judged where a link gives no step or the steps differ. Such a value stated
provisional or emulated is proposed again, its from replaced where the captures show it, else whole; any other is not. An
image key is read off a member every capture of the family names its image by: an inventory member of a dotted version its
id does not hold, related to a manager or alone of the manager's version; else the BMC's one manager; else any other
such member, judged as one nothing shows is the BMC's. Its pattern is fitted to the names they give, and the key of each
set that lists a capture of the family goes with it, of the version it cuts. A capture left out of what is read over the
family is counted in a judgement.
Printed as the capture holds them: resource paths and the pointers of their members, with a broken body's query (a role's
path that may be a unit's own id is judged instead), a gauge's reading, a page size, a relayed controller's level, the
line, channel and version an image key cuts, collection type names, header names and the values of those of a form tyto
knows, the unauthorised answer's member names, and the state names and unit label the capture is tagged with.
Every other text is a form tyto knows, such as a registry's code or a type, or is left blank, and a number in an answer's
body is 0. A capture read as a baseline gets a new family of its own name. A
relayed controller whose level the family's key does not cut from the name its member gives is proposed a pattern fitted
to the names the family's captures give: the family's own with its version widened to any word, the dotted version in a
word, the whole name, or a word of the name with a digit, a dotted one first, where it cuts every name to a level that
is no unit's own, one for them all unless they differ in a dotted version, which each capture's level is then cut from:
the version alone where the names' words hold more beside it, as a build after a dash does, each word holds one dotted
version after the same text, and it tells them apart as the words do, so a later build of a version seen reads as that
version's level; where none does, or the names differ in a word that may be a unit's own, as a serial, or in one no
version explains, it is judged. An untagged capture is proposed into the set it fits, one of a controller its tree gives
the capture's family, keyed by the image the capture shows, or by none where the family reads none, in a tree whose
captures each show its system and chassis model, with the conditions it shows on that tree, its unit among them, and the
bodies it breaks declared, where the tree takes the entry, holds every relayed controller the capture shows, and roost
check would model the capture listed; a set that lists a machine and no capture, and that gaps lists as unlinked, takes
it as its primary, ahead of the machine, where the capture is keyed by an image and each machine the set lists shows its
system and chassis model, and the set's unlinked judgement says why where it does not. A capture keyed by an image,
whose model one tree's captures and machines each show, at a level of its BMC that tree holds no set of, is proposed
into it as a further level set: the set, keyed by the image, listing the capture and binding its host's power and image,
the level added to the topology, and a new bundle at it, each relay at the level the capture shows, its components
judged for you to state, as a firmware's version is the capture's own text, where the tree holds a set of each, takes
the entry, and roost check would model the capture on the bundle; the three go together or not at all, and it is never
proposed into a tree, or a set, of another model. A capture proposed into a set has its measures bound there at once, a
row sharing the signal a set of another level of the controller binds the place to, where one does by a row of that
place alone; and a measure at a place that another bundle selecting the set it would go in binds in a set of its own is
bound instead in the set that lists the capture, sharing that row's signal, or judged where that row is a pattern's, or
names a signal the tree does not hold, or where no set of the tree lists the capture, or a set of that bundle does, as a
second row there would bind the place twice. Each capture of a run reads the roost as what the run proposed before it
would leave it, and of two whose proposals exclude each other, the first holds. Otherwise, as where several fit, no set
fits, or a capture of the same conditions is listed, it is judged; a capture of another unit is tagged with it by tyto
capture tag --unit. Every gap is proposed for or judged, the measures of a capture no set names, and no proposal lists,
at once; a measure a row of a pattern binds is no gap. Nothing is proposed that would take a file past the bytes or
nodes its loader reads it within, its tree past a tree's, or the roost's trees past the bytes a check reads, with the
file written at two spaces to a level, as tyto writes its files, and what the run's other captures propose counted: what
would is counted in one judged fragment of the file and class, and a signal is proposed only with its row, and not past
the entries or key work a tree's loader reads. Nor is a measure's row proposed where a check would refuse it: past the
stated rows a bundle that selects the set may hold, or at a place that a capture the set's bundles start, or may start,
does not show, but where that capture shows the relay dark and holds none of its set's paths; each is counted in one
judged fragment of the set and class. With --propose the exit is 1 where anything is proposed or judged, and 0 where
there is no gap.`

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
			if req.Waivers != "" && req.Capture == "" {
				return exit.Usagef("--waivers are one capture's: give --capture, or keep each capture's in the roost's waivers/")
			}
			if set["propose"] == "true" {
				if set["json"] == "true" {
					return exit.Usagef("--propose prints YAML, not JSON")
				}
				return propose(cmd, req)
			}
			all, err := author.Find(req)
			if err != nil {
				return authorExit(err)
			}
			found := 0
			for _, g := range all {
				found += len(g.Gaps) + g.More
				if g.Refused != "" {
					found++
				}
			}
			out := &written{w: cmd.OutOrStdout()}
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
				return out.or(&exit.Error{Kind: exit.Findings, Err: fmt.Errorf("%d gaps", found)})
			}
			return out.or(nil)
		}}.command(environ)
}

// propose prints the fragments that would close the gaps of the request's captures, and is a finding where it prints any.
func propose(cmd *cobra.Command, req author.Request) error {
	all, err := author.Propose(req)
	if err != nil {
		return authorExit(err)
	}
	n := 0
	out := &written{w: cmd.OutOrStdout()}
	for _, p := range all {
		n += len(p.Fragments) + p.More
		fmt.Fprint(out, p.Text())
	}
	if n > 0 {
		return out.or(&exit.Error{Kind: exit.Findings, Err: fmt.Errorf("%d proposals", n)})
	}
	return out.or(nil)
}
