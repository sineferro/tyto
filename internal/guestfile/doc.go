// SPDX-License-Identifier: BSD-3-Clause

// Package guestfile writes, of what a roost says of a machine, the files that two other programs read to show the machine's
// devices in its guest: cuckoo's file of a device that is on the PCI bus and does nothing, and owlet's of the GPUs that NVML
// lists. It knows the documented formats of the two and nothing else of them.
//
// A fact that the roost lacks is left out where the format lets it be, and is given by the user where it does not.
package guestfile
