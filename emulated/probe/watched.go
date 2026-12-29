// SPDX-License-Identifier: BSD-3-Clause

package probe

import (
	"slices"

	"github.com/sineferro/tyto/emulated"
)

// banks are the offsets of the direction and the interrupt-enable registers of each bank of 32 lines of the main controller,
// from its base: lines A0 to D7 first.
var banks = [...][2]uint32{{0x004, 0x008}, {0x024, 0x028}, {0x074, 0x098}, {0x07c, 0x0e8}, {0x084, 0x118}, {0x08c, 0x148},
	{0x1e4, 0x178}, {0x1ec, 0x1a8}}

// watched is the pins of the main controller that the firmware has as inputs with their interrupt on, as a service that waits
// for a line's edges has them, or why they are not known. An input the firmware only reads looks as one it never asked for.
func watched(c *emulated.Controller, named []Controller) (out []string, unknown string) {
	i := slices.IndexFunc(named, func(c Controller) bool { return c.Kind == KindMain })
	switch {
	case i < 0:
		return nil, "the image's device tree names no line of the main gpio controller"
	case !named[i].banked || named[i].addr > 1<<32-0x200:
		return nil, "its registers are not laid out as this probe reads them"
	}
	base := uint32(named[i].addr)
	for b, regs := range banks {
		dir, _, err := c.Word(base + regs[0])
		if err == nil {
			var on uint32
			on, _, err = c.Word(base + regs[1])
			dir = on &^ dir
		}
		if err != nil {
			return nil, "the monitor did not read the controller's registers"
		}
		for bit := range 32 {
			if dir>>bit&1 != 0 {
				out = append(out, pinName(b*32+bit))
			}
		}
	}
	return out, ""
}

// The registers of the LPC block that say which of the host's I/O ports the firmware snoops: the enables, a bit for each of two
// channels, and their ports, 16 bits each. The bytes snooped are in the register after, which is not read: that takes them.
const (
	snoopEnables = 0x80
	snoopPorts   = 0x90
)

var snoopOn = [...]uint32{1 << 0, 1 << 2}

// postPort is the port a host writes its POST codes to.
const postPort = 0x80

// hostPorts is the I/O ports of the host that the firmware snoops, by channel, 0 for a channel that is off, or why they are not
// known.
func hostPorts(c *emulated.Controller, lpc uint32) (out [len(snoopOn)]uint16, unknown string) {
	if lpc == 0 {
		return out, "the image's device tree does not say where their registers are"
	}
	on, _, err := c.Word(lpc + snoopEnables)
	ports, _, perr := c.Word(lpc + snoopPorts)
	if err != nil || perr != nil {
		return out, "the monitor did not read their registers"
	}
	for i, bit := range snoopOn {
		if on&bit != 0 {
			out[i] = uint16(ports >> (16 * i)) //nolint:gosec // the channel's half
		}
	}
	return out, ""
}
