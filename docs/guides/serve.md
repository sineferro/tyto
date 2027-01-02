# Serve a node

`tyto serve` starts a simulated node: a Redfish endpoint over HTTPS for the tool under test, [IPMI over LAN](ipmi.md)
where the platform has it, and an operator API on a separate listener for you. This guide starts a node from a sanitized
capture, then from a platform tree that models the machine, shows how to read what the run tells you about itself, and
stops it. To drive the node, read [operator.md](operator.md), and to test a tool against it,
[test-a-tool.md](test-a-tool.md). Every flag is in [cli.md](../reference/cli.md) and
[config.md](../reference/config.md).

Build tyto first, from the repository root, with `go build`. The commands below run `tyto` from your path.

## What a node needs

- **Accounts.** The file `--accounts` names holds one `user:password:role` line per account. Keep it at mode 0600: `serve`
  refuses [a file of credentials](../security.md#boundaries) that its group or others can read or write. With no file,
  tyto generates one Administrator and writes its password only to the file `--inventory` names. That file is whole before
  `serve` prints an address; where it cannot be written, `serve` exits 2. A node whose BMC is
  [emulated](#run-the-bmc-from-its-firmware-image) generates none: its firmware has its own.
- **An operator token.** `TYTO_ADMIN_TOKEN` gives it, or the file that `--admin-token-file` names, but not both. It has at
  least 16 characters, printable ASCII and no space among them; white space around it does not count. It is read from neither
  the command line nor the settings file. If the file is not there, `serve` makes it at mode 0600, with a new token. So look
  for a mistyped path if your token is refused.
  With neither, where `--admin-addr` is a loopback address (`127.0.0.1`, the default, or `::1`) or a unix socket, `serve` draws a
  token from the system's random source and prints it once on standard output, as `token <value>` after the addresses; it is in no
  log, status or file that `serve` writes, but whoever reads that output, or a file it is redirected to, has it. On any other
  address `serve` exits 2.
- **Tokens that may only read**, if you want any. `TYTO_ADMIN_READ_TOKEN` gives one, or the file that `--admin-read-token-file`
  names gives up to 64, but not both: see [operator.md](operator.md#a-token-that-may-only-read).
- **Something to serve.** `--replay` names a sanitized capture directory, or `--platform` names a platform tree of the
  roost `--roost` names.

The examples use these, and the test roost, `testing/roost/`, which holds no capture of a real machine:

```
(umask 077; echo 'admin:example-password-1:Administrator' > accounts)
export TYTO_ADMIN_TOKEN=$(head -c 24 /dev/urandom | base64)
```

## Replay a sanitized capture

`--replay` serves a capture directory as it was taken: each part is answered by the controller that answered it, and a
write is refused as the family refuses it and changes nothing. A capture that still carries its `UNSANITIZED` marker is
refused with exit 4.

```
tyto serve --replay ~/roosts/lab/captures/sanitized/lab1-20261208T130052Z --roost ~/roosts/lab \
    --accounts accounts --addr 127.0.0.1:8443 --admin-addr 127.0.0.1:9443
```

`serve` prints the addresses it listens on, then runs until it is stopped:

```
redfish 127.0.0.1:8443
admin 127.0.0.1:9443
```

Where the platform serves IPMI over LAN, at any of its bundles, a third line names its UDP address. `--ipmi-addr` sets it,
`:8623` by default, every interface. With `--ipmi-addr 127.0.0.1:8623` the line is:

```
ipmi 127.0.0.1:8623
```

[The IPMI guide](ipmi.md) says how to reach it, as which user, and what it answers.

The family of the node is the one the capture records. Name another with `--family`, which a capture that records none
needs. `--roost` lets the roost's own families load beside tyto's. A capture is made with [capture.md][roost: capture.md];
it is safe to serve once `tyto capture verify` exits 0 on it.

A replay changes nothing a client writes. To let a client's `PATCH` of a captured resource stick, pass
`--replay-writes=pin`: the value is stored as an operator pin and reads back as written until you clear it. A pin is
a stand-in, and the run's status lists it.

Point the tool under test at the first address, with an account of the file:

```
curl -sk -u admin:example-password-1 https://127.0.0.1:8443/redfish/v1/Systems
```

The certificate is made for the run, so a client must be told to trust it or to skip the check, as `-k` does here.

The controllers that tyto simulates answer a `HEAD` as they would a `GET` of the same path, faults that match `GET`
included, without the body. That is a stand-in: no capture has shown how a BMC answers a `HEAD`.

## Model a machine from a roost

A replay answers as the capture did and never moves. A **platform tree** of a roost models the machine behind the
controller: its power, boot progress, firmware levels and controllers move as the tree states, and the operator can
press its buttons. Name the tree with `--platform`:

```
tyto serve --roost testing/roost --platform boot --accounts accounts
```

The tree's set names the capture it is served from, so `--platform` alone serves the tree's own capture. Add
`--replay DIR` to model another capture on the tree. The capture must fit the tree, and `serve` refuses one that does
not, with exit 4; [roost.md][roost: roost.md] says what a tree requires of it. One thing is not refused but shown otherwise than
captured: where the capture has a switch out, or its link at no lanes, and a link [behind
it](operator.md#a-switch-takes-what-is-behind-it) up, the node starts with that link at 0, and has it at the captured width once
the switch is mended.

A modelled node serves the same Redfish surface, with the machine's state bound into the answers, and IPMI over LAN
where its platform states it. A client that powers the system off sees it go off, after the delay the model gives. The
operator API gains the machine's acts, the controllers' resets and lockdown, and snapshot and restore. A model is not
served with `--replay-writes=pin`.

What a client may change beyond the machine's power and boot is what the tree's sets switch on
([capabilities.md][roost: capabilities.md]): firmware updates, staged BIOS settings, writes that do machine acts,
event subscriptions and the event stream, a replaced certificate, the certificates of a collection and attested parts.
A client may also write the account policy and the session timeout ([operator.md](operator.md#accounts-and-sessions)).

### Secure Boot

A tree shows Secure Boot by three things: the choice of a part that `SecureBootEnable` sets, with the resets that it waits
for; the `certificates` of the databases, the platform key's with a choice of its own; and `stated` rows that show both in
words. The invented card of the test roost has them, and its scenario `secure-boot` is what a client sends:

```
tyto serve --roost testing/roost --platform card --accounts accounts
```

The card's `SecureBootCurrentBoot` reads `Enabled` once both choices are in effect, and `Disabled` without a platform key,
whatever a client enabled. That is all that the certificates do. tyto checks no signature, no date and no chain by them, and
starts an unsigned image as it does a signed one. The computer's virtual machine or program is not given them: its firmware
starts what it finds, with Secure Boot shown as enabled or not.

## Serve a scenario's start

A scenario names where its machine starts. `--scenario` serves a node there, so a tool under test meets the level a
scenario would have begun on:

```
tyto serve --roost testing/roost --scenario relevel-fresh --machine levels --accounts accounts
```

The machine is the one the scenario applies to (its `needs` and `roles`); `--machine` names it, and may be left out
when the scenario applies to one machine only. Applying here is `needs` and `roles` alone: the scenario's `require` is
not judged, so a machine the harness would pass over for its `require` still counts. The bundle is the machine's own
entry in the scenario's `machines`, else
the scenario's `start`, else the tree's only bundle. The node serves that bundle's own capture of the machine, as
`--platform` and `--bundle` would. A scenario's steps are not run, but its `schedule` is: the node is loaded with it
before it is announced, so an
`after: 0s` entry has been made when a client first connects, and the others fall due on the node clock (wall time,
unless you advance or rescale it). Every node of `--count` has it. A node that refuses an entry ends the start with
exit 4. The flag excludes `--replay`, `--platform`, `--bundle`
and `--family`, and `--machine` needs `--scenario`. `serve` refuses, with exit 2, a scenario the roost lacks, a machine it
does not apply to, several machines and none named, and a tree of several bundles that the scenario gives no start; and,
with exit 4, a scenario that does not read and a start its tree lacks. The node takes the `level` act as a node served
with `--platform` does: it moves to the new bundle's own capture. A machine with no tree has no such act.

## Run a program as the host's software

`--host-program FILE` has a modelled node run a program of yours as the software of the computer's host, from boot complete until
the host goes down. [host-program.md](host-program.md) has the rules. It excludes a `--vm` file that gives `qemu`; with
`--emulate`, whose file then gives `emulator` alone, it runs beside the emulated controller.

## Run the host in a virtual machine

[host-vm.md](host-vm.md) is the walk-through; this is the reference.

By default the computer a modelled node's BMC powers boots by the machine's own timers: its POST, its OS and its answers
to a graceful shutdown are the platform's figures, and no guest is there. `--vm FILE` has the node run that computer's host
as a virtual machine, a process of QEMU that the node starts when the computer is powered on and ends when it is powered
off, so that a tool under test powers on, resets and shuts down something that boots. The computer's power, its
POST and its boot progress are still the machine's: the guest is what the OS answers with, and what it does of its own
accord (turn itself off, reset) the machine takes as the computer's own act.

The guest's console is the computer's console: what the guest writes, firmware included, is what serial over LAN and the
operator's console read, and what a client types goes to the guest. The machine holds the last 64 KiB of the output. Of
what is typed, no more than 4 KiB waits for a guest that does not read it: what is typed past that is lost, though the client
is told that it was taken, as a serial port loses what its host has no room for. A power loss or reset drops what the guest
has not read, so none of it is typed at the next boot. The operator's `machine-console-write` is refused with 409, and
`machine-console` has nothing to give, as the guest reads what is typed itself.

The console of a PC is the guest's first serial port, `ttyS0`, unless the platform's host states `consolePort: ttyS1` (see
[hardware.yaml][roost: roost.md#hardwareyaml]). The guest has both, and the other leads nowhere. An operating system
has to have its console on that port (`console=ttyS1` on a Linux kernel's command line), or serial over LAN shows the
firmware's text alone. [An Arm computer](host-vm.md#an-arm-computer) has it on `ttyAMA0`.

The POST walks its states by the node's clock up to the last one before boot complete, and waits there: the boot is
complete when the guest's firmware hands over to a boot entry that is a disk, a network or a medium. A firmware that reports
no bootable entry, or that starts its own shell, leaves the host at the platform's no-boot state where it names one, until
you pick an entry there that it hands over to; a setup or boot menu is neither. A guest that resets begins the POST again. The
`post-hang` fault stops the guest while it stands, at the state it names or at the handover if that is sooner. Clearing it, or
moving it to a state that the POST has passed, lets the guest go on and the boot complete.

A boot order that you write is given to the guest's firmware at its next boot, and one that the guest writes is shown once it
reboots or goes off. An entry stands for a boot option by the device that its path names. The entry that an operating system
makes for itself at its installation names a partition and a file, and so no device: it is no disk's. A written order that
starts with a disk puts the disk's own entry, and the others it names, ahead of the operating system's, and an order in which
the operating system's entry comes first is shown by the devices that follow it. A boot override changes no order: it is the
firmware's next boot (`BootNext`) of each boot that it is for, in place of one that the guest asked for itself.

A host that is killed while its firmware rearranges a full variable store can leave one that neither the firmware nor the node can
read. The guest then stops before its first console output, and the next start of the node is refused for its variables. Remove
`vars.fd` from the node's directory and start again: the node makes a new one from the template. The boot entries that the guest
made, and its other variables, go with the old file; its disks do not.

```
$ cat vm.yaml
qemu: /opt/qemu/bin/qemu-system-x86_64
directory: vms
$ tyto serve --roost testing/roost --platform boot --accounts accounts --vm vm.yaml
```

The file is YAML, and an unknown key is refused:

| key | |
| --- | --- |
| `qemu` | the program: a path, or a name looked up on the path of programs; required. A script may stand in for it if it ends in `exec` of the program: on Linux a tyto that is killed takes its own child with it and no process under that, so a script that runs the program as a command would leave it running. A script that ends before the program ends it, and the host is lost |
| `architecture` | the host's: `x86-64`, which is meant where it is left out, or `aarch64`, [an Arm computer](host-vm.md#an-arm-computer), whose program is another |
| `code` and `vars` | the firmware's code image and its variables' template, both or neither; by default `../share/qemu/edk2-x86_64-code.fd` and `../share/qemu/edk2-i386-vars.fd` beside the program, and `edk2-aarch64-code.fd` and `edk2-aarch64-vars.fd` there for `aarch64` |
| `memory` | MiB of memory, 2048 by default |
| `processors` | how many, 2 by default |
| `disk` | MiB of each disk file the node makes, 1024 by default; at most 1048576 |
| `accelerator` | `kvm` or `tcg`, which is software emulation and slower; left out, the program takes KVM on Linux, or HVF on macOS, where it can, and `tcg` where it cannot. With `kvm` it never falls back: the start is refused where you cannot open `/dev/kvm` for reading and writing, or where `architecture` is not the computer's own |
| `directory` | where the node keeps its files; required |
| `network` | where the first network card leads, a mapping ([below](#the-guests-network)); left out, nowhere |
| `cards` | where each network card leads and its speed, a mapping in place of `network` ([below](#each-card-of-its-own)) |
| `unlisted-cards` | network cards that Redfish shows nothing of, a list ([below](#cards-that-redfish-does-not-show)) |
| `slots` | what is in the guest's PCIe slots, a mapping by number ([below](#the-guests-pcie-slots)); left out, there is no slot |
| `virtio-console` | the path of the unix socket at which another program listens for a console more of the guest ([below](#a-console-more)); left out, there is none |
| `virtio-ports` | virtio serial ports of the guest, a list, each with another program at its other end ([below](#ports-for-other-programs)); left out, there is none |
| `orders` | the path of the unix socket at which another program has orders for the computer ([below](#orders-from-another-program)); left out, there is none |
| `state-port` | `true` for a port on which the guest reads the state of its machine ([below](#the-state-of-the-machine-in-the-guest)); left out, there is none |
| `pci-layout` | `true` to show the guest the PCI layout that the platform tree has for the computer ([below](#the-pci-layout-in-the-guest)); left out, it has its own devices alone |

A relative path in the file is the file's own directory's, a program named without a directory excepted. Node *i* of
`--count` uses `directory/node-i`, made if it is not there, with mode 0700 and locked while the node runs: a second node,
or a second tyto, on the same directory refuses to start. It holds `vars.fd`, which the node copies from the template the
first time and writes the guest's boot into, and the guest's disks, `disk0.raw`, `disk1.raw` and so on
([below](#the-guests-identity-and-disks)). The node proves the settings before it listens, by running the program once as it
will run the host and ending it, and refuses the start, with exit 2 and the step named, when the program, the firmware, the
variables or the directory is unusable or the program does not start.

The program runs in QEMU's seccomp sandbox, with spawning, raising privileges, setting resources and the obsolete system
calls denied. Only Linux has it: on macOS and the BSDs, or with a QEMU built without seccomp, `--no-sandbox` runs the program
outside it, and nothing then filters the program's system calls. Elsewhere than Linux, a node with `--vm` and without
`--no-sandbox` refuses the start with exit 2, naming the flag, and `--no-sandbox` without `--vm` or `--emulate` is a usage
error. The flag is one for every QEMU the node runs, the host's and an emulated controller's.

Where the kernel does not end a child with its parent, which is every system but Linux, each QEMU is run under a small
reaper, the `tyto` binary run again beside the program, which leads the process group of the two. When the node itself ends,
by a crash or a signal it does not take too, the reaper kills the whole group. A node that ends a program kills the group
itself, and returns only once the program is gone. So a reaper that is killed or stopped from outside while the node runs does
no harm until the node ends without ending the program, which then runs on. On Linux the kernel ends the program with the node,
but not what the program has started, which the sandbox keeps it from.

Only a modelled node whose BMC powers a computer that has a host can run it: `--vm` with `--replay` alone is refused, as
is a platform whose computer has no POST. A host of a node that was powered on when it started is running when the node is
announced. The program and the guest end when the node does, whichever way it ends. A host that vanishes without the
node's say (the program killed from outside, or crashing) is a power loss to the computer: it turns off, and `failures`
lists it with kind `host` and the computer's id, a marker the log names too. The operator's `snapshot` and `restore`
answer 409 while the computer is on or changing its power, and a restore does for a snapshot that holds it so: a process is
no part of a snapshot. A graceful restart asks the guest to shut down, and powers the computer on again only if the guest is
off within five minutes by the node's clock. A move to another level, by the operator or by a firmware update, leaves the guest
running.

The guest's RTC and the clock of the node's controllers are one clock. The program starts, and starts again at each power-on
and DC cycle, with its RTC at the node's time plus the offset the machine holds for the computer, which is none at first;
so a guest's clock reads what Redfish and IPMI show. A guest that sets its RTC sets the offset: the controllers' times follow
it from then on, on Redfish, IPMI and the logs, while what they have dated already keeps its date. A controller whose NTP is on
tells the node's time whatever the RTC, and a time that a client set keeps its distance from the RTC's. The offset is part of
the machine, so it outlives power off, AC loss, a snapshot and a move to another level. A change of
under two seconds from the offset held is no set.
The node's clock is the RTC's reference and runs at the real rate, so the operator's `clock-advance` and `clock-scale` are refused
with 409 on a node that runs a host, as are a schedule entry or scenario that would make either; the clock a test of tyto itself
drives is another matter.

### The guest's identity and disks

The guest reads its identity from the machine, not from the settings: the manufacturer, model, serial number, UUID and
SKU of the ComputerSystem the node serves for that computer, and the manufacturer, serial number and asset tag of the first
chassis it links, as its firmware's system and chassis tables, so a tool that reads the guest's DMI data and one that
reads Redfish see the same. With [`setup`](cloud-init.md) the asset tag alone may differ: the guest always has `OpenStack
Compute`, whatever a client writes. Each replica of `--count` has the identity its own tree serves. A value the machine does
not show, or that a table cannot carry (longer than 64 characters, or not printable ASCII), is left to the program's
default and never made up, and a UUID that is not in the 8-4-4-4-12 form is left out.

The program makes these tables as it starts, so the guest goes on with the ones it has until it has a new process. The node
reads the values again at each power-on, and at each reset that a client, the operator or the machine makes: where one is
another by then, the reset ends the program and starts it, in place of asking it to reset the guest. So an asset tag or serial
number that a client writes, the serial number of a chassis that `machine-replace` puts in, a serial number or UUID that
[`machine-identity`](operator.md#change-the-numbers-of-the-hardware) gives, and what a restored snapshot or a
move to another bundle brings are there from that boot on. A value that a table cannot carry is left out then too, and stops
nothing. Where the reset itself makes firmware active, and that moves the node to a bundle that shows another identity, the
guest of that boot can still have the old one, as the node moves only once the reset is made: it gets the new one at the next
reset that is ordered, or power-on. A reboot by the guest's own OS keeps the process, and so the old values, unless the boot has
a request or an order to be given. A pin is a change of the Redfish answer alone and is not shown to the guest. With an
[emulated BMC](emulate.md) a tag that a client writes is its firmware's, and does not reach the guest.

The guest has one NVMe disk for each Drive of that system's Storage resources that the served tree holds, in the order
of the links, each with the drive's serial number. A drive whose `Status.State` is `Absent` is none, and so is one the
tree has no resource for. A SimpleStorage resource is not read: it lists devices inline and has no Drive to take a
serial from. A model that lists no drives, not even absent ones, gives the guest the disk that `install` in the
platform's hardware file names, if that part is a `disk`, with the part's name as its serial, and without one no disk.
At most 64 are held; a computer with more refuses the start (exit 2), and so does one that lists more than 1024 Storage
resources, or more than 1024 drives in all of them, empty bays included. The disks are read when the node starts: a move
to another level, or a firmware update, leaves the guest as it was opened.

NVMe serials are at most 20 characters. A longer one is cut to its last 20 characters, and a drive that shows no serial,
or one that an earlier disk shows, or one that is not printable ASCII, is `disk` and its place in the list (`disk1`
for the second). The node's directory holds the disks as `disk0.raw`, `disk1.raw` and so on, by place in the list, a
sparse file of `disk` MiB made the first time the node opens. What the guest discards, formats or writes zeros over takes
no room in it, where the file system can give it back. A file that is there is the disk as it is: never
truncated, grown or replaced, so what the guest wrote stays through a power cycle, a kill and a new tyto, and an image
put at `disk0.raw` before the first start is what the first disk holds, and what the guest boots if the machine has a
drive at all. The files go by place in the list, not by drive, so give the node a new directory when the machine's
drives change. A `disk.raw` left by an earlier tyto is no longer attached, and is not touched.

### The guest's network

The guest has one network card, virtio unless [`cards`](#each-card-of-its-own) gives it another model, for each
EthernetInterface of the system that the served tree holds, in the order of the collection, at the PCI addresses `0x10.0` to
`0x10.7`. A card's address is the interface's `MACAddress`, or else its `PermanentMACAddress`; an interface that is `Absent`,
or has no unicast address of its own, or repeats one that an earlier has, is no card, and each replica of `--count` has the
addresses its own tree serves. Where a row of the platform gives the address to a part, the card has that of the part in the
machine as QEMU starts. After a [`machine-replace`](operator.md#a-new-part-has-its-own-numbers), or a
[`machine-identity`](operator.md#change-the-numbers-of-the-hardware), which reaches an address with no such row too, the guest that
runs keeps the old one. It has the new one from its next power-on or reset that a client, the operator or the machine makes, as
with its [identity](#the-guests-identity-and-disks): such a reset ends QEMU and starts it again. The boot entries of the card are
then at the new address, in their order. A reboot by the guest's own OS keeps the old one, unless the boot has a request or an
order to be given. A machine that shows no card has one, with the address `52:54:00:12:34:55` plus the node's number. At most eight cards are
given: the rest are listed among the run's divergences, as `host-boot`, with the words "network cards with no room", for as long
as the guest lives.

The boot options of the system stand for the cards in order: the first network option for the first card, the second for the
second, and so for the options of an HTTP boot. A request for `Pxe` or `UefiHttp` is of the first card.

Each card leads nowhere unless the file's `network` mapping says where the first one does. Left out, none does: a guest
that boots by network finds no server. The mapping holds either `tap` or the others, and is refused with exit 2 if it does not
read:

| key | |
| --- | --- |
| `tap` | the name of a tap that you made for the node's user, with no script (`ip tuntap add dev NAME mode tap user USER`), which the first card is on; `%n` stands for the node's number, and more than one node needs it. A tap that is not there or cannot be opened ends the start with exit 2, naming it; the other cards lead nowhere. Taps are for Linux |
| `tftp` | a directory, relative to the file's own, that the program's own network serves by TFTP; this and the keys below put the first card on that network, which is unrestricted but for a cloud's metadata address: it reaches what the machine reaches |
| `bootfile` | the name of the file in `tftp` that a network boot is told to fetch; needs `tftp` |
| `http` | an `http` or `https` address, with no login and of at most 1024 characters, that an HTTP boot fetches: the boot entry that the node makes for an HTTP boot holds it |
| `metadata` | what the guest finds at `169.254.169.254`, a cloud's metadata address. Left out, nothing answers there. `open` lets the guest reach what the machine reaches there; `unix:` and the path of a socket, relative to the file's directory, with `%n` for the node's number, or a host and port, lead port 80 of the address to a service of yours, with a connection for each of the guest's |
| `setup` | a directory of seeds, relative to the file's own, with which cloud-init sets the guest up at its first boot ([the guide](cloud-init.md)); not with `metadata`, and for one card |

A QEMU that cannot lead that address to a socket runs without `metadata` and `setup` as before, and the log says that the address is open.
With `setup`, or a service in `metadata`, the start is then refused with exit 2.

`network: {}` is the program's own network alone, with outside access. An address of the machine that runs the node is reached
from the guest as `10.0.2.2`.

#### Each card of its own

`cards`, in place of `network`, says it of any card, by the `Id` of the card's EthernetInterface, which is the port that
`machine-cable` takes too. A program that cables many machines writes one entry for each end of a cable:

```yaml
qemu: /opt/qemu/bin/qemu-system-x86_64
directory: vms
cards:
  NIC.1: {socket: /run/site/n1-nic1, peer: /run/site/sw1-port1, speed: 25000}
  NIC.2: {socket: /run/site/n1-nic2, peer: /run/site/sw2-port1, speed: 25000}
  NIC.3: {outside: true}
```

| key | |
| --- | --- |
| `socket` and `peer` | the two ends of a cable, both given: the unix datagram socket that this card has, which the node's program makes, and the one of the card at the other end, whose file has the two the other way round. Each Ethernet frame is one datagram. The other end need not be there: what is sent then is lost, and it may come and go. The directory of `socket` has to be there, a socket that an earlier run left in its place is replaced, and anything else in its place, a socket that a program still has open too, ends the start with exit 2 |
| `tap`, `tftp`, `bootfile`, `http`, `metadata`, `setup` | as in `network` |
| `outside` | `true` for the program's own network alone, as `network: {}` is |
| `speed` | the speed in Mb/s that the guest reads of the card, with full duplex. It is what the card says and slows nothing; Redfish shows its own. Left out, the guest reads none |
| `model` | `virtio`, which is meant where it is left out, or `e1000e`, QEMU's Intel 82574L, whose interface Linux has on the PCI device itself, and whose driver the guest needs. It is at the same PCI address and has the same MAC, and the firmware of QEMU 11.1 boots from it by network and by HTTP as from a virtio card, but for [an Arm computer's](host-vm.md#an-arm-computer). It shows 1000 Mb/s, and its `speed` can be no other |

An entry that says nowhere to lead, as `{speed: 25000}`, leaves the card leading nowhere, and so does a card with no entry. A
path may be relative to the file's directory, may have `%n` for the node's number, which more than one node needs in `socket`,
and is at most as long as a unix socket's name may be, 107 bytes on Linux. Refused with exit 2 are an entry that mixes
`socket`, `tap` and the user network, a tap or `socket` that two cards have, however its path is written, a `model` of any
other name, and an `Id` that is empty or that no card has. The card that a machine without an EthernetInterface has cannot be
named.

The sockets carry frames and no state of the link, which each node is told: that a cable is pulled by `machine-cable`, and that
the other end has no power by `machine-link` or `machine-links`, so that neither undoes the other. An HTTP
boot of a card has the address of the card's own entry.

#### Cards that Redfish does not show

`unlisted-cards` gives the guest cards that the machine has no EthernetInterface for, as one that a management card shows to the
computer that it is in:

```yaml
unlisted-cards:
  - {mac: "02:00:5e:00:20:01", socket: run/%n.net, peer: run/%n.net-peer}
```

Each is virtio and one end of a cable, with `socket` and `peer` as [above](#each-card-of-its-own), and all three keys are
required. They come at the PCI functions after those of the machine's cards, none of which moves, and with these they are at
most eight: a file that gives more than there is room for is refused with exit 2, as is one that gives a card the `mac` of
another card of the guest. With `--count` each node's card has the same `mac`. No act of the operator is of such a card, no boot
option stands for it, and nothing that a client reads names it. The guest's firmware tries to boot from it as from any card,
after the others. The `mac` of a card that is put in later, as a part of the machine, is not compared with it.

### The guest's PCIe slots

`slots` puts a PCI device that another program serves by vfio-user into a slot of the guest, whose own driver then finds it:

```yaml
qemu: /opt/qemu/bin/qemu-system-x86_64
directory: vms
slots:
  1: {vfio-user: run/card}
  2: {vfio-user: run/card-%n}
  3: {vfio-user: run/nic, functions: {count: 16, vfio-user: run/nic.vf%f}}
```

The key is the slot's number, 1 to 8, and `vfio-user` the path of the unix socket at which that program listens. The path follows
the rules of a card's `socket`: relative to the file's directory, `%n` for the node's number, which more than one node needs, at
most 107 bytes, and no two devices with one socket, a card's included. A mapping that breaks them is refused with exit 2. Slots
are for Linux, and need a QEMU that has `vfio-user-pci`, which the start checks. `functions` gives the device
[virtual functions](#virtual-functions), `part` has it follow [a part of the machine](#a-slot-with-a-part), and `control` has it
be [told which part it is](#a-device-that-is-told-which-part-it-is).

- **The port.** Each slot given is a PCIe root port, of 32 GT/s and 16 lanes, with the slot's number, at PCI `0x8.0` for slot 1 to
  `0xf.0` for slot 8; the device is alone on the bus behind it, with its virtual functions. No other device moves for it. A slot
  not given has no port.
- **The guest's memory** is shared with every such program, which reads and writes it by itself.
- **When it connects.** The node connects each time that it starts QEMU for the host: at a power-on, at the end of a power cycle,
  and at a reset that gives the boot a target, a new boot order or the like. QEMU's end, as at a power-off, closes the connection.
  So the other program has to take a new connection after the last has ended, and can take the two for the device's power. Any
  other reset keeps the connection, and the device is told of it. The run of QEMU that proves the settings before the node listens
  does not connect, and a boot that finds nothing to boot has no slots, as it has no disks.
- **Nobody listens.** tyto and the other program may start in either order, but at a power-on the program has to be there. If it
  is not, the host does not start, which is a loss as of any host that ends unbidden: the computer turns off, and `failures` lists
  it. The slot is named among the run's divergences, as `host-boot`, with the words "slot 1 with no program at its socket", until
  the next start, and the log names the path as the cause of the loss. The node looks without connecting.
- **The program ends while the guest runs.** The guest runs on with a device whose reads and writes fail, as if it had gone dead
  in its slot. It stays so until QEMU starts again: a program that has come back is not connected to before the next power-on, and
  no divergence says so. To have the device back at once, `machine-reseat` the [part](#a-slot-with-a-part) of the slot; a guest
  that does not let go of the dead device then has the new one from its next reset on. Without a part power the computer off and
  on, as a reset keeps the connection. A card that serves two computers is gone from both, so do it for each: reseat the card in
  the one, and power the other off and on. A reset of such a guest may end QEMU (11.1 does), which is a loss of the host as above,
  with the slot named the same way. A program that ends in the middle of a request can end QEMU too. The project's QEMU runs on
  through both from release `11.2.0-sineferro-4` on.
- **The program is stopped, but not dead.** Its socket is still there, so no slot is named. At a power-on QEMU gives up on a
  program that takes the connection and does not answer after 5 seconds of its own, and the host is lost. Under a guest that runs,
  each access of the guest to the device waits 5 seconds in QEMU, in 11.1 and in 11.2. A reset then does not come to an end in the
  10 seconds that the node gives QEMU to answer, and the host is lost: the computer turns off. If the program goes on and answers
  late, the device goes on too with the project's QEMU from release `11.2.0-sineferro-4` on, and a network card's driver makes its
  interface anew. With an older one the device is dead as above.

#### A slot with a part

tyto's machine may have a part for the card that the slot holds. Without more the two know nothing of each other: pull the part,
and the guest still has the card. `part` names it, as the platform's `hardware.yaml` does:

```yaml
slots:
  1: {part: card1, vfio-user: run/card}
```

The device is then in the guest for as long as the part works: it and all that carries it are in, it has power, no interrupted
flash left it dark, and its link is up where it has one. A part that the machine does not have is refused with exit 2. Several
slots may name one part, whose card then has [a device in each](#slots-with-one-part).

- **It goes once the guest lets go of it.** Any act or fault that takes the part out, its power or its link has the guest asked for
  the device by ACPI, as for an orderly removal. The device works until the guest's operating system has let go of it, which takes
  Linux some milliseconds where no driver has it, and as long as the driver takes where one has. Then the connection to the other
  program ends. A card that is pulled from a running server gives the guest no such time: its driver finds the device gone. No act
  on the machine waits for the guest.
- **A guest that does not let go** has the device still, and it works: a firmware, an operating system without ACPI hot plug, or a
  guest that is stopped. It is asked again each 5 seconds, so an operating system that was only starting lets go some seconds after
  it is up. Any reset, the guest's own too, and a power-off end it.
- **It comes back** with the part, by a new connection, which the other program can take for the card's power as at a power-on. A
  `machine-reseat` or `machine-replace` of a part that is in takes the old device out and puts a new one in, once the guest has
  let go of the old one. So does a reset of the host that cuts the part's power for a moment.
- **At a start** of the host a part that does not work has an empty port, and nobody need listen at its socket.
- **Where the guest differs** from the machine, a divergence says so, as `host-boot`, until it is over:

  | words | what is so |
  |---|---|
  | slot 1 with no program at its socket | the part is back and nobody listens. The host runs on, and the node looks again each 5 seconds |
  | slot 1 with its old device still, as the guest has not let go of it | the part has gone, back or not, and the guest was asked again after 5 seconds |
  | slot 1 with a device that the program of the host did not take | QEMU refused it, or the other program did not answer in 5 seconds: the log has what QEMU said. The next try is when the part has gone and come back, or at the next start |
  | slot 1 without its device, as the guest let go of it | someone turned the slot off in the guest. The device is back as above |
  | slot 1 without its device until the host's next start, as it has virtual functions | see below |

- **The other program is stopped, but not dead.** QEMU waits 5 seconds for it as the guest lets go of the device, and 5 more as it
  is given the new one, which it then does not take. Where the guest's driver talks to the device meanwhile, each access waits as
  long, and the host may be lost, as with a slot without a part. While QEMU waits it takes no other command: a reset, a press of
  the power button, and a change of the virtual media or the cables wait too, and so does what is asked after them. A forced
  power-off alone does not.
- **Virtual functions** go with the device. But QEMU keeps their connections until it ends, and cannot be given them again. So the
  device is back when QEMU next starts for the host, as at a power cycle. Turn the computer off before you take such a card out.
- **The link.** The guest reads the width and the speed that the other program's device tells, at the device and at the port, and
  not the width that the part has in the machine: QEMU has no way to be told it. A width of 0, by `machine-link` or a bad seat, is
  a part without a device, and so is one [behind a switch that is out](operator.md#a-switch-takes-what-is-behind-it). The empty
  port still reads as trained at the best that it can be.
- **Memory.** The firmware leaves room in a port that is empty as the guest starts. A 32-bit memory region of 16 MiB found none
  there once the device came, where one of 1 MiB did, and 64-bit prefetchable ones of 4 GiB.
- **With `pci-layout`** the functions of the layout that have the same `part`, or one that it carries by `board`, and what is
  below them, are not shown, as the slot has the device. The ports of the layout above them stay, with nothing behind them. The
  `divergences` count what is left out.

#### Slots with one part

A card may show a computer more than one device: a network port, and another function by which its management is reached. Give
each a slot of its own, and all of them the `part`:

```yaml
slots:
  1: {part: card1, vfio-user: run/card, control: run/card.control}
  2: {part: card1, vfio-user: run/card.management}
```

- **They go out together.** The guest is asked for each of them, and has each until it has let go of that one.
- **They come in together**, in the order of the slots, once the guest has let go of all of them and a program listens at the
  socket of each. Until then all are out, and each slot has its word among the divergences: the one that is waited for its own,
  as above, and any other "slot 2 without its device, as it comes with that of slot 1".
- **One of them at most has `control`**, and speaks for all: the program is told once, before the first connection. Two are
  refused with exit 2. With `control` a program that is missing at any of the sockets keeps no host from starting, but the host
  has none of the devices then. Without it the host does not start.
- **One with virtual functions** keeps the others out with it, until QEMU next starts for the host.
- **A device that QEMU refuses** keeps none of the others out, and its slot says so. A program that ends while the guest runs
  leaves each device that it served as in any slot.

#### A device that is told which part it is

A device that another program serves has a serial number and addresses of that program's own. The machine has others for the part:
Redfish and IPMI show those, and `machine-replace` [gives the part new ones](operator.md#a-new-part-has-its-own-numbers), or
`machine-identity` [other ones](operator.md#change-the-numbers-of-the-hardware). With
`control` the node tells the program, before each connection, which part its device is, so that the guest finds the card that the
BMC shows:

```yaml
slots:
  1: {part: card1, vfio-user: run/card-%n, control: run/card-%n.control}
```

`control` is the path of a second unix socket of the same program, with the rules of `vfio-user`: `%n` in it, at most 107 bytes,
and no other device's. It needs `part`, as the numbers are a part's, and takes no `%f`: a device with virtual functions has one
control socket for all of them, and so has a part with several slots. Another mapping is refused with exit 2. Without the key
nobody is told anything.

**The call**, for whoever writes such a program (cuckoo is one): HTTP/1.1 over that socket, in a connection of
its own.

```
POST /v0/card/identity
Content-Type: application/json

{"serialNumber":"SYN-NIC-0002","partNumber":"NIC-100","mac":"02:00:5e:00:30:01",
 "guid":"02:00:5e:03:00:00:30:01","nodeGuid":"02:00:5e:03:00:00:30:00"}
```

`mac` and `guid` are those of the part's first port, by the ports' names in the roost, in lower case with colons: a card's others
follow from them. The GUID is that of the port whose MAC address is told, and is told only where the machine has one for that
port: else the device keeps its own, beside the new MAC address. `nodeGuid` is the card's own GUID, which an InfiniBand driver
shows as `node_guid`. Any member may be left out, and what is left out stays as the program has it: `{}` changes nothing, and is
sent for a part without numbers. The status alone decides:

| status | what it says | what the node does |
|---|---|---|
| 204 | the device is that part from now on, or was already | connects |
| 409 | a machine is connected to the device, which is another part so far: nobody changes a card that is in use | tries again after half a second |
| 422 | the device has no place for a member, as a GPU has none for a MAC address; nothing was changed | sends each member alone, the serial number first |
| any other | the identity is not taken, and nothing was changed | leaves the slot empty, and tries again after 5 seconds |

- **After a 422** each member that is refused with 422 again is one that the device does not show, so that the guest reads nothing
  wrong, and the log names it. The serial number is not one of these: a device that has no place for it gets no connection.
- **Take the calls one after another**, in the order that they come. The connection to the device comes after the 204, never
  before it. The call is made before every connection, so nothing has to be kept over a new start of the program.
- **It is the identity and nothing else.** What the device keeps in its flash, its firmware, its settings and the faults that you
  gave it stay: the node says who the card is, and does not make it a new one.
- **A card with a computer of its own**, which runs whether the host does or not, may be one whose program answers 409 to new
  numbers for as long as that computer is on. Numbers that `machine-identity` or `machine-replace` gave then do not reach it: the
  node asks again until the 5 seconds of a start are up, and the host starts without the card. It is asked every half second from
  then on, and the card comes once its computer is off or the old numbers are given back.
- **What is told** is what the machine has of the part that the slot names, at that moment: `q:card1.serial`, `.part-number`,
  `.guid`, and `.mac.` and `.guid.` with a port, as the platform's rows bind them. The numbers of a part that it carries by
  `board`, or that carries it, are not taken: name the part that has them. Blanks at the ends are left out. A number is not sent
  where no row binds one, where it cannot be read, or where the text is no such number, as `N/A` or a group's address. None is
  made up: the device goes on with the one that it was told last, of the part before too, or with its own if it was told none.
- **When.** At each start of QEMU for the host, before it, and before a part that is back is put in. The run that proves the
  settings tells nobody. Another [bundle](operator.md#move-to-another-bundle) may show a number that the one before had no row
  for: the program is told it at the next connection. So a number that `machine-identity` changes reaches the device as the host
  next starts, and not before: until then the guest has the old one, and the BMC shows the new. If the card has a computer of its
  own, that start has the card let go by it and restarts it once. So change numbers while you set the machine up, before the first
  start. The part that `machine-replace` puts in is told at once, as the guest lets go of the old one. A restore needs the
  computer off, so the next power-on tells what was restored.
- **A program that is not there, or does not answer**, keeps no host from starting, unlike one without `control`: the slot is
  empty then, and the device comes later as that of a part that is back. All control sockets together have 5 seconds as the host
  starts, and what is asked of the computer meanwhile waits. A device with virtual functions cannot come later: it is out until
  QEMU next starts for the host.
- **While the slot is empty** a divergence says why, beside those above, and the log has what the program answered, the first 1
  KiB:

  | words | what is so |
  |---|---|
  | slot 1 without its device, as no program answers at its control socket | nobody listens there, or not in 5 seconds |
  | slot 1 without its device, as another connection has it still | 409: the old connection has not ended, or another machine has the device |
  | slot 1 without its device, as its program did not take the identity of the part | any other answer |

- **A network that knows the card by its address** has to follow. An InfiniBand fabric knows a port by its GUID, so a simulated
  one must name the GUID that the machine shows, and be told the new one after a swap, or be given the one that `machine-replace`
  states.

#### Virtual functions

A program that serves a device with SR-IOV has a socket for each function: the physical one's, which is the slot's `vfio-user`,
and one for each virtual function. `functions` says how many the guest's device has, `count`, and where they are served, a
`vfio-user` in which `%f` is the function's number, from 1. `%n` is the node's number there too. It needs a QEMU whose
`vfio-user-pci` can be a virtual function (`sriov-pf`): the project's does from release `11.1.3-sineferro-5` on. The start tries
it, and refuses another with exit 2.

- **The sockets.** The program has to have made all of them once the physical function's is there: make that one last. A `%f` is
  needed in the path where the count is more than 1, is refused in the slot's own path, and no two functions may come to one
  socket: with several nodes keep the two numbers apart, as in `run/nic-%n.vf%f`.
- **The directory** needs room for a socket of the start's own trial: the path of `node-N/vf.sock` in it is at most 107 bytes.
- **In the guest.** The device has the count as the most virtual functions that it can turn on, and none of them is there until
  the guest's driver turns them on, as by `sriov_numvfs`. The physical function is function 0 behind the slot's port, and virtual
  function 1 is at `00.1`, 7 at `00.7`, 8 at `01.0` and 127 at `0f.7`, all on the port's one bus: the port forwards ARI, so what
  is written as a device number is a part of the function's.
- **What the programs have to agree in.** QEMU makes the SR-IOV capability of the count, the numbers and the memory of the virtual
  functions given. It puts it where the physical function's program has its own, which may not be the first extended capability
  and needs 8 bytes free behind it, for ARI. All virtual functions have the vendor of the physical one, and one device number and
  memory of one size. QEMU ends where that is not so, which is a loss of the host, and the log has its reason.
- **Another count** takes a new start of QEMU: give it in the file, start the node again, and the guest has it from the next
  power-on. A reboot of the guest keeps what QEMU started with, and none is added while it runs.
- **Nobody listens** at the socket of a virtual function: the host does not start, as above, and the divergence has the number,
  "slot 3 with no program at the socket of its virtual function 9", or the first few of several, "slot 3 with no program at the
  sockets of 8 of its 16 virtual functions: 9, 10, 11 and 5 more". That is also what a count that is higher than the program
  serves looks like.
- **How many.** The devices of all slots of all nodes that `--count` runs have at most 128 functions together, each physical one
  counted, also that of a slot without virtual ones: one device with 127 virtual functions, or eight with 15 each. More are
  refused with exit 2, but where none is virtual, as with 17 nodes of eight plain slots, the run starts and the log warns of it.
  QEMU and a bus would take 255 virtual functions for each slot. But QEMU hands every function's program the guest's
  memory as open files over the socket, two at a time to each at a start. Linux counts those that no program has read yet for
  all of your processes together, and once they are more than 1024, the usual limit of open files, other programs of yours fail
  to send theirs, a desktop's windows first. 128 functions have 256 on the way at once. A program that hangs, and reads nothing
  for the 5 seconds that QEMU waits, leaves its own there, up to four of them for each start of the guest. If you run several
  tyto at once under one user, add their functions up. A program that serves a function has to receive what comes with each
  message and close what it does not use.
- **The log** has the first few only of the warning that QEMU has for each virtual function from the eighth on, that a slot "is
  not valid", which means nothing here.

The state of the device is the other program's. A `snapshot` of the node is refused while the host is on, with slots as without,
and one taken while it is off says nothing of the device. tyto never has QEMU save a machine that runs or load one, so no device
is handed a state from when it was another card. Whoever loads one with QEMU by hand has to tell the program first which part it
was then.

### The PCI layout, in the guest

With `pci-layout: true` the guest is shown the PCI functions of the computer as well, from the file that the platform tree has
under `pci/` for the computer at the node's bundle: its root buses, the ports and switches on them, and what is behind those.

```yaml
qemu: /opt/qemu/bin/qemu-system-x86_64
directory: vms
pci-layout: true
```

**An endpoint is a stand-in: it is present, and it does not work.** It has the vendor, device, class, subsystem, revision and link
of the layout, and no memory, no interrupt and nothing behind them. It is there for what reads the list of PCI devices and how
they hang together. An OS may load the driver that its numbers call for, which then finds no device to drive and fails; so may a
driver that a cluster installs because it saw the numbers.

- **The guest's own devices** stay where they are on bus 00, with the key as without: its disks, cards, slots and controllers. So
  a tool that counts network cards counts those that work and the stand-ins of the layout's too. The bus behind a slot's port can
  be another. The firmware numbers the buses behind the ports of bus 00 in the order of their device numbers, so those behind a
  port of the layout at a lower one than the slot's come first, and those at a higher one move nothing. With slot 1, which is at
  `0x08`, and ports of the layout at `00:02.0` and `00:14.0` that have endpoints behind them, the device in the slot is at
  `02:00.0`, and at `01:00.0` without the layout.
- **What is as in the layout.** The device and function number of all that is shown, and what it is behind; the number of a root
  bus of domain `0000`, where that has room; the numbers of a stand-in; and links, by the greatest speed and width that QEMU has
  and the layout's reaches.
- **What is not.** The guest has one PCI domain, `0000`, and [root buses of others](#root-buses-of-other-domains) have other
  numbers. The buses below a root are numbered by the guest's firmware. A bridge has the vendor, device and other numbers of
  QEMU's own port or switch. Each further root bus is a device on bus 00 too: the first sixteen from `0x19.0` to `0x1a.7`, and any
  after them from `0x06.0` to `0x07.7`. There is no slot number, no hotplug and no NUMA node.
- **Places on bus 00.** A function of the layout's bus 00 is shown where the guest has no device of its own at that device number.
  `0x00`, `0x1d`, `0x1e` and `0x1f` are never free. By the settings and the machine `0x08` to `0x0f` go to slots 1 to 8, each only
  where it is given; `0x10` to the network cards; `0x11` to `0x18` to the disks, eight at each; `0x1b` to the state port; and
  `0x1c` to a USB controller that a BMC run by `--emulate` can have. So another slot or disk can take a function of the layout out
  of the guest. The layout's own further roots take `0x19`, and with more than 8, 16 or 24 of them `0x1a`, `0x06` and `0x07`.
- **Ports beside a function 0 that is no port.** A guest looks for the other functions of a device only where it has a function 0.
  On bus 00 that is a stand-in as any other. On a further root bus QEMU takes ports alone, so an empty port stands there in its
  place, which the layout does not have: it takes a bus, and the `divergences` count it by words of its own, "PCI functions shown
  as an empty port, for the ports beside them: 2".
- **Links.** Where the layout says nothing of what a link can be, it is told as the least there is, 2.5 GT/s and one lane, or as
  what the link is where that is said. A stand-in whose link as it is is unsaid reads as trained at the best it can be, and one
  whose link is down as trained at the least, as QEMU has none that is down. A port reads the link of what is behind it, and one
  with nothing behind it, or a switch, as trained at the best it can be. A stand-in on bus 00 itself shows no link. A subsystem or
  a revision that is unsaid is 0.
- **Parts that are out.** A function of which the layout names the `part` is there while that part works, as [the device of a
  slot](#a-slot-with-a-part) is. Pull the part, or cut its power or its link, and the function is gone with all that is below
  it, by [the rule that the machine goes by](operator.md#a-switch-takes-what-is-behind-it), when QEMU is next started for the
  host: at a power-on, at the end of a power cycle, and at a reset that gives the boot a target or the like. Until then the
  guest keeps it. A function with no `part` is there while what it is behind is, so a layout made without the parts never
  changes. Where function 0 of a device is out, the whole device is, with what is below it, as a guest does not find the others
  without it. A part that a slot has is the slot's device alone.
- **A move to another level** leaves the layout as it was opened, though the [state port](#the-pci-address-of-a-part) tells the
  addresses of the new level's. A boot that finds nothing to boot has none.

What QEMU cannot show is left out with all that is below it, and the run's `divergences` list each reason as `host-boot`, with the
number of functions, as in "PCI functions left out, behind no port: 12":

| words | the functions |
| --- | --- |
| with an unsaid parent | that the layout has behind a bridge it does not know |
| behind no port | endpoints on a further root bus, or on the bus inside a switch |
| at a place on bus 00 that is not free | functions of bus 00 at a device number where the guest has a device of its own, or a further root |
| of storage or USB | endpoints of class `01` or `0c03`, whose drivers go by the class: the firmware's would wait for them at each boot |
| behind a port by another device number than 0 | among them many virtual functions |
| of a device whose function 0 is not shown | which no guest looks for, such as root ports beside a function 0 that the layout lacks, or that is storage on bus 00 |
| of a bridge that is no port, or below one | a bridge to conventional PCI by its programming interface, `01`; a semi-transparent bridge, of class `0609`; or one behind a port with no port behind itself |
| on a root bus with no room | on a root bus for which there are not enough numbers in a row left of the 256, or past the 32 further roots that a guest can have; those that keep their own number come first |

The start is refused with exit 2 where the platform tree has no layout for the computer at the bundle, where nothing of it can be
shown, and where QEMU lacks a device that it takes: `pcie-placeholder`, the stand-in, is in the project's build and not in QEMU's
own. The node runs the program twice to prove the settings, the second time with the layout.

A guest boots more slowly the more ports it has, as its firmware numbers them anew at each boot: with QEMU 11.1 under KVM one that
was up in 2 seconds took 4 with 20 ports, 11 with 80, 55 with 152 and 85 with 192. Those are of one layout each. The time depends
on the number of root buses and the shape of the tree too, so another layout with as many ports may take more or less: one with 41
ports and switches on 21 root buses added 2 or 3 seconds.

#### Root buses of other domains

On many servers each root port has a PCI domain of its own, often with its bus `00`. The guest has one domain, so there those
root buses are further ones of domain `0000`, and the `divergences` say how many, "PCI root buses shown at another address than
their own: 12".

- **Which.** Every root bus of another domain. Of domain `0000`, bus 00 where it has a port at device `00`, which is the place of
  the guest's own host bridge; and a root bus that would run into the next one's number, or into the buses that the slots and the
  ports of bus 00 take.
- **The number.** In the order of domain and bus, each takes the first bus number from which there is room for it and for a bus
  for each of its ports. They start at `09`, past the buses of eight slots, whether or not there are any, and past one more for
  each port that is shown on or below bus 00. A layout with the root buses `0001:00`, `0002:00` and `0002:80`, of two ports each,
  is shown as `0000:09`, `0000:0c` and `0000:0f`.
- **What a reader loses.** Every tool in the guest prints domain `0000`, and an address of the layout, such as `0002:80:00.0`,
  is not that of the guest. Do not look a device up by the address that it has on the real machine, nor tell by the domain which
  processor or root port it belongs to. Two functions are on one root bus in the guest where they are on one in the layout, and
  the device and function numbers on the way are the layout's, so that what is near what still reads right. To find a root bus
  again, count: where they all are moved and none is left out, `lspci -t` has them in the order of the layout.

A bus 00 with a host bridge at `00:00.0`, as a PC has, is the guest's bus 00, and what collides there is left out. It is not moved,
because on a further root bus only ports can be shown, and its endpoints would all be gone.

### A console more

The guest's console is a serial port, which serial over LAN and the operator have. `virtio-console` gives it one more, for another
program:

```yaml
virtio-console: run/%n.console
```

It is the path of a unix stream socket at which that program listens, with the rules of a card's `socket`: `%n` for the node's
number, which more than one node needs, and no other device's path. The guest's firmware and a boot loader that uses its
console, as GRUB does, write there too and read their keys there, on x86-64 and on aarch64. Linux has the console as
`/dev/hvc0`. A kernel with `console=hvc0` writes its messages there, and systemd starts a login on it then; without that enable
`serial-getty@hvc0.service` where you want one. What the guest writes comes over the socket as it is, and what the program
writes is typed at the console. None of it is part of serial over LAN, of the console that the operator reads, or of a snapshot.

The program may start after the guest and may come and go: QEMU, 9.2 or later, looks for it each second. What the guest writes
while nobody is there is lost, and so may be what it writes faster than the program reads. The run of QEMU that proves the
settings does not connect. The console is behind the controller at PCI `0x1b.0`, as the ports of the next section are.

### Ports for other programs

A program in the guest and one outside can have a line of their own, without a network: a virtio serial port, as guest agents
use. `virtio-ports` is a list of them:

```yaml
virtio-ports:
  - {name: org.example.agent.0, socket: run/%n.agent}
```

Linux has each as `/dev/virtio-ports/` and its `name` where udev runs, and else as the device in `/sys/class/virtio-ports` whose
`name` is that. A name is of 1 to 64 letters, digits and `._:+=@-`, and begins with a letter or a digit. No two ports have one,
and `tyto.state` is that of [the state port](#the-state-of-the-machine-in-the-guest). `socket` is the path of a unix stream
socket at which the other program listens, with the rules of `virtio-console`'s. There are at most 29, and any other list is
refused with exit 2.

As with `virtio-console`, the program may start after the guest and may come and go, QEMU looks for it each second, the run that
proves the settings does not connect, and what goes over the line is no part of a snapshot.

While nobody listens, a program of a Linux guest that writes to its port waits, as at a pipe that is full: what it had begun to
write arrives once the other program is there. One that opened the port with `O_NONBLOCK` gets `EAGAIN` in place of the wait,
and one that reads gets the end of the file, so an agent that reads tries again. A reset from outside may start QEMU anew, and
the program outside then sees its connection end and another come. (Linux 6.12, with the ports of QEMU 11.2.)

### Orders from another program

A device in a computer may do more than show itself: a management card can take the computer down, and have it start what the card
gives it. `orders` names a program that has such orders:

```yaml
orders: run/%n.orders
```

It is the path of a unix stream socket at which the program listens and answers HTTP, with the rules of a card's `socket`. The node
asks, and never the program:

| the node asks for | the program answers with |
|---|---|
| `GET /v0/computer/orders` | at once, `{"number": 7}`: the number of its last order, which the node does not carry out; with `"held": true` where the computer is to be held as things stand, which it does carry out |
| `GET /v0/computer/orders?after=7&wait=30s` | its last order, once that has another number than 7: `{"number": 8, "order": "boot", "arguments": "console=ttyS0"}`; or 204 once the wait is over |
| `GET /v0/computer/boot/kernel?number=8`, and `initramfs` | the file, of the boot with that number; 409 once there is another order |
| `POST /v0/card/power-cycle`, without a body, as the machine [loses its AC](#a-hold-is-the-programs) | 204, once whatever it held is let go of |

The node asks for the first from when the computer is first on until it has the answer, and then only as the AC went or came back.
`number` is a whole number from 0, which only tells one order from another: any other than the last is a new order. `arguments`
may be left out where there are none. `order` is one of these:

- **`hold`** ends the guest's process at once. The computer stays on, as the BMC sees it and goes on answering, and no guest
  runs until the program orders a `boot` or a `reset`. [The hold is the program's](#a-hold-is-the-programs).
- **`boot`** resets the computer, and its guest starts once from the kernel and the initramfs with `arguments` as its command
  line, on the same firmware, disks, cards and slots. Linux sees `initrd=initrd` before the arguments. An initramfs that is an
  empty file is none, and the guest starts without one. The guest's next reset, whoever asks for it, starts it from its disk as
  ever, in a new process of QEMU.
- **`reset`** resets the computer, as the BMC would.

The machine carries out the reset of the last two: it is counted, its POST runs again, and where the machine refuses it, as in the
middle of a power request, the order is over and the log says so. A boot override of the client is not used up by a `boot`, and
waits for the boot after it. A reset that a client asked for just before does not take the place of the order's: the guest goes
through both.

Each order takes the place of the one before it, also of a `boot` that still waits for its files or for the machine's reset. The
restore of a snapshot ends a `reset` or a `boot` that waits for the machine's reset; a `boot` whose files are still on their way
goes on.

A `boot` or a `reset` for a computer that is off is passed over, and is not kept: the computer's next start is from its disk.
That goes for a boot whose files are on their way, or whose reset is yet to come, as the power goes. A `hold` is of the next
start then.

A boot whose files do not come, or come cut short, has the node ask for the last order at once. If that is another it is carried
out; if it is the same, the files are asked for again after a second, and so on. So a program that has a newer order should cut
a file that is on its way. A boot with a file that is [too large](../bounds.md#a-hosts-virtual-machine), or with arguments that
are no command line, is over.

Arguments are no command line where they are longer than 4 KiB or have a control character in them, as a newline at the end.
Nobody tells the program of a boot that is over so: the node only asks, and says nothing back. What there is to see is a line in
the node's log, `orders: order 8: a boot with arguments that no kernel takes`, that the files were never asked for, and a
computer that was not reset. A guest that runs then runs on. A computer that was held stands without one until its next reset
or power cycle, as the order has ended the hold. Give a new number to the order that puts it right.

Where QEMU cannot start with the files, as with one of 2 GiB or more on x86-64, or the firmware refuses the kernel, as one that
is an empty file or none at all, or the kernel crashes before it writes anything, the computer stands without a guest: the disk
is not started in its place. The BMC has it on, with no system started. The program ordered a boot and holds nothing, so any
reset or power cycle starts the guest from its disk then, as after a boot with a file that is too large where the computer was
held. For that the node asks the firmware for its setup in such a boot, which the guest sees as the first bit of the EFI
variable `OsIndications`; it is taken back before the next. The firmware does not say that it started a kernel, so the BMC has
the system as started from the first line that the kernel or its system writes to the serial console, and as at the end of its
POST for as long as they write none. Give the guest much more `memory` than the initramfs is large: one of 1.9 GiB did not start
in 4 GiB, and did in 8.

The program need not be there: the node asks again each second, and carries out an order that it has not seen once the program
is back. It keeps the number that it had, so a program that is started again needs other numbers than before, larger or smaller.
An answer with a new number and no `order` is that of a program that has begun anew and has none yet. The log has a line that
begins `orders:` for each order, and one for what became of it where that is not what it says. Whoever can write to that
socket's place decides what the guest runs, so keep it in a directory of your own.

#### A hold is the program's

A held computer is held for the program, as a management card keeps the computer that it is in down while it loads it. Whoever
else acts on it changes nothing of that:

- **A reset** by a client, the operator or the machine is carried out as far as the BMC sees it, and no guest starts. The log
  says that the host is held still.
- **Power off and on**, and a DC cycle, leave it held, once it is on again.
- **A loss of the AC ends it**, as the device has its power from the machine: `machine-ac-loss` of the last feed, or an AC cycle.
  The computer starts from its disk when it is next on, and not before. Every order from before the loss is over. The node tells
  the program by `POST /v0/card/power-cycle`, also where the computer was off already. The whole card loses its power with that,
  for another computer that has it too. As the AC is back it asks for the last order, and makes the call once more if the program
  holds the computer again, for what it was asked for while there was no AC.
- **A program that does not answer that call** within 5 seconds, or is not there, keeps no hold here. If it says that it holds the
  computer once it answers again, it gets the call then. One that is stopped may carry out the first call as it goes on, when the
  computer may be on already.
- **A program that does not know the call**, and answers anything but 204, has its orders stand, a hold too. The log says so.
- **The program's `boot` or `reset`** ends the hold as the order comes, also where the computer is off, or the boot comes to
  nothing.
- **A program that goes away** holds on. When it is back with the number that it had, nothing has changed.
- **A program that has begun anew**, which answers with another number and no `order`, knows of no hold. The node has the
  machine reset the computer if that stands without a guest for the program's orders, and it starts from its disk.

If the program is gone for good, end the hold by hand. Be such a program for a moment, at the path that `orders` has for the
node, with a number that was never used:

```sh
python3 - run/1.orders <<'EOF'
import os, socket, sys, time
if os.path.exists(sys.argv[1]):
    os.remove(sys.argv[1])
s = socket.socket(socket.AF_UNIX)
s.bind(sys.argv[1])
s.listen()
c, _ = s.accept()
c.recv(4096)
body = b'{"number": %d}' % time.time_ns()
c.sendall(b"HTTP/1.1 200 OK\r\nContent-Length: %d\r\n\r\n%s" % (len(body), body))
c.close()
os.remove(sys.argv[1])
EOF
```

The node asks each second, so this ends at once, and the guest starts from its disk. Ending the node and starting it again does
the same, but for the state of the machine, which begins anew: a node knows of no hold until a program tells it.

### The state of the machine, in the guest

On a real server the operating system sees the machine that it runs on: a hot card, a link that has lost lanes, a part that is
gone. With `state-port: true` a program in the guest can read it, over a virtio-serial port that needs no network and no
controller that answers. The port is named `tyto.state`: Linux has it as `/dev/virtio-ports/tyto.state` where udev runs, and else
as the device in `/sys/class/virtio-ports` whose `name` is that. Its controller is a device of the guest's own at PCI `0x1b.0`; no
other device moves for it, and it is there for this setting, [`virtio-console`](#a-console-more) and
[`virtio-ports`](#ports-for-other-programs) alone.

What comes over it is lines, each one JSON object, in UTF-8:

```
{"format":1,"all":{"card1.power":"on","q:card1.temp0":"40.7"},"unreadable":{},"facts":{"card1.pci-address":"0000:41:00.0"}}
{"format":1,"set":{"q:card1.temp0":"41.2"}}
{"format":1,"set":{"card1.power":"off","q:card1.temp0":null},"unreadable":{"q:card1.temp0":"unpowered"}}
{"format":1,"set":{"f:card1.absent":""},"unreadable":{"q:card1.temp0":"absent"}}
```

- **`format`** is on every line and is 1. It becomes another number only where a program that reads this one would go
  wrong; pass over a member or a key that you do not know. It stands for the form of the lines and not for the keys,
  which are roost's and hold as [its format][roost: keys.md] does.
- **`all`** is the whole state, and is sent each time that the port is opened. **`set`** is what is another since the line
  before, with `null` for a key that is no more. A later `all`, with the `unreadable` and the `facts` beside it, takes the
  place of everything.
- **`unreadable`** has the keys that `all` would have if they could be read now, each with the word that the operator API has for
  why, its `validity`: `unpowered`, `absent`, `not-sampled` (no reading, as of one past the range of a number) or `failed`
  (of a firmware's version, where the image in the flash is found bad). Beside `all` it is the whole list, `{}` if there is none. After that it is what is another since the line before, with `null` for a key that can be
  read again or is no more, and is left out where nothing is; a line may have it with no `set`. A fault is never in it.
- **`facts`** has what the roost states of the machine and is no state of it: `card1.pci-address`, [the PCI address of a
  part](#the-pci-address-of-a-part). It is told as `unreadable` is: whole beside `all`, and after that only what is another, as
  after a move to another level, with `null` for one that is no more.
- **An older tyto** has neither: an `all` without `unreadable` beside it is of one that does not say why a value is missing, and
  one without `facts` of one that tells no address. `{}` says that there is none.
- **Begin at the first `all`.** The port may still hold the end of what an earlier reader left, which is a part of a line, or
  changes to a state that you have not seen; QEMU tells of openings at most once a second, so `all` can take that long. An empty
  line comes before each `all` and means nothing. Where a line after it cannot be read, open the port again for a new `all`.
- **The keys** are those of `machine` in the [operator API](operator.md#follow-the-machine), and each value is the text that it has
  there: `q:` and a signal's name, or a number of a part, as its serial number (`q:card1.serial`), its UUID or the MAC address of
  a port ([all of them](operator.md#a-new-part-has-its-own-numbers)), which is told in one notation, that of the first place that
  shows it, where another place may write it otherwise: compare the digits; the `power`, `health` and `link-width` of a part;
  the version of a firmware that is active (`bios.fw.active`); and a fault of a part, which is there while it stands, whatever its
  value: `f:card1.absent` (out), `.misseat`, `.dark` (dead after a flash) and `.fallback` (on its other image).
- **What cannot be read** is in `unreadable` and not in `all`, as the temperature of a part with no power. A key in neither is one
  that the machine does not have at its present level, or a fault that does not stand. The numbers of a part that is out stay.
- **How often**: at each change of the machine, so mostly at each second, when the signals are sampled. Those of a part that gets
  its power back, or is put in, are read as it does, in the same line. Changes that come while a
  line is being read are one line after it.
- **Silence says nothing.** A line comes only where something is another. No line means that the machine is quiet, or that its
  node hangs or is gone: the port has no sign of life.
- **A move to another level** is a change like others: a `set` of what is another. A restore meets no reader, as it is refused
  while the computer is on: a guest that starts after it opens the port and gets an `all`.
- **The port's other end stays open** for as long as the virtual machine runs. An end of file means that it is gone.
- **A line has no bound of its own**: an `all` is as long as the machine has keys, so read to the end of the line.

It is the machine as it is, whatever a controller shows of it or whether one answers. Never told are BIOS settings, which may
be passwords, the addresses of images, what clients asked of the machine, a value that the machine knows only by its place in
a Redfish body (so a number of a part is told only where a row of the node's level gives it to the part), and that a fault or a
hold was put on a signal or on the host by a test. No word in `unreadable` tells of one: a sum that a hold drives past the range
of a number is `not-sampled`, as it is where a value given from outside does so.

A guest that does not read, or stops, holds up nothing: the node keeps one line for it and no more. The port goes one way: what the
guest writes to it is read and dropped.

#### The PCI address of a part

`card1.pci-address` is where the platform's PCI layout has the part, as the roost states it: domain, bus, device and function, in
lower case hexadecimal, as `0000:41:00.0`. **It is not an address in the guest**, where that place is empty or another device's: the
guest's firmware numbers its own buses, and tyto does not know how. Use it to show where the layout has the part, not to open
a device.

It comes from the [PCI layout](#the-pci-layout-in-the-guest) that the platform tree has for the computer at the node's bundle,
from the functions that name their `part`; of several of one part it is the lowest that is no bridge, if there is one. It is told whether or not `pci-layout` shows
the layout to the guest, and stays while the part is out. With no layout, or no function that names the part, there is no key. Nor
is there one for a part that one of the guest's [`slots`](#the-guests-pcie-slots) has, or for one that it carries by `board`: that
device is real to the guest, which has its address.

To give a roost the addresses, name the parts as the layout is made: `tyto roost pci` with
`--parts 0000:41:00.0=card1,0000:61:00.0=card2` ([the PCI layout][roost: PCI layout]).

### Cables and virtual media

A cable that the operator pulls (`machine-cable`) puts that card's link down in the guest, which sees its carrier go, and
the interface's `LinkStatus` in Redfish follows; put back, both are up again. A `machine-link` that takes the port's link down
does the same, as the port's other end would: the card's link is up only where the cable is in and that link is up. The port
is the `Id` of the card's EthernetInterface, and a port that no card stands for does nothing. A guest started again has the
cables and the links as they are.

An image that a client inserts into a virtual media slot is fetched by the node from the address the client gave, so the node
makes that request, from the machine that runs it: it follows the client's address, and reaches what the machine reaches. The
node fetches `http` and `https` only, through no proxy, without checking a certificate, sending no login, and following at most
three redirects. An insert whose address holds a login is refused as one that cannot be read, and so nothing keeps or shows it; a
redirect to such an address ends the fetch. An image is at most 16 GiB; a transfer that gets no byte for 30 seconds has stalled,
and one is ended at 30 minutes in all. The image is kept in a file in the node's directory until it is ejected or the host is
powered off, and a file that a run that died left is removed at the next start. A fetch never holds anything up:
Redfish answers the insert as it does without a host, and the guest has the image once it is there.

Each image is a read-only USB device on the guest's controller at PCI `0x1d.0`, a CD where it holds an ISO 9660 volume and a
USB disk where it does not, plugged into the running guest, or, for a guest that starts, before it runs. At most four are held
at once; the rest are listed. An eject takes the device out, waiting up to five seconds for the guest to let it go. A boot
request of `Cd` or `UsbCd` is of the first CD and one of `Usb` of the first USB disk; one with no such device is listed as
no device. A boot that asks for one that is not there while an image is still on its way waits for the fetches to end, up to
a minute, and a power-off, a newer start or reset and the end of the node cut the wait; a boot that asks for anything else
goes on at once. A slot past the four takes the first place that an eject frees. A boot order that puts media first while
its image is not in is put in at the first start that has it.

An image that could not be given is listed among the run's divergences, as `host-boot`, with the words "virtual media", the slot's name and one cause for as long as the slot holds it:
"an address that is neither http nor https", "an address that refused, or did not answer", "an answer that was no image",
"a transfer that stalled or took too long", "an image that was too large", "an image that could not be stored or attached" and
"more images than the VM holds". The address is never in it.

## Run the BMC from its firmware image

[emulate.md](emulate.md) is the walk-through; this is the reference.

By default the node's BMC is the simulated controller. `--emulate bmc --image bmc=FILE --vm SETTINGS` has the node run the
BMC's own firmware image in QEMU instead, as the platform tree's `emulation/bmc.yaml` says (see
[the emulation file][roost: roost.md#emulationcontrolleryaml]): its flash is built from the image the first time, its
boot environment is kept, and its Redfish service is what the firmware itself serves. The node still models the machine
behind it, so the operator API reads and acts on the machine as before; AC loss and return take the firmware's power and
give it back, and the operator's reset of the BMC is a reset of the emulated machine.

The settings file gives `emulator`, the program that runs the image (for example `qemu-system-arm`), and `directory`, where
node `i` keeps the controller's files, in `node-i/bmc`; it may leave out `qemu`, and then the host runs no virtual machine
and the file gives none of the host's keys.
The platform tree needs an emulation file with a recipe for the BMC's level, and the node needs the emulator program and an
image that the recipe's storage holds. An image whose SHA-256 the recipe does not list runs, with a warning in the log. A
firmware that does not answer within the recipe's bound is logged as not ready, and logged again if it answers later.
So is one that had answered, then restarted or was reset, and has not answered again within that bound; a service that
stops answering with no restart is not watched for. One whose process ends, or whose monitor breaks, or that could not
be started because its boot environment could not be written, is listed among the run's failures as `controller`. The
firmware's console is never in the log: when it is not ready in time, at first or after a restart, or is lost, the
console's last text (64 KiB at most) is written to `console.log` in the controller's
directory, and the log says where. Each start removes the file of the start before.

A controller that is lost stays so until an AC cycle, or AC lost and restored, starts it again: its process ended, its monitor
broke, it could not be started, or its storage could not be built again. Taking it out and putting it back starts it too, and so
does replacing it. Until then a reset of it changes nothing, whoever asks. The operator's `controller-reset` and
`controller-factory-default`, made by a scenario or the schedule too, are refused with 409 and the reason `controller-lost`. A
lost BMC refuses each Redfish connection and answers no IPMI datagram. What a client asks of a lost HMC through a simulated BMC
gets the BMC's own not-ready answer.

`--emulate hmc` runs the controller behind the BMC from its own image in the same way, in `node-i/hmc`, and a simulated BMC relays to
it what its clients ask of it. The settings file's `hmc-user` and `hmc-password` give the account the BMC logs in to it with, by
Basic authentication on each request it relays; the client's own login never reaches it. Without them, it is asked with no
login, and answers only what its firmware serves without one. Keep a file that holds the password at mode 0600: one that is open
to its group or others is refused. Its flash and its reset to factory are as the BMC's.

The parts that the recipe's `i2c` list names are played by the node on the firmware's buses, each over a socket in the
controller's directory: a temperature sensor follows a signal of the machine, an EEPROM holds a FRU device of the BMC's IPMI,
a register file reads the presence, power and firmware versions of the machine's parts, a clock chip tells the
controller's time, and a PMBus power part reads the signals of a component. A part answers from what the node last gave it, the clock from the node's time, and never waits on the
emulator. A part that answers too late is cut off by the emulator and connected again, which
loses one transfer; the firmware runs on.

The recipe's `lines` join the firmware's pins to the machine: its power, reset and NMI outputs act on the computer, and its
inputs follow the computer's power. The inputs that change together are set one at a time, in the order the recipe lists
them and with the delays it states for each edge, as a board's lines follow its power good: a firmware may miss an edge
that comes too close behind another (see [the lines][roost: roost.md#emulationcontrolleryaml]).

The emulator runs in QEMU's seccomp sandbox (`-sandbox`), which QEMU has on Linux alone: elsewhere `tyto serve` refuses
`--emulate` and names `--no-sandbox`, which runs the emulator outside the sandbox, as it runs the host's program, and so
with no filter on the firmware's system calls. Where the emulator does not start in the sandbox, as one built without
seccomp does not, the refusal names the flag too, unless it was given. The emulator runs in the controller's directory, with
no sound and networks that lead nowhere: only the firmware's HTTPS port (443), its IPMI over LAN port (UDP 623) and the
ports that a link of another emulated controller names toward it are forwarded, the TCP ones from sockets in the
controller's directory, the UDP one from a loopback port of the node's own, and the firmware's other ports are closed.

### What an emulated BMC serves

The node listens on `--addr` and, where `--ipmi-addr` is given, on `--ipmi-addr`, and hands every connection and datagram to
the firmware's own service byte for byte. It reads no request and rewrites no answer, so what a client sees, its Redfish
tree, its IPMI and its sessions, is the firmware's, and the roost's capture of the BMC is not what is served. The node
refuses connections while the firmware does not answer: before it has, after an AC loss or a cycle until it answers again,
and once it is lost. Connections and flows open when the firmware ends, or is reset, are ended with it. At most 256 connections
are held at once; one more is reset. A client that shuts its end of a connection leaves the firmware's end open for a minute
at most, and one that does not take what the firmware sends it for a minute is reset. A connection that is only quiet stays. An IPMI client's flow ends after a minute with no datagram.

These faults work, since they need no request: `reset`, `hang` and `latency` of Redfish connections, and `ipmi-latency` and
`ipmi-drop` of IPMI datagrams, each with no `method`, `path`, `netFn` or `command`. They meet each connection, or datagram,
where a simulated node's meet each request, so `count`, `probability` and `window` count connections and datagrams, and a
connection a fault holds counts as `holding` until it ends. An IPMI fault counts every datagram, presence pings and malformed
ones included, where a simulated BMC counts only the commands it parses. A `hang` has no `bytes`. An `ipmi-drop` has the
firmware carry out the datagram and loses its answer; an `ipmi-latency` holds the datagram back before the firmware sees it,
and a datagram held back when the firmware ends, or is reset, is dropped and keeps its count.

Since the node reads no datagram, it gives each answer of the firmware to the oldest datagram of that client not yet
answered, and what the firmware sends while none waits, such as the console of serial over LAN, to the client as well. A
datagram the firmware never answers, such as a request before its IPMI service is up, is forgotten once the
client's flow has had no answer for a second; until then, an `ipmi-drop` after it lets its own datagram's answer through and
loses the next one's.

The HTTPS service is forwarded from a socket, `https.sock` in the controller's directory, which no other process can take. A
directory whose path leaves no room for the socket's name in a socket's address (about a hundred bytes) is refused when the node
opens the controller, as it is for the console's and the parts' sockets. The socket is left in the directory when the node
ends, and the next start's emulator binds it afresh. Many connections at once may find the emulator's socket full for a moment;
the node then dials again, for up to two seconds. The IPMI service needs a UDP port, which is chosen when the node opens the
controller. Where another process has taken it by the time the emulator starts, the emulator is launched again on a fresh
port, three launches in all; then the BMC is lost, the log says that its forward could not be set up, and the next start
begins on yet another port.

Everything that needs a request read or an answer rewritten is refused with 409 and the reason `bmc-emulated-request`: the
faults `status`, `tls`, `truncate`, `expire` and `stale-etag`, `ipmi-code`, `ipmi-truncate` and `ipmi-expire`, any fault with a
`method`, `path`, `netFn` or `command`, a `hang` with `bytes`, pins and desync. The calls on the simulated controller are
refused with the reason `bmc-emulated-simulated`: the session timeout, `controller-lockdown`, `controller-unlock`,
`controller-reports`, `controller-log`, `controller-apply-fails`, a call on any controller but the BMC's reset, `surface-set`,
the update expectations, refusals and stalls, the attestation symptoms, a level move, `snapshot`,
`snapshot-take` and the restore, and the request logs `requests`, `redfish-requests` and `ipmi-requests`, which only the
simulated controller keeps. The node's clock cannot be scaled or advanced, since the firmware runs on wall time.

An update is the firmware's own: it writes its flash and restarts, and the node reads none of its tasks or versions, so the
machine's versions and level do not change by it. Where an update leaves the boot environment without the file's variables,
the emulator is stopped, ended and started again on the same flash with them put back, once a start: a firmware that loses
them again boots as it is, and the log says so. An AC loss writes nothing: the flash holds what the firmware had written. A
factory default of the BMC builds its storage again beside the old, from the image only if its hash is still the one the node
was started with, and starts it where it ran.

A recipe with a `clock`, or a `clock` part on a bus, has the firmware given the controller's time, the one its answers are
dated by, and a time the firmware sets is the controller's from then on, NTP turned off as a client turns it off to set the
clock; without either the firmware is given no date. With a `clock`, the firmware's clock is read every 5 s, and not at a
reset, whose registers the emulator has cleared by then: a set in the 5 s before a reset or an AC loss can be lost. The acts
on the machine, AC, buttons, the host, are the node's own and work as before, and the operator's reset of the BMC is a reset
of the emulated machine, which ends the connections the firmware held.

`machine-remove` of an emulated controller, or of a part that carries it, stops its emulator until `machine-reseat` or
`machine-replace`, whatever else is done meanwhile, and the computer runs on. Put back, it starts on its flash as it left it; a
new one starts from a fresh copy of the image ([emulate.md](emulate.md#take-an-emulated-controller-out)).

The firmware has the MAC addresses of its network ports from the machine, each time it is started. Where
[`machine-identity`](operator.md#change-the-numbers-of-the-hardware) gave one another address, the operator's reset, and a reboot
that the firmware makes itself, end the emulator's process and start it again on the same flash, with the new network card and the
new address in the boot environment. The node refuses connections until the service answers again. So the addresses that wait are
taken at whichever start comes first, and a change by itself starts nothing.

### The host of an emulated BMC

A recipe's `kcs` or `ssif` gives the host's virtual machine an IPMI interface to the firmware, and its `console` joins a
serial port of the firmware to the host's console. The interface of the host follows the firmware: a KCS port for a
`kcs` channel, an SMBus device for an `ssif`, which an Arm computer's host goes without. A request of the host is passed
to the firmware one at a time, in the order they come, and its answer comes back; one the firmware does not answer in
time is answered with a completion code that says so, and the next goes on as normal. Over KCS the node plays a Linux
host's driver: it waits up to 5 seconds for the firmware to take or give each byte, and a wait that runs out, or a
channel in a state the step does not expect, is followed by an abort and the request sent again, until the third such
failure, the aborts' own included. What bounds a request is its caller: a request of the host's guest is answered within
3.5 seconds, before the emulator answers the guest with a timeout of its own at 4, so a wait of 5 never runs out for it,
though a channel astray is still recovered from; the BIOS's ask has its 10 seconds, room for one recovery; the clear has
its 15, room for two; and no request takes more than 30 seconds. A request cut short leaves the channel to the next
one's start, which aborts what is left of it. Over SMBus a request that gets no answer is sent again after a pause of
some seconds, a few times, before the host is told it failed. A firmware that refuses to be read over SMBus, as one on
the register set that takes writes alone does, is refused by name once, in the log, and each request of the host is then
answered with an error.

When the host's power comes on, the node plays its BIOS. It asks the firmware for the system's boot options, takes the
answer as the host's boot request (a request that is not valid, or names no device, is none), and clears a request for one
boot alone in the firmware once the machine has it. The host's start waits for the answer, for at most 10 seconds: POST does
not begin and the host's virtual machine does not launch before. A firmware that answers late, refuses, or restarts leaves
the host to start after the wait with no boot request, whatever one an earlier start left, and the node logs it once for the
start. The clear has a bound of its own, 15 seconds, so an answer that comes late in the wait is cleared all the same, and a
clear the firmware refuses is logged. The operator's level move, a snapshot and a restore are refused on such a node. Where
the node moves itself to the level of new firmware during the wait, the start goes on waiting for the same answer. Every
start is held so, be it by power coming on, by a reset of the host or by one that its guest makes itself, since a BIOS reads
its controller's boot request at every POST; a reset that comes during a wait is part of that wait. A start that installs an
image is not, nor one that the hardware keeps from running. Only a node that emulates its BMC does this: a start under a
simulated controller is never held.

With `post-codes` in the recipe the firmware is given the machine's POST codes on the host's port 0x80, in order, and no start of
the host or request of its interface waits for that ([emulate.md](emulate.md#the-hosts-post-codes)).

What the host writes to its serial console is typed at the firmware's port, and what the firmware writes to the port reaches the
host as typed text, from the moment the node serves. Each direction holds a bounded amount, and the text that comes past it
is lost.

### Probe an image first

Before an image has an emulation file, `tyto fw probe --machine TYPE --image FILE` boots it with no machine behind it
and says what it wanted: how far the boot got, both the furthest stage and the stage at the end, how long the console
had then been silent, the restarts, the units that failed to start or were started again once started, the GPIO lines
the console says were not found, the pins of the SoC's main GPIO controller the firmware drove, and, from an emulator
that traces them, the I2C addresses nothing answered. Pins of other controllers, such as a second GPIO controller or
serial GPIO, are not read. Where the monitor stops answering, or no read of every pin completed, the report says the
pins are not known. It then prints an emulation file as far as the run tells, which `tyto roost check` reads once it is
in the platform tree. Lines and parts are left to you, since only you know the board.

The addresses are listed where the emulator has the `i2c_start_unanswered` trace event (`qemu-system-arm -trace help`
lists it): by bus, with each address, whether the start was to send or to receive, and how often it was seen. Stock QEMU
has no such event, and the report then says that the list is not available. The list needs an emulator built with the
`log` trace backend: with `simple` the file is binary and reads as no addresses and lines not understood, and with
`syslog` the report says the trace could not be read. Once the trace is longer than is read of it, the probe turns the
event off and the report says the list was cut.

```
tyto fw probe --machine ast2600-evb --image obmc.static.mtd --out probe-out
```

Without `--emulation` the image is put whole at the start of one flash of its size, and the board has one network port,
the first the machine wires. An image laid out or wired otherwise needs a file that says so, given with `--emulation`; run
the probe again with each change. The exit code is 0 when the service root answered and 1 when it did not, when the run
was interrupted, or when a file of `--out` could not be written at the end, with the report printed in each case. Where
the emulator ended or did not start, its own last messages go to standard error and follow the report in `report.txt`. A
printed file from a run whose service root did not answer says so above its ready bound, which is then the one the run
used. The run's own directory, made under `--out` or else the temporary directory, holds a unix socket, so that path
must be short. See [the command line](../reference/cli.md#tyto-fw-probe).

## Choose a machine or platform

List the roost's `platforms/` directory: each subdirectory is a tree you can serve. Each holds the `bundles/` that say
which firmware level every controller runs.

```
$ ls testing/roost/platforms
boot  card  counted  desync  ...
```

- A tree with one bundle needs no more than `--platform`.
- A tree with several refuses, with exit 2, until you choose one with `--bundle`:

  ```
  $ tyto serve --roost testing/roost --platform levels --accounts accounts
  tyto serve: platforms/levels is refused: the tree has several bundles: name one
  $ tyto serve --roost testing/roost --platform levels --bundle b2 --accounts accounts
  ```

- A machine is a file in `machines/`. It is the data a fixture is built from, and a tree's set may name it as its
  capture. You choose a machine by choosing the tree that models it. [roost.md][roost: roost.md] says how a tree
  names its capture, and [concepts.md](../concepts.md) says what a machine is.
- A name that is not in the roost is refused with exit 4, as `platforms/nope is refused: the platform tree does not
  load`. Naming neither `--replay` nor `--platform` is a usage error, exit 2.

To serve several nodes in one process, give `--count N`. Node `i` takes the ports `--addr`, `--admin-addr` and
`--ipmi-addr` name plus `i-1`, and serves its own identity, drawn from the capture's under `--deployment-id` and its
number: its own serials, UUIDs, MACs, addresses and names, in the bodies and the headers of its answers. A serial that is a
JSON number is drawn as a number of as many digits. The path of a resource and its `Id` are the capture's on every node,
even where they hold a serial, since links, pins, places and scenarios name a resource by them. `--inventory` writes
a JSON record for each node, at mode 0600: its number, addresses, first Administrator and password, the serials, UUIDs
and MACs it serves, and its places. The operator API's address is `api`, a `host:port` or `unix:<path>` as `--admin-addr`
takes it, and `apiTLS` is `true` where the API [speaks TLS](#serve-the-operator-api-over-tls).

A node's MAC addresses stay as far apart as the capture's. All that have one maker's prefix, the first three bytes, move by one
distance, on every card of the machine, and a GUID with `0300` or `fffe` in its middle is made from the moved address as the
captured one was from its own. So where the capture has P1 at `02:00:5E:00:20:01`, P2 at `02:00:5E:00:20:02` and the node GUID
`02005e0300002000`, a node that has P1 at `02:00:5E:12:1C:83` has P2 at `02:00:5E:12:1C:84` and the node GUID
`02005e0300121c82`. A [new part](operator.md#a-new-part-has-its-own-numbers) keeps the distances too. No two nodes of a deployment
start with one address. Five things to know:

- A part that is put in later draws its addresses in its own machine, and nothing compares them with those of the other nodes.
- The distances are those of the capture that is served, and `capture sanitize` draws each address by itself. So where a
  part's own addresses are not near to each other, of one maker and less than 256 apart, the node
  [numbers them in a row](operator.md#a-new-part-has-its-own-numbers). A part's addresses are those that rows of the platform
  give it: with `--replay` alone, or no row, scattered ones stay so.
- UUIDs and serial numbers are drawn each by itself. So is any other GUID, since nothing tells it from a serial number of
  16 hex digits, and so is one of decimal digits alone.
- Should no move of many tried leave every address of a prefix free, those that are not free are drawn each by itself.
- Nothing compares two deployments: nodes of two ids may come to share an address, though rarely.

To start the nodes of a deployment one by one, give each `--node-number i` with the same `--deployment-id`: it has the
identity that node `i` of one run with `--count` has, on the addresses given. The numbers go to 64. One file of
[`--identity`](#state-the-numbers-of-a-part) does for them all: a node started by its number alone takes its own part of it, and
the log says how many nodes of the file are not in the run. What stands there of those is read as text and held to nothing else.
With `--count` above 1 a node that is not in the run is refused.

### State the numbers of a part

`--identity` names a YAML file of the numbers that the nodes start with, any of their kind, real ones too:

```yaml
nodes:
  1:
    nic1: {serial: Real-nic-7, mac.P1: "02:11:22:00:30:01"}
    /redfish/v1/Chassis/1: {part-number: Real-chassis-7}
  2:
    accel1: {uuid: 2b0c7a51-6d3e-4f82-9a17-c45e08d1f36b}
```

```
tyto serve --roost testing/roost --platform integrity --bundle b1 --count 2 --deployment-id lab --identity numbers.yaml
```

A node is named by its number (1 for one that has none), and a part by its name in the platform's `hardware.yaml`. The names of the
numbers are those of [`machine-replace`](operator.md#a-new-part-has-its-own-numbers): `serial`, `part-number`, `uuid`, `guid`,
`mac.<port>` and `guid.<port>`. The first card above has the port GUID `0211220300003001`, the node GUID `0211220300003000`
and the second port's GUID `0211220300003002`, as they are that far apart in the capture.

- **A key that begins with `/` is the path of a Redfish resource**, and has the numbers `mac`, `serial`, `part-number` and `uuid` that
  the resource shows, as the `resources` of [`machine-identity`](operator.md#change-the-numbers-of-the-hardware) do and by the
  same rules. It needs no row of the platform, so it reaches the BMC's own address and the serial number of the system. A number
  that is a part's is stated of the part by it.
- **The other addresses of a part follow one that is stated**, as in a new part. A stated serial number, part number or UUID leads
  nothing: beside it the addresses are as without the file.
- **All else is as without the file**: the node's own with `--deployment-id` or `--count`, and the capture's for a single node.
- **They are the numbers of the start.** A guest, a card at its control socket, Redfish, IPMI and `--inventory` show them, and a part
  replaced has them again when its stated serial number is put in.
- **Every place that has the old number shows the new one**, places that no row binds too, but for these, which stay the
  capture's: a path and an `Id`; a part number, or a serial number that two members of one collection have, where no row binds
  it to the part; a GUID in another form, as `0x...` or in groups of four, inside of a text or in a member that no row binds and
  that is not known to hold one; and a serial number that is a JSON number there, unless the one stated is of digits alone. A
  longer word that has the old number in it, as `<serial>-B`, has the new one in it, unless the capture gives that word as a
  number of its own.
- **Two parts that have one serial number** in the capture, as a card and its processor, are mostly one number to the machine,
  which has the name of one of them. State it of that one, and both show it. Stated of the other it is refused, and the message
  names the one to state.
- **Exit 2** is the answer to a number that no row gives the part, as it would show nowhere, one that the resource does not show, two
  texts for one number, a text that is no number of its
  kind, has a control character or is longer than 4096 bytes, the MAC address of a group or a GUID that is made from one, a part
  or a node that is not in the run, and one address for two parts or ports. So it is to a serial or part number that a FRU
  inventory device of the node shows and cannot hold: one of a single character, of over 63, or outside Latin-1. On a node that
  shows its capture it is so too to an address that another part has there and keeps. The message names the place and never the
  number. A computer or a chassis is a part here where a row gives it a number, as `q:host.serial`.
- The file is read once. No log has its numbers, but the inventory and a snapshot do, and so do the arguments of the QEMU that
  runs a guest: the computer's serial number and UUID and the cards' MAC addresses, which any user of this machine can read
  while it runs. A node of the file does not [move to another bundle](operator.md#move-to-another-bundle), as one of a
  deployment does not.
- **A controller that `--emulate` runs has them from its board**, from its first start on: the address of a network port that its
  emulation file names, and the texts of a FRU device in an EEPROM. What its firmware shows of them is the firmware's own affair. A
  number of the controller's own that the board has no place for is refused with exit 2. Those of the system, the chassis, the
  parts and the computer's interfaces are the machine's and taken.

Where a machine stands is not its identity. A platform tree that has a [`placement.yaml`][roost: roost.md#placementyaml] names
what the machine shows of it, and `--place` gives it:

```
tyto serve --roost my-roost --platform my-tray --deployment-id rack-a --node-number 5 --place slot=12,index=4 ...
```

Every resource the place points at then shows the value. A text over IPMI, as a FRU field, shows it too where its source is
one of the place's pointers and the place is a string; a FRU field is empty for a string it cannot hold, as one of a single
character. The value is the start's: a move to another level, a crash and a restore of a snapshot taken elsewhere leave it as
given, and no snapshot holds it. A place not given shows as captured. A name the platform lacks, a value out of the
place's range and a string with a comma in it are refused with exit 2, and so is any place on a node whose BMC runs its own
firmware. With `--count` above 1, every node shows the same places.

`--test-ca` has a node whose tree attests parts re-sign them under a test certificate authority, whose root is drawn
from `--deployment-id`, so that every node of a deployment shares it. A client that trusts the root, which the operator
API gives at `attestation/root`, can verify each part's chain and signed measurements
([operator.md](operator.md#attestation)). Anyone who knows the deployment's id can draw its keys: trust the root only in
a test.

## Read the run's validity

A simulator that silently invents answers misleads the tool under test, so every node says what it invented. Read it from
the operator API, which answers plain HTTP unless it is given
[a certificate](#serve-the-operator-api-over-tls):

```
curl -s -H "Authorization: Bearer $TYTO_ADMIN_TOKEN" http://127.0.0.1:9443/admin/v1/status
```

Beside it, `emulated` lists each controller that runs its own firmware in an emulator: its id, the SHA-256 of the `image`, the
`level` of the recipe it runs by and the version of the `emulator`. The object `runValidity` has these members:

| Member | Holds |
|---|---|
| `mode.run` | `R-replay` for a replay, `L0` for a node modelled on a platform tree |
| `unvalidated` | each controller running on no profile of its own: its key, and why |
| `source` | each value in use that no capture supplied: its controller, name, value (text, or a list) and `from` |
| `pins` | the operator pins in force |
| `warnings` | what the import noted, in fixed words, such as `importer: the bodies give no platform key`, and [what the family's IPMI states and the node does without](ipmi.md#what-a-node-does-without) |
| `unknown` | answers no fingerprint of the family names, served as the BMC's |
| `exposure` | true when the operator listener is on an address the tool under test could reach |
| `placement` | each place the platform declares: its name, the value the node shows and `from`, `start` for one given with `--place` and `capture` for one left as captured |
| `uncalibrated` | the capacity values (session cap, connection cap, socket guard) no capture calibrated |
| `fixtures` | the capture each controller's set came from: its level, when it was taken and its age on the node clock |
| `unmodelledWrite` | a modelled node's writes no model stands behind, which it refused, each counted |
| `dark` | the controllers a bundle the node was at served and its bundle now does not, their state held aside |
| `divergences` | ways the run answers otherwise than the platform would |
| `failures` | a panic recovered at a node's boundary, which restarts its controllers as their reset does (each keeps its store, lockdown, accounts and metric report entries, unless the crash left them unreadable, when it starts as composed and that panic is listed under its id; a stored value that it cannot hold is left out alone, and the log names its place; and it loses its sessions; unlike a reset, their request logs start empty, the old entries counted as dropped; a replay restarts as after an AC restore), a Redfish or IPMI port that could not be listened on again, or a host run by `--vm` that vanished or a `--host-program` that crashed, each with its marker; absent until one occurs |
| `requestsDropped` | how many entries the log of the requests over Redfish gave way to newer ones |
| `ipmiRequestsDropped` | how many the log of those over IPMI did |
| `solCharactersLost` | how many characters a host wrote for an active console of serial over LAN that were dropped before they were sent or given up after their retries. What a console flushed, and what was under way as it ended, [is not counted](ipmi.md#serial-over-lan) |
| `scheduleFailed` | how many scheduled acts failed, the [schedule](operator.md#schedule-an-act) never trying one again |

The members after `exposure` are listed only when they hold something. The full shape is in
[operator-api.json](../reference/operator-api.json).

### Where a value came from

The `source` list holds only values no capture supplied, so a value the capture holds is not in it. Each row says, in
`from`, where its value came from:

- `roost` or `embedded`: the family the node is served on, and whether the roost or tyto defines it.
- `manual` or `emulated`: the family's author wrote it in, and chose the label. `manual` is the usual one, from a manual
  or from watching a BMC; tyto gives `emulated` no behaviour of its own.
- `provisional`: nothing the roost holds says what this machine does, so tyto chose a default. It may differ from the
  real machine.
- `client`: a client set it while the node ran, as the IPMI channel's limit or a setting of serial over LAN.

A node with an emulated BMC lists the platform's IPMI rows too, as those of serial over LAN, since it still composes the
BMC that the platform describes. They say nothing of what a client gets over IPMI, which is
[the firmware's](#what-an-emulated-bmc-serves).

The row `readings of a number several sensors give` lists places of the older bodies, as a fan of `Thermal`. Such a reading
follows the sensor of its chassis that gives its sensor number. Where several do, as two owners of sensors in one chassis
may, it follows the one its unit, its name or its captured value tells; where nothing tells, it is in this row, and moves
with none of them. A stated row of the controller's set that names the sensor's quantity at the place binds it, and takes
it off the list.

A `provisional` row is the one to read. The `boot` platform of the test roost lists, for the BMC, a controller boot of
`30s` and a host power delay of `2s`, both `provisional`: a test that depends on how long a real controller takes to
boot has learned nothing from this run. Give the family the real value, from a capture or by hand, and the row stops
being `provisional`.

A result from a run with rows in `unvalidated`, or with `provisional` rows that bear on what you tested, means less than
it appears to. Check the status before you trust a result, and again after the run: `unmodelledWrite`, `divergences` and
`failures` fill as the node runs. `GET /admin/v1/requests` lists each request the node answered, with its status, and
marks one a pin or a fault changed.

## The operator listener and stopping

`--admin-addr` takes the number of an address and a port, `127.0.0.1:9443` by default, or `unix:` and the whole path of a socket.
A name, as `localhost:9443`, is refused, and so is a path that does not begin with `/`:

```
tyto serve --roost testing/roost --platform boot --accounts accounts --admin-addr unix:/tmp/tyto-admin.sock
curl -s --unix-socket /tmp/tyto-admin.sock -H "Authorization: Bearer $TYTO_ADMIN_TOKEN" \
    http://localhost/admin/v1/status
```

The node prints the address as the flag takes it, a line `admin unix:/tmp/tyto-admin.sock` or `admin 127.0.0.1:9443`. For `curl`,
leave out the `unix:`.

The socket is made at mode 0600 and removed when the node stops. One that a killed run left at the path is replaced; a socket
that a program has open, or anything else there, is not, and the start is refused. The operator API changes what the node answers, so keep it
off any network the tool under test can reach: the loopback default or a socket. `status` reports `exposure` when it is
anywhere else, over TLS too. On a replay the machine and controller routes, `snapshot` and `restore` answer
404; see [operator.md](operator.md). The Redfish address defaults to `:8443`, every interface; give `--addr 127.0.0.1:8443`
if the tool under test runs on the same host.

A program that starts nodes and should not leave them behind gives each `--end-with-stdin` and a pipe as its standard input, and
holds the other end open: the system closes it however that program ends, and the node then stops as below. With `/dev/null` as
its input such a node ends at once.

Stop the node with SIGINT (Ctrl-C), SIGTERM or SIGHUP, which a closed terminal sends and a run under `nohup` ignores. It
exits 0. Calls of the operator API that still run have 2 seconds to answer. Then their connections are closed, and `serve` waits
until each call has ended: a long advance of the clock goes on to its end. A signal sent while the node starts waits for the
start: the node then ends, with 0, or with the exit of a start that failed. From a script, stop the process you started, by its
PID:

```
tyto serve ... &
pid=$!
...
kill -INT "$pid"; wait "$pid"
```

Exit codes: 0 stopped by a signal, 2 a usage error (a bad flag or address, no token where one is needed), 4 the input is
refused, or a file of credentials is open to others, 5 internal. [exit-codes.md](../reference/exit-codes.md) lists them all.

### Serve the operator API over TLS

The operator listener speaks plain HTTP. Give it a certificate and its key, both in PEM, and it speaks TLS instead, 1.2 or
later. A unix socket takes no certificate:

```
tyto serve --roost testing/roost --platform boot --accounts accounts --admin-addr 0.0.0.0:9443 \
    --admin-cert tls.crt --admin-key tls.key --admin-token-file token
curl -s --cacert ca.crt -H "Authorization: Bearer $(cat token)" https://sim.example:9443/admin/v1/status
```

Every node of a `--count` shows the same certificate. The listener asks for no client certificate: the token is what lets a
client in. A certificate that has expired is refused at the start. A key file or a token file that is open to its group or
others is refused, but for [one that root owns](../security.md#boundaries), as Kubernetes mounts it. A handshake that fails is
told to the client alone.

### Files that change while the node runs

The certificate and its key are read again at each connection, and each token file at each request, so that they may be replaced
in place, as Kubernetes replaces a mounted secret, without a restart, which would cut the power of the simulated machine. Once
a new token is good the old one is refused. To make a reader's token the operator's, take it out of the readers' file first: while
both files have it, the operator's old one stays. In the file of `--admin-read-token-file` each token ends as its own line
goes, and an empty file ends them all. Put a new file in its place in one step (`mv`): of one that is being written, a request
may find only the first lines. A connection that is open keeps the certificate it was made with.

A file that is gone, cannot be read, is over 64 KiB or is open to others by then, a certificate and key that do not match and
a token that is too short, or one among those that may only read that is the admin's or there twice, change nothing: the last
good one stays in use, and standard error says so, once for each new reason. At the start the same is a usage error, exit code
2, but for two cases: a file that is open to others ends with exit code 4, and a file of `--admin-token-file` that is not there is
made.

[roost: capabilities.md]: https://github.com/sineferro/roost/blob/main/docs/reference/capabilities.md
[roost: PCI layout]: https://github.com/sineferro/roost/blob/main/docs/guides/characterize.md#the-pci-layout
[roost: capture.md]: https://github.com/sineferro/roost/blob/main/docs/guides/capture.md
[roost: keys.md]: https://github.com/sineferro/roost/blob/main/docs/reference/keys.md
[roost: roost.md]: https://github.com/sineferro/roost/blob/main/docs/reference/roost.md
[roost: roost.md#emulationcontrolleryaml]: https://github.com/sineferro/roost/blob/main/docs/reference/roost.md#emulationcontrolleryaml
[roost: roost.md#hardwareyaml]: https://github.com/sineferro/roost/blob/main/docs/reference/roost.md#hardwareyaml
[roost: roost.md#placementyaml]: https://github.com/sineferro/roost/blob/main/docs/reference/roost.md#placementyaml

## Learn how it ended

tyto can tell a URL of yours how it ended: by itself, with an error, by a crash or without a word. It can also tell a
Sentry of its errors, without their words. All is off unless a variable of the environment asks for it.

| Variable | Holds |
|---|---|
| `TYTO_TELL` | The URL that is told, `http://` only for a loopback address |
| `TYTO_TELL_TOKEN` | The bearer token for it, of 16 or more printable characters |
| `TYTO_TELL_CA` | A PEM file to trust for that URL, in place of what the system trusts |
| `TYTO_SENTRY_DSN` | The DSN of a Sentry |
| `TYTO_SENTRY_ENVIRONMENT` | `program` (also if not given), `lab` or `test` |
| `TYTO_PROFILES` | `yes`: Go's profiles at `/debug/pprof/` of the operator API, for its full token alone |

tyto takes them out of its environment, so no program that it starts gets them. With `TYTO_TELL` or
`TYTO_SENTRY_DSN` it starts a second process of itself, which sends once the first has ended. To try it, send SIGQUIT.
[libhootl's guide on watching](https://github.com/sineferro/libhootl/blob/main/docs/guides/watching.md) says what is sent, and
what never is.
