# Run a BMC from its firmware image

By default a modelled node's BMC is tyto's simulated controller. `--emulate` has the node run the BMC's own firmware image
in QEMU instead. The firmware is then the BMC: its Redfish tree, its accounts, its sessions and its IPMI are its own. tyto
plays the board around it, the power lines, the parts on its buses and the host's side of the host interface, from a machine
that it models as it does for the simulated controller.

This guide walks you from an image to a served node. [serve.md](serve.md#run-the-bmc-from-its-firmware-image) is the
reference for how the node behaves and [the emulation file][roost: roost.md#emulationcontrolleryaml] for every key.
What is described here is tried under QEMU with public OpenBMC images. tyto makes no claim that an image runs, or a board
answers, as it would on real hardware.

Beside this guide you will want:

- [serve.md](serve.md#run-the-bmc-from-its-firmware-image), how an emulated node serves;
- [operator.md](operator.md) and [operator-api.json](../reference/operator-api.json), the calls that read and act on the machine;
- [the roost reference on the emulation file][roost: roost.md#emulationcontrolleryaml], every key of the emulation file;
- [the command line reference for `tyto fw`](../reference/cli.md#tyto-fw), the flags of the probe.

## What you need

- A firmware image, a public OpenBMC build for a board that QEMU has, such as `ast2600-evb`, `romulus-bmc`,
  `catalina-bmc` or `gb200nvl-bmc`. tyto ships none and never fetches one.
  [Unpack it](#unpack-the-image) before you give it to tyto.
- QEMU for Arm, `bin/qemu-system-arm` of the project's
  [QEMU build](https://github.com/sineferro/qemu-build/releases), release `11.1.3-sineferro-5`, or any of 11.1.4 and
  later, whose patch queue adds what emulating a BMC needs that upstream QEMU lacks. The [POST codes](#the-hosts-post-codes)
  and the [eSPI bus](#the-host-on-the-espi-bus) need `11.2.0-sineferro-4` or later. `scripts/fetch-emulation.sh`
  fetches the release that CI pins. Stock QEMU is not enough for most boards.
- A roost with a platform tree for the machine, and in it an [emulation file](#the-emulation-file) for the controller.
- On Linux, a QEMU built with seccomp, or `--no-sandbox` ([the sandbox](#the-sandbox)).
- About 1 GB of memory and a couple of processors for each emulated controller, beside the host's own.
- Disk for the drives. tyto writes each flash drive of the emulation file in full and copies the image's pieces into
  each drive, so a run takes about the size of its flashes and what the pieces hold in disk where its directory is: the
  temporary directory or `--out` for the probe, the settings file's `directory` for a node. In an eMMC drive the blank
  rest and the zeros of its pieces take none. A flash drive is at most 4 GiB and an eMMC drive at most 64 GiB, and what a
  run writes (each flash's size and what is not zero of each eMMC drive's pieces) is at most 16 GiB.

## Unpack the image

Published images often come compressed, and `--image` takes the flash image itself, not the download. Of the five
that `scripts/fetch-emulation.sh` pins, and fetches and unpacks, three come as an `.xz` file, one as a `.tar.gz` archive that
holds the image among other files, and one as it is:

```
xz -dc image.static.mtd.xz > image-bmc
tar -xzOf ast2600-default-image.tar.gz ast2600-default-image/image-bmc > image-bmc
```

tyto reads the image as raw bytes. An image published as qcow2 is converted to raw first, with QEMU's own `qemu-img`:

```
qemu-img convert -O raw image.qcow2 image-bmc
```

### An image that boots from eMMC

Without `--emulation` the probe puts the image whole at 0 of one flash of its size, as a flash-booting board wants. An
image that boots from eMMC needs an emulation file from the first run, given with `--emulation`, whose `storage` puts it
on an eMMC drive:

```yaml
storage:
  - {as: flash, size: 128MiB}
  - {as: emmc, index: 2, size: 4GiB, pieces: [{at: 0}]}
```

- The image is laid out as QEMU's eMMC wants it: the boot partitions first, the user area after them. QEMU's
  documentation for the board's machine shows how such an image is built. The piece puts it whole at 0 of the drive.
- The first drive is still a flash, the boot flash, left blank with no pieces. Its size is that of the board's flash
  chip, 128 MiB in the example: the emulator refuses to start with a flash of another size, and says so in its last
  messages, which the report quotes.
- The eMMC drive's `index` is the one at which the board's QEMU machine attaches its eMMC, 2 in the example. QEMU's
  documentation for the machine, or its functional test for the machine, gives it as the `index` of the `if=sd` drive.
- The drive is at most 64 GiB. What is not zero of the pieces put on it, and the flashes beside it, come to at most
  16 GiB (see the limits below), so an image that is mostly blank is put whole on its drive.

## Ask the image what it wants

`tyto fw probe` boots an image with no machine behind it and reports what it looked for:

```
tyto fw probe --emulator /opt/qemu/bin/qemu-system-arm --machine ast2600-evb --image image-bmc --out probe-out
```

The report says how far the boot got (`loader`, `kernel`, `init`, `login`, `redfish`) and when, how long the console had
been silent at the end, the restarts, the units that failed to start or were started again with no stop between (most
often a service whose process ended once it was started, on purpose or not; systemd shows that only while it starts up),
the GPIO lines the console says were not found, the lines the image's device trees name, the inputs the firmware
watches, the pins of the main GPIO controller the firmware drove, where the emulator traces them with its `log` backend
the I2C addresses nothing answered, and how each in-band interface answered. After the report it prints an emulation
file as far as the run tells. `--out` keeps both, as `report.txt` and `emulation.yaml`, with the console in
`console.log`.

Where the stage at the end is the loader's and the console had then been silent for 60 seconds or more, the report says
so: the boot stopped there, or its kernel writes to another console. The probe cannot tell the two apart.

The exit code is 0 when the service root answered and 1 when it did not. A slow or loaded machine needs a longer `--within`
than the default 5 minutes. To probe again with a change, give your file with `--emulation`: any file `tyto serve` takes
will do. The probe leaves out of its run the parts that need the platform tree around them, the `pmbus`, `pldm` and
`cpld-config` parts, the held flashes and the chipset's flash, and its report lists each by kind and place; the file it prints
still holds them, so the loop keeps them. The
[command line reference](../reference/cli.md#tyto-fw-probe) lists the flags.

## The emulation file

`platforms/<tree>/emulation/bmc.yaml` says how one board runs a firmware. Start from the file the probe printed and add what
only you know about the board, then check the roost with `tyto roost check`.

| Key | What you say there |
|---|---|
| `machine` | QEMU's machine type, and its options and memory where the board's own will not do |
| `storage` | the flash and eMMC drives, and which parts of the image go where |
| `environment` | variables kept in the boot environment, such as the MAC of each port |
| `network` | the network ports, one of which serves Redfish |
| `lines` | the pins the firmware drives or reads: power, reset, NMI, power good, the buttons and more |
| `kcs` or `ssif` | the interface the host talks IPMI to the firmware over |
| `post-codes` | `true` where the firmware watches the host's I/O port 0x80 |
| `espi` | that the BMC is wired to the host's chipset by an eSPI bus, the signal that is the chipset's temperature, and the flash that belongs to the chipset |
| `console` | the BMC's serial port that the host's console arrives on |
| `i2c` | the parts tyto plays on the board's buses |
| `adc` | the rails of the board that the firmware measures on the controller's own [analog inputs](#the-rails-on-the-analog-inputs) |
| `clock` | where the firmware keeps its date, for a board without a clock chip in `i2c` |
| `links` | the network that joins the BMC to a second controller, an HMC |
| `usb` | the hub through which the firmware gives the host USB devices, such as virtual media |
| `ready` | how long a start may take before it is told as not ready, 3 minutes by default |

Each part of `i2c` is at an address of a bus, and its `kind` says what tyto plays there:

| `kind` | The part |
|---|---|
| `sensor` | a temperature sensor, which follows a signal of the machine |
| `eeprom` | an EEPROM that holds a FRU device of the BMC's IPMI |
| `cpld` | a CPLD's registers: presence, power and firmware versions of the machine's parts |
| `cpld-config` | the port through which the firmware programs a CPLD |
| `clock` | a real-time clock chip, which tells the controller's time |
| `pmbus` | a PMBus power part, which reads signals of a component |
| `pldm` | a PLDM firmware device reached by MCTP over I2C |

The reference says which other keys each kind takes.

### What tyto plays

The reference holds a file to its form. What tyto can do of it is less, and is listed here:

| What the file names | What tyto has |
|---|---|
| the `chip` of a `clock` | `nct3018y` |
| the `chip` of a `pmbus` | `mp5990` and `xdp710`, which take no `shunt`, and `ltc4287`, which needs it; each reads `vin`, `vout`, `iout`, `pin` and `temp` |
| the `chip` of a `cpld-config` | `lcmxo2-4000hc` and `lcmxo3lf-4300c` |
| the `rtc` of `clock` | `two-counter` |
| the `format` of a `holds`, of a drive or of the chipset's flash | `ffs` |
| the `pin` of a line | `gpio`, a bank `A` to `Z` or `AA` to `AC`, and a digit 0 to 7 |
| `console` | `ttyS0` to `ttyS12`, but for the port of the firmware's own console |
| `i2c` and `adc` | on the BMC's board alone, not on that of a second controller |

`tyto roost check` refuses a recipe that asks for anything else, whatever level it is for, as does `tyto fw probe
--emulation`. `tyto serve --emulate` refuses the recipe that it would run; a node with a simulated controller reads none:

```
tyto roost check: platforms/site/emulation/bmc.yaml is refused: it asks what the simulator cannot do: /recipes/0/i2c/2/chip: a power part that tyto does not play
```

## Finding your board's wiring

The KCS channel, the serial port of the host's console and the power lines are facts of your board and its image. Find them
from the probe's report and from the firmware's console log, `console.log` in the probe's `--out`, along with what the
board's documents and device tree say.

tyto never changes an image: what the board has to tell it goes in by [`environment`](#the-emulation-file). An example is the
clock. QEMU runs the AST2600's counter at 1 GHz, and a firmware that takes it for 1.2 GHz loses one second in six. Have the
boot command run `fdt set /timer clock-frequency "<1000000000>"`.

The report has these parts for it:

- **The lines the device trees name.** The probe reads the device trees in the image, up to eight that each name a
  controller not found in one before, says `and more` where there is another, and lists the lines each GPIO controller
  names, under the controller and its kind: the main GPIO controller (the SoC's at the lowest address, by pin, such as
  `gpioP0`; none where that one names no line), another GPIO controller, a serial GPIO controller, an I2C GPIO expander
  or another controller. The names are the board's own, such as a power button or a power-good line, and are the best
  start for `lines`. Lines of a serial GPIO controller or an I2C expander cannot be wired.
- **The inputs the firmware watches.** The pins of the main controller that are inputs with their edge interrupts on,
  each with its name where the device tree gives one. The firmware waits on these, so a power-good line or a button is
  among them where it is on the main controller. An input the firmware only reads now and then is not told apart from an
  untouched pin.
- **The I/O ports of the host the firmware watches for POST codes**, `none` where it watches no port. Where `0x80` is the first
  of them, the emulation file that the probe prints has `post-codes: true`. This needs nothing of the emulator but the SoC's
  registers, so it says nothing of whether your QEMU can give the firmware the codes.
- **The pins the firmware drove**, each as `rest 0, last 1, changes seen 37`: its level at rest, its last level and how
  often it was seen to change, with its name. The pins are read every so often, so a count is a least. A restart puts the
  pins back and is not counted, but the firmware driving a pin again after it is, so weigh a count against the restarts. A
  pin that changes all the time is a heartbeat or a status light, not a power line; a pin set once at boot is a level,
  such as a select line. A power output changes when the firmware turns the host on or off, and seldom otherwise.
- **The I2C addresses nothing answered**, each with the kernel driver the console says took it: one of a fixed list of
  names, such as `at24` for an EEPROM or `pmbus` for a power part, `another driver`, or `no driver on the console` for one
  a program asked for, as a scan of the bus does, or one whose driver the console did not tell of. A bus is matched by
  its number, and the kernel numbers its buses by the device tree's aliases or else in the order it found them, so the
  numbers can differ from the emulator's; a kernel booted `quiet` tells of no driver at all. The driver says which `i2c`
  part to play there. The trace ends before the in-band interfaces are asked, so the SSIF's own address is not among
  them.
- **The in-band interfaces.** Once the service answered, each KCS channel from 1 to 4 and the SSIF the emulation file
  names is asked for the device id, each for at most 90 seconds and within `--within`: a KCS channel is sent it once and
  waits up to a minute for the start of the answer, and the SSIF is sent it again where the firmware gave none. The
  console's parts of the report take in the time of the asks. Each says `answered` with the completion code and the time
  taken, `took no byte of the request` (nothing in the firmware serves that channel), `took the request, no answer`,
  `not wired` (the emulator has no such channel, or the file names no SSIF), `refused` (the firmware takes no read over
  SMBus), `an answer that breaks the interface's rules` (which a channel the firmware serves but left in an error state
  gives too), `the firmware restarted before it answered`, `no firmware ran to take it`, or `not asked` and `not asked
  to its end` with the reason, the bound or an interrupt.
  Where the firmware restarted after its service first answered, the report says that the asks fell in a restart: what
  they got then says nothing about the channels, so probe again.

From these:

- **The power lines.** A pin the firmware drove is not thereby a power line. Wired as `power-out`, a pin that toggles all
  the time presses the machine's power button again and again: leave out any pin with many changes. Match the names the
  device trees give with the inputs the firmware watches and the pins it drove, and check each line by asking the firmware
  to turn the host on and off and seeing that the machine follows. Where the board's power-good lines are listed under a
  serial GPIO controller, see the limits below.
  Every line needs `active`, the level that means asserted. A name that ends in `_N` or `-n` usually says `low`; where the
  name says nothing, try one and see that the machine does what was asked, then the other. A chassis control line, which
  the firmware holds for as long as the host is to have power, also needs `mode: level` on `power-out`; without it each
  assertion is a press of a power button. With the pins and levels of your board:

  ```yaml
  recipes:
    - # the recipe's other keys
      lines:
        power-out: {pin: gpioA0, active: high, mode: level}  # chassis control
        power-good: {pin: gpioA1, active: high}
  ```
- **The KCS channel**, `kcs`. Take the channel the report says answered, with a code of `0x00`. A channel that
  took no byte is not served by the firmware. Where none answered, the console log shows which channels the kernel set up;
  try one at a time, turning the host on with `machine-button`, and a BIOS ask that gets no answer is logged by the node as
  `the firmware did not answer in time`. A slow or loaded machine can give the same with the right channel.
- **The host's POST codes**, `post-codes`. Take it from the report's list of the host's I/O ports. A firmware that watches the
  port usually has a service that keeps the codes. See [the host's POST codes](#the-hosts-post-codes).
- **The eSPI bus**, `espi`. Probe with `--emulation` and a file that says `espi: {}`: the report then lists the channels of
  the bus that the firmware readied, for which it has a driver. One that readied none has no use for the key.
- **The console's port**, `console`. The console log shows the port that the firmware's console server takes for the host.
  It is used only with a [host virtual machine](host-vm.md).

## Serve the node

The settings file that `--vm` names takes `emulator`, the program that runs the image, and `directory`, where the node keeps
the controller's files. Add `qemu` to have the host run as a virtual machine as well
([host-vm.md](host-vm.md)); without it the host is simulated.

As an example, take the public OpenBMC image for `ast2600-evb` that `scripts/fetch-emulation.sh` pins. The test
roost's `host` platform has no emulation file of its own, so copy the roost and add the one written for that image:

```
cp -r testing/roost myroost
mkdir myroost/platforms/host/emulation
cp testing/emulation/roost/platforms/host/emulation/bmc.yaml myroost/platforms/host/emulation/
tyto roost check myroost
```

That file is for that one image: it names the image's power lines by editing its boot command. Then:

```
$ cat vm.yaml
emulator: /opt/qemu/bin/qemu-system-arm
directory: vms
$ export TYTO_ADMIN_TOKEN=a-token-of-16-bytes-or-more
$ tyto serve --roost myroost --platform host --emulate bmc --image bmc=image-bmc --vm vm.yaml \
    --addr 127.0.0.1:8443 --ipmi-addr 127.0.0.1:8623
```

The firmware takes its own time to boot, minutes rather than seconds on a machine without spare processors. Until it
answers, the node refuses connections; after that, `curl -k https://127.0.0.1:8443/redfish/v1` gets the firmware's own
service root. You log in with the image's own accounts, not with `--accounts`, and tyto generates none.
[Finding the login](#finding-the-login) says where to learn them. A public image's default password is public, so keep the
listeners on loopback unless you mean otherwise.

### Finding the login

tyto does not know the image's accounts, and the probe does not report them. Look, in this order, at:

- the documentation that comes with the image;
- the build it came from: the settings that made it name the users and set their passwords;
- for a public OpenBMC build, the OpenBMC project's documentation, which states the default account of such builds.

The first start builds the flash from the image in `vms/node-1/bmc` and later starts use it as it is, with whatever the
firmware has written there. To start again from an image, [replace the controller](#take-an-emulated-controller-out), or stop
the node and remove that directory.

A recipe may list the images it was tried with by their SHA-256. Another image runs, with a warning in the log.

### A second controller

`--emulate hmc` runs the controller behind the BMC from its own image, with its own `emulation/hmc.yaml`, and
`--emulate bmc,hmc --image bmc=FILE,hmc=FILE` runs both. The BMC reaches the HMC through a `links` entry of `bmc.yaml`.
With only the HMC emulated, the simulated BMC logs in to it with `hmc-user` and `hmc-password` of the settings file.

## What the machine owns and what the firmware does

The machine is the truth about the hardware: what is powered, what is present, what each part reads and which firmware it
runs. The operator API reads and acts on it as on any modelled node: AC loss and return, the buttons, the host. The firmware
sees the machine only through its wires, and what it believes may lag or differ.

The firmware's surfaces are forwarded byte for byte. tyto reads no request and rewrites no answer.

The numbers of the board are the machine's too, where the board has a place that the firmware reads them from:

| The number | Its place | When the firmware has a new one |
|---|---|---|
| the MAC address of an interface | the `network` port of the same name, and each variable of `environment` that is `{mac: PORT}` | at the controller's next start |
| a serial or part number, or another text of a FRU device | the `eeprom` of `i2c` that holds the device | the EEPROM has it at once, and the firmware when it reads it again |

`--identity` [states them for the start](serve.md#state-the-numbers-of-a-part), and `machine-identity`
[changes them later](operator.md#change-the-numbers-of-the-hardware). A port is the interface that has the port's name as its `Id`,
of the first manager of that controller in the capture. One that the capture lacks has an address that tyto makes up, another for
each controller that is put in.

- **A start** is the first one, a return of AC, the controller put back or a new one in its place, `controller-reset`, a reset to factory or a reboot of the firmware itself. Where
  an address changed, a reset or reboot starts the emulator's process again with the new network card. The rest of the flash stays, but
  for a reset to factory.
- **The variables of `environment` are the board's.** One that a user set inside of the firmware, such as another `ethaddr`,
  is written over at the next start, reset or reboot, since the machine and its board would tell two addresses otherwise. Change it
  by `machine-identity`. Where the firmware changes such a variable once more after a reset that wrote it over, it boots with its own
  until AC returns, and the log says so. All other variables stay as the firmware wrote them.
- **A number of the controller with no such place is the firmware's own**: a UUID that it makes up, or a serial number that it keeps
  in its flash. tyto refuses to state or change it, since nothing would show it.
- **The numbers of the system, the chassis and the parts, and the addresses of the computer's interfaces, are the machine's**, place
  or none. A guest and a FRU device in an EEPROM have them. What the firmware's Redfish shows of them is what it read there.
- **A firmware may keep an address of its own** in its flash, as a user's network settings can, and use that in place of the network
  card's. tyto does not read those.

## The host's POST codes

A BIOS writes a byte to I/O port 0x80 at each step of its POST, and a BMC that watches the port keeps them, so that a boot that
stops can be told by its last code. With `post-codes: true` in the recipe the firmware sees the codes of the machine's POST:

- They are the codes that the platform states for the simulated BMC, with the
  [`post-code`][roost: capabilities.md#post-code] capability of the BMC's set: `init` through the POST's states in turn, and
  the captured code when the boot is complete. A code is one byte in hexadecimal, `92` or `0x92`. The firmware is given nothing
  at a state whose code is something else, and none at all where the set does not have the capability; the log says both as the
  node starts. `off` is what a simulated BMC shows for a host without power. No host writes it, so the firmware does not get it.
- A boot that hangs at a state (the `post-hang` fault) leaves that state's code as the last. One that finds nothing to boot
  has written every code but that of the boot's end.
- The machine never waits for the firmware. A code that the firmware does not take within 5 seconds is dropped, and the log
  has a line for the boot with how many were:

  ```
  POST codes of the host that the firmware did not take within 5s, in one boot: 3
  ```
- Codes are lost as they are on a board. While the BMC restarts, is out, or is replaced, the host goes on with its POST, and
  what it wrote then is not given to the firmware later. The firmware is not watching the port until late in its own boot, and
  what is written before that is lost without a line in the log, since the port does not say that nobody watches it.
- With a [host virtual machine](host-vm.md) they are still the codes of the machine's POST, not of the guest: tyto does not see
  what the guest's firmware writes to port 0x80. The code of the boot's end, and those of the states that the POST had not come
  to by then, come when the guest's firmware hands over to its OS.

The emulator must have the port: the properties `snoop0` and `snoop1` of its LPC device, which the project's QEMU
has from release `11.2.0-sineferro-4` on, and stock QEMU does not have. Without them the node runs as if the recipe did not name
the codes, and the log says so once:

```
the emulator has no port for the host's POST codes, which the recipe names: the firmware is given none
```

What the firmware makes of the codes is its own. An OpenBMC image that keeps them shows them in Redfish as the `PostCodes` log of
its system, with its newest boot first. It sorts them into boots by when it sees the host's power change, so a code that comes
close to that can be under the boot before, or missing.

## The host on the eSPI bus

Many boards wire the BMC to the host's chipset by eSPI. Where the recipe says `espi`, tyto plays the chipset there:

```yaml
recipes:
  - # the recipe's other keys
    espi:
      temperature: chipset.temp  # a signal of the machine, in degrees Celsius
      flash: {size: 64MiB, holds: {component: bios, firmware: fw, format: ffs}}  # left out: the BMC reaches none this way
```

- **The wires.** The firmware sees the computer's power and resets on the virtual wires: `SLP_S5#`, `SLP_S4#`, `SLP_S3#`,
  `SUS_STAT#` and `PLTRST#` go up in that order as it is powered on, and down as it is powered off, cycled or loses AC. A reset
  lowers `PLTRST#` alone, for 10 ms. Before `PLTRST#` goes down the firmware is warned by `HOST_RST_WARN`, and has a second to
  acknowledge it. One that has not readied the channel is not warned. They follow the machine, whoever turned it on or off, and
  whether its host is simulated or a [virtual machine](host-vm.md).
- **OOB messages.** The firmware may ask the chipset for its temperature and its clock. The first is the signal that `temperature`
  names, in whole degrees, or `ff` where the key is left out or the signal has no valid reading. The second is the computer's
  clock, in UTC. Any other request is taken and gets no answer.
- **The chipset's flash.** On a board whose BIOS flash belongs to the chipset, the firmware reads, writes and erases it over the
  bus. tyto carries each request out on the file `chipset.img` of the controller's directory. As on a chip, a write only
  clears bits, and an erase sets those of whole blocks, of 4, 64, 128 or 256 KiB. A request past the end fails and changes
  nothing. All of the flash can be written: tyto has no regions and no lock of the chipset's. When the host reads it is told under
  [Flash the parts](#flash-the-parts).
- **A restart** of the firmware, of the node, or another controller in its place finds the wires at the computer as it is then.
  What passed meanwhile is not played again.

The machine waits for none of this. Only a request over KCS or SSIF and a POST code are held, for at most 3 seconds, until the
wires show the computer that makes them, so that a firmware sees a boot's `PLTRST#` before the boot's first request or code. An
emulator that takes the connection and then says nothing holds the first of them, and not the ones after it. One that speaks
another version of the device's protocol has nothing on its bus, and the node logs that once.

The bus needs an AST2600 and an emulator with the device `espi-extern`, which the project's QEMU has from release
`11.2.0-sineferro-4` on. With one that lacks the device, the node logs `the
emulator has no espi-extern device: nothing is on the firmware's eSPI bus` as it starts, and runs the firmware without it. The
chipset's flash is then neither built nor read, and the BIOS stays at the version the machine has. With a
machine type that has no eSPI controller, the emulator refuses to start.

tyto does not play the processors' temperatures. The POST codes go by a [way of their
own](#the-hosts-post-codes). A BIOS flash that is the BMC's own is a drive with [`holds`](#flash-the-parts), however the board
brings it to the host.

## The rails on the analog inputs

A BMC measures the rails of its board with its own analog-to-digital converter. An emulator gives such an input no voltage of
its own: it reads something else each time, and a firmware that watches the rail raises alarms that mean nothing. With `adc`
in the recipe, each input has the volts of a signal of the machine:

```yaml
    adc:
      - engine: 0
        reference: 1.8
        channels:
          - {channel: 0, signal: board.p12v, ratio: 0.1124}
          - {channel: 6, signal: board.p1v2}
```

The board's device tree and the firmware's configuration say what to write:

- **`engine` and `channel`** are the converter and its input. In a Linux device tree they are `adc0` or `adc1` and the number
  that `io-channels` gives. A device tree that lists the inputs under `iio-hwmon` numbers the firmware's sensors in that order.
- **`reference`** is the voltage of the supply that `vref-supply` names. Leave it out where the device tree has none.
- **`ratio`** is what the board's divider leaves of the rail, which is the `ScaleFactor` of an OpenBMC `ADC` sensor. Leave it
  out where there is none.
- **`signal`** is a signal of `hardware.yaml` in volts. State one for each rail, at the volts that the rail is to have.

The inputs are set before the firmware runs, and follow the signals from then on. To take a rail out of its limits, set its
signal ([operator.md](operator.md)): the firmware's sensor follows and raises its own alarm. A signal that cannot be read, as
of a part without power, is 0 V at the input. An input has no noise, no error and no settling.

The emulator must have the inputs: the properties `adci[N]` and `vref` of the engines of its converter, which the project's
QEMU has from release `11.2.0-sineferro-6` on, and stock QEMU does not have. A node whose recipe names an input does
not start without them, nor where the controller has no such engine or channel:

```
emulated: the emulator cannot be given an analog input that the recipe names
```

## Take an emulated controller out

[`machine-remove`, `machine-reseat` and `machine-replace`](operator.md#replace-the-bmc) work on a controller that runs its firmware
in an emulator, and on a part that carries one. The computers run on. The controller has to be a part of the machine: a component
of the platform's [`hardware.yaml`][roost: roost.md#hardwareyaml], such as `bmc: {kind: bmc}`. The test roost's `host` platform has
none, so add it to the copy to try this there; without it the calls answer 400.

- **Out**, its emulator is killed, as at a loss of AC: what the firmware had not yet written to its flash is lost, and what it was
  writing into a part is cut. Nothing starts it while it is out: no return or cycle of AC and no reset, which is refused with
  `absent`. The node refuses connections meanwhile.
- **Back in by `machine-reseat`**, it starts on its flash, eMMC and boot environment as it left them, so its accounts and settings
  are there.
- **Another one by `machine-replace`** starts from a fresh copy of its image, with the boot environment of a first start and its own
  MAC address. The old one's storage is deleted as the new one goes in, since nothing can bring it back. The first one's
  serial number brings its address back, on a fresh copy too. A flash that a part of the machine holds, as the host's, is that
  part's and stays.
- **The image has to be there still**, the one that the node was started with. Where it is not, the new controller starts nothing:
  the run lists a failure, the controller is lost, and each AC cycle or reseat tries again.
- **A power line read as a level** orders nothing by where the firmware first has it after such a start, so a computer that is on stays
  on. What the firmware does with its lines after that, it does to the computer.
- **After a restart of the node itself** the machine is as the roost says, with every part in and the numbers of the start, while the
  directory holds the storage of the controller that was in last. Remove the directory to have the first start's too.

That real firmware finds its computer on and leaves it so depends on the firmware. That a pull loses only what was not written yet
is taken to be so of real hardware, and was not measured on any.

## Flash the parts

The firmware may flash what its board lets it reach. tyto plays the part, and what the part then holds becomes a fact of
the machine:

- **The host's flash**, a `storage` entry with `holds`, or the [chipset's](#the-host-on-the-espi-bus), `flash` of `espi`. The host
  reads it as its POST begins, at each power on and each reset, whoever caused it: tyto makes the version on it the machine's
  active one before the BIOS asks the BMC for anything. A flash that holds no image the part would run leaves the version marked
  as failed.
  - What is on the flash has the last word: a version that the operator gave the part by `machine-firmware` lasts until the next
    start.
  - While the controller is out, the flash is not read. The first start with one in reads it.
  - A recipe with neither `kcs` nor `ssif` gives the BIOS no way to the BMC. There the flash is read only as the firmware
    asserts its power line for a computer that is off, and not at a reset or an operator's power on.
- **A PLDM device**, `kind: pldm`. The device takes an image of at most 64 MiB, counts and hashes it, keeps none of it, and
  the version it was told becomes the part's. The firmware must also have an MCTP node on the bus and be told of the
  endpoint, which the file alone does not do.
- **A CPLD**, `kind: cpld-config`. The design is opaque to tyto: it keeps the usercode and whether it was written whole. It
  takes force when the part configures itself again, such as after AC returns, not after a power cycle of the computer.

Which firmware kinds a part has is declared in the tree's `hardware.yaml`, and the versions a node starts with come from its
capture or bundle. A BMC's update of its own flash is the firmware's
own affair: the node reads none of it and the machine's versions do not change by it.

## What is refused

Whatever needs a request read or an answer rewritten is refused with 409 and the reason `bmc-emulated-request`: faults that
set a status or a code, truncate or expire answers, or match a method or path, as well as pins and desync. Faults on the
connection or datagram itself still work: `reset`, `hang`, `latency`, `ipmi-latency` and `ipmi-drop`.

Operator calls that belong to the simulated controller are refused with the reason `bmc-emulated-simulated`, and snapshot
and restore are among them. tyto cannot save and put back an emulated node's state, the flash of its parts included. The
node's clock cannot be scaled or advanced, since the firmware runs on wall time.
[serve.md](serve.md#what-an-emulated-bmc-serves) has the full list.

## The sandbox

The firmware is not trusted. It runs in QEMU's seccomp sandbox, with no route out, and only its HTTPS and IPMI over LAN ports
are forwarded, beside those a link names. Only Linux has the sandbox: on macOS and the BSDs, or with a QEMU built without
seccomp, give `--no-sandbox`, to `serve` and to `fw probe`. Without it nothing filters the program's system calls.

## Limits

- A link carries all the firmware's connections to its peer over one stream, so it serves one connection at a time:
  connections open at once mix their bytes. Toward an emulated peer the stream is cut, and the emulator makes it again,
  once the peer takes nothing for 10 seconds or the BMC's firmware takes nothing of the answer for a minute.
- A peer cannot refuse a connection over a link. Where an emulated peer's port refuses, or its firmware is not up, tyto
  drops the stream, but the emulator does not end the firmware's connection: a request there gets no answer and ends at
  its client's own timeout.
- A snapshot holds no part's flash, neither a drive's nor the chipset's, and an emulated node takes no snapshot at all.
  What the firmware and the parts have written stays in the node's directory only. It takes none while its controller is out, or after that was replaced, either.
- tyto does what the firmware's lines say. An image whose state manager has no hard-off service can answer a Redfish
  `ForceOff` with success and move no line, and the host stays on. Shut it down through its OS, or hold the machine's power
  button with `machine-button-hold` ([operator.md](operator.md#press-and-hold-a-machines-button)).
- POST codes come on port 0x80 alone, a byte each. A firmware that watches another port, or that has port 0x80 on the second of
  the SoC's two channels, is given none.
- Only a host virtual machine has an OS to talk to the firmware in-band, to use its console port or to join its USB
  devices. With a simulated host, tyto only plays the BIOS, which asks the firmware for the boot options.
- An image may need what tyto and QEMU do not play: a root of trust that must answer, an encrypted image, or a part that
  QEMU does not model. The probe's report is where to look first.
- In-band IPMI over a BT interface is not wired, only over KCS and SSIF. A firmware that serves its host over BT cannot be
  asked in-band.
- A host whose firmware expects its processor's service engine, or a power sequencer that tyto does not play, cannot be
  powered by the firmware. The operator's power button still turns the machine on and off.
- A board that keeps its boot environment on eMMC cannot have it set by `environment`, which writes the boot flash. A
  firmware that there picks a new MAC at each boot can lose its forward after its own reboot, and then answers no one:
  restart the node.
- An emulated firmware keeps its own short timeouts, such as how long its in-band driver holds an answer. On a saturated
  host the guest misses them however long tyto waits, and in-band requests fail. `make emulation` refuses to start
  while the host's one-minute load is above its CPU count (`TYTO_TEST_ANY_LOAD=1` runs anyway); give `tyto serve` a
  host with room to spare.
- A vendor's firmware can differ from the public builds in ways that none of them shows.
- An I2C GPIO expander whose pins are power lines is not modelled yet, and nor are power lines for more than one computer.
- Power-good and other lines on a serial GPIO controller (SGPIO) cannot be driven: the emulator does not model one, so an
  image that waits on them for the host's power never sees it come. The probe's report says when lines sit on one.
- An image whose own Redfish offers no reset target for its system cannot have the host's power driven through Redfish.
- A firmware that aggregates a satellite controller needs a recipe that gives it one, through `links` to a
  [second controller](#a-second-controller); none is provided.
- A flash drive is at most 4 GiB, an eMMC drive at most 64 GiB, and a run writes at most 16 GiB: each flash's size, and
  of each eMMC drive's pieces what is not zero, counted in blocks of 64 KiB as the drive is built. Drives already in the
  directory are not built again and not counted. A recipe whose flashes alone pass it is refused when the file is
  checked; one whose image does, when the drives are built, with "the drives would write past the bound on what one
  build writes", which leaves none.
- Each flash, the chipset's too, is written in full and each piece of the image copied, so a probe, and a node's first
  start, take that much disk in their directory: the blank rest of an eMMC drive and the zeros of its pieces take none. A reset to
  factory builds a new set beside the old before it replaces it, so the directory briefly holds both. A new controller's set is built once the old
  one's is gone. A probe removes
  its run directory when it ends; a node keeps its drives until you remove its directory.
- A large image is read in full to identify it each time a node or a probe starts and at each reset to factory, and
  again to build the drives that are not there yet, at a first start and at each reset to factory. A new controller takes the
  same as a reset to factory. So an image of 16 GiB
  adds that much reading to each.

[roost: capabilities.md#post-code]: https://github.com/sineferro/roost/blob/main/docs/reference/capabilities.md#post-code
[roost: roost.md#emulationcontrolleryaml]: https://github.com/sineferro/roost/blob/main/docs/reference/roost.md#emulationcontrolleryaml
[roost: roost.md#hardwareyaml]: https://github.com/sineferro/roost/blob/main/docs/reference/roost.md#hardwareyaml
