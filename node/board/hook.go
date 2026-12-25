// SPDX-License-Identifier: BSD-3-Clause

//go:build !testhooks

package board

import (
	"github.com/sineferro/tyto/emulated"
	"github.com/sineferro/tyto/machine"
)

// partsFed is the test's hook on the controller's parts having been set to the machine as it was at seq.
func partsFed(uint64) {}

// lineTaken is the test's hook on the controller's word of a line having been taken, and the act it ordered of the machine for
// it, nil for none.
func lineTaken(emulated.Word, machine.Act) {}

// powerRead is the test's hook on the computer's power having been read for an order of a line, before the order.
func powerRead() {}

// spliced is the test's hook on another controller's stream having reached port of the firmware.
func spliced(int) {}

// restartTaken is the test's hook on the machine having been told of a reset the firmware made of its own.
func restartTaken() {}

// relayAt is the test's hook on a fault of a connection or a datagram being at unit.
func relayAt(string) {}
