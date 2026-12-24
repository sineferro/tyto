// SPDX-License-Identifier: BSD-3-Clause

// Package board puts an emulated controller on the board of a node: it wires a controller that runs its own firmware in an
// emulator, package emulated's, to the machine the node models and to the node's sockets.
//
// Toward the machine it is what the board's copper is. The controller has power while the machine has AC. The firmware's input
// lines, the parts on its buses and its clock read what the machine holds; what the firmware drives, its output lines, a flash
// of a part, a new CPLD design or its own reset, is an act of the controller on the machine; and the host's console, its IPMI
// interface and what its BIOS asks at a start go to the firmware. Toward the clients it carries each connection and datagram
// to the firmware untouched, once the faults that the operator set on it are done with.
//
// The package knows its node only as Node says: values and functions, no lock and no other part of it. The operator's lock is
// the node's, taken by Node.Acting: a method that requires it held is one of the node's acts, and every word of the emulator
// that changes the machine is taken as one, as are a flash, a CPLD's new design, the BIOS's answer and an order of a level
// line given again. The clock, the console and a part's answer to the firmware never wait for it, since whoever holds it may
// be waiting for the emulator. What is set on the parts may, where a design or an order is owed, and nobody who holds the lock
// waits for that; Close waits for all of these, so it is called without it. The operator's lock comes before any of the
// package's own, each of which is a leaf: nothing of the node but its clock is called with one held.
package board
