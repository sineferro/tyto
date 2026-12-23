// SPDX-License-Identifier: BSD-3-Clause

package command

import (
	"errors"
	"fmt"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/sineferro/tyto/author"
	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/internal/config"
	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/roost"
)

var authorExits = []exit.Row{
	{Kind: exit.OK, Words: "done"},
	{Kind: exit.Usage, Words: "usage error: a bad flag, a directory, capture, denylist or waivers file that is not there\n" +
		"or cannot be used, or a file that cannot be written"},
	{Kind: exit.Policy, Words: "the capture or the roost is refused, or a file to write is there already"},
	{Kind: exit.Internal, Words: "internal error: the capture could not be verified, or standard output could not be written"},
}

// exitInterrupted is a scaffold a signal ended, as roost compare's is, having removed what it wrote.
const exitInterrupted exit.Kind = 13

var scaffoldExits = append(slices.Clone(authorExits),
	exit.Row{Kind: exitInterrupted,
		Words: "a signal ended the run; nothing was written, unless it says what it wrote could not all be removed"})

// the flags of the aids: the roost they read, and the capture of it.
var (
	roostFlag = config.Flag{Name: "roost", Env: "TYTO_ROOST", Default: ".", Help: "the roost; the working directory by default"}

	verifyFlags = []config.Flag{
		{Name: "denylist", Help: "a file of words the residual scan reports, one per line, as capture verify takes it"},
		{Name: "waivers", Help: "a file of waivers for residual findings, as capture verify takes it"},
	}

	scaffoldFlag = slices.Concat([]config.Flag{
		{Name: "capture", Help: "a sanitized capture of the roost: its name in captures/sanitized, or its directory there; " +
			"required"},
		{Name: "platform", Help: "the name of the platform tree to write, which must not be there; required"},
		{Name: "machine", Help: "the name of a machine to write too, from the capture's answers, which must not be there; " +
			"the tree's set then lists it beside the capture"},
		roostFlag,
	}, verifyFlags)
)

const roostScaffoldLong = `Write the repetitive files of a roost from one sanitized capture of it, so that a characteriser starts
from a platform tree that checks and states what is left.

The capture is read only once its sanitize report is beside it and verifies as tyto capture verify verifies it, with the
--denylist given and with --waivers, or else the roost's waivers/<capture>.jsonl where it holds one, and never if it
carries the UNSANITIZED marker. Its family must be one the roost or tyto has; tyto capture tag --family records it on
a capture that lacks it. What is written, as new files under platforms/<platform>/ alone:

  topology.yaml                   the BMC, and each controller the capture shows, relayed behind it, with a join to each:
                                  one that answered, and one dark in it, of which it shows a trace and no answer, at a
                                  stand-in level; a controller the profile of the capture's image relays that the capture
                                  shows no trace of is not written; a join waits for the host's boot where the capture
                                  shows the host on and past its POST, and answers always where it does not
  hardware.yaml                   the computer, a signal for each gauge and discrete reading the capture shows that holds
                                  it, an exponent form's as its plain decimal or, past what one holds, as captured, the
                                  wiring and statechart the model needs, and the state its boot completes at where the capture
                                  shows the host on and past its POST; a counter is left to gaps --propose, which judges the
                                  rate one capture cannot show
  bundles/b1.yaml                 the one bundle, each controller at its level
  controllers/<id>/<level>.yaml   a set for each controller: the BMC's names the capture, with its image key where the family
                                  reads one and the level of each relayed controller that answered, as the family's key reads
                                  it, and every set binds the places the capture shows its host's power and the readings
                                  its controller answered at, the BMC's its image too
  divergences.yaml                the stand-ins, listed in a node's status as provisional: the signals, a join that answers
                                  always for want of a boot to wait on, and the level of each dark controller
  states.yaml                     the states the capture records, when it records any

With --machine, machines/<machine>.yaml too: one style for each controller that answered, drawn from the head of its first
answer, and each answered resource as plain data under its style. Its set lists the capture first, which compare holds
the tree to, and the machine beside it, which scenarios start. The
file holds what the capture shows and no more: the answers to what is missing, and the failures, are for the
characteriser. A capture too large for a machine file, or one the roost's machines have no room left for, is refused.

Each relayed controller written is said on standard error, "relay <id> at <level>:", and whether its level is the one
its answer gives, as the family's key reads it, or a stand-in level, as it answered nothing. A body of the capture
that strict JSON refuses is declared a defect in the capture's entry, by its path and the way it breaks, and each that
no set of the roost declared already is said on standard error as "declared a body strict JSON refuses: <path>
<fault>". A broken body the tree is built from, a system, chassis or manager of any controller, refuses the capture. A
capture is refused where the family's key does not read its BMC's image, or the level of a relayed controller that
answered, and where it relays a controller the profile of its image does not. A value the capture cannot give is left
unstated, and a node served on the files lists it as a stand-in. A platform tree that is there already is never
written into: if it, or any file to write, is there, nothing is written.
A run that fails part way, or that SIGINT or SIGTERM ends, removes what it wrote, and says so where it could not.
roost check exits 0 on what is written.`

