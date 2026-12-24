// SPDX-License-Identifier: BSD-3-Clause

package command

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/sineferro/tyto/capture"
	"github.com/sineferro/tyto/internal/config"
	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/sanitize"
)

var verifyExits = []exit.Row{
	{Kind: exit.OK, Words: "clean"},
	{Kind: exit.Findings, Words: "residual findings, each named on standard error"},
	{Kind: exit.Usage, Words: "usage error: a bad flag, input or path, or a filesystem the operator must fix"},
	{Kind: exit.Internal, Words: "internal error"},
}

var sanitizeExits = []exit.Row{
	{Kind: exit.OK, Words: "clean; the marker was removed"},
	{Kind: exit.Findings, Words: "residual findings: the output stays marked, see the report"},
	{Kind: exit.Usage, Words: "usage error: a bad flag, key, input or path, or a filesystem the operator must fix"},
	{Kind: exit.Internal, Words: "internal error"},
}

var tagExits = []exit.Row{
	{Kind: exit.OK, Words: "the tags are recorded"},
	{Kind: exit.Usage, Words: "usage error: a bad flag, a capture that is not complete, or a path the operator must fix"},
	{Kind: exit.Internal, Words: "internal error"},
}

const captureLong = `Record a BMC's Redfish service into a capture directory and sanitize it.

The raw capture is written marked UNSANITIZED under the roost's captures/raw/, git-ignored, and kept, so a roost,
from --roost or TYTO_ROOST, is required unless both --raw and --out are given. Once the capture is complete it is
sanitized, with the key --key names or one of its own, even when the logout failed (exit 12): with --out the
sanitized capture is written there; otherwise it is staged beside the raw one as <name>.sanitized and a clean one is
moved with its report to the roost's captures/sanitized/<name>/, while one with findings stays staged, marked. --raw
writes the raw capture alone, at --out when given, else in the roost, and needs no key. A run that stops before it is
complete is not sanitized; one whose stop allows a resume is sanitized once a resume completes it.

A flag can also be set under its name in the --config YAML file, and a flag beats the file. These
settings are keys of the file alone, with no flag: %s. These limits are fixed and no setting:
%s. The environment sets TYTO_ROOST and TYTO_KEY, as --roost and --key do, and the
credentials alone. Durations are Go durations (250ms, 5m), counts decimal integers, and a boolean
given in the file is one of 1, t, T, TRUE, true, True, 0, f, F, FALSE, false or False.

The credentials come from TYTO_USER and TYTO_PASSWORD. One unset is asked for when standard input and
standard error are both terminals, and is a usage error otherwise.

Any other TYTO_ variable that is set is refused, naming it, so that none is dropped without a word;
those that begin TYTO_TEST_ belong to the tests and are not.`

const captureSanitizeLong = `Make a capture directory or a directory of IPMI dumps safe to share.

The output is written marked, scanned where it is written, and loses its marker only when the run finds nothing.
With --out it is written there. Without it a roost is needed, from --roost or TYTO_ROOST: the output is staged as
<input name>.sanitized under the roost's captures/raw/, and a clean one is moved with its report to the roost's
captures/sanitized/<input name>/, while one with findings stays staged, marked, and the run says where. --roost is
ignored when --out is given. A --metrics-out output is marked by the file beside it named for it with .UNSANITIZED
added, which comes off with the output's marker. Inside a git work tree --out, --trace-out and --metrics-out must
be paths git ignores, or the run is refused.

A flag can also be set under its name in the --config YAML file, and a flag beats the file; TYTO_KEY and TYTO_ROOST
name the key file and the roost as --key and --roost do. These settings are keys of the file alone, with no flag: %s.`

const captureTagLong = `Record the named states, the unit and the family a capture shows, after it was taken, as tyto capture
--state, --unit and --family do when it is taken. At least one of --state, --unit and --family is required.

The states replace any the capture records, the unit any unit and the family any family; a flag not given leaves what the
capture holds. The unit is an opaque label: it follows the same rules as a unit a roost's controller set lists. The family
is the one the tools read the capture as. A capture that records no family a roost holds, or the wrong one, gets it
this way before roost gaps or roost scaffold read it. With no roost to look in, tag holds the family to the form of a
family's name alone: a tool that reads the capture refuses one its roost and tyto lack. Only capture.json changes. A
sanitized capture is tagged in place: capture verify reads the report beside it for its rules alone, so a late tag
changes nothing it holds the capture to, and it scans the states, the unit and the family as it scans every member. A
roost that lists the capture holds its tags to what it records.`

const captureVerifyLong = `Run the residual scan alone over a sanitized capture directory or directory of IPMI dumps,
as capture sanitize scans what it writes. Nothing is written.

With the report beside the output, <output name>.sanitize-report.json, the rule files it lists are applied, and --rules,
if given, must name the same files in the same order. The run exits 2, naming the first file that differs, when a name
or a file's digest is not the one the report lists. Without the report it says so, and holds no file to a digest.
TYTO_ROOST names the roost whose sanitizer directory holds them, as --roost does.`

func captureCommand(environ []string) *cobra.Command {
	cmd := tool{
		use: "capture", short: "Record a BMC's Redfish service and sanitize the capture",
		long: fmt.Sprintf(captureLong, strings.Join(config.Names(capture.Flags, config.Config), ", "),
			strings.Join(config.Names(capture.Flags, config.Default), ", ")),
		exits: capture.Exits, flags: capture.Flags, noArgs: true,
		run: func(cmd *cobra.Command, set map[string]string, _ []string) error {
			return capture.Main(cmd.Context(), capture.Env{Stdin: cmd.InOrStdin(), Stdout: cmd.OutOrStdout(),
				Stderr: cmd.ErrOrStderr(), Getenv: lookup(environ)}, set)
		},
	}.command(environ)
	cmd.AddCommand(tool{
		use: "sanitize", short: "Make a capture directory safe to share",
		long:  fmt.Sprintf(captureSanitizeLong, strings.Join(config.Names(sanitize.Flags, config.Config), ", ")),
		exits: sanitizeExits, flags: sanitize.Flags, noArgs: true,
		run: func(cmd *cobra.Command, set map[string]string, _ []string) error {
			return sanitize.Main(sanitizeEnv(cmd, environ), set)
		},
	}.command(environ), tool{
		use: "tag", short: "Record the named states, the unit and the family a complete capture directory shows",
		long: captureTagLong, exits: tagExits, flags: capture.TagFlags, noArgs: true,
		run: func(cmd *cobra.Command, set map[string]string, _ []string) error { return capture.Tag(set) },
	}.command(environ), tool{
		use:   "verify",
		short: "Run the residual scan alone over a sanitized capture directory or directory of IPMI dumps",
		long:  captureVerifyLong, exits: verifyExits, flags: sanitize.VerifyFlags, noArgs: true,
		run: func(cmd *cobra.Command, set map[string]string, _ []string) error {
			return sanitize.Verify(sanitizeEnv(cmd, environ), set)
		},
	}.command(environ))
	return cmd
}

// sanitizeEnv is what the sanitizer's commands take from their process.
func sanitizeEnv(cmd *cobra.Command, environ []string) sanitize.Env {
	return sanitize.Env{Stdout: cmd.OutOrStdout(), Stderr: cmd.ErrOrStderr(), Getenv: lookup(environ)}
}
