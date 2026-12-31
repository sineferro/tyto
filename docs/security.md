# Security

tyto serves a node to the tools under test, from data that came from a real BMC. This page says what it protects, against
what, and where the lines are drawn. Taking that data is roost's work, `tyto capture` and `tyto record` included: read
[roost's security page][roost: security.md] before you capture a BMC, and before you share a capture.

## Assets

| Asset | Why it matters |
|---|---|
| Credentials | A served account, the operator API's token. They grant control |
| Identifiers | Serials, MAC and IP addresses, hostnames, UUIDs, certificates. They identify a real machine and site |
| Raw captures and traces | Credentials and identifiers of a real unit, unsanitized |
| Snapshots | Account password digests, BIOS settings with their passwords, an attached image's address with any token in its query, and a replaced certificate's key in clear |

## Threat model

- **A BMC malfunctions; it is not an adversary.** A broken BMC sends huge or endless bodies, malformed JSON, odd headers,
  links that loop, or nothing at all, and a capture holds what it sent. tyto bounds every input by count and by bytes,
  parses strictly, and reports in fixed words that never quote what it read.
- **A roost is trusted.** The site that runs it writes it. Its files are still read through one bounded, strict reader,
  so a mistake in one is refused with words that name the file, not misread.
- **The tool under test talks to the served node, and must not reach the operator API.** The operator API changes what
  the node answers, so a tool that can reach it can change its own test.
- **The operator is trusted.** tyto does not defend against someone who already controls the machine it runs on.

## Boundaries

- **Served authentication.** A served node answers a GET of `/redfish`, `/redfish/v1`, `/redfish/v1/$metadata` and
  `/redfish/v1/odata` without credentials, and a session create; everything else needs an account. Accounts come from the
  file `--accounts` names, or the settings file's `accounts` key. With none given, tyto generates one Administrator and
  writes its password nowhere but the `--inventory` file. No account ships with tyto. A node keeps the digest of a
  password a client sets, and where a bundle of its platform serves IPMI, whose logins need it, the password itself: in
  memory only, never in a log, the status or a snapshot. The digest is a plain SHA-256 with no salt, and a snapshot has it, so
  whoever reads a snapshot can guess a weak password: give a served account no password that is used anywhere else.
- **Files of credentials.** `serve` refuses with exit 4 a file that its group or others can read or write: the accounts file,
  the files of `--admin-token-file`, `--admin-read-token-file` and `--admin-key`, and the `--vm` file where it holds
  `hmc-password`. Keep them at mode 0600. One is taken that root owns and its group may only read (0440 or 0640), as
  Kubernetes mounts a secret for a user who is not root: give the volume `defaultMode: 0400` and the pod an `fsGroup`.
  `--insecure-files` takes a file whatever its mode, and then whoever can read it can log in or steer the node.
- **Inventory file.** `serve --inventory` writes, for each node, its address, the first Administrator's user and
  password, and the serials, UUIDs and MACs it serves, to a file at mode 0600.
- **Operator token.** The operator API's token is read from `TYTO_ADMIN_TOKEN` or from the file that `--admin-token-file` names,
  never from the command line or the settings file, and has at least 16 characters. A file that is not there is made at mode
  0600, with a new token. Where neither is given and the operator listener is a loopback address or a unix socket, `serve` draws
  one and prints it once on standard output, never to a log: keep that output, and any file it is redirected to, to those who
  may steer the node. On any other address the token must be given. A token file is read again at each request, and a new token
  in it ends the old one's use. Keep the file to those who may steer the node.
- **Tokens that may only read.** `TYTO_ADMIN_READ_TOKEN` gives one, or the file that `--admin-read-token-file` names up to 64,
  one per line. Whoever has one can change nothing over the operator API, and is not told what would let them in elsewhere: no
  snapshot, which has the digests of passwords; no schedule, whose acts have whatever was written into them; no seed, from
  which the tokens of sessions over Redfish are drawn; and no value of a setting, of an attached image's address or of a pin,
  each of which can be or have a password that a client sent. The rest they do see: serial numbers, addresses, the paths and
  queries that clients asked for, and each fault in force. Give each reader a token of their own, so that one can be ended
  without the others. No log or list says which token a call bore. A file that is gone, or that `serve` cannot take, when it is
  read again ends no token: the last good ones stay in force, which standard error says once. An empty file ends them all. After
  you took a token out, check that a call with it is answered with 401.
- **Operator listener.** It binds loopback by default, or a unix socket (`unix:<path>`), which only its owner can open. Keep it
  off any network the tool under test can reach; the run's status reports exposure when it is not, whether it speaks TLS or not.
  It speaks plain HTTP, so that anyone on the network's path reads the token, unless `--admin-cert` and `--admin-key` give it a
  certificate, which a unix socket does not take. TLS keeps the token from those who listen in, and does not keep the tool away:
  the token alone does that.
- **The state that a guest reads.** With `state-port` a host's virtual machine reads its machine's state over a port of its own.
  What is told is a list of kinds of keys (`node.guestReads`): no setting, no address of an image and no value of a Redfish body
  is among them. Beside them it is told why a value cannot be read, and the PCI addresses of parts from the platform tree.
  What the guest writes to the port is dropped.
- **The programs that a guest is given to.** The program at the socket that `orders` names can end the guest and start it from a
  kernel of its own, and so runs what it likes in the guest, with its disks. The one at `virtio-console` has a console of the
  guest, where most systems give a login, and those in `virtio-ports` have what a program in the guest gives them there. What
  runs in the guest for them can do what any guest can, and no more. Keep the sockets in a directory that only you can write.
- **The guest's network.** A guest whose card leads outside (`network` with none of its keys or with `tftp`, `bootfile` or
  `http`, and a card in `cards` with one of these or `outside`) reaches all that the machine running tyto reaches but for
  `169.254.169.254`, where a cloud's metadata service may give out that machine's credentials. That address is closed to the guest,
  unless `metadata: open` lets it through. A QEMU that cannot close it leaves it open, and the node's log says so at its start.
  Only that address is closed: a cloud's other ones, and whatever else the machine reaches, stay in reach. Where you do not
  trust what runs in the guest, use a tap or a pair of sockets.
