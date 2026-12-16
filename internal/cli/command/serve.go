// SPDX-License-Identifier: BSD-3-Clause

package command

import (
	"github.com/spf13/cobra"

	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/serve"
)

const serveLong = `Serve a sanitized capture directory as a simulated node: the Redfish API over HTTPS, and the operator API.
Each part of the capture is answered by the controller that answered it, on the protocol profile its bodies'
BMC image selects; writes are refused as the family refuses them, and change nothing. With --replay-writes=pin a
PATCH of a captured resource is stored as an operator pin instead: it reads back as written until cleared, status
lists it, and the request log marks it and each answer it changes.

Operator pins force a value of a resource until cleared, bypassing everything the node holds: POST
/admin/v1/pins/set takes {"controller", "path", "pointer" or "metricProperty" and "metricId", "value"}, and
/admin/v1/pins/clear the same without the value. A metric report's entry is named by the property it reports, and
by its id where two report one property, never by its place in the list. A pinned value is written in the form the
captured one takes.

The capture's family is the one it records, unless --family names another; a capture that records none needs
--family. The family's rows for the BMC image's line, channel and level select the profile; an image no
row names is listed unvalidated and served on the family defaults. --roost, or the TYTO_ROOST variable, names a
roost (see tyto roost --help): its families load beside tyto's own, and one with a name tyto already has is refused.

--platform names a platform tree of the --roost, and --bundle the bundle in it the node runs, which may be left out
when the tree has one: the capture --replay names is then modelled on the tree, served through the platform's
machine, its bound values moving with the machine's state, and the BMC judges writes as the family does, refusing
and listing in status each write no model stands behind. The operator API gains the machine's physical acts
(POST /admin/v1/machine/button, ac-loss, ac-restore, ac-cycle, reseat, replace, firmware, hold and release), how a
computer's OS answers a graceful request (POST /admin/v1/machine/os {"computer", "response": honours, ignores or
delays, and "delay" with delays}), the controllers' reset, factory-default, lockdown and unlock
(POST /admin/v1/controller/...), and GET /admin/v1/snapshot
and POST /admin/v1/restore of the machine and each controller's durable state, which drops every pin. A reset of a
controller, by the operator or by the BMC's own Manager.Reset, takes it down for its boot: the BMC then drops every
connection unanswered, sessions ended unless its set has reset-keeps-sessions, and the relayed controller answers
through the BMC's not-ready form. The controllers' power is the machine's: while its AC is lost every controller is
dark, the BMC dropping every connection unanswered, writes included, and their sessions end with it; when the AC comes
back each boots as after its reset. An AC cycle is a loss and a return at once: the controllers lose their sessions
and boot. A restore of a snapshot taken without AC leaves them dark, and one taken with it finds them up. A panic in
the relayed controller takes it alone down, listed among the failures, until the operator resets it. A model is not
served with --replay-writes=pin.

--scenario names a scenario of the --roost and serves a node at its start: the machine it applies to (--machine names it,
and may be left out when there is one), on the bundle the scenario gives it, with the machine's own capture. The
scenario's steps are not run, but its schedule is: each node is loaded with its entries before it is announced, those due
at once are made, and the rest fall due on the node clock. A node that refuses an entry ends the start with exit 4. It
excludes --replay, --platform, --bundle and --family.

The operator API's token is read from TYTO_ADMIN_TOKEN only, and holds at least 16 bytes. Keep the operator
listener off any network the tool under test can reach: loopback (the default) or unix:<path>; status reports
exposure otherwise. It speaks plain HTTP, not TLS. A clock advance steps at most 24 hours.

Where the platform serves IPMI over LAN, at any of its bundles, the node answers it over UDP on --ipmi-addr and
prints that address after the other two. Elsewhere the flag does nothing.

With --count N it serves N nodes in the one process, node i on the ports --addr, --admin-addr and --ipmi-addr name
plus i-1 (a port of 0 binds any free one), or on unix:<path>.i; it prints each node's addresses in turn. Each
node serves its own identity, drawn from the capture's under --deployment-id and its number, so the same
deployment id and number always serve the same identity. A panic in one node restarts that node alone, as after
a reset of its controllers (on a replay, an AC restore), and is listed in its own run validity. --inventory writes
one record per node, mode 0600: its address, the first Administrator to log in as, and the serials, UUIDs and MACs it
serves. Every node draws its own IPv4 addresses from the same 508 reserved ones, so --count times the capture's
addresses may not pass 508.`

var serveExits = []exit.Row{
	{Kind: exit.OK, Words: "stopped by a signal"},
	{Kind: exit.Usage, Words: "usage error: a bad flag, setting or address"},
	{Kind: exit.Policy, Words: "the input is refused"},
	{Kind: exit.Internal, Words: "internal error"},
}

func serveCommand(environ []string) *cobra.Command {
	return tool{
		use: "serve", short: "Serve a simulated node", long: serveLong, exits: serveExits, flags: serve.Flags,
		noArgs: true,
		run: func(cmd *cobra.Command, set map[string]string, _ []string) error {
			return serve.Main(cmd.Context(), serve.Env{Stdout: cmd.OutOrStdout(), Stderr: cmd.ErrOrStderr(),
				Getenv: lookup(environ)}, set)
		},
	}.command(environ)
}
