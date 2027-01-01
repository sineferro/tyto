# Run a computer's host in a virtual machine

By default a modelled node's computer boots by the machine's own timers, and nothing answers inside it. `--vm` has the node
run the computer's host as a virtual machine instead, so that a tool under test powers on, resets and shuts down
something that boots, and reads a console that something writes. This guide walks through it, from what to install to how to
test against it. [serve.md](serve.md#run-the-host-in-a-virtual-machine) is the reference for every rule and number, and
[operator.md](operator.md) lists the acts. The guest is a stand-in for an OS and its firmware, run on QEMU; tyto makes no
claim that it answers as a particular real server does.

## What you need

- A QEMU build for x86-64 with its firmware beside it, the project's own where you can: `bin/qemu-system-x86_64` and
  `share/qemu/edk2-x86_64-code.fd` with `share/qemu/edk2-i386-vars.fd`. Without `code` and `vars` in the settings file, the node
  looks for the firmware at that place beside the program.
- For an [Arm computer](#an-arm-computer), `bin/qemu-system-aarch64` with `edk2-aarch64-code.fd` and `edk2-aarch64-vars.fd`.
- `/dev/kvm`, where there is one: the program asks for KVM and falls back to software emulation, which boots more slowly.
  `accelerator: kvm` in the settings file has the start refused instead, and `accelerator: tcg` has it emulate in any case.
- A disk image with an OS on it, if you want the guest to boot more than the firmware. See [disks](#identity-and-disks).
- For a guest on a tap, root, once, to make the tap ([network](#network)).
- On Linux, a QEMU built with seccomp, which the project's is, or `--no-sandbox` ([the sandbox](#the-sandbox)).

## The settings file

`--vm FILE` names a YAML file. Two keys are required:

```
$ cat vm.yaml
qemu: /opt/qemu/bin/qemu-system-x86_64
directory: vms
$ tyto serve --roost testing/roost --platform boot --accounts accounts --vm vm.yaml
```

`architecture`, `memory`, `processors`, `disk`, `accelerator` and `code` and `vars` have defaults, `network` or `cards` says
where the network cards lead, `slots` what is in the [PCIe slots](#devices-in-pcie-slots), `virtio-console` who has [a console
more](#a-console-for-another-program), `virtio-ports` who has [a port](serve.md#ports-for-other-programs), `orders` who may
[hold the guest or start it from a kernel](#orders-from-another-program), and `pci-layout` whether the guest is shown the
computer's [PCI layout](#the-pci-layout). [serve.md](serve.md#run-the-host-in-a-virtual-machine) has the table of keys. A path
in the file is relative to the file.

Only a modelled node whose BMC powers a computer with a host and a POST can run one: `--vm` with `--replay` is refused. Before
the node listens it runs the program once, as it will run the host, and ends it. A step that fails refuses the start with exit
2 and names the step: the program, the firmware, the variables, the directory, or a tap. A node that was powered on when it
started has its guest running when it is announced.

## An Arm computer

The host is a PC unless the settings file says otherwise:

```
$ cat vm.yaml
qemu: /opt/qemu/bin/qemu-system-aarch64
architecture: aarch64
directory: vms
```

It is QEMU's machine `virt`, booted by UEFI with ACPI, and takes an arm64 image of an OS as a PC takes one for x86-64. The rest of
this guide holds for it with these differences:

- KVM is for a guest of the computer's own architecture. On an x86-64 computer an Arm guest is emulated in software, whatever
  the computer has, and `accelerator: kvm` is refused. It has a Cortex-A76 there, and each of its `processors` may keep one of the
  computer's busy.
- Its serial ports are `ttyAMA0` and `ttyAMA1`. The console is `ttyAMA0`, whatever `consolePort` the platform states, as the
  firmware uses no other. Linux takes it without being told.
- The firmware has no driver for a card of `model: e1000e`, so nothing boots from the network on one, and the log says so where
  `tftp`, `bootfile` or `http` is given for it. Linux has a driver for the card.
- A directory belongs to one architecture: its `vars.fd` is of no use to the other's firmware, and the start is refused.
- An NMI reaches nothing, as the machine has none.
- With an [emulated BMC](emulate.md) that has a KCS port, the guest's IPMI interface is a device on the PCI bus. One on an SMBus is
  left out, and the log says so.

All of this was tried in software emulation on an x86-64 computer, and none of it on an Arm computer.

## The sandbox

The node runs the program in QEMU's seccomp sandbox, which denies it spawning other programs, raising its privileges,
setting its resources and the system calls QEMU marks obsolete. A tap that takes no script needs none of these. Only Linux
has the sandbox: on macOS and the BSDs, or with a QEMU built without seccomp, give `--no-sandbox` beside `--vm`, or
`no-sandbox: true` in the `--config` file. Elsewhere than Linux, a node without it refuses to start with exit 2 and names
the flag. `--no-sandbox` without `--vm` or `--emulate` is refused. Without the sandbox nothing filters the program's system
calls.

## What the node does with the power

The computer's power, its POST and its boot progress stay the machine's. The guest is what the OS answers with.

| the computer is... | the node... |
| --- | --- |
| powered on | starts the program, with the guest's clock set from the node's |
| powered off, or loses power (a hold of the button, an AC loss) | ends the program with a signal, never by asking it |
| reset | asks the program to reset the guest, or starts it anew where the boot needs what it takes only as it starts; one that is off is started |
| cycled (DC or AC) | ends the program, and starts it again when the power comes back |
| asked to shut down or restart | tells the guest, which answers or not; a restart powers on if the guest is off in five minutes |

What the guest does of its own accord, turn itself off or reset, the machine takes as the computer's own act. A program
that is killed from outside, or crashes, is a power loss to the computer, and the run's `failures` lists it. The program ends
with the node, whichever way the node ends, on Linux. It can also stop the guest by itself and stay, as after an error of KVM: the
log says so, the computer stays on, and the guest goes on at the next reset.

The watchdog of a PC's chipset never resets the guest, though Linux finds one and says it runs. That of the program goes on through a
reset, and would reset a system that is slow to boot.

### Orders from another program

A device that you serve in a [slot](#devices-in-pcie-slots) may have a say in the computer that it is in, as a management card
has. `orders: run/orders` in the settings file names the unix socket at which its program has orders for the computer: `hold`
ends the guest and leaves the computer on, `boot` starts the guest once from a kernel and an initramfs that the program gives,
and `reset` resets the computer. The next reset of a guest that was started so starts it from its disk again. A computer that is
off is not turned on by an order. A hold is that program's: no reset or power cycle by anybody else ends it, but a loss of the AC
does, of which the node tells the program. The guide says [how to end it by hand](serve.md#a-hold-is-the-programs) if the program
is gone. See [orders from another
program](serve.md#orders-from-another-program) for what the program answers.

## What the guest boots

tyto prepares no image and installs nothing in the guest. Bring any image; one with cloud-init can install what you need at
its first boot, from a directory that you name: see [Set up a guest with cloud-init](cloud-init.md).

The firmware finds its boot options from what the model says: the guest's disks, its network cards and the images a client
inserted, each by the device it stands for. A boot order that you write, and a boot override, are written to the guest's EFI
variables before the next boot; a boot order the guest writes is shown once it reboots or goes off. An override is the
firmware's next boot, in place of one the guest asked for.

The POST walks its states by the node's clock to the last one before boot complete, and waits there. The boot is complete when
the firmware hands over to a disk, a network entry or a medium. A guest with nothing to boot leaves the host at the platform's
no-boot state, where it names one. What the guest could not be given is listed among the run's divergences as `host-boot`, in
fixed words: a target or an option with no device, variables that could not be read, a card with no room, functions of the PCI
layout that are left out, or an image that could not be given. A boot that finds no server on the network took about a minute to
give up on the project's QEMU build. That is as observed, not a bound the node keeps.

The guest's variable store is `vars.fd` in the node's directory. A guest killed while its firmware rearranges a full store can
leave one that nothing can read; the next start is then refused. Remove `vars.fd` and start again.

A client's Secure Boot settings and certificates do not reach the guest. Its firmware checks no signature for them, whatever the
node shows.

## The console

Serial over LAN, and the operator's console, carry what the guest writes to the serial port the platform gives serial over
LAN, firmware included, and what a client types goes to the guest. The machine keeps the last 64 KiB of the output. The
operator's `machine-console-write` is refused with 409.

An OS image needs `console=` on its kernel command line, naming the serial port the platform gives serial over LAN. That
is `ttyS0` unless the platform's host states `consolePort: ttyS1`, and [another on an Arm computer](#an-arm-computer).
Without it serial over LAN shows the firmware and most likely goes quiet after the boot loader, though the OS runs,
since Linux picks its console by that argument.

The guest has both ports, `ttyS0` and `ttyS1`, and the one that is not the console leads nowhere. Name none beyond them: Linux can
stop for good as it starts, if its console is a serial port that is not there.

### A console for another program

A device that you serve in a [slot](#devices-in-pcie-slots) may have a console of the computer it is in, as a management card has.
`virtio-console: run/console` in the settings file gives the guest a console more, `/dev/hvc0` on Linux, whose other end is a
program of yours that listens at that unix socket. It may come and go. The serial port stays the console that serial over LAN and
the operator have. See [a console more](serve.md#a-console-more).

For a line between a program in the guest and one of yours, as an agent has, give it a port by name with
[`virtio-ports`](serve.md#ports-for-other-programs).

## The clock

The guest's RTC and the controllers' clock are one. The program starts with its RTC at the node's time, so the guest reads what
Redfish and IPMI show, and a guest that sets its RTC by two seconds or more moves the controllers' times after it. A smaller
move is not taken for a set: the firmware writes the RTC back at each boot and can lose up to a second. So after many resets the
guest can be some seconds behind the controllers, until it sets its clock or the computer is powered off and on. The node's
clock runs at the real rate, so the operator's `clock-advance` and `clock-scale` are refused with 409, as is a schedule entry
that would make either.

## Network

Each card is a virtio network card, unless the file says otherwise, with the MAC of the model's EthernetInterface, at most
eight. Where the first card leads is the `network` mapping:

- left out: nowhere. A guest that boots by network finds no server.
- `tftp` and `bootfile`: the program's own network serves that directory by TFTP, and a network boot fetches the file. `http`
  names an address that an HTTP boot fetches.
- `metadata` and `setup`: what the guest finds at a cloud's metadata address, `169.254.169.254`, on the program's own network. Left
  out, nothing answers there. See [below](#the-metadata-address).
- `tap`: a tap you made for the node's user beforehand, with no script, as root:
  `ip tuntap add dev tap0 mode tap user USER`. The node refuses to start when the tap is missing and names it. Taps are for Linux.

`cards`, in place of `network`, says where each card leads, by the `Id` of its EthernetInterface, and the speed that the guest
reads of it. Beside the choices above a card can be one end of a cable to another machine's: a pair of unix sockets, `socket` and
`peer`, with no root and no bridge. See [each card of its own](serve.md#each-card-of-its-own).

A card in `cards` can also be of another model: `eth0: {outside: true, model: e1000e}` is QEMU's Intel 82574L. Choose it
for a tool that looks for the server's cards on PCI: Linux has its interface on the PCI device itself, and a virtio
card's below a virtio device, where udev gives it no `PCI_SLOT_NAME`. Keep `virtio` otherwise, as it costs less to
emulate and can show any `speed`, where an `e1000e` shows 1000 Mb/s.

A card that Redfish shows nothing of, as one between the computer and a device that you serve in a slot, goes into the list
`unlisted-cards` with its `mac`, `socket` and `peer`: see [cards that Redfish does not
show](serve.md#cards-that-redfish-does-not-show).

The user network is unrestricted but for [one address](#the-metadata-address): the guest reaches what the machine that runs the node
reaches ([security](../security.md#boundaries)). The operator's `machine-cable` pulls a
card's cable, which the guest sees as its carrier going, and Redfish shows the link down. Both come back when it is put back.
`machine-link` does the same for a port whose other end is down, and a port is up only where neither holds. See [the
network](serve.md#the-guests-network) for the rules.

### The metadata address

A machine in a cloud gets its credentials at `169.254.169.254`, and a guest on the program's own network would reach that too. So the
node closes the address to the guest, that one alone, on every card on that network. One line of the settings changes what is there:

```yaml
network: {setup: seeds}                     # tyto sets the guest up: see the guide to cloud-init
network: {metadata: "unix:/run/my-metadata"}  # your own service: a unix socket, or a host and port as 127.0.0.1:8080
network: {metadata: open}                   # the guest reaches what this machine reaches there
```

Your own service gets a connection for each one that the guest makes to port 80 of the address, with the bytes that the guest
sends. QEMU itself connects to a unix socket, and the node to a host and port. While nobody listens there, or a service at a unix
socket hangs with its queue full, the guest's connection is closed as soon as it is made.

It needs a QEMU that leads an address outside of the guest's network to a unix socket, as the project's own does from release
`11.2.0-sineferro-3` on. The node asks it as it starts. With one that does not, a file that names no service runs all the same and the log says that the address is open, while one
with `setup` or a service of your own is refused.

## Devices in PCIe slots

To test a driver or a tool with a PCI device that QEMU does not have, let another program serve the device by vfio-user, and give
its unix socket in the settings file. The guest finds the device behind a root port of its own. Linux only, with a QEMU that has
`vfio-user-pci`:

```yaml
slots:
  1: {vfio-user: run/card}
  2: {vfio-user: run/card-%n}
```

The number is the slot's, 1 to 8, and `%n` in a path the node's number. The two programs may start in either order, but the other
one has to listen when the computer is powered on, or the host does not start and the run's divergences name the slot. It has to
take a new connection at each power-on, as a power-off ends the last. If it dies while the guest runs, the device is dead to the
guest until the next power-on, and a reset may end the host, which the divergences then put down to the slot. If it lives and does not
answer, as in a debugger, the guest gets slow, and a start or a reset can lose the host after ten seconds at most: the divergences
then name the slots whose program may hang. The guest's memory is shared with it.

A device that is a part of the machine, as a network card, follows it with `part`: pull the card, and the guest loses the device.
With `control` its program is told the serial number, part number and addresses that the machine has for the part, so that the
guest and the BMC show one card, after a swap too:

```yaml
slots:
  1: {part: card1, vfio-user: run/card, control: run/card.control}
```

The program has to take [the call](serve.md#a-device-that-is-told-which-part-it-is), else the slot stays empty. A card with
several devices has a slot for each, all with its `part`, and they [go and come together](serve.md#slots-with-one-part).

A device with SR-IOV has a socket for each of its functions. Say how many virtual ones there are, and where each is served, `%f`
being its number from 1:

```yaml
slots:
  1: {vfio-user: run/card, functions: {count: 16, vfio-user: run/card.vf%f}}
```

The program makes the socket of the physical function, the slot's own, last. The guest's driver turns the virtual functions on, by
`sriov_numvfs`. A new count is there from the next start of the node and power-on, not from a reboot of the guest. It takes the
project's QEMU, release `11.1.3-sineferro-5` or later. All slots of all nodes have at most 128 functions together, a plain
slot's one counted too. See [virtual functions](serve.md#virtual-functions).

A snapshot is refused while the host is on, as ever, and one taken while it is off holds nothing of the device: what the device
keeps is for its own program to save. See [the guest's PCIe slots](serve.md#the-guests-pcie-slots) for the rules.

## The PCI layout

With `pci-layout: true` in the settings file the guest is shown the PCI layout that the platform tree has for the computer at the
node's bundle: the root buses, the ports, the switches, and for each endpoint a stand-in with the numbers and the link of the
layout. A stand-in is present and does not work. Use it for a tool that lists PCI devices or reads how near they are to each
other, not for one that asks a driver: a driver may be loaded for a stand-in, and fails. It needs a QEMU that has
`pcie-placeholder`, as the project's does.

The guest has one PCI domain. On a server whose root ports each have a domain of their own the guest shows them as root buses of
that one, at other numbers, in the same order and with the same tree below; the run's divergences count them. So compare the tree
and the device numbers with the real machine, and not the addresses.

The guest's own disks and cards stay as they are beside it, so a tool that counts network cards counts the stand-ins too. A part
that the layout names is gone from the guest at the power-on after it is pulled, a switch with all that is behind it. What
cannot be shown is counted by reason in the run's divergences. A boot takes longer with a layout, a minute or more with some of
over a hundred ports: how long depends on the number of ports, on that of root buses and on the shape of the tree. See [the PCI
layout, in the guest](serve.md#the-pci-layout-in-the-guest) for the rules.

## The state of the machine

With `state-port: true` in the settings file a program in the guest reads the state of its own machine, such as temperatures,
health, link widths and parts that are gone, why a value cannot be read, and a part's PCI address in the platform's layout, as lines
of JSON from the port `/dev/virtio-ports/tyto.state`. It is the machine as it is, and not what the BMC shows. See
[the state of the machine, in the guest](serve.md#the-state-of-the-machine-in-the-guest).

## Files for the programs that show a GPU

Two programs beside tyto can show a guest the GPUs of its machine: `cuckoo` serves a [slot](#devices-in-pcie-slots) with a device
that the PCI bus lists and that does nothing, and `owlet`, in the guest, answers through NVML from the [state of the
machine](#the-state-of-the-machine). Each reads a file that says what the GPU is. The roost says that already, so tyto writes both
files from it, to the standard output:

```
$ tyto roost device --platform rack --bundle b1 --part gpu0 --with device.yaml > gpu0.yaml
$ tyto roost gpus --platform rack --bundle b1 --with product.yaml > gpus.yaml
```

What a roost does not have is never made up. It is left out, or you give it in the file of `--with`, whose members go into the
result as they are written:

| In the file | Comes from |
| --- | --- |
| **device:** the ids, the class, the best link | the part's function in the platform's PCI layout, the lowest that is no bridge; a best link that the layout does not say is required of `--with` |
| the subsystem, the revision, the trained link | the same function; left out where the layout does not say it, and the link where it was down |
| the serial number | the machine of the roost that `--machine` names; left out without it, and `cuckoo` is then given one as it starts |
| the ranges of memory, the vital product data, the serial number in PCI configuration space | `--with` alone |
| **gpus:** the GPUs and their order | the parts of the kind `gpu`, by PCI address, then those without one by name |
| the keys of the UUID, serial and part number, PCI address, fabric GUID, power state and health | the platform, each where the state port tells it of a GPU at least |
| the links | the parts with a link whose `board` is the GPU, by the numbers at the end of their names, which have the GPU's name in them |
| the faults | a GPU that is pulled, or left without firmware by a flash, is lost; more by `--with` |
| the keys of the temperature, the power and the module | the signals of the GPUs with the [`kind`][roost: roost.md#hardwareyaml] `temperature`, `power` or `module` |
| the keys of the slot and the tray index | the signal with the kind `slot` or `tray-index`, of the GPUs, of a part that carries them all, by its `board`, or of a part of the kind `chassis` |
| the key of the chassis' serial number | `--with` alone: a roost does not say which of its parts, or whether the rack around them, is the chassis that NVML means |
| `mokka`: the driver, the memory and all else of the product | `--with` alone, and required |
| the far end of a link | nothing: no roost has it |

A signal gives its key only where it is the one that fits. Where a GPU has two temperatures, say, or only a board that carries some
of the GPUs has a slot, or a signal has another `kind` at another GPU, or none there, no key is written, and a comment at the top
names the signals: name one below `keys`, by `--with`. The same goes for the signals of the GPUs that have no `kind`, which the
comment lists too. Better still, give them one in the roost.

A member of `--with` that the roost gives too is refused, and so is a key that the state port cannot tell. A trained link above
the best one is refused, and a platform without a PCI layout gives no device. Make the files again when the roost changes, rather
than edit them. The [reference](../reference/cli.md) has the flags.

## Media

A virtual media slot a client inserts into is fetched by the node, from the address the client gave, and attached as a read-only
USB device: a CD for an ISO 9660 volume, a USB disk otherwise. Four are held at once. The fetch is bounded: `http` and `https`
only, at most three redirects, none to an address with a login, which the insert refuses too, an image of at most 16 GiB, thirty
seconds without a byte, thirty minutes in all. [bounds.md](../bounds.md) has them all. The insert answers at once, as it does
without a host.

A boot that asks for a CD or a USB disk while an image is still on its way waits for the fetches, up to a minute. One that asks
for anything else goes on at once. See [cables and virtual media](serve.md#cables-and-virtual-media).

## Identity and disks

The guest reads its identity (manufacturer, model, serial number, UUID and SKU, and the first chassis's) from the
machine, so a tool that reads the guest's DMI data and one that reads Redfish see the same. Only the asset tag of a
guest that is [set up by cloud-init](cloud-init.md) is always `OpenStack Compute`. A value that changes while the guest
runs, as an asset tag that a client writes to the chassis, is there after the computer's next power-on or reset, as a
server's firmware writes its tables when it boots. That is any reset that a client or the operator asks for. A reboot
that the guest makes by itself does not show it, unless a boot request or a boot order was waiting for that boot. The
guest has one NVMe disk for each drive of the system's Storage resources, or where they list none, the one that the
platform's `install` names. The disks are files in the node's directory, `disk0.raw`, `disk1.raw` and so on, made sparse
the first time and never changed after: put an image at `disk0.raw` before the first start, and the guest boots it. See
[identity and disks](serve.md#the-guests-identity-and-disks).

An [image installed on the computer](operator.md#install-an-image-on-a-computer) is not written to them. The machine kills the guest
as the install begins and starts it once it ends, from the disks as they were.

## The directory and its lock

Node *i* of `--count` keeps its files in `directory/node-i`, made with mode 0700 and locked while the node runs. A second node, or
a second tyto, on the same directory refuses to start. One that starts right after another was killed waits up to two seconds for the
QEMU of that one to end. Give the node a new directory when the machine's drives change.

## What the node refuses on a VM host

| act | answer | because |
| --- | --- | --- |
| `machine-console-write` | 409 `guest-console` | the guest reads its console itself |
| `clock-advance`, `clock-scale` | 409 `host-vm-clock` | the guest's RTC runs at the real rate |
| `snapshot`, `snapshot-take`, `restore`, computer on | 409 `host-on`, `snapshot-host-on` | a process is no part of a snapshot |

[operator.md](operator.md#errors) lists the reasons. A move to another firmware level leaves the guest running.

## Test against it

A tool under test uses the node as it uses any other: Redfish, IPMI and serial over LAN. For tyto's own tests there are three
more layers:

- The units replay recordings of what crossed the program's monitor and console, and run without QEMU.
- The journeys run a guest of tyto's own in a real QEMU. `make journeys` needs `TYTO_TEST_QEMU` to name the program,
  with `qemu-system-aarch64` beside it, and refuses to start while the host's one-minute load is above its CPU count
  (`TYTO_TEST_ANY_LOAD=1` runs anyway). It builds the guest from a pinned kernel that `scripts/guest-kernel.sh` fetches
  into a cache, runs the host tests of `node/e2e` and the guest's own boot test, then the journey scenarios on that host.
- `make scenarios HOST=vm` runs the journey scenarios (`host-provision`, `host-run`) of a roost, `ROOST=<dir>`, on VM
  hosts. A scenario that needs an act the node refuses, or a machine with no host, no drive or a console on the second port,
  is `n/a`; see [scenarios.md](scenarios.md).

[development.md](../development.md) says how the journeys are recorded and gated.

[roost: roost.md#hardwareyaml]: https://github.com/sineferro/roost/blob/main/docs/reference/roost.md#hardwareyaml