- **The setup of a guest.** With `setup` the node serves a machine's seed to that machine's guest alone, over a socket in the
  node's directory that only the node's user can open. Every user and program on the guest can read it. No log, error, snapshot or
  answer of the operator API holds anything of a seed, or of the text that a guest sends with its report.
- **A device in a guest's slot.** The program at a socket that `slots` names shares the memory of the host's virtual machine, all
  of it, to read and to write. Name the sockets of programs that you trust with it. The one at `control`
  is told the serial number and the addresses of the slot's part.
- **Raw input is refused.** An `UNSANITIZED` file marks raw output, and serve refuses what carries one
  ([data-path.md](data-path.md#the-marker)). Output files are created readable by their owner alone.
- **SimpleUpdate fetch.** A served node's SimpleUpdate makes the simulator GET the URL the client names, from the
  machine tyto runs on, within the bounds in [bounds.md](bounds.md#firmware-updates): redirects, head and image size,
  and time.
- **Event pushes.** A served node whose controller has the `event-service` capability posts each event to the
  destination a client subscribed, from the machine tyto runs on. A destination is an `http` or `https` address with no
  login in it. The push checks no certificate, takes no proxy, follows no redirect, and reads no more of the answer than
  [bounds.md](bounds.md#event-logs-and-the-event-service) says, keeping none of it.
- **Host program.** `serve --host-program` runs the program you name with your rights, in no sandbox, and types to it what a
  client types at the host's console over serial over LAN: a program that hands that to a shell gives the client your account.
  The program is given none of tyto's `TYTO_` settings, the operator's token among them, and the rest of your environment.
  It can read each file that you can, those of `--admin-token-file`, `--admin-read-token-file` and `--admin-key` among them.
- **Test CA.** `serve --test-ca` re-signs the attested parts under a root drawn from `--deployment-id` alone. Its keys are
  held in memory and never written, but anyone who knows the deployment's id can draw them, so trust the root only in a
  test.
- **Replaced certificates.** A controller with `certificate-replace` keeps the key a client gave it, in clear, in every
  snapshot until a factory default. Keep snapshot files as you would keep that key.

## Malformed-input rules

`CLAUDE.md` lists the rules. Their reasons: an error that echoes a BMC's bytes carries a real value into logs and bug
reports; a count cap alone once let a chain of large links exhaust memory; a second, unbounded parse path is a hole; and a
run that removes more than it made can remove what it should not.

A machine file that `tyto roost scaffold --machine` writes holds bodies copied from a sanitized capture, out of reach of
its report and of `capture verify`. Review it as you review the capture before you commit or share it.

## Reporting a leak

If you find real data in a tyto output or in this repository, report it privately, through the repository's private
security advisories on GitHub, never in a public issue. Say where it is, what class it is (a serial, an address,
a credential, a name), its length and its shape. Never include the value: a report that quotes it spreads it. The same
rule holds for tyto's own errors, logs and test failures.

[roost: security.md]: https://github.com/sineferro/roost/blob/main/docs/security.md
