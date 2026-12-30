// SPDX-License-Identifier: BSD-3-Clause

package command

import (
	"context"

	"github.com/sineferro/roost/program/cli"
	"github.com/sineferro/roost/program/config"
	"github.com/sineferro/roost/program/exit"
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
and listing in status each write no model stands behind. The operator API gains the machine's physical acts, under
POST /admin/v1/machine/ (GET /admin/v1/openapi.json lists every route the node answers), how a
computer's OS answers a graceful request (POST /admin/v1/machine/os {"computer", "response": honours, ignores or
delays, and "delay" with delays}), the controllers' reset, factory-default, lockdown and unlock
(POST /admin/v1/controller/...), and GET /admin/v1/snapshot
and POST /admin/v1/restore of the machine and each controller's durable state, which drops every pin.
POST /admin/v1/snapshot/take {"name"}, which can be scheduled for an instant, keeps a snapshot until the next, and
GET /admin/v1/snapshot/taken?name= answers with it.
A reset of a controller, by the operator or by the BMC's own Manager.Reset, takes it down for its boot: the BMC then drops every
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

--vm names a YAML file that has a modelled node run the host of the computer its BMC powers as a virtual machine, a
process of QEMU that the node starts at the computer's power-on and ends at its power-off, so that the guest answers
the OS's part: a press of the power button, a graceful shutdown or restart, an NMI. Its keys are qemu (the program: a
path, or a name looked up on the path of programs; required), architecture (the host's, x86-64 by default, or
aarch64), code and vars (the firmware's code and its variables' template, both or neither, beside the program by
default), memory (MiB, 2048 by default), processors (2 by default), disk (MiB of each disk file made, 1024 by
default), accelerator (kvm, which must then be usable, or tcg, software emulation; by default the system's own where
it can be had, else tcg), directory (required), network or cards, unlisted-cards, slots, virtio-console, virtio-ports,
orders, state-port and pci-layout. An unknown key is refused. A relative path in it is the file's own directory's.
Node i uses directory/node-i, locked while it runs, and the program is run once to prove the settings before the node
listens; a program, firmware or directory that cannot be used ends the start with exit 2, naming which. A client's
virtual media insert makes the node fetch the address it gave (bounds in the serve guide). The guest's identity
(manufacturer, model, serial numbers, UUID) is the capture's as the node serves it. The guest has one disk for each
drive of the computer's storage that Redfish shows, at most 64 (where it lists none, one for the disk that install in
the platform's hardware file names): the node makes them in its directory as disk0.raw, disk1.raw and so on, sparse,
the first time, and keeps one that is there as it is. The guest has one network card for each EthernetInterface of the
computer's system that Redfish shows with a unicast address of its own, at most 8, each with that address (one card
with a default address, made apart for each node, where there is none). A card leads nowhere unless the mapping
network says where the first does: tap (the name of a tap that you made without a script; %n stands for the node's
number) or else the user network, unrestricted, with tftp (a directory to serve), bootfile (the name in it that a
network boot fetches) and http (an http or https address that an HTTP boot fetches from); network: {} is the user
network alone. There the guest finds nothing at a cloud's metadata address, 169.254.169.254, unless metadata is open
or names a service of yours (unix: and a socket's path, or a host and port), or setup a directory of seeds for
cloud-init. The mapping cards takes its place and says it of each card, by the Id of its EthernetInterface: tap, tftp,
bootfile, http, metadata and setup as above, outside: true for the user network alone, socket and peer for a cable
(the unix datagram socket of this end and that of the other), speed, in Mb/s, that the guest reads of the card, and
model, virtio by default or e1000e, an Intel card on PCI itself, of 1000 Mb/s alone; a card that it leaves out leads
nowhere. The list unlisted-cards gives the guest cards that Redfish shows nothing of, each a mapping with mac, socket
and peer. The mapping slots says what is in the guest's PCIe slots, by number, 1 to 8: vfio-user, the unix socket on
which another program serves a PCI device, and functions, for one with virtual functions: their count and vfio-user,
the socket of each, %f in it its number, at most 128 functions over all slots; and part, for a device that follows a
part of the machine, by its name in the platform's hardware.yaml; slots with one part go and come together. The node
connects at each start of the virtual machine, and the host does not start where nobody listens. A device with a part
is there only while the part works: at a start without it nobody need listen, and the node connects anew when it comes
back, or at the next start for a device with virtual functions. Beside part, control is the unix socket on which that
program is told the serial number, the part number and the addresses of the part before each connection, given in one
slot of the part; where it does not take them the slot stays empty, and the host starts without it. Slots are for
Linux alone. virtio-console is the unix socket at which another program listens for a console of the guest beside the
serial ports. virtio-ports is a list of ports of the guest, each a mapping with name, as which the guest finds it, and
socket, the unix socket at which another program listens. orders is the unix socket at which another program has
orders for the computer: to hold it with no system, to start it once from a kernel that the program gives, or to reset
it; no other's reset ends its hold. With state-port: true the guest has a virtio-serial port, tyto.state, on which it
reads the state of its machine as lines of JSON. With pci-layout: true it is shown the PCI layout that the platform
tree has for the computer at the bundle: buses, ports and switches, and for an endpoint a stand-in that is there and
does not work; status's divergences count what cannot be shown. The snapshot and restore of the operator API answer
409 while the computer is on or changing its power. A host that vanishes unbidden turns the computer off and is listed
in status's failures. The flag needs a modelled node whose computer has a host.

--host-program names a program that a modelled node runs as the software of that host instead, in place of an operating
system and its services. The machine walks the POST, and the program is started at boot complete with no
arguments; TYTO_NODE, TYTO_COMPUTER, TYTO_SERIAL and TYTO_UUID in its environment say which host it is, and no other
variable that begins with TYTO_ reaches it. Its standard streams are the host's serial console. A press of the power
button and a graceful shutdown or restart are a SIGTERM to it; its end after one, or by itself with status 0, turns the
computer off. Any other end by itself is a crash: the computer stays on with nothing running, and status's failures list
it. A reset, a forced off or a power loss kills it, with what it started, and so does the end of tyto. Left running are
a process of another user, as sudo starts one, a container that a daemon runs for it and, on any system but Linux, a
process that left its process group. It runs as you do, in no sandbox. The snapshot and restore of the operator API
answer 409 while the computer is on or changing its power. A program that is not found or may not be run ends the start
with exit 2.

The operator API's token is read from TYTO_ADMIN_TOKEN or from the file --admin-token-file names, never both, and has at
least 16 characters, printable ASCII with no space among them. A file that is not there is made, mode 0600, with a new
token. Where neither is given and --admin-addr is a loopback address (127.0.0.1 or ::1) or unix:<path>, a token is drawn
for the run and printed once on standard output, as "token <value>" after the addresses; on any other address it must be
given. The file is read again at each request, so a new token takes the place of the old while the node runs; where the
file is gone or no good by then, the last good token stays in use, and standard error says so once for each reason.

Other tokens may only read: one from TYTO_ADMIN_READ_TOKEN, or up to 64 from the file --admin-read-token-file names, one
per line, where an empty line and one that begins with # are passed over. Each is as the one above, and none is the
admin's or there twice. That file is read again at each request too: a token whose line is gone has ended, and the
others go on. Such a token is enough for the reads but for snapshot, snapshot/taken and schedule, and for graphql; any
other call answers it with 403, read-only. It is told no seed, and no value of a setting, an image's address or a pin.

Keep the operator listener off any network the tool under test can reach: loopback (the default) or unix:<path>, the
whole path of a socket that its owner alone can open. A name, as localhost:9443, is no address. status reports exposure
otherwise, TLS or not. A clock advance steps at most 24 hours.

A signal that ends the run gives the calls of the operator API that still run 2 seconds to answer. The run then waits until each
of them has ended.

The operator listener speaks plain HTTP, or, given --admin-cert and --admin-key, TLS with that one certificate on every
node of the run. It asks for no client certificate, and a unix socket takes neither file. Both files are read again
at each connection, as the token's is at each request, and a pair that is gone or no good by then leaves the last good
one in use.

A file of credentials that its group or others can read or write is refused with exit 4: that of --accounts, of
--admin-token-file, of --admin-read-token-file and of --admin-key, and that of --vm where it holds hmc-password. The
group of a file that root owns may read it, as Kubernetes mounts a secret. --insecure-files takes them all.

Where the platform serves IPMI over LAN, at any of its bundles, the node answers it over UDP on --ipmi-addr and
prints that address after the other two. Elsewhere the flag does nothing.

With --count N it serves N nodes in the one process, node i on the ports --addr, --admin-addr and --ipmi-addr name
plus i-1 (a port of 0 binds any free one), or on unix:<path>.i; it prints each node's addresses in turn. Each
node serves its own identity, drawn from the capture's under --deployment-id and its number, so the same
deployment id and number always serve the same identity. A panic in one node restarts that node alone, as after
a reset of its controllers (on a replay, an AC restore), and is listed in its own run validity. --inventory writes
one record per node, mode 0600: its number, its addresses, that of the operator API as --admin-addr takes it and
whether TLS is on there, the first Administrator to log in as, the serials, UUIDs and MACs it serves, and what it
shows at each place its platform declares. Every node draws its own IPv4 addresses from the
same 508 reserved ones, so the last node's number times the capture's addresses may not pass 508.

--node-number N serves node N of the deployment first, for nodes that are started one by one: it has the identity that
node N of one run of them all has. Its addresses are the ones given, whatever its number.

--identity names a YAML file of numbers that a modelled node starts with, any of their kind, real ones too. Under
nodes, by the node's number and then the part's name in the platform's hardware.yaml, it gives serial, part-number, uuid, guid,
mac.<port> and guid.<port>, as machine-replace takes them. In place of a part, the path of a Redfish resource gives the mac,
serial, part-number and uuid that it shows, as machine-identity takes them: the BMC's own address, or the system's serial
number. The board of a controller that --emulate runs must have a place for a number that is that controller's own. The other
addresses of a part follow one that is given, as in a new part. All else is as without the file: the node's own under
--deployment-id or --count, and the capture's otherwise. A number that no row of the platform gives the part or that the
resource does not show, two texts for one number, a text that is no number of its kind, the MAC address of a group, a part or
a node that is not there, one address given twice or that another part keeps, and a serial number that IPMI cannot show end
the start with exit 2, naming the place and never the number. With --node-number and no --count the file may name the nodes
from 1 to 64 that others serve: the log says how many.

--place slot=12 has every node show 12 at the place slot, where the platform's placement.yaml says a tool reads it. A
place not given shows as captured. A name the platform does not declare, or a value outside the place's range, is
refused.`

var serveExits = []exit.Row{
	{Kind: exit.OK, Words: "stopped by a signal, or by the end of standard input"},
	{Kind: exit.Usage, Words: "usage error: a bad flag, setting or address"},
	{Kind: exit.Policy, Words: "the input is refused, or a file of credentials is open to its group or others"},
	{Kind: exit.Internal, Words: "internal error"},
}

func serveTool() cli.Tool {
	return cli.Tool{
		Use: "serve", Short: "Serve a simulated node", Long: serveLong, Exits: serveExits, Flags: serve.Flags,
		Run: func(ctx context.Context, env config.Env, set map[string]string, _ []string) error {
			return serve.Main(ctx, serve.Env{Stdin: env.Stdin, Stdout: env.Stdout, Stderr: env.Stderr,
				Getenv: env.Getenv}, set)
		},
	}
}
