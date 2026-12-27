# Set up a guest with cloud-init

A [host in a virtual machine](host-vm.md) boots whatever is on its disk. Where that is an image with cloud-init, such as the cloud
images that Debian, Ubuntu and AlmaLinux publish, tyto can hand it its setup: a name, users and keys, packages, files and
scripts. You bring the image as it is and a directory of seeds. tyto changes nothing in the image.

Leave it off where the software under test provisions the machine: that software then gives cloud-init its data.

## A first setup

Make a directory with a seed in it, from [the example](cloud-init/user_data), put your public key into it, and name the directory
in the settings file of the virtual machine:

```
$ mkdir -p seeds/default
$ cp docs/guides/cloud-init/user_data seeds/default/
$ cat vm.yaml
qemu: /opt/qemu/bin/qemu-system-x86_64
directory: vms
network:
  setup: seeds
```

Put the image, as a raw file, in place as the first disk of each node, `vms/node-1/disk0.raw` and so on. Start the node and power
the machine on. The status lists the setup among the run's divergences, as `host-setup`, with how it stands: not asked for in this
run, taken, finished, succeeded or failed.

It needs a QEMU that can lead a guest to an address outside of the guest's own network, as the project's own can. With another
the start is refused, and says so.

## What a seed holds

`seeds/default` is for every machine. A machine that needs something else has a directory beside it, by its name, `seeds/node-3`
for the third node. Each file is looked for there first, and only where it is not there in `default`.

| File | What it is |
| --- | --- |
| `user_data` | cloud-init's user data: a `#cloud-config` file, a script, or any other form that it takes |
| `vendor_data.json` | vendor data, which the user data overrides: a JSON string that holds a `#cloud-config` file or a script, or a list of them |
| `network_data.json` | the network's configuration, in OpenStack's form; without it the guest asks for an address by DHCP on its first card |
| `files/` | whatever the guest is to fetch, from `http://169.254.169.254/files/`, directories and ranges included, several at once if it likes |

- Each machine needs one of `user_data` and `vendor_data.json`. The start is refused where a machine has neither, where one of the
  three files is larger than 1 MiB, and where a JSON file is not valid. The refusal names the file, and nothing that is in it.
- The three are read as the node starts, and a file in `files/` when the guest asks for it.
- A symbolic link that leads out of the machine's directory, or to nothing, is refused: the start for one of the three files, and
  the guest's request for one in `files/`. The file of the same name in `default` does not stand in for it.
- Every user and program on the guest can read the seed from the service for as long as the guest runs.

## What a template can use

cloud-init fills in user data and vendor data whose first line is `## template: jinja`, so one file can serve many machines:

| In a template | Is |
| --- | --- |
| `{{ v1.local_hostname }}` | the machine's name, `node-1` for the first node, which the guest also takes as its host name |
| `{{ v1.instance_id }}` | its instance id, which is the system UUID that the firmware shows |
| `{{ ds.meta_data.place.rack }}` | a part of where the machine stands, if it was given a place |
| `{{ ds.meta_data.macs[0] }}` | the MAC address of its first card, and so on |

## Say how it went

The example runs its steps with `sh -eu`, which stops at the first that fails, and then posts to
`http://169.254.169.254/succeeded` or `/failed`. `/finished`, which cloud-init's own `phone_home` can use, says only that the setup is
over. The report is as true as your script. tyto keeps the word and nothing of the text that comes with it: look on the guest, in
`/var/log/cloud-init-output.log` and what your script writes, for why.

## Once for a disk

The service is there at each boot, on the guest's own network, but cloud-init sets a machine up once: it writes the instance id to the
disk, and later boots with the same id ask nothing. The id stays the machine's own. So a **new disk** in the same machine is set up
again, from the seed as it is when the node starts, and an old disk takes no changed seed, even if its first setup failed. For that
give it a fresh disk, or run `cloud-init clean` on the guest.

## What to look out for

- **Let the setup reach the disk.** End it with `sync`, as the example does, and shut the guest down rather than cut its power right
  after. A guest whose files were not on the disk yet can come up without a network, for good.
- **The asset tag** of the chassis is `OpenStack Compute` for the guest, by which cloud-init knows such a machine, and in Redfish
  where the chassis shows a tag. Maker, model and serial number stay the machine's own. A firmware image that serves Redfish itself
  shows its own.
- **The setup is of one card**, on the program's own network. One on a tap or a cable, or that leads nowhere, is refused.
