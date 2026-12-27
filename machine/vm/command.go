// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"strconv"
	"time"

	"github.com/sineferro/tyto/internal/qemu"
)

// The descriptors the child finds its two streams on.
const (
	qmpFD     = 3
	consoleFD = 4
)

// The accelerators that Settings may state.
const (
	AcceleratorKVM = "kvm"
	AcceleratorTCG = "tcg" // software emulation
)

// kvmDevice is what a program that runs with KVM opens.
const kvmDevice = "/dev/kvm"

// accelerators is the list the machine is asked to try where the settings state none, best first, with software emulation
// always last.
func accelerators(goos string) string {
	switch goos {
	case "linux":
		return "kvm:tcg"
	case "darwin":
		return "hvf:tcg"
	}
	return "tcg"
}

func quote(s string) string { return qemu.Quote(s) }

// commandLine is the arguments of the program: a PC run by accel, one accelerator or a list to try, with its monitor
// on descriptor 3 and its serial port on 4, no default devices, no display, stopped until told to go, and still there once its
// guest has shut down, and sandboxed if asked. Each disk is an NVMe controller of its own, whose file gives back what the
// guest discards or writes zeros over: a tool that wipes it would fill the file to the size of the disk.
func commandLine(accel, code, vars string, disks []drive, memory, processors int, sandboxed bool) []string {
	args := []string{
		"-machine", "q35,accel=" + accel, "-cpu", "max",
		"-m", strconv.Itoa(memory), "-smp", strconv.Itoa(processors),
		"-nodefaults", "-no-user-config", "-display", "none", "-no-shutdown", "-S",
		"-drive", "if=pflash,unit=0,format=raw,readonly=on,file=" + quote(code),
		"-drive", "if=pflash,unit=1,format=raw,file=" + quote(vars),
		"-chardev", "socket,id=qmp,fd=" + strconv.Itoa(qmpFD), "-object", "monitor-qmp,id=mon0,chardev=qmp",
		"-chardev", "socket,id=con,fd=" + strconv.Itoa(consoleFD), "-serial", "chardev:con",
		"-device", "virtio-rng-pci" + guestPCI.option(rngDevice, 0),
		"-device", "qemu-xhci,id=usb" + guestPCI.option(mediaUSB, 0),
	}
	if sandboxed {
		// Nothing the program is given has to spawn: a tap is opened with no script, and a command that is denied closes
		// its connection as the one we give would.
		args = append(args, "-sandbox", qemu.Sandbox)
	}
	for i, d := range disks {
		id := "disk" + strconv.Itoa(i)
		args = append(args, "-drive", "if=none,id="+id+",format=raw,discard=unmap,detect-zeroes=unmap,file="+quote(d.path),
			"-device", "nvme,drive="+id+",serial="+quote(d.serial)+guestPCI.option(diskDevice, i))
	}
	return args
}

// rtcArgs start the guest's RTC at the machine clock, which is the node's time at plus offset, to the second, and have it
// run on the host's time from there: through a reset of the guest, and a pause of the program.
func rtcArgs(at time.Time, offset time.Duration) []string {
	return []string{"-rtc", "base=" + at.UTC().Truncate(time.Second).Add(offset).Format("2006-01-02T15:04:05") + ",clock=host"}
}