func scaffoldCommand(environ []string) *cobra.Command {
	return tool{use: "scaffold", short: "Write a platform tree from a sanitized capture", long: roostScaffoldLong,
		exits: scaffoldExits, flags: scaffoldFlag, noArgs: true,
		run: func(cmd *cobra.Command, set map[string]string, _ []string) error {
			req, err := authorRequest(environ, set, scaffoldFlag)
			if err != nil {
				return err
			}
			if req.Capture == "" || req.Platform == "" {
				return malformed(cmd)
			}
			// A signal ends the run between the steps of its read and plan, or between files, removing those written.
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			res, err := author.Scaffold(ctx, req)
			if err != nil {
				return scaffoldExit(err)
			}
			out := &written{w: cmd.OutOrStdout()}
			for _, f := range res.Files {
				fmt.Fprintln(out, f)
			}
			for _, r := range res.Relays {
				how := "the level its answer gives, as the family's key reads it"
				if r.Dark {
					how = "a stand-in level, as it answered nothing"
				}
				fmt.Fprintf(cmd.ErrOrStderr(), "%s: relay %s at %s: %s\n", cmd.CommandPath(), r.ID, r.Level, how)
			}
			for _, d := range res.Declared {
				fmt.Fprintf(cmd.ErrOrStderr(), "%s: declared a body strict JSON refuses: %s %s\n", cmd.CommandPath(), d.At,
					d.Breaks)
			}
			return out.or(nil)
		}}.command(environ)
}

// scaffoldExit is err, a scaffold's refusal, as the command's exit: as authorExit has it, but for a run a signal ended,
// and for one whose rollback left some of what it wrote, which says so.
func scaffoldExit(err error) error {
	interrupted, left := errors.Is(err, author.ErrInterrupted), errors.Is(err, author.ErrLeft)
	var words string
	switch {
	case interrupted && left:
		words = "a signal ended the run; what it wrote could not all be removed"
	case interrupted:
		words = "a signal ended the run; nothing was written"
	case left:
		return &exit.Error{Kind: exit.Usage, Err: errors.New("a file cannot be written, and what was written could not all be " +
			"removed")}
	default:
		return authorExit(err)
	}
	return &exit.Error{Kind: exitInterrupted, Err: errors.New(words)}
}

// authorRequest is the request the flags set, the roost from --roost, TYTO_ROOST or the working directory.
func authorRequest(environ []string, set map[string]string, flags []config.Flag) (author.Request, error) {
	eff, err := config.Settings(flags, set, lookup(environ))
	if err != nil {
		return author.Request{}, err
	}
	return author.Request{Roost: eff["roost"].Val, Capture: eff["capture"].Val, Platform: eff["platform"].Val,
		Machine: eff["machine"].Val, Denylist: eff["denylist"].Val, Waivers: eff["waivers"].Val}, nil
}

// authorExit is err as the command's exit: what the caller must fix is a usage error, and everything a roost, a capture or the
// files to write are refused for is a policy refusal, in the words the refusal has, which quote nothing of the input.
func authorExit(err error) error {
	var typed *exit.Error
	kind := exit.Policy
	switch {
	case errors.As(err, &typed):
		return err
	case errors.Is(err, roost.ErrNoDir), errors.Is(err, author.ErrCapture), errors.Is(err, author.ErrTree),
		errors.Is(err, author.ErrWrite), errors.Is(err, author.ErrLists), errors.Is(err, importer.ErrAbsent):
		kind = exit.Usage
	case errors.Is(err, author.ErrVerify):
		kind = exit.Internal
	}
	return &exit.Error{Kind: kind, Err: errors.New(strings.TrimPrefix(strings.TrimPrefix(err.Error(), "author: "), "roost: "))}
}
