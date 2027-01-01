// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"strconv"
	"time"

	"github.com/sineferro/libhootl/qemu/child"
)

// The accelerators that Settings may state.
const (
	AcceleratorKVM = "kvm"
	AcceleratorTCG = "tcg" // software emulation
)

// The architectures that Settings may state.
const (
	ArchitectureX86 = "x86-64"
	ArchitectureArm = "aarch64"
)

// architecture is what the program's machine is for one: its type, and the firmware's files beside the program.
type architecture struct {
	machine, code, vars string
	kcs                 string   // the device of its KCS interface
	native              string   // the architecture as Go names it
	emulated            string   // the processor where it is sure to be emulated in software
	onePort             bool     // the firmware has its console on the first serial port, whatever the platform says
	noE1000E            bool     // the firmware does not boot from an e1000e
	more                []string // arguments for this type alone
}

var architectures = map[string]architecture{
	ArchitectureX86: {machine: "q35", code: "edk2-x86_64-code.fd", vars: "edk2-i386-vars.fd", kcs: "isa-ipmi-kcs",
		native: "amd64", emulated: "max",
		// The program's chipset watchdog runs on through a reset, and Linux starts it at each boot. So it would reset a
		// guest once more, a minute after its BMC did, where the next system is slow to come up.
		more: []string{"-global", "ICH9-LPC.noreboot=true"}},
	// Its KCS interface is in the slot that a PC has its chipset in, which no other device of ours takes. All that
	// max has for Arm costs twice the time of this processor in emulation.
	// The interrupt controller that it has by default gives all PCI devices 64 message interrupts between them, and the
	// newest gives enough.
	ArchitectureArm: {machine: "virt,gic-version=max", code: "edk2-aarch64-code.fd", vars: "edk2-aarch64-vars.fd",
		kcs: "pci-ipmi-kcs,addr=0x1f", native: "arm64", emulated: "cortex-a76",
		onePort: true, noE1000E: true},
}

// processor is the processor of the machine run by accelerator, or a list to try, on a computer of the architecture goarch.
func (a architecture) processor(accelerator, goarch string) string {
	if goarch != a.native || accelerator == AcceleratorTCG {
		return a.emulated
	}
	return "max"
}

// kvmDevice is what a program that runs with KVM opens.
const kvmDevice = "/dev/kvm"

// accelerators is the list the machine is asked to try where the settings state none, best first, with software emulation
// always last, and alone on a computer of another architecture.
func (a architecture) accelerators(goos, goarch string) string {
	if goarch != a.native {
		return AcceleratorTCG
	}
	switch goos {
	case "linux":
		return "kvm:tcg"
	case "darwin":
		return "hvf:tcg"
	}
	return "tcg"
}

func quote(s string) string { return child.Quote(s) }

// commandLine is the arguments of the program: a machine run by one accelerator or a list to try, with its monitor
// on descriptor 3 and its serial port on 4, no default devices, no display, stopped until told to go, and still there once its
// guest has shut down, and sandboxed if asked. Each disk is an NVMe controller of its own, whose file gives back what the
// guest discards or writes zeros over: a tool that wipes it would fill the file to the size of the disk.
func (s Settings) commandLine(vars string, disks []drive) []string {
	args := []string{
		"-machine", architectures[s.Architecture].machine + ",accel=" + s.Accelerator, "-cpu", s.processor,
		"-m", strconv.Itoa(s.Memory), "-smp", strconv.Itoa(s.Processors),
		"-nodefaults", "-no-user-config", "-display", "none", "-no-shutdown", "-S",
		"-drive", "if=pflash,unit=0,format=raw,readonly=on,file=" + quote(s.Code),
		"-drive", "if=pflash,unit=1,format=raw,file=" + quote(vars),
		"-chardev", "socket,id=qmp,fd=" + strconv.Itoa(child.MonitorFD), "-object", "monitor-qmp,id=mon0,chardev=qmp",
		"-chardev", "socket,id=con,fd=" + strconv.Itoa(child.ConsoleFD), "-serial", "chardev:con",
		"-device", "virtio-rng-pci" + guestPCI.option(rngDevice, 0),
		"-device", "qemu-xhci,id=usb" + guestPCI.option(mediaUSB, 0),
	}
	args = append(args, architectures[s.Architecture].more...)
	if !s.NoSandbox {
		// Nothing the program is given has to spawn: a tap is opened with no script, and a rule connects to a socket.
		args = append(args, "-sandbox", child.Sandbox)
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
