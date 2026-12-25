# Run a program as a host's software

By default a modelled node's computer boots by the machine's own timers, and nothing answers inside it.
`--host-program FILE` has the node run a program of yours as the software of that computer's host: what an operating system and
its services are on a real server. It is there while the host is up and gone while it is not, so a tool under test that powers
the computer off through the BMC finds the service gone, and finds it again after the next boot. tyto knows nothing of what the
program does. To boot a real operating system, run the host [in a virtual machine](host-vm.md); a node has one of the two.

```
$ cat software
#!/bin/sh
echo "service of node $TYTO_NODE is up"
exec my-service --listen "127.0.0.1:$((8000 + TYTO_NODE))"
$ tyto serve --roost testing/roost --platform host --accounts accounts --host-program ./software
```

`FILE` is a path, or a name looked up on the path of programs, and is run with no arguments: a script gives what a program
needs. `host-program: FILE` in the `--config` file does the same, so each node that you start by its own command has its own.
Only a modelled node whose BMC powers a computer that has a host can run one. A program that is not found or that you may not
run ends the start with exit 2. Nothing is run to try it.

**The program runs as you, with your rights, in no sandbox.** It can read and change what you can. What a client types over
serial over LAN is typed to it, so do not hand its input to a shell where you do not trust the client.

## What the program is told

It has your environment, without any variable that begins with `TYTO_`, since the operator's token is one, and with these:

| variable | |
| --- | --- |
| `TYTO_NODE` | the node's number: 1, or 1 to N with `--count N` |
| `TYTO_COMPUTER` | the computer's id, as the operator API names it |
| `TYTO_SERIAL`, `TYTO_UUID` | the serial number and the UUID of the computer's system, as the node serves them; empty where it shows none |

It is told no address of the node's. It starts in the directory that tyto was started in, in a session of its own with no
terminal.

## What the computer's power does with it

| the computer... | the program... |
| --- | --- |
| is powered on | starts once the POST has walked its states: at boot complete, which the machine shows as with no program |
| hangs in its POST, or finds nothing to boot | does not start |
| is asked to shut down or restart, or its power button is pressed | is sent a SIGTERM. When it ends, the computer turns off, and a restart powers it on again if that was within five minutes. During the POST there is no software to ask, and nothing happens |
| is forced off, or loses its AC | is killed as the power goes, with no signal it can take |
| is reset | is killed as the reset ends, and starts again after the POST |
| is cycled (DC or AC) | is killed, and starts again after the POST once the power is back |
| has [an image installed](operator.md#install-an-image-on-a-computer) | is killed as the install begins, and the same program starts again after the POST that follows it: nothing of the image reaches it |
| gets an NMI, a pulled cable or an inserted image | is not told |

`machine-os` still says how a graceful request is answered: `ignores` sends the program nothing, and `delays` sends the SIGTERM
after the delay. A program that takes no notice of a SIGTERM keeps the computer on until it is forced off.

A program that ends by itself:

- **with status 0** is an operating system that shut down: the computer turns off, as after `poweroff`.
- **with any other status, or by a signal**, is an operating system that crashed. The computer stays on with nothing running, as a
  server does whose kernel panicked, and shows boot complete still, as its BMC knows no better. The run's `failures` lists
  it as `host`, and the log says how it ended. A reset or a power cycle starts it again. So does a program that could
  not be run, and the log says why, as "exec format error" for a script without its first line.

The end of the program itself is what counts, so it must stay in the foreground: one that puts itself in the background has ended.
A script that does not end in `exec` gets the SIGTERM itself, and what it runs does not.

## The console

The program's standard output and error are the host's serial console: serial over LAN and the operator's console read them, and the
machine keeps the last 64 KiB. They are pipes and not a terminal, so many programs hold back their output until a buffer is full.
What a client types is the program's standard input. The operator's `machine-console-write` is refused with 409.

## What it leaves

What the program started ends when it ends, and when tyto does, even by a kill. The program is run under a small reaper, the
`tyto` binary run again, that sees to it. The reaper kills the program's process group and, on Linux, every process below the
program that left the group, as a daemon does. It is not in the group itself, so a program may signal its own whole group, as
`kill 0` does. These get away and are left running:

- **A process of another user**, such as one that `sudo` started: it refuses your signals. Nothing waits for it. Where the program
  itself becomes one, as by `exec sudo`, no SIGTERM reaches it either, and an order that ends it is done after 5 seconds with the
  program still running.
- **What a daemon runs at the program's request**, such as a container of `docker run`: it is the daemon's process and was never
  below the program. Have the program stop it on a SIGTERM, and remove one that an earlier run left as it starts, since a forced
  off gives it no time to.
- **A process that left the group, on any system but Linux.** tyto looks for one on Linux only.

If the reaper itself is killed, that is a crash of the host's software, and tyto ends the program's group alone.

## Snapshots, levels and the clock

A process is no part of a snapshot: `snapshot`, `snapshot-take` and `restore` answer 409 `host-on` while the computer is on or
changing its power, and a snapshot that holds the computer on is refused with `snapshot-host-on`. A move to another firmware
level leaves the program running. `clock-advance` and `clock-scale` work as with no program: they move the POST and the machine's
delays, and the program, which reads the system's own clock, does not see them.
