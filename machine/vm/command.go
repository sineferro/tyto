// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// The descriptors the child finds its two streams on.
const (
	qmpFD     = 3
	consoleFD = 4
)

// The disks' PCI addresses: eight functions to a slot, as a slot holds no more, from firstDiskSlot on.
const (
	firstDiskSlot = 0x11
	slotDisks     = 8
	// MaxDisks is the most disks a VM holds: eight in each slot from 0x11 to 0x18, which no other device has.
	MaxDisks = 8 * slotDisks
)

// accelerators is the list the machine is asked to try, best first, with software emulation always last.
func accelerators(goos string) string {
	switch goos {
	case "linux":
		return "kvm:tcg"
	case "darwin":
		return "hvf:tcg"
	}
	return "tcg"
}

// quote doubles the commas of a value of an option, which is how the option's own syntax takes one.
func quote(s string) string { return strings.ReplaceAll(s, ",", ",,") }

// commandLine is the arguments of the program: a PC with its monitor on descriptor 3 and its serial port on 4, no
// default devices, no display, stopped until told to go, and still there once its guest has shut down, and sandboxed if
// asked. Each disk is an NVMe controller of its own, from the address 0x11.0 on, clear of the devices above it.
func commandLine(goos, code, vars string, disks []drive, memory, processors int, sandboxed bool) []string {
	args := []string{
		"-machine", "q35,accel=" + accelerators(goos), "-cpu", "max",
		"-m", strconv.Itoa(memory), "-smp", strconv.Itoa(processors),
		"-nodefaults", "-no-user-config", "-display", "none", "-no-shutdown", "-S",
		"-drive", "if=pflash,unit=0,format=raw,readonly=on,file=" + quote(code),
		"-drive", "if=pflash,unit=1,format=raw,file=" + quote(vars),
		"-chardev", "socket,id=qmp,fd=" + strconv.Itoa(qmpFD), "-object", "monitor-qmp,id=mon0,chardev=qmp",
		"-chardev", "socket,id=con,fd=" + strconv.Itoa(consoleFD), "-serial", "chardev:con",
		"-device", "virtio-rng-pci,addr=0x1e", "-device", "qemu-xhci,id=usb,addr=0x1d",
	}
	if sandboxed {
		// Nothing the program is given spawns: a tap is opened with no script.
		args = append(args, "-sandbox", "on,obsolete=deny,elevateprivileges=deny,spawn=deny,resourcecontrol=deny")
	}
	for i, d := range disks {
		id := "disk" + strconv.Itoa(i)
		args = append(args, "-drive", "if=none,id="+id+",format=raw,file="+quote(d.path),
			"-device", "nvme,drive="+id+",serial="+quote(d.serial)+
				fmt.Sprintf(",addr=0x%x.%d,multifunction=on", firstDiskSlot+i/slotDisks, i%slotDisks))
	}
	return args
}

// rtcArgs start the guest's RTC at the machine clock, which is the node's time at plus offset, to the second, and have it
// run on the host's time from there: through a reset of the guest, and a pause of the program.
func rtcArgs(at time.Time, offset time.Duration) []string {
	return []string{"-rtc", "base=" + at.UTC().Truncate(time.Second).Add(offset).Format("2006-01-02T15:04:05") + ",clock=host"}
}
